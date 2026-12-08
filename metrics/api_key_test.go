package metrics

import (
	"fmt"
	"path/filepath"
	"testing"
)

// keyEv builds an event authenticated by one API key from one source IP.
func keyEv(keyID, name, ip string, ok bool) Event {
	e := ev("p1", ok, 200, 100)
	e.ApiKeyID = keyID
	e.ApiKeyName = name
	e.ClientIP = ip
	return e
}

func TestTopKeysRanksByRequestsAndKeepsLatestName(t *testing.T) {
	reset(t)
	for i := 0; i < 3; i++ {
		Record(keyEv("k1", "old name", "10.0.0.1", true))
	}
	Record(keyEv("k1", "new name", "10.0.0.1", false))
	Record(keyEv("k2", "two", "10.0.0.2", true))

	got := TopKeys(0)
	if len(got) != 2 || got[0].KeyID != "k1" || got[0].Requests != 4 {
		t.Fatalf("top = %+v, want k1 with 4 requests first", got)
	}
	// A rename shows on the next request, so a deleted key still has a label.
	if got[0].Name != "new name" {
		t.Fatalf("name = %q, want the latest", got[0].Name)
	}
	if got[0].Success != 3 || got[0].Failed != 1 {
		t.Fatalf("outcomes = %+v", got[0])
	}
	if l := TopKeys(1); len(l) != 1 {
		t.Fatalf("limit=1 returned %d rows", len(l))
	}
}

// The two leaderboards must add up: unkeyed traffic from a resolved caller is
// one row under the empty key id, and an event with neither key nor IP (an
// internal call) is in neither table.
func TestTopKeysCountsUnkeyedCallersOnly(t *testing.T) {
	reset(t)
	Record(keyEv("", "", "10.0.0.1", true))
	Record(keyEv("", "", "", true))
	got := TopKeys(0)
	if len(got) != 1 || got[0].KeyID != "" || got[0].Requests != 1 {
		t.Fatalf("unkeyed = %+v, want one row with 1 request", got)
	}
}

func TestTopKeysListsSourceIPsBusiestFirst(t *testing.T) {
	reset(t)
	Record(keyEv("k1", "", "10.0.0.1", true))
	for i := 0; i < 2; i++ {
		Record(keyEv("k1", "", "10.0.0.2", true))
	}
	ips := TopKeys(0)[0].IPs
	if len(ips) != 2 || ips[0].IP != "10.0.0.2" || ips[0].Requests != 2 {
		t.Fatalf("ips = %+v, want 10.0.0.2 first with 2", ips)
	}
}

func TestKeyIPTableIsBounded(t *testing.T) {
	reset(t)
	base := nowMs()
	for i := 0; i <= maxIPsPerKey; i++ {
		e := keyEv("k1", "", fmt.Sprintf("10.0.0.%d", i), true)
		e.TimeMs = base + int64(i)
		Record(e)
	}
	ips := TopKeys(0)[0].IPs
	if len(ips) != maxIPsPerKey {
		t.Fatalf("ips = %d, want capped at %d", len(ips), maxIPsPerKey)
	}
	// The least recently seen address is the one evicted.
	for _, ip := range ips {
		if ip.IP == "10.0.0.0" {
			t.Fatalf("oldest IP survived the cap: %+v", ips)
		}
	}
}

func TestTopKeysWindowScopesToHours(t *testing.T) {
	reset(t)
	Record(keyEv("k1", "", "10.0.0.1", true))
	old := keyEv("k2", "", "10.0.0.2", true)
	old.TimeMs = nowMs() - 3*3600000
	Record(old)

	if got := TopKeysWindow(0, 0); len(got) != 2 {
		t.Fatalf("all-time = %d rows, want 2", len(got))
	}
	got := TopKeysWindow(1, 0)
	if len(got) != 1 || got[0].KeyID != "k1" || got[0].Requests != 1 {
		t.Fatalf("1h window = %+v, want only k1", got)
	}
	// 24 h reads the hourly rollups and keeps both.
	if got := TopKeysWindow(24, 0); len(got) != 2 {
		t.Fatalf("24h window = %+v, want 2 rows", got)
	}
	got = TopKeysRange(nowMs()-3600000, 0, 0)
	if len(got) != 1 || got[0].KeyID != "k1" {
		t.Fatalf("1h range = %+v, want only k1", got)
	}
}

// A windowed view lists only the source IPs seen inside the window.
func TestTopKeysWindowListsOnlyIPsSeenInWindow(t *testing.T) {
	reset(t)
	old := keyEv("k1", "", "10.0.0.9", true)
	old.TimeMs = nowMs() - 3*3600000
	Record(old)
	Record(keyEv("k1", "", "10.0.0.1", true))
	ips := TopKeysWindow(1, 0)[0].IPs
	if len(ips) != 1 || ips[0].IP != "10.0.0.1" {
		t.Fatalf("1h ips = %+v, want only 10.0.0.1", ips)
	}
}

func TestKeysPersistRoundTrip(t *testing.T) {
	reset(t)
	for i := 0; i < 2; i++ {
		Record(keyEv("k1", "one", "10.0.0.1", true))
	}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := Save(path); err != nil {
		t.Fatalf("save: %v", err)
	}
	reset(t)
	if err := Load(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	got := TopKeys(0)
	if len(got) != 1 || got[0].Requests != 2 || got[0].Name != "one" {
		t.Fatalf("restored lifetime = %+v", got)
	}
	if len(got[0].IPs) != 1 || got[0].IPs[0].IP != "10.0.0.1" || got[0].IPs[0].Requests != 2 {
		t.Fatalf("restored ips = %+v", got[0].IPs)
	}
	if w := TopKeysWindow(24, 0); len(w) != 1 || w[0].Requests != 2 {
		t.Fatalf("restored 24h window = %+v", w)
	}
}

func TestResetClearsKeys(t *testing.T) {
	reset(t)
	Record(keyEv("k1", "", "10.0.0.1", true))
	Reset()
	if got := TopKeys(0); len(got) != 0 {
		t.Fatalf("after reset = %+v, want empty", got)
	}
}
