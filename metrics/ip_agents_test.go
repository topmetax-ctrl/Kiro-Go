package metrics

import (
	"path/filepath"
	"strings"
	"testing"
)

// uaEv is an IP-attributed event from one User-Agent at a given time.
func uaEv(ip, ua string, timeMs int64) Event {
	e := ipEv(ip, true, 100)
	e.UserAgent = ua
	e.TimeMs = timeMs
	return e
}

func TestNormalizeUserAgent(t *testing.T) {
	cases := map[string]string{
		"":                                   "",
		"claude-cli/2.1.280 (external, cli)": "claude-cli/2.1.280 (external, cli)",
		"  curl/8.7.1  ":                     "curl/8.7.1",
		"evil\r\nX-Injected: 1":              "evil X-Injected: 1",
		"tab\t\tseparated":                   "tab separated",
	}
	for in, want := range cases {
		if got := NormalizeUserAgent(in); got != want {
			t.Errorf("NormalizeUserAgent(%q) = %q, want %q", in, got, want)
		}
	}
	// A caller-controlled header must not choose its own storage size, and the
	// cut must not split a multi-byte rune into invalid UTF-8.
	long := strings.Repeat("é", maxUserAgentLen)
	got := NormalizeUserAgent(long)
	if len(got) > maxUserAgentLen {
		t.Fatalf("len = %d, want <= %d", len(got), maxUserAgentLen)
	}
	if !strings.HasPrefix(long, got) || strings.ContainsRune(got, '�') {
		t.Fatalf("cut mid-rune: %q", got)
	}
}

func TestRecordStoresNormalizedUserAgent(t *testing.T) {
	reset(t)
	Record(uaEv("10.0.0.1", "agent\nwith newline", nowMs()))
	evs, _ := Events(EventFilter{})
	if len(evs) != 1 || evs[0].UserAgent != "agent with newline" {
		t.Fatalf("event UA = %+v", evs)
	}
}

func TestTopIPsListsAgentsBusiestFirst(t *testing.T) {
	reset(t)
	now := nowMs()
	Record(uaEv("10.0.0.1", "claude-cli/2.1.279", now-120000))
	Record(uaEv("10.0.0.1", "curl/8.7.1", now-60000))
	Record(uaEv("10.0.0.1", "claude-cli/2.1.279", now-30000))
	// The newest request is a header-less one-off: it must not displace the
	// client this IP mostly runs. Equal counts fall back to recency.
	Record(uaEv("10.0.0.1", "", now))

	ips := TopIPs(0)
	if len(ips) != 1 {
		t.Fatalf("ips = %+v", ips)
	}
	got := ips[0].Agents
	want := []AgentStat{
		{UserAgent: "claude-cli/2.1.279", Requests: 2, LastUsed: now - 30000},
		{UserAgent: "", Requests: 1, LastUsed: now},
		{UserAgent: "curl/8.7.1", Requests: 1, LastUsed: now - 60000},
	}
	if len(got) != len(want) {
		t.Fatalf("agents = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("agents[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestAgentTableEvictsLeastRecentlySeen(t *testing.T) {
	reset(t)
	now := nowMs()
	for i := 0; i <= maxAgentsPerIP; i++ {
		Record(uaEv("10.0.0.1", "agent/"+string(rune('a'+i)), now-int64(maxAgentsPerIP-i)*1000))
	}
	agents := TopIPs(0)[0].Agents
	if len(agents) != maxAgentsPerIP {
		t.Fatalf("len = %d, want %d", len(agents), maxAgentsPerIP)
	}
	for _, a := range agents {
		if a.UserAgent == "agent/a" {
			t.Fatalf("oldest agent kept, agents = %+v", agents)
		}
	}
	// All counts are equal, so recency orders them: the newest agent leads.
	if agents[0].UserAgent != "agent/"+string(rune('a'+maxAgentsPerIP)) {
		t.Fatalf("newest agent not first: %+v", agents[0])
	}
}

func TestTopIPsWindowListsOnlyAgentsSeenInWindow(t *testing.T) {
	reset(t)
	now := nowMs()
	Record(uaEv("10.0.0.1", "old-client/1.0", now-3*3600000))
	Record(uaEv("10.0.0.1", "new-client/2.0", now))

	if all := TopIPsWindow(0, 0); len(all) != 1 || len(all[0].Agents) != 2 {
		t.Fatalf("all-time agents = %+v", all)
	}
	got := TopIPsWindow(1, 0)
	if len(got) != 1 || len(got[0].Agents) != 1 || got[0].Agents[0].UserAgent != "new-client/2.0" {
		t.Fatalf("1h agents = %+v", got)
	}
	got = TopIPsRange(now-600000, 0, 0)
	if len(got) != 1 || len(got[0].Agents) != 1 || got[0].Agents[0].UserAgent != "new-client/2.0" {
		t.Fatalf("range agents = %+v", got)
	}
}

func TestIPAgentsPersistRoundTrip(t *testing.T) {
	reset(t)
	now := nowMs()
	Record(uaEv("192.168.1.1", "claude-cli/2.1.280", now))
	Record(uaEv("192.168.1.1", "claude-cli/2.1.280", now))
	path := filepath.Join(t.TempDir(), "state.json")
	if err := Save(path); err != nil {
		t.Fatalf("save: %v", err)
	}
	reset(t)
	if err := Load(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	ips := TopIPs(0)
	if len(ips) != 1 || len(ips[0].Agents) != 1 {
		t.Fatalf("restored = %+v", ips)
	}
	if a := ips[0].Agents[0]; a.UserAgent != "claude-cli/2.1.280" || a.Requests != 2 || a.LastUsed != now {
		t.Fatalf("restored agent = %+v", a)
	}
}
