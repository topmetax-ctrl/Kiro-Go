package metrics

import (
	"path/filepath"
	"strings"
	"testing"
)

// modelEv builds an event for one client model served by one provider/model.
func modelEv(client, provider, target, upstream string) Event {
	e := ev("p-"+provider, true, 200, 100)
	e.ClientModel = client
	e.ProviderName = provider
	e.TargetModel = target
	e.UpstreamModel = upstream
	return e
}

func TestTopModelsRanksAndListsWhatServedThem(t *testing.T) {
	reset(t)
	for i := 0; i < 3; i++ {
		Record(modelEv("opus", "CPA", "claude-opus-5-5", "claude-opus-5-5-20261101"))
	}
	Record(modelEv("opus", "Backup", "claude-opus-5-5", ""))
	Record(modelEv("sonnet", "Kiro pool", "", ""))

	got := TopModelsWindow(0, 0)
	if len(got) != 2 || got[0].Model != "opus" || got[0].Requests != 4 {
		t.Fatalf("top = %+v, want opus with 4 first", got)
	}
	// The upstream's own name wins over the route target; busiest pair first.
	s := got[0].Served
	if len(s) != 2 || s[0].Provider != "CPA" || s[0].Model != "claude-opus-5-5-20261101" || s[0].Requests != 3 {
		t.Fatalf("served = %+v", s)
	}
	if s[1].Provider != "Backup" || s[1].Model != "claude-opus-5-5" {
		t.Fatalf("second served = %+v, want the target when the upstream names none", s[1])
	}
	// The pool runs a model under its own name.
	if p := got[1].Served; len(p) != 1 || p[0].Model != "sonnet" {
		t.Fatalf("pool served = %+v", p)
	}
}

func TestTopModelsCapsNamesAndTable(t *testing.T) {
	reset(t)
	long := strings.Repeat("x", maxModelNameLen+50)
	Record(modelEv(long, "P", "", ""))
	Record(modelEv("   ", "P", "", ""))
	got := TopModelsWindow(0, 0)
	if len(got) != 1 || len(got[0].Model) != maxModelNameLen {
		t.Fatalf("got %d rows, model len %d; want one row capped at %d", len(got), len(got[0].Model), maxModelNameLen)
	}
	for i := 0; i < maxTrackedModels+5; i++ {
		Record(modelEv("m"+strings.Repeat("y", i%7)+string(rune('a'+i%26))+strings.Repeat("z", i/26), "P", "", ""))
	}
	if n := len(TopModelsWindow(0, 0)); n > maxTrackedModels {
		t.Fatalf("table grew to %d, cap %d", n, maxTrackedModels)
	}
}

func TestTopModelsWindowScopesToHours(t *testing.T) {
	reset(t)
	Record(modelEv("new", "P", "", ""))
	old := modelEv("old", "P", "", "")
	old.TimeMs = nowMs() - 3*3600000
	Record(old)
	if got := TopModelsWindow(1, 0); len(got) != 1 || got[0].Model != "new" {
		t.Fatalf("1h = %+v, want only new", got)
	}
	if got := TopModelsWindow(24, 0); len(got) != 2 {
		t.Fatalf("24h = %+v, want both", got)
	}
	if got := TopModelsRange(nowMs()-3600000, 0, 0); len(got) != 1 || got[0].Model != "new" {
		t.Fatalf("1h range = %+v, want only new", got)
	}
}

func TestModelsPersistRoundTrip(t *testing.T) {
	reset(t)
	for i := 0; i < 2; i++ {
		Record(modelEv("opus", "CPA", "claude-opus-5-5", ""))
	}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := Save(path); err != nil {
		t.Fatalf("save: %v", err)
	}
	reset(t)
	if err := Load(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	got := TopModelsWindow(24, 0)
	if len(got) != 1 || got[0].Requests != 2 || len(got[0].Served) != 1 ||
		got[0].Served[0].Provider != "CPA" || got[0].Served[0].Model != "claude-opus-5-5" {
		t.Fatalf("restored = %+v", got)
	}
}
