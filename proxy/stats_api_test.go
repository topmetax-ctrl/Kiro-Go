package proxy

// Tests for the detailed stats admin endpoints: provider drill-down, hourly
// history, per-provider reset, and event export.

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kiro-go/config"
	"kiro-go/metrics"
)

func initStatsConfig(t *testing.T, providers ...config.UpstreamProvider) {
	t.Helper()
	if err := config.Init(filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatalf("config.Init: %v", err)
	}
	if err := config.UpdateUpstreamConfig(providers, nil); err != nil {
		t.Fatalf("UpdateUpstreamConfig: %v", err)
	}
}

func getJSON(t *testing.T, h *Handler, target string) map[string]interface{} {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, target, nil)
	switch {
	case strings.HasPrefix(target, "/admin/api/provider-stats"):
		h.apiGetProviderDetail(rec, r)
	case strings.HasPrefix(target, "/admin/api/forward-history"):
		h.apiGetForwardHistory(rec, r)
	case strings.HasPrefix(target, "/admin/api/forward-cache-series"):
		h.apiGetForwardCacheSeries(rec, r)
	case strings.HasPrefix(target, "/admin/api/forward-stats"):
		h.apiGetForwardStats(rec, r)
	default:
		t.Fatalf("unrouted target %q", target)
	}
	if rec.Code != 200 {
		t.Fatalf("%s -> %d: %s", target, rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", target, err)
	}
	return out
}

func TestForwardStatsListsConfiguredProviderWithoutTraffic(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t, config.UpstreamProvider{
		ID: "up-idle", Name: "idle-provider", BaseURL: "https://idle.example/v1",
		Enabled: true, PriceInPerM: 3, PriceOutPerM: 15,
	})

	out := getJSON(t, &Handler{}, "/admin/api/forward-stats")
	providers, _ := out["providers"].([]interface{})
	var row map[string]interface{}
	for _, p := range providers {
		m := p.(map[string]interface{})
		if m["providerId"] == "up-idle" {
			row = m
		}
	}
	if row == nil {
		t.Fatalf("configured provider missing from stats: %v", providers)
	}
	// An unused provider must still be listed, with -1 (unknown) success rate
	// rather than a misleading 0%.
	if row["successRate"].(float64) != -1 {
		t.Fatalf("successRate = %v, want -1", row["successRate"])
	}
	if row["baseUrl"] != "https://idle.example/v1" || row["configured"] != true {
		t.Fatalf("config context missing: %+v", row)
	}
	if row["priceInPerM"].(float64) != 3 {
		t.Fatalf("price not exposed: %+v", row)
	}
}

func TestForwardStatsPrefersConfiguredNameOverRecordedName(t *testing.T) {
	metrics.Reset()
	metrics.Record(metrics.Event{
		ProviderID: "up-1", ProviderName: "old-name", Ok: true, Status: 200,
	})
	initStatsConfig(t, config.UpstreamProvider{ID: "up-1", Name: "new-name", Enabled: true})

	out := getJSON(t, &Handler{}, "/admin/api/forward-stats")
	for _, p := range out["providers"].([]interface{}) {
		m := p.(map[string]interface{})
		if m["providerId"] == "up-1" && m["providerName"] != "new-name" {
			t.Fatalf("renamed provider still shows %v", m["providerName"])
		}
	}
}

func TestForwardStatsIncludesKiroPool(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	metrics.Record(metrics.Event{
		ProviderID: metrics.KiroPoolID, ProviderName: metrics.KiroPoolName,
		Ok: true, Status: 200, LatencyMs: 10,
	})

	out := getJSON(t, &Handler{}, "/admin/api/forward-stats")
	var found bool
	for _, p := range out["providers"].([]interface{}) {
		m := p.(map[string]interface{})
		if m["providerId"] == metrics.KiroPoolID {
			found = true
			if m["isPool"] != true {
				t.Fatalf("pool row not flagged: %+v", m)
			}
		}
	}
	if !found {
		t.Fatal("kiro pool absent from provider list")
	}
}

func TestProviderDetailRequiresID(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admin/api/provider-stats", nil)
	(&Handler{}).apiGetProviderDetail(rec, r)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestProviderDetailForUnusedProviderIsEmptyNotError(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t, config.UpstreamProvider{ID: "up-new", Name: "brand-new", Enabled: true})

	out := getJSON(t, &Handler{}, "/admin/api/provider-stats?id=up-new")
	if out["name"] != "brand-new" {
		t.Fatalf("name = %v, want brand-new", out["name"])
	}
	d := out["detail"].(map[string]interface{})
	if d["requests"].(float64) != 0 {
		t.Fatalf("requests = %v, want 0", d["requests"])
	}
}

func TestProviderDetailBreakdown(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t, config.UpstreamProvider{ID: "up-1", Name: "p1", Enabled: true})

	metrics.Record(metrics.Event{
		ProviderID: "up-1", ClientModel: "m1", Ok: true, Status: 200,
		LatencyMs: 100, InputTokens: 10, OutputTokens: 5,
	})
	metrics.Record(metrics.Event{
		ProviderID: "up-1", ClientModel: "m2", Ok: false, Status: 429,
		LatencyMs: 50, ErrorMsg: "rate limited",
	})

	out := getJSON(t, &Handler{}, "/admin/api/provider-stats?id=up-1")
	d := out["detail"].(map[string]interface{})
	if len(d["models"].([]interface{})) != 2 {
		t.Fatalf("models = %v", d["models"])
	}
	if len(d["statuses"].([]interface{})) != 2 {
		t.Fatalf("statuses = %v", d["statuses"])
	}
	if len(d["recentErrors"].([]interface{})) != 1 {
		t.Fatalf("recentErrors = %v", d["recentErrors"])
	}
}

func TestForwardHistoryReturnsRequestedHours(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	metrics.Record(metrics.Event{ProviderID: "up-1", Ok: true, Status: 200, LatencyMs: 10})

	out := getJSON(t, &Handler{}, "/admin/api/forward-history?id=up-1&hours=6")
	buckets := out["buckets"].([]interface{})
	if len(buckets) != 6 {
		t.Fatalf("buckets = %d, want 6", len(buckets))
	}
	last := buckets[len(buckets)-1].(map[string]interface{})
	if last["requests"].(float64) != 1 {
		t.Fatalf("current hour = %v, want 1 request", last["requests"])
	}
	if out["unit"] != "hour" {
		t.Fatalf("unit = %v, want hour", out["unit"])
	}
}

// The 1-hour range must switch to per-minute buckets: an hourly series for one
// hour is a single bar, which is not a trend.
func TestForwardHistoryOneHourUsesMinuteBuckets(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	metrics.Record(metrics.Event{ProviderID: "up-1", Ok: true, Status: 200, LatencyMs: 10})

	out := getJSON(t, &Handler{}, "/admin/api/forward-history?id=up-1&hours=1")
	if out["unit"] != "minute" {
		t.Fatalf("unit = %v, want minute", out["unit"])
	}
	buckets := out["buckets"].([]interface{})
	if len(buckets) != 60 {
		t.Fatalf("buckets = %d, want 60 minute buckets", len(buckets))
	}
	last := buckets[len(buckets)-1].(map[string]interface{})
	if last["requests"].(float64) != 1 {
		t.Fatalf("current minute = %v, want 1 request", last["requests"])
	}
}

// An unknown provider must yield an empty series rather than 60 fabricated
// zero-buckets that would render as a real, flat chart.
func TestForwardHistoryOneHourUnknownProviderIsEmpty(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)

	out := getJSON(t, &Handler{}, "/admin/api/forward-history?id=nope&hours=1")
	if bs, ok := out["buckets"].([]interface{}); ok && len(bs) != 0 {
		t.Fatalf("buckets = %d, want 0", len(bs))
	}
}

// The aggregate (empty id) view must also honour minute granularity.
func TestForwardHistoryOneHourAggregate(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	metrics.Record(metrics.Event{ProviderID: "up-1", Ok: true, Status: 200, LatencyMs: 10})
	metrics.Record(metrics.Event{ProviderID: "up-2", Ok: true, Status: 200, LatencyMs: 20})

	out := getJSON(t, &Handler{}, "/admin/api/forward-history?hours=1")
	if out["unit"] != "minute" {
		t.Fatalf("unit = %v, want minute", out["unit"])
	}
	buckets := out["buckets"].([]interface{})
	last := buckets[len(buckets)-1].(map[string]interface{})
	if last["requests"].(float64) != 2 {
		t.Fatalf("aggregate current minute = %v, want 2", last["requests"])
	}
}

func TestResetProviderStatsEndpoint(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	metrics.Record(metrics.Event{ProviderID: "up-1", Ok: true, Status: 200})
	metrics.Record(metrics.Event{ProviderID: "up-2", Ok: true, Status: 200})

	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/admin/api/forward-stats/reset-provider",
		strings.NewReader(`{"id":"up-1"}`))
	(&Handler{}).apiResetProviderStats(rec, r)
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	for _, p := range metrics.ProviderStats() {
		if p.ProviderID == "up-1" && p.Requests != 0 {
			t.Fatalf("up-1 not reset: %d requests", p.Requests)
		}
		if p.ProviderID == "up-2" && p.Requests != 1 {
			t.Fatalf("up-2 collaterally reset: %d requests", p.Requests)
		}
	}
}

func TestResetProviderStatsRejectsMissingID(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/admin/api/forward-stats/reset-provider",
		strings.NewReader(`{}`))
	(&Handler{}).apiResetProviderStats(rec, r)
	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestExportForwardEventsCSV(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	metrics.Record(metrics.Event{
		ProviderID: "up-1", ProviderName: "p1", ClientModel: "m1", Endpoint: "claude",
		Ok: true, Status: 200, LatencyMs: 120, TTFBMs: 30,
		InputTokens: 100, OutputTokens: 50, CostUSD: 0.001,
	})

	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admin/api/forward-events/export", nil)
	(&Handler{}).apiExportForwardEvents(rec, r)

	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Fatalf("content type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "forward-events.csv") {
		t.Fatalf("disposition = %q", cd)
	}

	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("csv parse: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want header + 1", len(rows))
	}
	// apiKey sits between account and endpoint; inputTokens shifts one right.
	if rows[0][0] != "time" || rows[0][3] != "apiKey" || rows[0][13] != "inputTokens" {
		t.Fatalf("unexpected header: %v", rows[0])
	}
	if rows[1][13] != "100" || rows[1][14] != "50" {
		t.Fatalf("token columns = %v", rows[1])
	}
}

func TestExportForwardEventsJSONRespectsFilters(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	metrics.Record(metrics.Event{ProviderID: "up-1", Ok: true, Status: 200})
	metrics.Record(metrics.Event{ProviderID: "up-2", Ok: false, Status: 500})

	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet,
		"/admin/api/forward-events/export?format=json&provider=up-2", nil)
	(&Handler{}).apiExportForwardEvents(rec, r)

	var out struct {
		Total    int             `json:"total"`
		Exported int             `json:"exported"`
		Items    []metrics.Event `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Total != 1 || out.Exported != 1 {
		t.Fatalf("total/exported = %d/%d, want 1/1", out.Total, out.Exported)
	}
	if out.Items[0].ProviderID != "up-2" {
		t.Fatalf("filter ignored: %+v", out.Items)
	}
}

func TestEventFilterFromQueryParsesAllDimensions(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet,
		"/x?provider=p&account=a&status=error&code=429&model=sonnet&since=100&until=200", nil)
	f := eventFilterFromQuery(r.URL.Query(), 5, 25)
	if f.ProviderID != "p" || f.AccountID != "a" || f.Status != "error" {
		t.Fatalf("identity filters = %+v", f)
	}
	if f.StatusCode != 429 || f.Model != "sonnet" {
		t.Fatalf("code/model = %+v", f)
	}
	if f.SinceMs != 100 || f.UntilMs != 200 {
		t.Fatalf("time range = %+v", f)
	}
	if f.Offset != 5 || f.Limit != 25 {
		t.Fatalf("pagination = %+v", f)
	}
}

func TestEventFilterFromQueryIgnoresJunk(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x?code=abc&since=xyz", nil)
	f := eventFilterFromQuery(r.URL.Query(), 0, 50)
	if f.StatusCode != 0 || f.SinceMs != 0 {
		t.Fatalf("junk should parse to zero, got %+v", f)
	}
}

// The Stats tab sends ?hours=N; without server-side scoping the selector looks
// inert because every figure stays all-time.
func TestForwardStatsHoursScopesProviderFigures(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t, config.UpstreamProvider{
		ID: "up-1", Name: "one", BaseURL: "https://one.example/v1", Enabled: true,
	})
	now := time.Now().UnixMilli()
	metrics.Record(metrics.Event{
		TimeMs: now, ProviderID: "up-1", Ok: true, Status: 200, LatencyMs: 10,
	})
	metrics.Record(metrics.Event{
		TimeMs: now - 5*3600000, ProviderID: "up-1", Ok: true, Status: 200, LatencyMs: 10,
	})

	requestsFor := func(target string) float64 {
		out := getJSON(t, &Handler{}, target)
		for _, p := range out["providers"].([]interface{}) {
			m := p.(map[string]interface{})
			if m["providerId"] == "up-1" {
				n, _ := m["requests"].(float64)
				return n
			}
		}
		t.Fatalf("up-1 missing from %s", target)
		return 0
	}

	if got := requestsFor("/admin/api/forward-stats?hours=1"); got != 1 {
		t.Fatalf("hours=1 requests = %v, want 1", got)
	}
	if got := requestsFor("/admin/api/forward-stats?hours=24"); got != 2 {
		t.Fatalf("hours=24 requests = %v, want 2", got)
	}
	// No hours param keeps the existing all-time behaviour.
	if got := requestsFor("/admin/api/forward-stats"); got != 2 {
		t.Fatalf("unscoped requests = %v, want 2", got)
	}
}

// A configured-but-idle provider must stay listed in a scoped response too,
// otherwise the range filter silently hides upstreams from the table.
func TestForwardStatsHoursStillListsIdleProvider(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t, config.UpstreamProvider{
		ID: "up-idle", Name: "idle-provider", BaseURL: "https://idle.example/v1", Enabled: true,
	})
	out := getJSON(t, &Handler{}, "/admin/api/forward-stats?hours=1")
	for _, p := range out["providers"].([]interface{}) {
		if p.(map[string]interface{})["providerId"] == "up-idle" {
			return
		}
	}
	t.Fatalf("idle provider dropped from scoped response: %v", out["providers"])
}

// historyRequests sums the requests across a /forward-history bucket list.
func historyRequests(t *testing.T, raw interface{}) float64 {
	t.Helper()
	buckets, ok := raw.([]interface{})
	if !ok {
		t.Fatalf("buckets not a list: %v", raw)
	}
	sum := 0.0
	for _, b := range buckets {
		m, _ := b.(map[string]interface{})
		n, _ := m["requests"].(float64)
		sum += n
	}
	return sum
}

// The custom from/to window must scope the provider figures exactly like the
// hours presets do, default `to` to now, and leave the no-params all-time
// call untouched.
func TestForwardStatsFromToScopesProviderFigures(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t, config.UpstreamProvider{
		ID: "up-1", Name: "one", BaseURL: "https://one.example/v1", Enabled: true,
	})
	now := time.Now().UnixMilli()
	metrics.Record(metrics.Event{
		TimeMs: now, ProviderID: "up-1", Ok: true, Status: 200, LatencyMs: 10,
	})
	metrics.Record(metrics.Event{
		TimeMs: now - 5*3600000, ProviderID: "up-1", Ok: true, Status: 200, LatencyMs: 10,
	})

	requestsFor := func(target string) float64 {
		out := getJSON(t, &Handler{}, target)
		for _, p := range out["providers"].([]interface{}) {
			m := p.(map[string]interface{})
			if m["providerId"] == "up-1" {
				n, _ := m["requests"].(float64)
				return n
			}
		}
		t.Fatalf("up-1 missing from %s", target)
		return 0
	}

	if got := requestsFor(fmt.Sprintf("/admin/api/forward-stats?from=%d", now-3600000)); got != 1 {
		t.Fatalf("from=1h ago requests = %v, want 1", got)
	}
	if got := requestsFor(fmt.Sprintf("/admin/api/forward-stats?from=%d&to=%d", now-24*3600000, now)); got != 2 {
		t.Fatalf("explicit 24h window requests = %v, want 2", got)
	}
	// No window params keeps the existing all-time behaviour.
	if got := requestsFor("/admin/api/forward-stats"); got != 2 {
		t.Fatalf("unscoped requests = %v, want 2", got)
	}
}

// Malformed custom windows must be rejected with 400 on every endpoint that
// accepts them, not silently mis-read.
func TestForwardStatsRejectsBadWindow(t *testing.T) {
	targets := []string{
		"/admin/api/forward-stats?from=abc",
		"/admin/api/forward-stats?from=0",
		"/admin/api/forward-stats?from=500&to=100",
		"/admin/api/forward-history?from=abc",
		"/admin/api/top-ips?from=abc",
		"/admin/api/top-keys?from=abc",
		"/admin/api/top-models?from=abc",
		"/admin/api/provider-stats?id=up-1&from=abc",
	}
	for _, target := range targets {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		switch {
		case strings.HasPrefix(target, "/admin/api/provider-stats"):
			(&Handler{}).apiGetProviderDetail(rec, req)
		case strings.HasPrefix(target, "/admin/api/forward-history"):
			(&Handler{}).apiGetForwardHistory(rec, req)
		case strings.HasPrefix(target, "/admin/api/top-ips"):
			(&Handler{}).apiGetTopIPs(rec, req)
		case strings.HasPrefix(target, "/admin/api/top-keys"):
			(&Handler{}).apiGetTopKeys(rec, req)
		case strings.HasPrefix(target, "/admin/api/top-models"):
			(&Handler{}).apiGetTopModels(rec, req)
		case strings.HasPrefix(target, "/admin/api/forward-stats"):
			(&Handler{}).apiGetForwardStats(rec, req)
		}
		if rec.Code != 400 {
			t.Fatalf("%s -> %d, want 400", target, rec.Code)
		}
	}
}

// The trend endpoint must scope to the custom window and name the granularity
// it picked, so the client labels the axis honestly.
func TestForwardHistoryFromToScopesAndNamesUnit(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t, config.UpstreamProvider{
		ID: "up-1", Name: "one", BaseURL: "https://one.example/v1", Enabled: true,
	})
	now := time.Now().UnixMilli()
	metrics.Record(metrics.Event{
		TimeMs: now, ProviderID: "up-1", Ok: true, Status: 200, LatencyMs: 10,
	})
	metrics.Record(metrics.Event{
		TimeMs: now - 5*3600000, ProviderID: "up-1", Ok: true, Status: 200, LatencyMs: 10,
	})

	out := getJSON(t, &Handler{}, fmt.Sprintf("/admin/api/forward-history?from=%d", now-3600000))
	if out["unit"] != "minute" {
		t.Fatalf("1h window unit = %v, want minute", out["unit"])
	}
	if got := historyRequests(t, out["buckets"]); got != 1 {
		t.Fatalf("1h window buckets = %v requests, want 1", got)
	}

	out = getJSON(t, &Handler{}, fmt.Sprintf("/admin/api/forward-history?from=%d&to=%d", now-24*3600000, now))
	if out["unit"] != "hour" {
		t.Fatalf("24h window unit = %v, want hour", out["unit"])
	}
	if got := historyRequests(t, out["buckets"]); got != 2 {
		t.Fatalf("24h window buckets = %v requests, want 2", got)
	}
}

// An export that stopped short of the ring would silently lose the oldest events
// of a long measurement window.
func TestExportForwardEventsCoversTheWholeRing(t *testing.T) {
	metrics.Reset()
	defer metrics.Reset()
	initStatsConfig(t)
	n := 5200 // more than the ring held before it was enlarged
	for i := 1; i <= n; i++ {
		metrics.Record(metrics.Event{TimeMs: int64(i), ProviderID: "up-1", Ok: true, Status: 200})
	}
	rec := httptest.NewRecorder()
	(&Handler{}).apiExportForwardEvents(rec, httptest.NewRequest(http.MethodGet, "/admin/api/forward-events/export?format=json", nil))
	var out struct {
		Total    int `json:"total"`
		Exported int `json:"exported"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Total != n || out.Exported != n {
		t.Fatalf("total/exported = %d/%d, want %d/%d", out.Total, out.Exported, n, n)
	}
}

// retention tells the dashboard how far back the memory-only views reach, so a
// percentile or per-minute chart can be labeled "since <time>" instead of
// passing for a longer window.
func TestForwardStatsCarriesRetention(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	metrics.Record(metrics.Event{ProviderID: "up-1", ProviderName: "p", Ok: true, Status: 200, TimeMs: 1234})

	out := getJSON(t, &Handler{}, "/admin/api/forward-stats")
	ret, ok := out["retention"].(map[string]interface{})
	if !ok {
		t.Fatalf("retention missing: %v", out)
	}
	if ret["eventRingSize"].(float64) != 1 || ret["eventRingOldestMs"].(float64) != 1234 {
		t.Fatalf("ring coverage wrong: %+v", ret)
	}
	if ret["eventRingCapacity"].(float64) != float64(metrics.EventRingCapacity) {
		t.Fatalf("capacity wrong: %+v", ret)
	}
	if ret["memorySinceMs"].(float64) <= 0 {
		t.Fatalf("memorySinceMs unset: %+v", ret)
	}
}

// Every history shape reports how far back the per-minute series can answer, so
// a chart can tell minutes with no data (before a restart) from minutes with
// zero requests.
func TestForwardHistoryReportsMinuteSince(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	since := metrics.MinuteSince()
	now := time.Now().UnixMilli()
	for _, target := range []string{
		"/admin/api/forward-history?hours=1",
		"/admin/api/forward-history?hours=24",
		fmt.Sprintf("/admin/api/forward-history?from=%d&to=%d", now-30*60*1000, now),
	} {
		out := getJSON(t, &Handler{}, target)
		got, ok := out["minuteSinceMs"].(float64)
		if !ok || int64(got) != since {
			t.Fatalf("%s: minuteSinceMs = %v, want %d", target, out["minuteSinceMs"], since)
		}
	}
}

func cacheUsageEvent(provider string, at int64, input, read, write int64) metrics.Event {
	return metrics.Event{
		TimeMs: at, ProviderID: provider, ProviderName: "p", ClientModel: "m", Ok: true, Status: 200,
		Usage: &metrics.EventUsage{InputTokens: &input, CacheReadInputTokens: &read, CacheCreationInputTokens: &write, Source: metrics.UsageSourceUpstream},
	}
}

func TestForwardCacheSeriesEndpoint(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	now := time.Now().UnixMilli()
	metrics.Record(cacheUsageEvent("up-1", now-5*60*1000, 306702, 303300, 3400))
	metrics.Record(cacheUsageEvent("up-1", now-2*60*1000, 150000, 0, 120000))
	// Pool traffic and an event outside the window must not appear.
	metrics.Record(cacheUsageEvent(metrics.KiroPoolID, now-60*1000, 1000, 900, 50))
	metrics.Record(cacheUsageEvent("up-1", now-3*60*60*1000, 1000, 900, 50))

	out := getJSON(t, &Handler{}, "/admin/api/forward-cache-series?hours=1")
	totals := out["totals"].(map[string]interface{})
	if out["eligible"].(float64) != 2 || totals["write"].(float64) != 123400 || totals["read"].(float64) != 303300 {
		t.Fatalf("totals wrong: %+v (eligible %v)", totals, out["eligible"])
	}
	if out["excluded"].(map[string]interface{})["pool"].(float64) != 1 {
		t.Fatalf("pool exclusion not reported: %+v", out["excluded"])
	}
	if out["bucketMs"].(float64) != 60000 || out["bigWriteMin"].(float64) != float64(metrics.DefaultBigWriteTokens) {
		t.Fatalf("bucket/threshold: %v %v", out["bucketMs"], out["bigWriteMin"])
	}
	if totals["bigWrites"].(float64) != 1 {
		t.Fatalf("bigWrites = %v, want 1 (120000 >= 100000)", totals["bigWrites"])
	}
	tops := out["topWrites"].([]interface{})
	if len(tops) != 2 || tops[0].(map[string]interface{})["write"].(float64) != 120000 {
		t.Fatalf("topWrites: %+v", tops)
	}
	ret := out["retention"].(map[string]interface{})
	if ret["eventLogSinceMs"].(float64) <= 0 || out["coverageFrom"].(float64) != ret["eventLogSinceMs"].(float64) {
		t.Fatalf("coverage and retention disagree: %v vs %v", out["coverageFrom"], ret["eventLogSinceMs"])
	}

	// Provider filter and the larger window.
	if got := getJSON(t, &Handler{}, "/admin/api/forward-cache-series?hours=6&provider=up-1")["eligible"].(float64); got != 3 {
		t.Fatalf("6h up-1 eligible = %v, want 3", got)
	}
	if got := getJSON(t, &Handler{}, "/admin/api/forward-cache-series?hours=6&provider=up-2,up-3")["eligible"].(float64); got != 0 {
		t.Fatalf("6h other providers eligible = %v, want 0", got)
	}
	// A custom window uses from/to; a malformed one is a 400, not a silent default.
	rec := httptest.NewRecorder()
	(&Handler{}).apiGetForwardCacheSeries(rec, httptest.NewRequest(http.MethodGet, "/admin/api/forward-cache-series?from=abc", nil))
	if rec.Code != 400 {
		t.Fatalf("bad from -> %d, want 400", rec.Code)
	}
}

func TestForwardEventsMinCacheWriteFilter(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	now := time.Now().UnixMilli()
	metrics.Record(cacheUsageEvent("up-1", now-3000, 1000, 0, 5000))
	metrics.Record(cacheUsageEvent("up-1", now-2000, 1000, 0, 50))
	metrics.Record(metrics.Event{TimeMs: now - 1000, ProviderID: "up-1", Ok: true, Status: 200})

	rec := httptest.NewRecorder()
	(&Handler{}).apiGetForwardEvents(rec, httptest.NewRequest(http.MethodGet, "/admin/api/forward-events?minCacheWrite=1000", nil))
	var out struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Total != 1 {
		t.Fatalf("minCacheWrite=1000: total %d err %v body %s", out.Total, err, rec.Body.String())
	}
}

func TestEventFilterFromQueryModelExact(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x?model=glm-5&modelExact=1", nil)
	if f := eventFilterFromQuery(r.URL.Query(), 0, 50); f.Model != "glm-5" || !f.ModelExact {
		t.Fatalf("exact pick = %+v", f)
	}
	r = httptest.NewRequest(http.MethodGet, "/x?model=glm", nil)
	if f := eventFilterFromQuery(r.URL.Query(), 0, 50); f.ModelExact {
		t.Fatalf("typed text must stay a substring match: %+v", f)
	}
}

func TestForwardEventsListsLogModels(t *testing.T) {
	metrics.Reset()
	for _, m := range []string{"glm-5", "glm-5", "claude-haiku-5-5"} {
		metrics.Record(metrics.Event{ProviderID: "p", ClientModel: m, Ok: true, Status: 200, LatencyMs: 10})
	}
	rec := httptest.NewRecorder()
	// The list ignores the query's own filters: it is what the filter can offer.
	(&Handler{}).apiGetForwardEvents(rec, httptest.NewRequest(http.MethodGet, "/admin/api/forward-events?model=haiku", nil))
	var out struct {
		Total  int                  `json:"total"`
		Models []metrics.ModelCount `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Total != 1 || len(out.Models) != 2 || out.Models[0].Model != "glm-5" || out.Models[0].Count != 2 {
		t.Fatalf("total=%d models=%+v", out.Total, out.Models)
	}
}

func TestForwardStatsWindowPercentilesFollowMinutes(t *testing.T) {
	metrics.Reset()
	initStatsConfig(t)
	old := metrics.Event{ProviderID: "p", Ok: true, Status: 200, LatencyMs: 9000,
		TimeMs: time.Now().Add(-90 * time.Minute).UnixMilli()}
	metrics.Record(old)
	metrics.Record(metrics.Event{ProviderID: "p", Ok: true, Status: 200, LatencyMs: 100})

	count := func(path string) float64 {
		pct, _ := getJSON(t, &Handler{}, path)["windowPercentiles"].(map[string]interface{})
		return pct["count"].(float64)
	}
	if got := count("/admin/api/forward-stats"); got != 1 {
		t.Fatalf("default 60-minute window counted %v events, want 1", got)
	}
	if got := count("/admin/api/forward-stats?minutes=120"); got != 2 {
		t.Fatalf("120-minute window counted %v events, want 2", got)
	}
	// Out-of-range minutes fall back to the series' own 60-minute default, and
	// the percentiles follow the series rather than the raw parameter.
	if got := count("/admin/api/forward-stats?minutes=121"); got != 1 {
		t.Fatalf("clamped window counted %v events, want 1", got)
	}
	if got := count("/admin/api/forward-stats?minutes=9223372036"); got != 1 {
		t.Fatalf("huge minutes counted %v events, want 1", got)
	}
}
