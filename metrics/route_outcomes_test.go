package metrics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func resetRouteOutcomes(t *testing.T) {
	t.Helper()
	routeOutcomes.reset()
	t.Cleanup(routeOutcomes.reset)
}

func TestRouteOutcomesCountPerHourAndRange(t *testing.T) {
	resetRouteOutcomes(t)
	base := (time.Now().UnixMilli()/3_600_000 - 5) * 3_600_000 // start of an hour, 5 h ago
	routeOutcomes.record(RouteFirstAttempt, base+10_000)
	routeOutcomes.record(RouteFirstAttempt, base+20_000)
	routeOutcomes.record(RouteRecoveredRetry, base+30_000)
	routeOutcomes.record(RouteRecoveredFallback, base+3_600_000+1)
	routeOutcomes.record(RouteFinalFailed, base+2*3_600_000+1)
	routeOutcomes.record(RouteCancelled, base+2*3_600_000+2)
	routeOutcomes.record(routeOutcomeKinds, base+2*3_600_000+3) // unknown: ignored

	all, since := RouteOutcomesRange(0, 0)
	if since != base+10_000 {
		t.Fatalf("since = %d, want the first record %d", since, base+10_000)
	}
	want := RouteOutcomeCounts{FirstAttempt: 2, RecoveredRetry: 1, RecoveredFallback: 1, FinalFailed: 1, Cancelled: 1}
	if all != want {
		t.Fatalf("all = %+v, want %+v", all, want)
	}
	// A window cutting the second hour part-way counts that whole hour, like
	// the provider rollups, and leaves the first and third out.
	got, _ := RouteOutcomesRange(base+3_600_000+1800_000, base+2*3_600_000)
	if (got != RouteOutcomeCounts{RecoveredFallback: 1}) {
		t.Fatalf("second hour = %+v", got)
	}
}

func TestRouteOutcomesNeverRecordedReportNoStart(t *testing.T) {
	resetRouteOutcomes(t)
	counts, since := RouteOutcomesRange(0, 0)
	if since != 0 || counts != (RouteOutcomeCounts{}) {
		t.Fatalf("empty store = %+v since %d", counts, since)
	}
}

func TestRouteOutcomesPruneOldHours(t *testing.T) {
	resetRouteOutcomes(t)
	now := time.Now().UnixMilli()
	routeOutcomes.record(RouteFirstAttempt, now-int64(hourWindowHours+3)*3_600_000)
	routeOutcomes.record(RouteFinalFailed, now)
	routeOutcomes.mu.Lock()
	n := len(routeOutcomes.hours)
	routeOutcomes.mu.Unlock()
	if n != 1 {
		t.Fatalf("hours kept = %d, want only the current one", n)
	}
}

func TestResetClearsRouteOutcomes(t *testing.T) {
	reset(t)
	resetRouteOutcomes(t)
	RecordRouteOutcome(RouteFirstAttempt)
	Reset()
	if counts, since := RouteOutcomesRange(0, 0); since != 0 || counts != (RouteOutcomeCounts{}) {
		t.Fatalf("after Reset = %+v since %d", counts, since)
	}
}

func TestRouteOutcomesPersistRoundTrip(t *testing.T) {
	reset(t)
	resetRouteOutcomes(t)
	hourStart := (time.Now().UnixMilli()/3_600_000 - 2) * 3_600_000
	routeOutcomes.record(RouteFirstAttempt, hourStart+1)
	routeOutcomes.record(RouteRecoveredRetry, hourStart+2)
	routeOutcomes.record(RouteRecoveredFallback, hourStart+3_600_000)
	routeOutcomes.record(RouteFinalFailed, hourStart+3_600_000+1)
	routeOutcomes.record(RouteCancelled, hourStart+3_600_000+2)
	before, sinceBefore := RouteOutcomesRange(0, 0)

	path := filepath.Join(t.TempDir(), "forward_stats.json")
	if err := Save(path); err != nil {
		t.Fatal(err)
	}
	routeOutcomes.reset()
	if err := Load(path); err != nil {
		t.Fatal(err)
	}
	after, sinceAfter := RouteOutcomesRange(0, 0)
	if after != before || sinceAfter != sinceBefore {
		t.Fatalf("round trip = %+v since %d, want %+v since %d", after, sinceAfter, before, sinceBefore)
	}
	perHour, _ := RouteOutcomesRange(hourStart, hourStart+3_600_000)
	if (perHour != RouteOutcomeCounts{FirstAttempt: 1, RecoveredRetry: 1}) {
		t.Fatalf("first hour after load = %+v", perHour)
	}
}

// A state file written before the outcome counters existed loads unchanged,
// with no outcomes and no start.
func TestStateFileWithoutRouteOutcomesLoads(t *testing.T) {
	reset(t)
	resetRouteOutcomes(t)
	RecordRouteOutcome(RouteFirstAttempt) // must be replaced by the file's (absent) state
	path := filepath.Join(t.TempDir(), "forward_stats.json")
	legacy := `{"cacheStatsVersion":2,"overall":{"requests":7,"success":6,"failed":1,"totalLatencyMs":70,"lastUsed":1},` +
		`"byProvider":{"p1":{"requests":7,"success":6,"failed":1,"totalLatencyMs":70,"lastUsed":1,"name":"P1","failStreak":1,` +
		`"hours":[{"h":` + jsonInt(time.Now().UnixMilli()/3_600_000) + `,"r":7,"s":6,"f":1}]}},"byRoute":{}}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Load(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	if counts, since := RouteOutcomesRange(0, 0); since != 0 || counts != (RouteOutcomeCounts{}) {
		t.Fatalf("legacy file outcomes = %+v since %d, want none", counts, since)
	}
	if s.overall.requests != 7 {
		t.Fatalf("overall requests = %d, want 7", s.overall.requests)
	}
	if hours, _ := ForwardAttemptHours(0, 0); len(hours) != 1 {
		t.Fatalf("provider rollups = %v, want the legacy hour", hours)
	}
}

// legacyPersistedState is the state file shape before the outcome counters:
// what an older build decodes into.
type legacyPersistedState struct {
	CacheStatsVersion int                          `json:"cacheStatsVersion"`
	Overall           persistedCounter             `json:"overall"`
	ByProvider        map[string]persistedProvider `json:"byProvider"`
	ByRoute           map[string]persistedRoute    `json:"byRoute"`
	ByIP              map[string]persistedIP       `json:"byIp,omitempty"`
	ByKey             map[string]persistedKey      `json:"byKey,omitempty"`
	ByModel           map[string]persistedModel    `json:"byModel,omitempty"`
	ToolStats         map[string]persistedToolAgg  `json:"toolStats,omitempty"`
}

// An older build reads a file that carries the counters: encoding/json skips
// the unknown field, and everything the old build knows survives.
func TestOlderBuildIgnoresRouteOutcomes(t *testing.T) {
	reset(t)
	resetRouteOutcomes(t)
	Record(Event{ProviderID: "p1", ProviderName: "P1", Ok: true, Status: 200, LatencyMs: 5})
	RecordRouteOutcome(RouteFirstAttempt)
	path := filepath.Join(t.TempDir(), "forward_stats.json")
	if err := Save(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		t.Fatal(err)
	}
	if _, ok := probe["routeOutcomes"]; !ok {
		t.Fatal("the saved file carries no routeOutcomes field")
	}
	var old legacyPersistedState
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatalf("older build cannot decode the new file: %v", err)
	}
	if old.Overall.Requests != 1 || old.ByProvider["p1"].Requests != 1 {
		t.Fatalf("older build read overall=%d provider=%d", old.Overall.Requests, old.ByProvider["p1"].Requests)
	}
}

// Recording is the forward path's hot path: within an hour it must not
// allocate, only take its own lock and add one.
func TestRecordRouteOutcomeDoesNotAllocate(t *testing.T) {
	resetRouteOutcomes(t)
	at := time.Now().UnixMilli()
	routeOutcomes.record(RouteFirstAttempt, at) // creates the hour bucket
	allocs := testing.AllocsPerRun(1000, func() {
		routeOutcomes.record(RouteRecoveredRetry, at)
	})
	if allocs != 0 {
		t.Fatalf("allocations per record = %v, want 0", allocs)
	}
}

func BenchmarkRecordRouteOutcome(b *testing.B) {
	routeOutcomes.reset()
	defer routeOutcomes.reset()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		RecordRouteOutcome(RouteFirstAttempt)
	}
}

func TestForwardAttemptHoursExcludesKiroPool(t *testing.T) {
	reset(t)
	now := time.Now().UnixMilli()
	hour := now / 3_600_000
	Record(Event{TimeMs: now, ProviderID: "p1", Ok: true, Status: 200})
	Record(Event{TimeMs: now, ProviderID: "p2", Ok: false, Status: 502})
	Record(Event{TimeMs: now - 3_600_000, ProviderID: "p1", Canceled: true, Status: 499})
	Record(Event{TimeMs: now, ProviderID: KiroPoolID, Ok: true, Status: 200})
	Record(Event{TimeMs: now - 5*3_600_000, ProviderID: KiroPoolID, Ok: true, Status: 200})

	hours, first := ForwardAttemptHours(now-2*3_600_000, now)
	if hours[hour] != 2 || hours[hour-1] != 1 || len(hours) != 2 {
		t.Fatalf("hours = %v, want 2 now and 1 an hour ago, pool left out", hours)
	}
	if first != (hour-1)*3_600_000 {
		t.Fatalf("first = %d, want the oldest non-pool hour %d (the pool's older hour does not count)", first, (hour-1)*3_600_000)
	}
	if hours, first := ForwardAttemptHours(now-10*3_600_000, now-9*3_600_000); len(hours) != 0 || first == 0 {
		t.Fatalf("quiet window = %v first %d", hours, first)
	}
}

func TestForwardAttemptHoursEmptyStore(t *testing.T) {
	reset(t)
	Record(Event{ProviderID: KiroPoolID, Ok: true, Status: 200})
	if hours, first := ForwardAttemptHours(0, 0); len(hours) != 0 || first != 0 {
		t.Fatalf("pool-only store = %v first %d, want nothing", hours, first)
	}
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestRouteOutcomeHoursSumsKindsPerHour(t *testing.T) {
	resetRouteOutcomes(t)
	hour := time.Now().UnixMilli()/3_600_000 - 3
	routeOutcomes.record(RouteFirstAttempt, hour*3_600_000+1)
	routeOutcomes.record(RouteFinalFailed, hour*3_600_000+2)
	routeOutcomes.record(RouteCancelled, (hour+2)*3_600_000)
	hours, since := RouteOutcomeHours(hour*3_600_000, (hour+3)*3_600_000)
	if len(hours) != 2 || hours[hour] != 2 || hours[hour+2] != 1 {
		t.Fatalf("hours = %v, want 2 in the first hour and 1 two hours later", hours)
	}
	if since != hour*3_600_000+1 {
		t.Fatalf("since = %d, want the first record", since)
	}
	if hours, _ := RouteOutcomeHours((hour+1)*3_600_000, (hour+2)*3_600_000); len(hours) != 0 {
		t.Fatalf("quiet hour = %v, want none", hours)
	}
}

// A damaged file that kept its hours but lost the start time starts at its
// oldest hour, so its counts are not read as absent.
func TestRouteOutcomesLoadDerivesStartFromHours(t *testing.T) {
	resetRouteOutcomes(t)
	hour := time.Now().UnixMilli()/3_600_000 - 5
	cutoff := hour - hourWindowHours
	routeOutcomes.load(&persistedRouteOutcomes{Hours: []persistedRouteOutcomeHour{
		{Hour: hour + 2, FirstAttempt: 3},
		{Hour: hour, FinalFailed: 1},
	}}, cutoff)
	counts, since := RouteOutcomesRange(0, 0)
	if since != hour*3_600_000 {
		t.Fatalf("since = %d, want the oldest hour %d", since, hour*3_600_000)
	}
	if (counts != RouteOutcomeCounts{FirstAttempt: 3, FinalFailed: 1}) {
		t.Fatalf("counts = %+v", counts)
	}
	// A saved start is kept as it is.
	routeOutcomes.load(&persistedRouteOutcomes{SinceMs: hour*3_600_000 + 7, Hours: []persistedRouteOutcomeHour{{Hour: hour, FirstAttempt: 1}}}, cutoff)
	if _, since := RouteOutcomesRange(0, 0); since != hour*3_600_000+7 {
		t.Fatalf("saved since = %d, want it unchanged", since)
	}
	// No hours and no start: nothing was ever recorded.
	routeOutcomes.load(&persistedRouteOutcomes{}, cutoff)
	if _, since := RouteOutcomesRange(0, 0); since != 0 {
		t.Fatalf("empty file since = %d, want 0", since)
	}
}

// A provider reset drops that provider's rollups: the hour it fell in and
// every hour before it can no longer vouch for traffic, for any provider.
func TestForwardAttemptHoursStartAfterProviderReset(t *testing.T) {
	reset(t)
	now := time.Now().UnixMilli()
	hour := now / 3_600_000
	for back := int64(0); back <= 3; back++ {
		Record(Event{TimeMs: now - back*3_600_000, ProviderID: "p1", Ok: true, Status: 200})
		Record(Event{TimeMs: now - back*3_600_000, ProviderID: "p2", Ok: true, Status: 200})
	}
	if !ResetProvider("p1") {
		t.Fatal("ResetProvider found no provider")
	}
	// The reset fell in the current hour, so no whole hour after it has begun.
	if hours, first := ForwardAttemptHours(0, 0); len(hours) != 0 || first != 0 {
		t.Fatalf("right after the reset = %v first %d, want nothing vouched for", hours, first)
	}

	// A reset two and a half hours ago: coverage restarts at the next hour.
	s.mu.Lock()
	s.rollupsResetMs = (hour-3)*3_600_000 + 30*60_000
	s.mu.Unlock()
	hours, first := ForwardAttemptHours(0, 0)
	if first != (hour-2)*3_600_000 {
		t.Fatalf("first = %d, want the first whole hour after the reset %d", first, (hour-2)*3_600_000)
	}
	if _, ok := hours[hour-3]; ok || hours[hour-2] != 1 || hours[hour] != 1 {
		t.Fatalf("hours = %v, want p2 only from the hour after the reset (p1's rollups are gone)", hours)
	}
}

// A full reset clears every rollup at once; the hour it fell in holds only
// part of that hour's attempts, so it does not vouch either.
func TestForwardAttemptHoursStartAfterReset(t *testing.T) {
	reset(t)
	Reset()
	Record(Event{ProviderID: "p1", Ok: true, Status: 200})
	if hours, first := ForwardAttemptHours(0, 0); len(hours) != 0 || first != 0 {
		t.Fatalf("after Reset = %v first %d, want nothing vouched for until the next hour", hours, first)
	}
}

func TestRollupsResetTimePersists(t *testing.T) {
	reset(t)
	resetRouteOutcomes(t)
	Record(Event{ProviderID: "p1", Ok: true, Status: 200})
	ResetProvider("p1")
	s.mu.Lock()
	want := s.rollupsResetMs
	s.mu.Unlock()
	if want == 0 {
		t.Fatal("ResetProvider did not stamp the reset time")
	}
	path := filepath.Join(t.TempDir(), "forward_stats.json")
	if err := Save(path); err != nil {
		t.Fatal(err)
	}
	reset(t)
	if err := Load(path); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	got := s.rollupsResetMs
	s.mu.Unlock()
	if got != want {
		t.Fatalf("reset time after load = %d, want %d", got, want)
	}
}
