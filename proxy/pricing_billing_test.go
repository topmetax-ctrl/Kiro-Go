package proxy

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"kiro-go/apikey"
	"kiro-go/billing"
	"kiro-go/config"
)

// pricedUsageJSON is the usage every priced test upstream reports: a mostly
// cached prompt (1000 fresh, 100000 cache read, 2000 cache write of which 500
// is the 1-hour tier) and 300 output tokens.
//
// With the default book's 5.5-generation weights (input 1, output 5, cache
// read 0.05, 5-minute write 1.25, 1-hour write 2) Sonnet (multiplier 1) costs
// 1000 + 1500 + 5000 + 1875 + 1000 = 10375 credits and Opus (multiplier 2)
// twice that. Charged as plain input, the same prompt would cost 103000.
const pricedUsageJSON = `"usage":{"input_tokens":1000,"output_tokens":300,` +
	`"cache_read_input_tokens":100000,"cache_creation_input_tokens":2000,` +
	`"cache_creation":{"ephemeral_5m_input_tokens":1500,"ephemeral_1h_input_tokens":500}}`

const (
	sonnetQuote = 10375
	opusQuote   = 20750
)

func pricedClaudeBody(model string) string {
	return `{"model":"` + model + `","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
}

// pricedUpstream answers every /messages call with pricedUsageJSON, echoing
// the model it was asked for. hits counts calls; during, when set, runs while
// the request is in flight.
type pricedUpstream struct {
	server *httptest.Server
	hits   atomic.Int32
	during atomic.Value // func()
}

func newPricedUpstream(t *testing.T) *pricedUpstream {
	t.Helper()
	u := &pricedUpstream{}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		if f, ok := u.during.Load().(func()); ok && f != nil {
			f()
		}
		var req struct {
			Model string `json:"model"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_p","type":"message","role":"assistant","model":"` + req.Model + `",` +
			`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",` + pricedUsageJSON + `}`))
	}))
	t.Cleanup(u.server.Close)
	return u
}

// newPricedEnv is a reservation env whose handler prices from a saved copy of
// the default book (version 1) and forwards each client model in routes to
// upstreamURL, rewritten to its target model when one is given.
func newPricedEnv(t *testing.T, upstreamURL string, routes map[string]string) (*reservationEnv, billing.Book) {
	t.Helper()
	env := newReservationEnv(t, 10)
	book, err := env.svc.SavePriceBook(billing.Default(), "test", "")
	if err != nil {
		t.Fatal(err)
	}
	env.h.pricing = billing.NewCatalog(book)
	setPricedRoutes(t, upstreamURL, routes)
	return env, book
}

func setPricedRoutes(t *testing.T, upstreamURL string, routes map[string]string) {
	t.Helper()
	p := config.UpstreamProvider{ID: "up-priced", Name: "priced", BaseURL: upstreamURL, ApiKey: "s", Enabled: true}
	var list []config.ModelRoute
	for model, target := range routes {
		list = append(list, config.ModelRoute{
			ID: "r-" + model, Model: model, Enabled: true,
			Targets: []config.RouteTarget{{UpstreamID: p.ID, TargetModel: target, Priority: 0, Weight: 1, Enabled: true}},
		})
	}
	if err := config.UpdateUpstreamConfig([]config.UpstreamProvider{p}, list); err != nil {
		t.Fatal(err)
	}
}

func setKeyQuota(t *testing.T, env *reservationEnv, credits float64, tokens int64, mode string) {
	t.Helper()
	in := apikey.UpdateInput{CreditLimit: &credits, TokenLimit: &tokens}
	if mode != "" {
		in.EnforcementMode = &mode
	}
	if _, err := env.svc.Update(env.rec.Key.ID, in); err != nil {
		t.Fatal(err)
	}
}

func keyEventFor(t *testing.T, env *reservationEnv, clientModel string) apikey.PublicEvent {
	t.Helper()
	for _, ev := range env.events() {
		if ev.ClientModel == clientModel {
			return ev
		}
	}
	t.Fatalf("no event for %s in %+v", clientModel, env.events())
	return apikey.PublicEvent{}
}

// A forwarded request is charged from the price book by the model the client
// asked for: Opus costs twice Sonnet for the same usage, cache reads are
// charged at their own weight rather than as fresh input, and the event names
// the model that served it.
func TestForwardChargesFromPriceBook(t *testing.T) {
	up := newPricedUpstream(t)
	env, _ := newPricedEnv(t, up.server.URL, map[string]string{
		"claude-sonnet-5":        "upstream-sonnet",
		"claude-opus-5-thinking": "",
	})
	for model, want := range map[string]float64{"claude-sonnet-5": sonnetQuote, "claude-opus-5-thinking": opusQuote} {
		rec := env.post("/v1/messages", pricedClaudeBody(model))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", model, rec.Code, rec.Body.String())
		}
		ev := keyEventFor(t, env, model)
		if ev.Status != apikey.OutcomeSuccess || ev.Credits != want {
			t.Fatalf("%s: status=%s credits=%v want %v", model, ev.Status, ev.Credits, want)
		}
		if ev.InputTokens != 103000 || ev.OutputTokens != 300 {
			t.Fatalf("%s: tokens in=%d out=%d", model, ev.InputTokens, ev.OutputTokens)
		}
		if ev.CacheReadTokens == nil || *ev.CacheReadTokens != 100000 {
			t.Fatalf("%s: cache read %v", model, ev.CacheReadTokens)
		}
	}
	if ev := keyEventFor(t, env, "claude-sonnet-5"); ev.EffectiveModel != "upstream-sonnet" {
		t.Fatalf("effective model %q, want the target model", ev.EffectiveModel)
	}
	if ev := keyEventFor(t, env, "claude-opus-5-thinking"); ev.EffectiveModel != "claude-opus-5-thinking" {
		t.Fatalf("effective model %q", ev.EffectiveModel)
	}
	u := env.usage()
	if u.Credits != sonnetQuote+opusQuote || u.RequestsSuccess != 2 || u.RequestsReserved != 0 {
		t.Fatalf("usage %+v", u)
	}
}

// A model the book does not price is charged nothing on a key without a
// credit limit, and is refused before any upstream call on a key with one.
func TestUnpricedModelRefusedForCreditLimitedKey(t *testing.T) {
	up := newPricedUpstream(t)
	env, _ := newPricedEnv(t, up.server.URL, map[string]string{"unpriced-model": ""})

	rec := env.post("/v1/messages", pricedClaudeBody("unpriced-model"))
	if rec.Code != http.StatusOK {
		t.Fatalf("unlimited key: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ev := keyEventFor(t, env, "unpriced-model"); ev.Credits != 0 || ev.Status != apikey.OutcomeSuccess {
		t.Fatalf("unpriced charge %+v", ev)
	}

	setKeyQuota(t, env, 1_000_000, 0, "")
	hits := up.hits.Load()
	before := env.usage()
	for _, tc := range []struct{ path, body string }{
		{"/v1/messages", pricedClaudeBody("unpriced-model")},
		{"/v1/chat/completions", `{"model":"unpriced-model","messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/responses", `{"model":"unpriced-model","input":"hi"}`},
	} {
		rec := env.post(tc.path, tc.body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "permission_error") ||
			!strings.Contains(rec.Body.String(), "unpriced-model") {
			t.Fatalf("%s: status=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
	}
	if up.hits.Load() != hits {
		t.Fatal("a refused request reached the upstream")
	}
	u := env.usage()
	if u.RequestsTotal != before.RequestsTotal || u.RequestsRejected != before.RequestsRejected+3 || u.RequestsReserved != 0 {
		t.Fatalf("usage after refusals %+v", u)
	}
	for _, ev := range env.events()[:3] {
		if ev.ErrorCode != apikey.ErrorModelNotPriced || ev.Status != apikey.OutcomeRejected {
			t.Fatalf("event %+v", ev)
		}
	}
}

// A strict key whose balance cannot cover the request's worst case is refused
// with 429 insufficient_quota before the upstream is called, and holds
// nothing afterwards.
func TestStrictKeyRefusedWhenBalanceCannotCoverEstimate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		credits float64
		tokens  int64
		word    string
	}{
		{"credits", 100, 0, "credits"},
		{"tokens", 0, 50, "tokens"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := apikey.UnsettledReservations()
			up := newPricedUpstream(t)
			env, _ := newPricedEnv(t, up.server.URL, map[string]string{"claude-sonnet-5": ""})
			setKeyQuota(t, env, tc.credits, tc.tokens, apikey.EnforceStrict)
			rec := env.post("/v1/messages", pricedClaudeBody("claude-sonnet-5"))
			if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "rate_limit_error") ||
				!strings.Contains(rec.Body.String(), tc.word) {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if up.hits.Load() != 0 {
				t.Fatal("a refused request reached the upstream")
			}
			u := env.usage()
			if u.RequestsReserved != 0 || u.CreditsReserved != 0 || u.TokensReserved != 0 || u.RequestsTotal != 0 || u.RequestsRejected != 1 {
				t.Fatalf("usage %+v", u)
			}
			ev := keyEventFor(t, env, "claude-sonnet-5")
			if ev.ErrorCode != apikey.ErrorInsufficientQuota || ev.Status != apikey.OutcomeRejected || ev.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("event %+v", ev)
			}
			if apikey.UnsettledReservations() != before {
				t.Fatal("refusal left an unsettled reservation")
			}
		})
	}
}

// A strict key holds the estimate while the request runs and is charged the
// actual quote when it settles; nothing stays reserved.
func TestStrictKeyHoldsEstimateThenChargesActual(t *testing.T) {
	up := newPricedUpstream(t)
	env, book := newPricedEnv(t, up.server.URL, map[string]string{"claude-sonnet-5": ""})
	setKeyQuota(t, env, 1_000_000, 0, apikey.EnforceStrict)
	var held float64
	up.during.Store(func() { held = env.usage().CreditsReserved })

	rec := env.post("/v1/messages", pricedClaudeBody("claude-sonnet-5"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var req ClaudeRequest
	if err := json.Unmarshal([]byte(pricedClaudeBody("claude-sonnet-5")), &req); err != nil {
		t.Fatal(err)
	}
	est, err := book.Estimate("claude-sonnet-5", int64(estimateClaudeRequestInputTokens(&req)), 64)
	if err != nil {
		t.Fatal(err)
	}
	if held != float64(est.Credits) || held <= 0 {
		t.Fatalf("held %v while in flight, want the estimate %d", held, est.Credits)
	}
	u := env.usage()
	if u.Credits != sonnetQuote || u.CreditsReserved != 0 || u.TokensReserved != 0 || u.RequestsReserved != 0 {
		t.Fatalf("usage after settle %+v", u)
	}
}

// An upstream that drops the connection mid-stream, after reporting usage, is
// settled as a failed request charged for what it consumed, not as an
// unexplained rejection.
func TestForwardMidStreamUpstreamDropChargesObservedUsage(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: message_start\n" +
			`data: {"type":"message_start","message":{"model":"claude-sonnet-5","usage":{"input_tokens":5000,"cache_read_input_tokens":40000,"output_tokens":1}}}` + "\n\n" +
			"event: content_block_delta\n" +
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial answer"}}` + "\n\n"))
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer up.Close()
	env, _ := newPricedEnv(t, up.URL, map[string]string{"claude-sonnet-5": ""})
	before := apikey.UnsettledReservations()

	env.post("/v1/messages", `{"model":"claude-sonnet-5","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)

	u := env.usage()
	if u.RequestsFailed != 1 || u.RequestsTotal != 1 || u.RequestsRejected != 0 || u.RequestsReserved != 0 {
		t.Fatalf("usage %+v", u)
	}
	ev := keyEventFor(t, env, "claude-sonnet-5")
	// 5000 fresh + 40000 cache read at 0.05 + 1 output at 5.
	if ev.Status != apikey.OutcomeFailed || ev.InputTokens != 45000 || ev.OutputTokens != 1 || ev.Credits != 7005 {
		t.Fatalf("event %+v", ev)
	}
	if apikey.UnsettledReservations() != before {
		t.Fatalf("unsettled rose by %d", apikey.UnsettledReservations()-before)
	}
}

// A non-stream body that breaks while it is read leaves the client with a
// proper error instead of an empty 200, and settles the key as failed.
func TestForwardNonStreamBodyReadFailureReturnsError(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"msg_cut","type":"message",`))
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer up.Close()
	env, _ := newPricedEnv(t, up.URL, map[string]string{"claude-sonnet-5": ""})

	rec := env.post("/v1/messages", pricedClaudeBody("claude-sonnet-5"))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"type":"error"`) {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
	ev := keyEventFor(t, env, "claude-sonnet-5")
	if ev.Status != apikey.OutcomeFailed || ev.StatusCode != http.StatusBadGateway {
		t.Fatalf("event %+v", ev)
	}
	if u := env.usage(); u.RequestsFailed != 1 || u.RequestsReserved != 0 {
		t.Fatalf("usage %+v", u)
	}
}

// A failure the client sees records the route target's model as the model
// that served the request.
func TestForwardFailureRecordsTargetModel(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"boom"}}`))
	}))
	defer up.Close()
	env, _ := newPricedEnv(t, up.URL, map[string]string{"claude-sonnet-5": "upstream-sonnet"})

	rec := env.post("/v1/messages", pricedClaudeBody("claude-sonnet-5"))
	if rec.Code < 500 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	ev := keyEventFor(t, env, "claude-sonnet-5")
	if ev.Status != apikey.OutcomeFailed || ev.EffectiveModel != "upstream-sonnet" {
		t.Fatalf("event %+v", ev)
	}
}

// Only the attempt that answers the client gives the key its cache figures: a
// failed attempt that was withheld for a retry must not leave its usage on
// the key's event.
func TestForwardWithheldAttemptCacheNotOnKeyEvent(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"busy"},` +
			`"usage":{"input_tokens":10,"cache_read_input_tokens":90000,"output_tokens":0}}`))
	}))
	defer primary.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_b","type":"message","role":"assistant","model":"claude-sonnet-5",` +
			`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10000,"output_tokens":5}}`))
	}))
	defer backup.Close()
	env, _ := newPricedEnv(t, primary.URL, map[string]string{"claude-sonnet-5": ""})
	ups := []config.UpstreamProvider{
		{ID: "up-a", Name: "primary", BaseURL: primary.URL, ApiKey: "a", Enabled: true},
		{ID: "up-b", Name: "backup", BaseURL: backup.URL, ApiKey: "b", Enabled: true},
	}
	route := config.ModelRoute{ID: "r-s", Model: "claude-sonnet-5", Enabled: true, Targets: []config.RouteTarget{
		{UpstreamID: "up-a", Priority: 0, Weight: 1, Enabled: true},
		{UpstreamID: "up-b", Priority: 1, Weight: 1, Enabled: true},
	}}
	if err := config.UpdateUpstreamConfig(ups, []config.ModelRoute{route}); err != nil {
		t.Fatal(err)
	}

	rec := env.post("/v1/messages", pricedClaudeBody("claude-sonnet-5"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	ev := keyEventFor(t, env, "claude-sonnet-5")
	if ev.CacheReadTokens != nil && *ev.CacheReadTokens != 0 {
		t.Fatalf("withheld attempt's cache read landed on the key: %d", *ev.CacheReadTokens)
	}
	if ev.InputTokens != 10000 || ev.Credits != 10000+5*5 {
		t.Fatalf("event %+v", ev)
	}
}

// A provider whose every connection is disabled is the operator's
// configuration, not a provider failure: 503, settled as rejected, no request
// quota consumed.
func TestForwardNoEnabledConnectionsIsRejected(t *testing.T) {
	env, _ := newPricedEnv(t, "http://127.0.0.1:1", map[string]string{"claude-sonnet-5": ""})
	p := config.UpstreamProvider{
		ID: "up-off", Name: "off", BaseURL: "http://127.0.0.1:1", Enabled: true,
		Connections: []config.UpstreamConnection{{ID: "c1", Name: "Key 1", ApiKey: "k", Enabled: false}},
	}
	route := config.ModelRoute{ID: "r-off", Model: "claude-sonnet-5", Enabled: true,
		Targets: []config.RouteTarget{{UpstreamID: p.ID, Priority: 0, Weight: 1, Enabled: true}}}
	if err := config.UpdateUpstreamConfig([]config.UpstreamProvider{p}, []config.ModelRoute{route}); err != nil {
		t.Fatal(err)
	}
	rec := env.post("/v1/messages", pricedClaudeBody("claude-sonnet-5"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	u := env.usage()
	if u.RequestsTotal != 0 || u.RequestsRejected != 1 || u.RequestsReserved != 0 {
		t.Fatalf("usage %+v", u)
	}
	if ev := keyEventFor(t, env, "claude-sonnet-5"); ev.Status != apikey.OutcomeRejected || ev.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("event %+v", ev)
	}
}

// A local web_search loop that fails after a round already ran charges the key
// for that round as a failed request.
func TestForwardLocalWebSearchFailureChargesConsumedRounds(t *testing.T) {
	searxng := newFakeSearxng(t, []map[string]interface{}{
		{"url": "https://example.com/a", "title": "A", "content": "answer", "engine": "duckduckgo", "score": 1.0},
	})
	upstream := newFakeUpstream(t,
		fakeUpstreamRound{body: `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5",
			"content":[{"type":"tool_use","id":"toolu_1","name":"web_search","input":{"query":"q"}}],
			"stop_reason":"tool_use","usage":{"input_tokens":100,"output_tokens":50}}`},
		fakeUpstreamRound{status: http.StatusBadRequest, body: `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`},
	)
	env, _ := newPricedEnv(t, upstream.server.URL, nil)
	provider := config.UpstreamProvider{
		ID: "prov-local", Name: "provider-local", BaseURL: upstream.server.URL,
		ApiKey: "upstream-secret", Enabled: true, WebSearchStrategy: "local",
	}
	route := config.ModelRoute{ID: "route-local", Model: "claude-sonnet-5", Enabled: true,
		Targets: []config.RouteTarget{{UpstreamID: provider.ID, Priority: 0, Weight: 1, Enabled: true}}}
	if err := config.UpdateUpstreamConfig([]config.UpstreamProvider{provider}, []config.ModelRoute{route}); err != nil {
		t.Fatal(err)
	}
	enabled := true
	ws := config.GetWebSearchConfigRaw()
	ws.Enabled = true
	ws.SearXNG.Enabled = &enabled
	ws.SearXNG.BaseURL = searxng.server.URL
	ws.SearXNG.MinimumResults = 1
	ws.Limits.MaxRounds = 4
	ws.Limits.MaxSearchesPerRequest = 5
	ws.Limits.MaxResultsPerSearch = 5
	ws.Limits.MaxConcurrentSearches = 2
	if err := config.UpdateWebSearchConfig(ws); err != nil {
		t.Fatal(err)
	}

	rec := env.post("/v1/messages", nativeWebSearchRequestBody("claude-sonnet-5", "q"))
	if rec.Code == http.StatusOK {
		t.Fatalf("second round failed upstream but the client got 200: %s", rec.Body.String())
	}
	if len(upstream.requests()) != 2 {
		t.Fatalf("upstream rounds %d, want 2", len(upstream.requests()))
	}
	u := env.usage()
	if u.RequestsFailed != 1 || u.RequestsRejected != 0 || u.RequestsReserved != 0 {
		t.Fatalf("usage %+v", u)
	}
	ev := keyEventFor(t, env, "claude-sonnet-5")
	// The first round: 100 input + 50 output at Sonnet's weights.
	if ev.Status != apikey.OutcomeFailed || ev.InputTokens != 100 || ev.OutputTokens != 50 || ev.Credits != 350 {
		t.Fatalf("event %+v", ev)
	}
}

// Once the key store is attached it is the only key source: a key deleted from
// the store is refused even while the stale config.json mirror still lists it,
// whether or not other keys remain.
func TestKeyDeletedFromStoreIsRefusedDespiteConfigMirror(t *testing.T) {
	for _, others := range []bool{false, true} {
		env := newReservationEnv(t, 0)
		if others {
			if _, _, err := env.svc.Create(apikey.CreateInput{Name: "other", Enabled: true}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := config.AddApiKey(config.ApiKeyEntry{Name: "stale", Key: env.secret, Enabled: true}); err != nil {
			t.Fatal(err)
		}
		if err := env.svc.Delete(env.rec.Key.ID, apikey.AdminMeta{}); err != nil {
			t.Fatal(err)
		}
		rec := env.post("/v1/messages", reservationClaudeBody)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("others=%v: status=%d body=%s", others, rec.Code, rec.Body.String())
		}
	}
}

// A key store that cannot be read fails closed with 503 instead of falling
// back to another key source.
func TestKeyStoreErrorFailsClosed(t *testing.T) {
	env := newReservationEnv(t, 0)
	if _, err := config.AddApiKey(config.ApiKeyEntry{Name: "stale", Key: env.secret, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.Close(); err != nil {
		t.Fatal(err)
	}
	rec := env.post("/v1/messages", reservationClaudeBody)
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), env.secret) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestApplyPricingLeavesRejectedAndUnpricedUncharged(t *testing.T) {
	book := billing.Default()
	book.Version = 4
	book.Prepare()
	in := apikey.CommitInput{Outcome: apikey.OutcomeRejected, ClientModel: "claude-sonnet-5", InputTokens: 1000, Credits: 7}
	applyPricing(&book, &in)
	if in.Credits != 7 || in.PriceVersion != 0 {
		t.Fatalf("rejected input changed: %+v", in)
	}
	in = apikey.CommitInput{Outcome: apikey.OutcomeSuccess, ClientModel: "nope", InputTokens: 1000, Credits: 7}
	applyPricing(&book, &in)
	if in.Credits != 0 || in.PriceVersion != 0 {
		t.Fatalf("unpriced input %+v", in)
	}
	in = apikey.CommitInput{Outcome: apikey.OutcomeCancelled, ClientModel: "claude-sonnet-5", InputTokens: 1000, OutputTokens: 10, Credits: 7}
	applyPricing(&book, &in)
	if in.Credits != 1050 || in.PriceVersion != 4 {
		t.Fatalf("cancelled input %+v", in)
	}
	applyPricing(nil, &in)
	if in.Credits != 1050 {
		t.Fatal("nil book changed the charge")
	}
}

// A client-chosen output budget far beyond any model's cannot overflow the
// worst-case estimate into something the balance covers: a strict key with
// 100 credits is still refused before the upstream is called.
func TestStrictKeyRefusesHugeOutputBudget(t *testing.T) {
	up := newPricedUpstream(t)
	env, _ := newPricedEnv(t, up.server.URL, map[string]string{"claude-sonnet-5": ""})
	setKeyQuota(t, env, 100, 0, apikey.EnforceStrict)
	for _, path := range []string{"/v1/messages", "/v1/chat/completions"} {
		body := `{"model":"claude-sonnet-5","max_tokens":9000000000000000000,"messages":[{"role":"user","content":"hi"}]}`
		rec := env.post(path, body)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("%s: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
	if up.hits.Load() != 0 {
		t.Fatal("a refused request reached the upstream")
	}
	if u := env.usage(); u.CreditsReserved != 0 || u.RequestsReserved != 0 || u.Credits != 0 {
		t.Fatalf("usage %+v", u)
	}
}

// eventPriceVersion reads the price version stored with the key's newest
// event for clientModel; 0 when it is NULL.
func eventPriceVersion(t *testing.T, env *reservationEnv, clientModel string) int64 {
	t.Helper()
	db, err := sql.Open("sqlite", env.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v sql.NullInt64
	if err := db.QueryRow(`SELECT price_version FROM request_events WHERE client_model=? ORDER BY ts DESC, rowid DESC LIMIT 1`,
		clientModel).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v.Int64
}

// A request is charged by the book that admitted it. Saving a book without
// the model while the request is in flight neither makes it free nor
// reprices it, and the event names the admission version.
func TestSettleChargesTheBookActiveAtAdmission(t *testing.T) {
	up := newPricedUpstream(t)
	env, book := newPricedEnv(t, up.server.URL, map[string]string{"claude-sonnet-5": ""})
	setKeyQuota(t, env, 1_000_000, 0, "")
	row, ok := book.Lookup("claude-sonnet-5")
	if !ok {
		t.Fatal("the default book does not price claude-sonnet-5")
	}
	var savedVersion int64
	up.during.Store(func() {
		nb := book.Clone()
		var keep []billing.ModelPrice
		for _, m := range nb.Models {
			if m.Model != row.Model {
				keep = append(keep, m)
			}
		}
		nb.Models = keep
		saved, err := env.svc.SavePriceBook(nb, "admin", "drop sonnet")
		if err != nil {
			t.Errorf("save: %v", err)
			return
		}
		savedVersion = saved.Version
		env.h.pricing.Set(saved)
	})
	if rec := env.post("/v1/messages", pricedClaudeBody("claude-sonnet-5")); rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if savedVersion <= book.Version || env.h.priceBook().Version != savedVersion {
		t.Fatalf("the mid-flight save did not become active: saved %d active %d", savedVersion, env.h.priceBook().Version)
	}
	if ev := keyEventFor(t, env, "claude-sonnet-5"); ev.Credits != sonnetQuote {
		t.Fatalf("charged %v, want the admission price %d", ev.Credits, sonnetQuote)
	}
	if v := eventPriceVersion(t, env, "claude-sonnet-5"); v != book.Version {
		t.Fatalf("price_version %d, want the admission version %d", v, book.Version)
	}

	// The next request is admitted under the new book, which no longer
	// prices the model: a credit-limited key is refused.
	up.during.Store(func() {})
	if rec := env.post("/v1/messages", pricedClaudeBody("claude-sonnet-5")); rec.Code != http.StatusForbidden {
		t.Fatalf("after the save: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// A newest price book that no longer decodes does not reset prices to the
// built-in default: the newest version that still decodes is charged.
func TestInitPricingFallsBackToNewestDecodableVersion(t *testing.T) {
	env := newReservationEnv(t, 0)
	good := billing.Default()
	good.Models[0].Multiplier = 7
	saved, err := env.svc.SavePriceBook(good, "admin", "custom")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", env.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO price_books(created_at,author,note,body) VALUES(1,'admin','broken','{"models":')`); err != nil {
		t.Fatal(err)
	}
	env.h.initPricing()
	got := env.h.priceBook()
	if got == nil || got.Version != saved.Version || got.Models[0].Multiplier != 7 {
		t.Fatalf("active book %+v, want version %d with the custom price", got, saved.Version)
	}
}
