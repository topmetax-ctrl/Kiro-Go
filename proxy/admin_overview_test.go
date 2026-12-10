package proxy

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"kiro-go/apikey"
	"kiro-go/billing"
	"kiro-go/config"
	"kiro-go/metrics"
)

const overviewTestPassword = "overview-admin-pw"

// overviewTestHandler is a handler over a fresh key store whose clock the
// test moves, with empty metrics and a known admin password.
func overviewTestHandler(t *testing.T) (*Handler, *apikey.Service, *time.Time) {
	t.Helper()
	mustInitConfig(t)
	config.SetPassword(overviewTestPassword)
	overviewLoadMetrics(t, `{}`)
	t.Cleanup(metrics.Reset)
	clock := new(time.Time)
	*clock = time.Now()
	svc, err := apikey.Open(filepath.Join(t.TempDir(), "apikeys.db"), []byte("overview-proxy-test-pepper-32b!!"),
		apikey.Options{Now: func() time.Time { return *clock }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return &Handler{keys: svc}, svc, clock
}

// overviewLoadMetrics replaces the metrics store with a state file's content.
// Tests seed past hours this way: metrics.Reset counts as a reset, after
// which rollups vouch only from the next whole hour, and outcome counters can
// only be backdated through a state file.
func overviewLoadMetrics(t *testing.T, state string) {
	t.Helper()
	metrics.Reset()
	path := filepath.Join(t.TempDir(), "forward_stats.json")
	if err := os.WriteFile(path, []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := metrics.Load(path); err != nil {
		t.Fatal(err)
	}
}

func overviewCommit(t *testing.T, svc *apikey.Service, clock *time.Time, at time.Time, keyID string, in apikey.CommitInput) {
	t.Helper()
	*clock = at
	if in.Endpoint == "" {
		in.Endpoint = "claude"
	}
	if err := svc.Commit(keyID, in); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func overviewNewKey(t *testing.T, svc *apikey.Service, in apikey.CreateInput) (string, string) {
	t.Helper()
	rec, secret, err := svc.Create(in)
	if err != nil {
		t.Fatalf("create %s: %v", in.Name, err)
	}
	return rec.Key.ID, secret
}

// overviewAt builds the response for a query string at a fixed now.
func overviewAt(t *testing.T, h *Handler, rawQuery string, now time.Time) overviewResponse {
	t.Helper()
	q, err := parseOverviewQuery(httptest.NewRequest(http.MethodGet, "/admin/api/overview?"+rawQuery, nil), now)
	if err != nil {
		t.Fatalf("query %q: %v", rawQuery, err)
	}
	return h.buildOverview(context.Background(), q, now)
}

func overviewGet(h *Handler, rawQuery string, password string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/admin/api/overview?"+rawQuery, nil)
	if password != "" {
		r.Header.Set("X-Admin-Password", password)
	}
	rec := httptest.NewRecorder()
	h.handleAdminAPI(rec, r)
	return rec
}

func hourStart(t time.Time) time.Time { return t.Truncate(time.Hour) }

func TestOverviewRequiresAdminPassword(t *testing.T) {
	h, _, _ := overviewTestHandler(t)
	if rec := overviewGet(h, "hours=24", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without password: %d", rec.Code)
	}
	if rec := overviewGet(h, "hours=24", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", rec.Code)
	}
	if rec := overviewGet(h, "hours=24", overviewTestPassword); rec.Code != http.StatusOK {
		t.Fatalf("with password: %d %s", rec.Code, rec.Body.String())
	}
}

func TestOverviewRejectsMalformedRanges(t *testing.T) {
	h, _, _ := overviewTestHandler(t)
	future := time.Now().Add(time.Hour).UnixMilli()
	for _, q := range []string{"hours=abc", "hours=0", "hours=-3", "hours=99999",
		"from=abc", "from=1000&to=500", "from=" + strconv.FormatInt(future, 10)} {
		if rec := overviewGet(h, q, overviewTestPassword); rec.Code != http.StatusBadRequest {
			t.Fatalf("%q: status %d, want 400", q, rec.Code)
		}
	}
	for _, q := range []string{"", "hours=1", "hours=720", "from=" + strconv.FormatInt(time.Now().Add(-3*time.Hour).UnixMilli(), 10)} {
		if rec := overviewGet(h, q, overviewTestPassword); rec.Code != http.StatusOK {
			t.Fatalf("%q: status %d, want 200", q, rec.Code)
		}
	}
}

// lookupPath walks a decoded JSON object; ok is false when a key is missing.
func lookupPath(v interface{}, path string) (interface{}, bool) {
	for _, part := range strings.Split(path, ".") {
		m, isMap := v.(map[string]interface{})
		if !isMap {
			return nil, false
		}
		if v, isMap = m[part]; !isMap {
			return nil, false
		}
	}
	return v, true
}

// Every contract field is present (null allowed), no secret or cost estimate
// leaks, and the figures match what was recorded.
func TestOverviewResponseFollowsContract(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	id, secret := overviewNewKey(t, svc, apikey.CreateInput{Name: "Windows key", Enabled: true})
	for i, outcome := range []string{apikey.OutcomeSuccess, apikey.OutcomeSuccess, apikey.OutcomeFailed} {
		overviewCommit(t, svc, clock, now.Add(-time.Duration(3+i)*time.Hour), id, apikey.CommitInput{
			Outcome: outcome, ClientModel: "claude-opus-5", InputTokens: 1000, OutputTokens: 100, LatencyMs: int64(1000 * (i + 1)),
			CacheReadTokens: overviewI64(800), CacheWriteTokens: overviewI64(100), CacheWrite1hTokens: overviewI64(40),
		})
	}
	*clock = now
	rec := overviewGet(h, "hours=24", overviewTestPassword)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, secret) || strings.Contains(body, secret[len(secret)-8:]) {
		t.Fatal("response carries key secret material")
	}
	if strings.Contains(body, "costUsd") {
		t.Fatal("response carries the metrics cost estimate")
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	paths := []string{
		"generatedAt", "range.from", "range.to", "range.hours", "status.state", "status.reasons",
		"coverage.logical.from", "coverage.logical.partial", "coverage.logical.gaps", "coverage.logical.checkedFrom",
		"coverage.raw.from", "coverage.raw.retentionDays", "coverage.credits.from", "coverage.outcomes.from",
		"kpis.requests.value", "kpis.requests.prev",
		"kpis.tokens.value", "kpis.tokens.input", "kpis.tokens.output", "kpis.tokens.prev",
		"kpis.credits.value", "kpis.credits.amount", "kpis.credits.currency", "kpis.credits.prev",
		"kpis.credits.pricedRequests", "kpis.credits.unpricedRequests", "kpis.credits.unpricedModels",
		"kpis.successRate.value", "kpis.successRate.success", "kpis.successRate.failed", "kpis.successRate.cancelled",
		"kpis.successRate.rejected", "kpis.successRate.prev",
		"kpis.latencyP95.value", "kpis.latencyP95.p50", "kpis.latencyP95.p99", "kpis.latencyP95.count", "kpis.latencyP95.prev",
		"kpis.cacheRead.value", "kpis.cacheRead.read", "kpis.cacheRead.input", "kpis.cacheRead.prev",
		"series.unit", "series.points",
		"tokens.uncachedInput", "tokens.cacheRead", "tokens.cacheWrite", "tokens.cacheWrite5m", "tokens.cacheWrite1h",
		"tokens.ttlFrom", "tokens.output",
		"performance.logicalRequests", "performance.upstreamAttempts", "performance.attemptsPerRequest",
		"performance.hoursFrom", "performance.finalSuccessRate", "performance.outcomes",
		"top.models.from", "top.models.total", "top.models.rank.requests", "top.models.rank.tokens",
		"top.models.rank.credits", "top.models.rank.amount",
		"top.keys.from", "top.keys.total", "top.keys.rank.requests", "top.keys.rank.tokens",
		"top.keys.rank.credits", "top.keys.rank.amount",
		"providers.total", "providers.enabled", "providers.disabled", "providers.states.healthy",
		"providers.states.degraded", "providers.states.cooldown", "providers.states.failing",
		"providers.states.stale", "providers.states.noTraffic", "providers.attention",
		"resources.routes", "resources.models", "resources.modelGroups", "resources.apiKeys.total",
		"resources.apiKeys.active", "resources.apiKeys.lowQuota", "resources.apiKeys.expiringSoon",
		"resources.apiKeys.expired", "attention",
	}
	for _, p := range paths {
		if _, ok := lookupPath(doc, p); !ok {
			t.Errorf("missing %s", p)
		}
	}

	resp := overviewAt(t, h, "hours=24", now)
	k := resp.KPIs
	if *k.Requests.Value != 3 || *k.SuccessRate.Success != 2 || *k.SuccessRate.Failed != 1 || *k.SuccessRate.Cancelled != 0 {
		t.Fatalf("requests/success = %v %+v", *k.Requests.Value, k.SuccessRate)
	}
	if math.Abs(*k.SuccessRate.Value-200.0/3) > 1e-9 {
		t.Fatalf("success rate = %v", *k.SuccessRate.Value)
	}
	if *k.Tokens.Value != 3300 || *k.Tokens.Input != 3000 || *k.Tokens.Output != 300 {
		t.Fatalf("tokens = %+v", k.Tokens)
	}
	if *k.CacheRead.Read != 2400 || *k.CacheRead.Input != 3000 || math.Abs(*k.CacheRead.Value-80) > 1e-9 {
		t.Fatalf("cache read = %+v", k.CacheRead)
	}
	// Two successes (1000 and 2000 ms): with the index rule floor((n-1)p)
	// every percentile is the first.
	if *k.LatencyP95.Count != 2 || *k.LatencyP95.Value != 1000 || *k.LatencyP95.P50 != 1000 || *k.LatencyP95.P99 != 1000 {
		t.Fatalf("latency over successes only = %+v", k.LatencyP95)
	}
	tk := resp.Tokens
	if *tk.UncachedInput != 300 || *tk.CacheWrite != 300 || *tk.CacheWrite1h != 120 || *tk.CacheWrite5m != 180 || *tk.Output != 300 {
		t.Fatalf("tokens block = %+v", tk)
	}
	if k.Credits.Amount != nil || k.Credits.Currency != nil {
		t.Fatal("without a price book the amount cannot be stated")
	}
	if k.Credits.PricedRequests != nil {
		t.Fatal("without a price book pricing coverage cannot be measured")
	}
	keys := resp.Top.Keys
	if keys.Total == nil || keys.Total.Requests != 3 || len(keys.Rank.Requests) != 1 ||
		keys.Rank.Requests[0].ID != id || keys.Rank.Requests[0].Name != "Windows key" || keys.Rank.Requests[0].Share != 100 {
		t.Fatalf("top keys = %+v", keys)
	}
	models := resp.Top.Models
	if models.Total == nil || len(models.Rank.Tokens) != 1 || models.Rank.Tokens[0].Model != "claude-opus-5" {
		t.Fatalf("top models = %+v", models)
	}
	if len(models.Rank.Amount) != 0 || len(keys.Rank.Amount) != 0 {
		t.Fatal("no amount ranking without a price book")
	}
	// Other tests in this package can leave key-store write errors behind;
	// those make the state degraded instead.
	wantState := overviewStateIdle
	if apikey.StoreHealthSnapshot().Status != apikey.StoreStatusOK {
		wantState = overviewStateDegraded
	}
	if resp.Status.State != wantState {
		t.Fatalf("no request in the last hour: state %q, want %q", resp.Status.State, wantState)
	}
}

func overviewI64(v int64) *int64 { return &v }

// Missing data is null, a real zero is 0: before the key store recorded
// anything the range is null, after it an hour without traffic is zero.
func TestOverviewNullVersusZero(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	empty := overviewAt(t, h, "hours=24", now)
	if empty.KPIs.Requests.Value != nil || empty.KPIs.SuccessRate.Value != nil || empty.KPIs.LatencyP95.Count != nil ||
		empty.Top.Keys.Total != nil || empty.Top.Models.Total != nil || empty.Tokens.UncachedInput != nil {
		t.Fatalf("nothing recorded must be null: %+v", empty.KPIs)
	}
	if empty.Coverage.Logical.From != nil || !empty.Coverage.Logical.Partial {
		t.Fatalf("logical coverage = %+v", empty.Coverage.Logical)
	}
	for _, p := range empty.Series.Points {
		if p.Requests != nil {
			t.Fatalf("point %d must be null before recording started", p.T)
		}
	}

	// A fresh store: closed hours, once read, are never read again, and a
	// test clock can backdate a commit into one.
	h, svc, clock = overviewTestHandler(t)
	id, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "k", Enabled: true})
	first := now.Add(-5 * time.Hour)
	overviewCommit(t, svc, clock, first, id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 10, LatencyMs: 50})
	*clock = now
	resp := overviewAt(t, h, "hours=24", now)
	k := resp.KPIs
	if *k.Requests.Value != 1 || *k.SuccessRate.Failed != 0 || *k.SuccessRate.Rejected != 0 {
		t.Fatalf("recorded zeros must be 0: %+v", k)
	}
	if k.Credits.Value != nil || resp.Top.Keys.Total.Credits != nil {
		t.Fatal("nothing was charged under a price book: credits are absent, not 0")
	}
	if k.Requests.Prev != nil {
		t.Fatal("the previous window predates recording: prev must be null")
	}
	if k.CacheRead.Value != nil || *k.CacheRead.Input != 0 {
		t.Fatalf("no cache figures reported: rate null, input 0: %+v", k.CacheRead)
	}
	if got := *resp.Coverage.Logical.From; got != first.Unix()*1000 {
		t.Fatalf("logical.from = %d, want the first recorded request %d", got, first.Unix()*1000)
	}
	if !resp.Coverage.Logical.Partial {
		t.Fatal("recording began inside the range: partial")
	}
	if resp.Tokens.CacheWrite5m != nil || resp.Tokens.TTLFrom != nil {
		t.Fatal("no row reported the cache-write split: null")
	}
	firstHour := hourStart(first).UnixMilli()
	for _, p := range resp.Series.Points {
		switch {
		case p.T < firstHour && p.Requests != nil:
			t.Fatalf("point %d before recording must be null", p.T)
		case p.T > firstHour && (p.Requests == nil || *p.Requests != 0):
			t.Fatalf("point %d after recording began must be 0", p.T)
		case p.T == firstHour && (p.Requests == nil || *p.Requests != 1):
			t.Fatalf("first recorded hour = %v", p.Requests)
		}
	}
}

// The previous window is compared only when the key store was recording
// before it and the metrics can vouch that it has no gap.
func TestOverviewPrevNeedsCoveredPreviousWindow(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	id, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "k", Enabled: true})
	overviewCommit(t, svc, clock, now.Add(-60*time.Hour), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	overviewCommit(t, svc, clock, now.Add(-30*time.Hour), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	overviewCommit(t, svc, clock, now.Add(-31*time.Hour), id, apikey.CommitInput{Outcome: apikey.OutcomeFailed, InputTokens: 1})
	overviewCommit(t, svc, clock, now.Add(-2*time.Hour), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	*clock = now

	if resp := overviewAt(t, h, "hours=24", now); resp.KPIs.Requests.Prev != nil {
		t.Fatal("no metrics rollup can vouch for the previous window: prev must be null")
	}
	metrics.Record(metrics.Event{TimeMs: now.Add(-70 * time.Hour).UnixMilli(), ProviderID: "p1", ProviderName: "P1", Ok: true, Status: 200})
	resp := overviewAt(t, h, "hours=24", now)
	k := resp.KPIs
	if k.Requests.Prev == nil || *k.Requests.Prev != 2 || *k.Requests.Value != 1 {
		t.Fatalf("prev = %v value = %v, want 2 and 1", k.Requests.Prev, *k.Requests.Value)
	}
	if k.SuccessRate.Prev == nil || *k.SuccessRate.Prev != 50 {
		t.Fatalf("prev success rate = %v", k.SuccessRate.Prev)
	}
	if k.LatencyP95.Prev == nil {
		t.Fatal("the previous window is inside raw retention: latency prev")
	}
	if resp.Range.From == nil || *resp.Range.From != now.Add(-24*time.Hour).Unix()*1000 {
		t.Fatalf("range.from = %v", resp.Range.From)
	}
	if resp.Coverage.Logical.Partial {
		t.Fatalf("fully covered range reported partial: %+v", resp.Coverage.Logical)
	}
}

// An hour where forwarding ran but the key store recorded nothing is a gap:
// its points are null, and logical data is said to start at the first
// request after it. Attempts per request counts only the whole hours after
// that start, since the hours before a gap cannot be trusted to hold every
// request. The Kiro pool never makes a gap.
func TestOverviewDetectsRecordingGaps(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	base := hourStart(now)
	id, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "k", Enabled: true})
	attempts := func(at time.Time, provider string, n int) {
		for i := 0; i < n; i++ {
			metrics.Record(metrics.Event{TimeMs: at.UnixMilli(), ProviderID: provider, ProviderName: provider, Ok: true, Status: 200})
		}
	}
	attempts(now.Add(-40*time.Hour), "p1", 1)
	overviewCommit(t, svc, clock, now.Add(-30*time.Hour), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	overviewCommit(t, svc, clock, base.Add(-8*time.Hour+time.Minute), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	attempts(base.Add(-8*time.Hour+time.Minute), "p1", 1)
	gap1, gap2 := base.Add(-6*time.Hour), base.Add(-5*time.Hour)
	attempts(gap1.Add(time.Minute), "p1", overviewGapMinAttempts)
	attempts(gap2.Add(time.Minute), "p1", overviewGapMinAttempts+2)
	attempts(base.Add(-7*time.Hour), "p1", overviewGapMinAttempts-1) // too few to call it a gap
	resume := base.Add(-4*time.Hour + 7*time.Minute)
	overviewCommit(t, svc, clock, resume, id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	attempts(resume, "p1", 1)
	attempts(base.Add(-2*time.Hour), metrics.KiroPoolID, 50) // pool traffic is not the key store's to record
	later := base.Add(-time.Hour + time.Minute)
	overviewCommit(t, svc, clock, later, id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	attempts(later, "p1", 3)
	*clock = now

	resp := overviewAt(t, h, "hours=24", now)
	lc := resp.Coverage.Logical
	if len(lc.Gaps) != 1 || lc.Gaps[0].From != gap1.UnixMilli() || lc.Gaps[0].To != resume.Unix()*1000 {
		t.Fatalf("gaps = %+v, want one from %d to %d", lc.Gaps, gap1.UnixMilli(), resume.Unix()*1000)
	}
	if lc.From == nil || *lc.From != resume.Unix()*1000 || !lc.Partial {
		t.Fatalf("logical = %+v, want from the first request after the gap", lc)
	}
	if lc.CheckedFrom == nil || *lc.CheckedFrom != hourStart(now.Add(-40*time.Hour)).UnixMilli() {
		t.Fatalf("checkedFrom = %v", lc.CheckedFrom)
	}
	if resp.Coverage.Raw.From == nil || *resp.Coverage.Raw.From != resume.Unix()*1000 {
		t.Fatalf("raw.from = %v", resp.Coverage.Raw.From)
	}
	for _, p := range resp.Series.Points {
		inGap := p.T == gap1.UnixMilli() || p.T == gap2.UnixMilli()
		if inGap != (p.Requests == nil) {
			t.Fatalf("point %d: requests %v, gap %v", p.T, p.Requests, inGap)
		}
	}
	perf := resp.Performance
	if perf.UpstreamAttempts == nil || *perf.UpstreamAttempts != 3 {
		t.Fatalf("attempts = %v: only whole hours after the gap count, and never the pool", perf.UpstreamAttempts)
	}
	if *perf.LogicalRequests != 1 || perf.AttemptsPerRequest == nil || *perf.AttemptsPerRequest != 3 ||
		perf.HoursFrom == nil || *perf.HoursFrom != base.Add(-3*time.Hour).UnixMilli() {
		t.Fatalf("performance = %+v", perf)
	}
	found := false
	for _, a := range resp.Attention {
		if a.Kind == overviewAttentionDataPartial && a.Count == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("attention = %+v, want data_partial", resp.Attention)
	}
	if resp.KPIs.Requests.Prev != nil {
		t.Fatal("the previous window was not checkable from its start: prev null")
	}
}

// Money follows each request's own price version, including the hour in
// which a new book became active; unpriced successes are listed.
func TestOverviewAmountsFollowEachRequestsVersion(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	switchHour := hourStart(now).Add(-3 * time.Hour)
	id, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "k", Enabled: true})

	book := billing.Default()
	book.UnitPrice = 4000
	*clock = switchHour.Add(-2 * time.Hour)
	v1, err := svc.SavePriceBook(book, "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	overviewCommit(t, svc, clock, switchHour.Add(10*time.Minute), id, apikey.CommitInput{
		Outcome: apikey.OutcomeSuccess, ClientModel: "claude-a", InputTokens: 10, Credits: 1000, PriceVersion: v1.Version})
	book.UnitPrice = 5000
	*clock = switchHour.Add(30 * time.Minute)
	v2, err := svc.SavePriceBook(book, "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	overviewCommit(t, svc, clock, switchHour.Add(40*time.Minute), id, apikey.CommitInput{
		Outcome: apikey.OutcomeSuccess, ClientModel: "claude-b", InputTokens: 10, Credits: 2000, PriceVersion: v2.Version})
	overviewCommit(t, svc, clock, now.Add(-time.Hour), id, apikey.CommitInput{
		Outcome: apikey.OutcomeSuccess, ClientModel: "gpt-x", InputTokens: 10})
	*clock = now

	resp := overviewAt(t, h, "hours=24", now)
	c := resp.KPIs.Credits
	const want = 1000*4000/1e6 + 2000*5000/1e6
	if c.Amount == nil || math.Abs(*c.Amount-want) > 1e-9 || *c.Value != 3000 || c.Currency == nil || *c.Currency != "VND" {
		t.Fatalf("credits = %+v amount %v", c, c.Amount)
	}
	if *c.PricedRequests != 2 || *c.UnpricedRequests != 1 || len(c.UnpricedModels) != 1 || c.UnpricedModels[0].Model != "gpt-x" {
		t.Fatalf("pricing coverage = %+v", c)
	}
	if tk := resp.Top.Keys.Total; tk == nil || tk.Amount == nil || math.Abs(*tk.Amount-want) > 1e-9 {
		t.Fatalf("top keys must value the switch hour exactly: %+v", tk)
	}
	if rank := resp.Top.Models.Rank.Amount; len(rank) != 2 || rank[0].Model != "claude-b" || math.Abs(*rank[0].Amount-10) > 1e-9 {
		t.Fatalf("model amount rank = %+v", rank)
	}
	if resp.Coverage.Credits.From == nil || *resp.Coverage.Credits.From != switchHour.Add(10*time.Minute).Unix()*1000 {
		t.Fatalf("credits.from = %v", resp.Coverage.Credits.From)
	}
	var sum float64
	for _, p := range resp.Series.Points {
		if p.Amount != nil {
			sum += *p.Amount
		}
	}
	if math.Abs(sum-want) > 1e-9 {
		t.Fatalf("series amounts sum to %v, want %v", sum, want)
	}
	found := false
	for _, a := range resp.Attention {
		if a.Kind == overviewAttentionPricingMissing && a.Count == 1 && len(a.Models) == 1 && a.Models[0] == "gpt-x" && a.Target == overviewTargetPricing {
			found = true
		}
	}
	if !found {
		t.Fatalf("attention = %+v, want pricing_missing for gpt-x", resp.Attention)
	}
}

func TestOverviewKeyStatesAndAttention(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	*clock = now.Add(-48 * time.Hour)
	expiredAt, soon := now.Add(-time.Hour), now.Add(3*24*time.Hour)
	expired, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "expired", Enabled: true, ExpiresAt: &expiredAt})
	expiring, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "expiring", Enabled: true, ExpiresAt: &soon})
	low, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "low", Enabled: true, CreditLimit: 100})
	overviewNewKey(t, svc, apikey.CreateInput{Name: "off", Enabled: false})
	overviewNewKey(t, svc, apikey.CreateInput{Name: "plain", Enabled: true})
	overviewCommit(t, svc, clock, now.Add(-time.Hour), low, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, Credits: 95})
	if _, err := svc.CreateModelGroup(apikey.ModelGroupInput{Name: "VIP", Models: []string{"m"}}); err != nil {
		t.Fatal(err)
	}
	*clock = now

	resp := overviewAt(t, h, "hours=24", now)
	got := *resp.Resources.APIKeys
	if got != (overviewKeyCounts{Total: 5, Active: 3, LowQuota: 1, ExpiringSoon: 1, Expired: 1}) {
		t.Fatalf("key counts = %+v", got)
	}
	if resp.Resources.ModelGroups == nil || *resp.Resources.ModelGroups != 1 {
		t.Fatalf("model groups = %v", resp.Resources.ModelGroups)
	}
	want := map[string]string{overviewAttentionKeyExpired: expired, overviewAttentionKeyLowQuota: low, overviewAttentionKeyExpiring: expiring}
	for _, a := range resp.Attention {
		id, ok := want[a.Kind]
		if !ok {
			continue
		}
		if a.Count != 1 || len(a.Keys) != 1 || a.Keys[0].ID != id || a.Target != overviewTargetKeys {
			t.Fatalf("%s = %+v", a.Kind, a)
		}
		delete(want, a.Kind)
	}
	if len(want) > 0 {
		t.Fatalf("missing attention items: %v", want)
	}
}

// Without a readable key store the status is unknown and store figures are
// null, while runtime blocks still answer.
func TestOverviewWithoutKeyStore(t *testing.T) {
	mustInitConfig(t)
	metrics.Reset()
	t.Cleanup(metrics.Reset)
	metrics.RecordRouteOutcome(metrics.RouteFirstAttempt)
	now := time.Now()
	resp := overviewAt(t, &Handler{}, "hours=24", now)
	if resp.Status.State != overviewStateUnknown || len(resp.Status.Reasons) != 1 || resp.Status.Reasons[0] != overviewReasonStoreUnhealthy {
		t.Fatalf("status = %+v", resp.Status)
	}
	if resp.KPIs.Requests.Value != nil || resp.Resources.APIKeys != nil || resp.Top.Keys.Total != nil {
		t.Fatal("store figures must be null")
	}
	if resp.Range.From == nil || *resp.Range.From != now.Add(-24*time.Hour).Unix()*1000 {
		t.Fatalf("range = %+v", resp.Range)
	}
	if resp.Performance.Outcomes == nil || resp.Performance.Outcomes.FirstAttempt != 1 || resp.Coverage.Outcomes.From == nil {
		t.Fatalf("outcome counters come from metrics: %+v", resp.Performance.Outcomes)
	}
	if len(resp.Attention) == 0 || resp.Attention[0].Kind != overviewAttentionStoreUnhealthy {
		t.Fatalf("attention = %+v", resp.Attention)
	}
}

func TestOverviewOutcomesStartEmpty(t *testing.T) {
	h, _, _ := overviewTestHandler(t)
	now := time.Now()
	if resp := overviewAt(t, h, "hours=24", now); resp.Performance.Outcomes != nil || resp.Coverage.Outcomes.From != nil {
		t.Fatal("no outcome recorded yet: null")
	}
	metrics.RecordRouteOutcome(metrics.RouteRecoveredFallback)
	metrics.RecordRouteOutcome(metrics.RouteFinalFailed)
	resp := overviewAt(t, h, "hours=24", time.Now())
	o := resp.Performance.Outcomes
	if o == nil || o.RecoveredFallback != 1 || o.FinalFailed != 1 || o.FirstAttempt != 0 || resp.Coverage.Outcomes.From == nil {
		t.Fatalf("outcomes = %+v", o)
	}
}

// Beyond seven days the series is per day, cut at midnight UTC+7.
func TestOverviewSeriesUnits(t *testing.T) {
	h, _, _ := overviewTestHandler(t)
	now := time.Now()
	if s := overviewAt(t, h, "hours=168", now).Series; s.Unit != "hour" || len(s.Points) < 168 || len(s.Points) > 169 {
		t.Fatalf("7 days: unit %s, %d points", s.Unit, len(s.Points))
	}
	s := overviewAt(t, h, "hours=720", now).Series
	if s.Unit != "day" || len(s.Points) < 30 || len(s.Points) > 31 {
		t.Fatalf("30 days: unit %s, %d points", s.Unit, len(s.Points))
	}
	for _, p := range s.Points {
		if (p.T/1000+overviewDayUTCOffset)%86400 != 0 {
			t.Fatalf("day point %d is not a UTC+7 midnight", p.T)
		}
	}
}

func TestCutOverviewWindow(t *testing.T) {
	H := int64(1_796_000_400) // an hour start
	m := int64(60)
	cases := []struct {
		name                  string
		from, to, now, raw    int64
		wantFrom, wantTo      int64
		firstWhole, lastWhole int64
		edges                 [][2]int64
	}{
		{"aligned up to now", H, H + 130*m + 1, H + 130*m, H - 3600, H, H + 130*m + 1, H, H + 7200, nil},
		{"leading partial", H + 20*m, H + 130*m + 1, H + 130*m, H - 3600, H + 20*m, H + 130*m + 1, H + 3600, H + 7200, [][2]int64{{H + 20*m, H + 3600}}},
		{"both edges cut", H + 20*m, H + 130*m, H + 300*m, H - 3600, H + 20*m, H + 130*m, H + 3600, H + 3600,
			[][2]int64{{H + 20*m, H + 3600}, {H + 7200, H + 130*m}}},
		{"inside one hour", H + 10*m, H + 40*m, H + 300*m, H - 3600, H + 10*m, H + 40*m, H + 3600, H - 3600, [][2]int64{{H + 10*m, H + 40*m}}},
		{"edges older than raw retention widen", H + 20*m, H + 130*m, H + 300*m, H + 3*3600, H, H + 3*3600, H, H + 7200, nil},
		{"open hour only", H + 130*m, H + 150*m + 1, H + 150*m, H - 3600, H + 130*m, H + 150*m + 1, H + 3*3600, H + 7200,
			[][2]int64{{H + 130*m, H + 150*m + 1}}},
	}
	for _, c := range cases {
		w := cutOverviewWindow(c.from, c.to, c.now, c.raw)
		if w.from != c.wantFrom || w.to != c.wantTo || w.firstWhole != c.firstWhole || w.lastWhole != c.lastWhole {
			t.Fatalf("%s: window %+v", c.name, w)
		}
		if len(w.edges) != len(c.edges) {
			t.Fatalf("%s: edges %v, want %v", c.name, w.edges, c.edges)
		}
		for i := range c.edges {
			if w.edges[i] != c.edges[i] {
				t.Fatalf("%s: edges %v, want %v", c.name, w.edges, c.edges)
			}
		}
	}
}

func TestClassifyProviderHealth(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) int64 { return now.Add(-d).UnixMilli() }
	cases := []struct {
		name string
		in   providerHealthInput
		want string
	}{
		{"disabled wins over failures", providerHealthInput{enabled: false, failStreak: 50, lastFailMs: ago(time.Second)}, providerStateDisabled},
		{"enabled without outcomes is not healthy", providerHealthInput{enabled: true}, providerStateNoTraffic},
		{"old evidence is stale, not failing", providerHealthInput{enabled: true, failStreak: 500, lastFailMs: ago(providerStaleAfter + time.Hour)}, providerStateStale},
		{"old success is stale", providerHealthInput{enabled: true, lastOkMs: ago(providerStaleAfter)}, providerStateStale},
		{"cooldown inside the window", providerHealthInput{enabled: true, failStreak: forwardCooldownThreshold, lastFailMs: ago(forwardCooldownWindow / 2)}, providerStateCooldown},
		{"failing after the window", providerHealthInput{enabled: true, failStreak: forwardCooldownThreshold, lastFailMs: ago(forwardCooldownWindow + time.Second), lastOkMs: ago(time.Hour)}, providerStateFailing},
		{"streak below threshold", providerHealthInput{enabled: true, failStreak: forwardCooldownThreshold - 1, lastFailMs: ago(time.Second), lastOkMs: ago(time.Minute), success: 100}, providerStateHealthy},
		{"degraded under the rate", providerHealthInput{enabled: true, lastOkMs: ago(time.Minute), success: 17, failed: 3}, providerStateDegraded},
		{"at the rate is healthy", providerHealthInput{enabled: true, lastOkMs: ago(time.Minute), success: 18, failed: 2}, providerStateHealthy},
		{"too few attempts to degrade", providerHealthInput{enabled: true, lastOkMs: ago(time.Minute), success: 5, failed: 5}, providerStateHealthy},
	}
	for _, c := range cases {
		if got := classifyProviderHealth(c.in, now); got != c.want {
			t.Fatalf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestBuildOverviewProvidersCountsAndOrders(t *testing.T) {
	now := time.Now()
	ms := func(d time.Duration) int64 { return now.Add(-d).UnixMilli() }
	providers := []config.UpstreamProvider{
		{ID: metrics.KiroPoolID, Name: "pool", Enabled: true},
		{ID: "off", Name: "Off", Enabled: false},
		{ID: "new", Name: "New", Enabled: true},
		{ID: "ok", Name: "Ok", Enabled: true},
		{ID: "deg", Name: "Deg", Enabled: true},
		{ID: "fail", Name: "Fail", Enabled: true},
		{ID: "cool", Name: "Cool", Enabled: true},
	}
	for i := 0; i < overviewProviderAttentionMax; i++ {
		id := "fail" + string(rune('a'+i))
		providers = append(providers, config.UpstreamProvider{ID: id, Name: id, Enabled: true})
	}
	stats := []metrics.ProviderStat{
		{ProviderID: metrics.KiroPoolID, FailStreak: 99, LastFail: ms(time.Minute)},
		{ProviderID: "ok", LastOk: ms(time.Minute), Success: 100},
		{ProviderID: "deg", LastOk: ms(time.Minute), Success: 10, Failed: 20},
		{ProviderID: "fail", FailStreak: 500, LastFail: ms(time.Hour)},
		{ProviderID: "cool", FailStreak: 3, LastFail: ms(time.Second)},
	}
	for i := 0; i < overviewProviderAttentionMax; i++ {
		stats = append(stats, metrics.ProviderStat{ProviderID: "fail" + string(rune('a'+i)), FailStreak: int64(10 + i), LastFail: ms(time.Hour)})
	}
	got := buildOverviewProviders(providers, stats, now)
	if got.Total != len(providers)-1 || got.Disabled != 1 || got.Enabled != len(providers)-2 {
		t.Fatalf("totals = %d/%d/%d", got.Total, got.Enabled, got.Disabled)
	}
	want := overviewProviderStates{Healthy: 1, Degraded: 1, Cooldown: 1, Failing: 1 + overviewProviderAttentionMax, NoTraffic: 1}
	if got.States != want {
		t.Fatalf("states = %+v, want %+v", got.States, want)
	}
	if len(got.Attention) != overviewProviderAttentionMax || got.Attention[0].ID != "cool" || got.Attention[1].ID != "fail" {
		t.Fatalf("attention order = %+v", got.Attention)
	}
	for _, row := range got.Attention {
		if row.ID == metrics.KiroPoolID || row.State == providerStateDegraded {
			t.Fatalf("unexpected attention row %+v (pool excluded, degraded ranks after the cap)", row)
		}
	}
	if got.Attention[0].LastOk != nil || got.Attention[0].LastFail == nil {
		t.Fatal("a time that never happened is null")
	}
}

// Credits before the first request charged under a price book are the
// upstream's metering, another unit: every credit and amount figure before it
// is null, and the previous window is compared only when priced from its
// start.
func TestOverviewCreditsStartAtTheFirstPricedRequest(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	base := hourStart(now)
	id, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "k", Enabled: true})
	metered := func(at time.Time, credits float64) {
		overviewCommit(t, svc, clock, at, id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, ClientModel: "m-old", InputTokens: 1, Credits: credits})
	}
	metered(base.Add(-60*time.Hour+10*time.Minute), 0.1)
	metered(base.Add(-40*time.Hour+10*time.Minute), 0.5)
	book := billing.Default()
	book.UnitPrice = 4000
	*clock = base.Add(-27 * time.Hour)
	v1, err := svc.SavePriceBook(book, "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	pricedFrom := base.Add(-26*time.Hour + 10*time.Minute)
	overviewCommit(t, svc, clock, pricedFrom, id, apikey.CommitInput{
		Outcome: apikey.OutcomeSuccess, ClientModel: "m-a", InputTokens: 1, Credits: 1000, PriceVersion: v1.Version})
	overviewCommit(t, svc, clock, base.Add(-2*time.Hour+10*time.Minute), id, apikey.CommitInput{
		Outcome: apikey.OutcomeSuccess, ClientModel: "m-b", InputTokens: 1, Credits: 4000, PriceVersion: v1.Version})
	*clock = now
	metrics.Record(metrics.Event{TimeMs: now.Add(-70 * time.Hour).UnixMilli(), ProviderID: "p1", ProviderName: "P1", Ok: true, Status: 200})

	day := overviewAt(t, h, "hours=24", now)
	if day.KPIs.Requests.Prev == nil {
		t.Fatal("the previous window is covered: requests prev")
	}
	if c := day.KPIs.Credits; c.Value == nil || *c.Value != 4000 || c.Prev != nil {
		t.Fatalf("24h credits = %v prev %v: the previous window started before the first priced request", c.Value, c.Prev)
	}
	if c := overviewAt(t, h, "hours=12", now).KPIs.Credits; c.Prev == nil || *c.Prev != 0 {
		t.Fatalf("12h credits prev = %v, want 0: that window is priced from its start", c.Prev)
	}

	two := overviewAt(t, h, "hours=48", now)
	const amount = 5000 * 4000 / 1e6
	if c := two.KPIs.Credits; c.Value == nil || *c.Value != 5000 || c.Amount == nil || math.Abs(*c.Amount-amount) > 1e-9 {
		t.Fatalf("48h credits = %v amount %v, want only the priced 5000", c.Value, c.Amount)
	}
	if f := two.Coverage.Credits.From; f == nil || *f != pricedFrom.UnixMilli() {
		t.Fatalf("credits.from = %v, want the first priced request", f)
	}
	meteredHour := hourStart(base.Add(-40 * time.Hour)).UnixMilli()
	for _, p := range two.Series.Points {
		switch {
		case p.T == meteredHour && (p.Requests == nil || *p.Requests != 1 || p.Credits != nil || p.Amount != nil):
			t.Fatalf("metered hour = requests %v credits %v amount %v, want 1, null, null", p.Requests, p.Credits, p.Amount)
		case p.T < hourStart(pricedFrom).UnixMilli() && (p.Credits != nil || p.Amount != nil):
			t.Fatalf("point %d before the first priced request has credits %v", p.T, p.Credits)
		case p.T >= hourStart(pricedFrom).UnixMilli() && p.Requests != nil && p.Credits == nil:
			t.Fatalf("point %d after the first priced request lacks credits", p.T)
		}
	}
	if tk := two.Top.Keys.Total; tk == nil || tk.Credits == nil || *tk.Credits != 5000 || tk.Amount == nil || math.Abs(*tk.Amount-amount) > 1e-9 {
		t.Fatalf("top keys total = %+v", tk)
	}
	tm := two.Top.Models
	if tm.Total == nil || tm.Total.Credits == nil || *tm.Total.Credits != 5000 ||
		len(tm.Rank.Credits) != 2 || tm.Rank.Credits[0].Model != "m-b" || *tm.Rank.Credits[0].Credits != 4000 {
		t.Fatalf("top models = %+v", tm)
	}

	from, to := base.Add(-45*time.Hour).UnixMilli(), base.Add(-30*time.Hour).UnixMilli()
	old := overviewAt(t, h, "from="+strconv.FormatInt(from, 10)+"&to="+strconv.FormatInt(to, 10), now)
	if v := old.KPIs.Requests.Value; v == nil || *v != 1 {
		t.Fatalf("requests before pricing = %v", v)
	}
	if c := old.KPIs.Credits; c.Value != nil || c.Amount != nil || old.Coverage.Credits.From != nil {
		t.Fatalf("a range before the first priced request has no credit figure: %+v", c)
	}
	if tk := old.Top.Keys; tk.Total == nil || tk.Total.Credits != nil || tk.Total.Amount != nil || len(tk.Rank.Credits) != 0 ||
		len(tk.Rank.Requests) != 1 || tk.Rank.Requests[0].Credits != nil {
		t.Fatalf("top keys before pricing = %+v", tk)
	}
	if tm := old.Top.Models; tm.Total == nil || tm.Total.Credits != nil || len(tm.Rank.Requests) != 1 || tm.Rank.Requests[0].Credits != nil {
		t.Fatalf("top models before pricing = %+v", tm)
	}
	for _, p := range old.Series.Points {
		if p.Credits != nil || p.Amount != nil {
			t.Fatalf("point %d before pricing has credits %v", p.T, p.Credits)
		}
	}
}

// After a provider reset the metrics no longer vouch for the hours before
// it, so they can neither show a gap nor count as covered.
func TestOverviewProviderResetStopsVouchingForEarlierHours(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	base := hourStart(now)
	id, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "k", Enabled: true})
	overviewCommit(t, svc, clock, now.Add(-30*time.Hour), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	*clock = now
	metrics.Record(metrics.Event{TimeMs: now.Add(-40 * time.Hour).UnixMilli(), ProviderID: "p2", ProviderName: "P2", Ok: true, Status: 200})
	for i := 0; i < overviewGapMinAttempts; i++ {
		metrics.Record(metrics.Event{TimeMs: base.Add(-5*time.Hour + time.Minute).UnixMilli(), ProviderID: "p1", ProviderName: "P1", Ok: true, Status: 200})
	}
	before := overviewAt(t, h, "hours=24", now)
	if len(before.Coverage.Logical.Gaps) != 1 || before.Coverage.Logical.CheckedFrom == nil || before.Performance.UpstreamAttempts == nil {
		t.Fatalf("before the reset: gaps %v checkedFrom %v attempts %v", before.Coverage.Logical.Gaps,
			before.Coverage.Logical.CheckedFrom, before.Performance.UpstreamAttempts)
	}
	if !metrics.ResetProvider("p1") {
		t.Fatal("ResetProvider found no provider")
	}
	after := overviewAt(t, h, "hours=24", now)
	if len(after.Coverage.Logical.Gaps) != 0 || after.Coverage.Logical.CheckedFrom != nil ||
		after.Performance.UpstreamAttempts != nil || after.Performance.AttemptsPerRequest != nil {
		t.Fatalf("after the reset: gaps %v checkedFrom %v attempts %v, want none vouched for", after.Coverage.Logical.Gaps,
			after.Coverage.Logical.CheckedFrom, after.Performance.UpstreamAttempts)
	}
}

// Attempts per request divides by the outcome counters where they cover an
// hour (exactly the forwarded requests) and by the key store's requests only
// before that.
func TestOverviewAttemptsPerRequestUsesOutcomeCounters(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	base := hourStart(now)
	hour := base.Unix() / 3600
	overviewLoadMetrics(t, `{"byProvider":{"p1":{"name":"P1","hours":[`+
		`{"h":`+strconv.FormatInt(hour-6, 10)+`,"r":2,"s":2,"f":0},`+
		`{"h":`+strconv.FormatInt(hour-3, 10)+`,"r":6,"s":5,"f":1}]}},`+
		`"routeOutcomes":{"since":`+strconv.FormatInt((hour-5)*3_600_000, 10)+`,"hours":[`+
		`{"h":`+strconv.FormatInt(hour-3, 10)+`,"fa":2,"ff":1}]}}`)
	id, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "k", Enabled: true})
	// Recording began before the range, so the key store is complete for all of it.
	overviewCommit(t, svc, clock, base.Add(-10*time.Hour), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	overviewCommit(t, svc, clock, base.Add(-6*time.Hour+10*time.Minute), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	for i := 0; i < 5; i++ { // keyed requests, some of them served by the Kiro pool
		overviewCommit(t, svc, clock, base.Add(-3*time.Hour+10*time.Minute), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	}
	*clock = now

	p := overviewAt(t, h, "hours=8", now).Performance
	if p.LogicalRequests == nil || *p.LogicalRequests != 1+3 || *p.UpstreamAttempts != 2+6 {
		t.Fatalf("logical %v attempts %v, want 1 from the key store and 3 from the counters, 8 attempts", p.LogicalRequests, p.UpstreamAttempts)
	}
	if p.AttemptsPerRequest == nil || *p.AttemptsPerRequest != 2 || p.HoursFrom == nil || *p.HoursFrom != base.Add(-6*time.Hour).UnixMilli() {
		t.Fatalf("performance = %+v", p)
	}
}

// A key store that fails to read leaves every block that depends on it null,
// says so in the status and attention, and keeps the runtime blocks.
func TestOverviewStoreFailureLeavesStoreBlocksNull(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	id, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "k", Enabled: true})
	overviewCommit(t, svc, clock, now.Add(-2*time.Hour), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	*clock = now
	built := overviewAt(t, h, "hours=24", now)
	if built.KPIs.Requests.Value == nil || built.Resources.APIKeys == nil {
		t.Fatal("a readable store fills its blocks")
	}

	assertNull := func(name string, r overviewResponse) {
		t.Helper()
		if r.KPIs.Requests.Value != nil || r.KPIs.Credits.Value != nil || r.Top.Keys.Total != nil || r.Top.Models.Total != nil ||
			r.Resources.APIKeys != nil || r.Resources.ModelGroups != nil || len(r.Series.Points) != 0 ||
			r.Coverage.Logical.From != nil || r.Coverage.Raw.From != nil || r.Performance.LogicalRequests != nil || r.Tokens.Output != nil {
			t.Fatalf("%s: store blocks must be null: %+v", name, r)
		}
	}
	// A failure part-way leaves no half-built figure behind.
	b := &overviewBuilder{resp: &built, records: []apikey.Record{{}}}
	b.dropStoreBlocks(now.UnixMilli())
	assertNull("dropped", built)
	if b.records != nil {
		t.Fatal("key records must go with the blocks")
	}

	_ = svc.Close()
	resp := overviewAt(t, h, "hours=24", now)
	assertNull("closed store", resp)
	if resp.Status.State != overviewStateUnknown || len(resp.Status.Reasons) == 0 || resp.Status.Reasons[0] != overviewReasonStoreUnhealthy {
		t.Fatalf("status = %+v", resp.Status)
	}
	if len(resp.Attention) == 0 || resp.Attention[0].Kind != overviewAttentionStoreUnhealthy {
		t.Fatalf("attention = %+v", resp.Attention)
	}
}

// The warm-up reads every hour a page load needs once, ahead of the first
// request.
func TestOverviewWarmUpFillsCaches(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	base := hourStart(now)
	id, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "k", Enabled: true})
	overviewCommit(t, svc, clock, base.Add(-3*time.Hour+10*time.Minute), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	*clock = now
	if err := warmOverviewCaches(context.Background(), svc, now); err != nil {
		t.Fatal(err)
	}
	// Closed hours are read once: a row backdated into an hour the warm-up
	// already read does not show, which proves the warm-up filled the cache.
	overviewCommit(t, svc, clock, base.Add(-3*time.Hour+20*time.Minute), id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 1})
	*clock = now
	if v := overviewAt(t, h, "hours=24", now).KPIs.Requests.Value; v == nil || *v != 1 {
		t.Fatalf("requests = %v, want the warmed 1", v)
	}
	if err := warmOverviewCaches(context.Background(), nil, now); err != apikey.ErrUnavailable {
		t.Fatalf("no key store: err = %v", err)
	}
}

// A refusal is decided but not a client success: the success KPI counts it in
// the denominator only. The routing views (final success, low_success) count
// it as served, since no retry or fallback could have changed it.
func TestOverviewRefusedIsDecidedButServed(t *testing.T) {
	h, svc, clock := overviewTestHandler(t)
	now := time.Now()
	id, _ := overviewNewKey(t, svc, apikey.CreateInput{Name: "k", Enabled: true})
	at := now.Add(-10 * time.Minute)
	overviewCommit(t, svc, clock, at, id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 10})
	for i := 0; i < 24; i++ {
		overviewCommit(t, svc, clock, at, id, apikey.CommitInput{
			Outcome: apikey.OutcomeRefused, InputTokens: 10,
			Finish: apikey.Finish{Protocol: "anthropic", StopReason: "refusal", Category: "cyber", Refused: true},
		})
	}
	*clock = now
	resp := overviewAt(t, h, "hours=24", now)
	sr := resp.KPIs.SuccessRate
	if sr.Value == nil || *sr.Value != 4 || *sr.Success != 1 || *sr.Refused != 24 || *sr.Failed != 0 {
		t.Fatalf("success KPI = %+v", sr)
	}
	if fs := resp.Performance.FinalSuccessRate; fs == nil || *fs != 100 {
		t.Fatalf("final success = %v, want 100 (refusals are served)", fs)
	}
	for _, r := range resp.Status.Reasons {
		if r == overviewReasonLowSuccess {
			t.Fatalf("refusals must not degrade the gateway: %v", resp.Status.Reasons)
		}
	}

	for i := 0; i < 25; i++ {
		overviewCommit(t, svc, clock, at, id, apikey.CommitInput{Outcome: apikey.OutcomeFailed, ErrorCode: apikey.ErrorProviderError})
	}
	*clock = now
	resp = overviewAt(t, h, "hours=24", now)
	low := false
	for _, r := range resp.Status.Reasons {
		low = low || r == overviewReasonLowSuccess
	}
	if !low {
		t.Fatalf("25 of 50 failed must still be low_success: %v", resp.Status.Reasons)
	}
	if fs := resp.Performance.FinalSuccessRate; fs == nil || *fs != 50 {
		t.Fatalf("final success = %v, want 50", fs)
	}
}
