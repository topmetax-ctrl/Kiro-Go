package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kiro-go/config"
	"kiro-go/metrics"
)

// outcomesAfter runs fn against a cleared metrics store and returns the
// logical outcomes it recorded.
func outcomesAfter(t *testing.T, fn func()) metrics.RouteOutcomeCounts {
	t.Helper()
	metrics.Reset()
	fn()
	got, _ := metrics.RouteOutcomesRange(0, 0)
	return got
}

func okUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func failingUpstream(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"message":"down"}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestForwardRouteOutcomeFirstAttempt(t *testing.T) {
	setupMultiTargetRoute(t, "m", okUpstream(t).URL)
	got := outcomesAfter(t, func() { forwardOnce(t, "m", false) })
	if (got != metrics.RouteOutcomeCounts{FirstAttempt: 1}) {
		t.Fatalf("outcomes = %+v, want one first-attempt success", got)
	}
}

func TestForwardRouteOutcomeRecoveredByFallback(t *testing.T) {
	setupMultiTargetRoute(t, "m", failingUpstream(t, 503).URL, okUpstream(t).URL)
	got := outcomesAfter(t, func() { forwardOnce(t, "m", false) })
	if (got != metrics.RouteOutcomeCounts{RecoveredFallback: 1}) {
		t.Fatalf("outcomes = %+v, want one fallback recovery", got)
	}
	// Two upstream attempts were filed for the one logical request.
	if n := metrics.Overall().Requests; n != 2 {
		t.Fatalf("attempts = %d, want 2", n)
	}
}

func TestForwardRouteOutcomeRecoveredByConnectionRetry(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.Header.Get("Authorization"), "key-a") {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"from-b"}`))
	}))
	defer primary.Close()
	setupProviderWithKeys(t, primary.URL, []string{"key-a", "key-b"}, "")
	got := outcomesAfter(t, func() { forwardOnce(t, "m", false) })
	if (got != metrics.RouteOutcomeCounts{RecoveredRetry: 1}) {
		t.Fatalf("outcomes = %+v, want one retry recovery", got)
	}
}

// The resend without the stream usage option is a second call to the same
// target: a retry, not a first attempt.
func TestForwardRouteOutcomeStreamUsageResendIsRetry(t *testing.T) {
	resetStreamUsageRejects(t)
	up := newRefusingChatUpstream(t, http.StatusBadRequest, `{"error":{"message":"Unrecognized request argument supplied: stream_options"}}`, false)
	setupMultiTargetRoute(t, "claude-sonnet-5", up.server.URL)
	got := outcomesAfter(t, func() {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(refusingChatBody))
		h := &Handler{}
		if !h.tryForwardUpstream(r, rec, []byte(refusingChatBody), "claude-sonnet-5", true, "/chat/completions", false, "") {
			t.Fatal("route did not forward")
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
	})
	if len(up.sent()) != 2 {
		t.Fatalf("upstream calls = %d, want the injected attempt and the resend", len(up.sent()))
	}
	if (got != metrics.RouteOutcomeCounts{RecoveredRetry: 1}) {
		t.Fatalf("outcomes = %+v, want one retry recovery", got)
	}
}

func TestForwardRouteOutcomeFinalFailure(t *testing.T) {
	// Every target fails with a retryable status: the last one's error reaches
	// the client.
	setupMultiTargetRoute(t, "m", failingUpstream(t, 503).URL, failingUpstream(t, 502).URL)
	got := outcomesAfter(t, func() { forwardOnce(t, "m", false) })
	if (got != metrics.RouteOutcomeCounts{FinalFailed: 1}) {
		t.Fatalf("all targets failing = %+v, want one final failure", got)
	}
	// A non-retryable refusal stops the walk and is final too.
	setupMultiTargetRoute(t, "m", failingUpstream(t, 400).URL, okUpstream(t).URL)
	got = outcomesAfter(t, func() { forwardOnce(t, "m", false) })
	if (got != metrics.RouteOutcomeCounts{FinalFailed: 1}) {
		t.Fatalf("400 = %+v, want one final failure", got)
	}
}

func TestForwardRouteOutcomeClientCancel(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	defer close(release)
	setupMultiTargetRoute(t, "m", slow.URL, okUpstream(t).URL)
	got := outcomesAfter(t, func() {
		ctx, cancel := context.WithCancel(context.Background())
		body := `{"model":"m","messages":[]}`
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			(&Handler{}).tryForwardUpstream(r, httptest.NewRecorder(), []byte(body), "m", false, "/messages", true, "")
		}()
		cancel()
		<-done
	})
	if (got != metrics.RouteOutcomeCounts{Cancelled: 1}) {
		t.Fatalf("outcomes = %+v, want one cancellation", got)
	}
}

// A route whose first target is the Kiro pool is declined by the forward path:
// the pool serves it, and no forwarded outcome is counted.
func TestForwardRouteOutcomeNotCountedWhenDeclined(t *testing.T) {
	if err := config.Init(filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatal(err)
	}
	route := config.ModelRoute{ID: "r-pool", Model: "m", Enabled: true, Targets: []config.RouteTarget{
		{UpstreamID: config.KiroPoolTargetID, Priority: 0, Weight: 1, Enabled: true},
	}}
	if err := config.UpdateUpstreamConfig(nil, []config.ModelRoute{route}); err != nil {
		t.Fatal(err)
	}
	got := outcomesAfter(t, func() {
		body := `{"model":"m","messages":[]}`
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		if (&Handler{}).tryForwardUpstream(r, httptest.NewRecorder(), []byte(body), "m", false, "/messages", true, "") {
			t.Fatal("a pool-first route must be declined")
		}
		body = `{"model":"unrouted","messages":[]}`
		r = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		if (&Handler{}).tryForwardUpstream(r, httptest.NewRecorder(), []byte(body), "unrouted", false, "/messages", true, "") {
			t.Fatal("an unrouted model must be declined")
		}
	})
	if (got != metrics.RouteOutcomeCounts{}) {
		t.Fatalf("outcomes = %+v, want none for declined requests", got)
	}
}

func TestForwardRouteOutcomeClassification(t *testing.T) {
	for _, tc := range []struct {
		name        string
		o           forwardOutcome
		sentEarlier bool
		want        metrics.RouteOutcome
	}{
		{"first call", forwardOutcome{committed: true, ok: true, calls: 1}, false, metrics.RouteFirstAttempt},
		{"second connection", forwardOutcome{committed: true, ok: true, calls: 2}, false, metrics.RouteRecoveredRetry},
		{"later target", forwardOutcome{committed: true, ok: true, calls: 1}, true, metrics.RouteRecoveredFallback},
		{"later target after a retry", forwardOutcome{committed: true, ok: true, calls: 3}, true, metrics.RouteRecoveredFallback},
		{"later target, nothing sent before", forwardOutcome{committed: true, ok: true, calls: 1}, false, metrics.RouteFirstAttempt},
		{"surfaced error", forwardOutcome{committed: true, status: 502, calls: 1}, false, metrics.RouteFinalFailed},
		{"cancelled mid-relay", forwardOutcome{committed: true, canceled: true, calls: 1}, true, metrics.RouteCancelled},
	} {
		if got := forwardRouteOutcome(tc.o, tc.sentEarlier); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The local web_search loop is one logical request however many model rounds
// it runs: its success, failure or cancellation records exactly one outcome.
func TestForwardRouteOutcomeLocalWebSearchCountsOnce(t *testing.T) {
	provider := config.UpstreamProvider{ID: "prov-x", Name: "provider-x", WebSearchStrategy: "local"}
	rt := config.ResolvedTarget{Provider: provider, Target: config.RouteTarget{UpstreamID: "prov-x"}}
	route := &config.ModelRoute{ID: "route-1", Model: "client-model"}
	ctx := context.Background()

	got := outcomesAfter(t, func() {
		(&Handler{}).recordForwardLocalRequest(ctx, threeRoundConsumption(provider), provider, rt, route, "client-model", "key-1")
	})
	if (got != metrics.RouteOutcomeCounts{FirstAttempt: 1}) {
		t.Fatalf("three rounds served: %+v, want one first-attempt success", got)
	}
	got = outcomesAfter(t, func() {
		(&Handler{}).finishForwardLocalFailure(ctx, threeRoundConsumption(provider), KiroRunResult{}, provider, rt, route,
			"client-model", "key-1", "req-1", 429, "rate limited")
	})
	if (got != metrics.RouteOutcomeCounts{FinalFailed: 1}) {
		t.Fatalf("failed after rounds: %+v, want one final failure", got)
	}
	got = outcomesAfter(t, func() {
		(&Handler{}).finishForwardLocalFailure(ctx, forwardLocalConsumption{}, KiroRunResult{}, provider, rt, route,
			"client-model", "key-1", "req-2", 499, "client canceled")
	})
	if (got != metrics.RouteOutcomeCounts{Cancelled: 1}) {
		t.Fatalf("client went away: %+v, want one cancellation", got)
	}
}

// A primary whose connections are all disabled sends nothing upstream, so the
// backup's success is the request's first attempt, not a fallback recovery.
func TestForwardRouteOutcomeTargetWithoutConnectionsIsNotTried(t *testing.T) {
	resetConnectionHealthForTest()
	if err := config.Init(filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatal(err)
	}
	backup := okUpstream(t)
	ups := []config.UpstreamProvider{
		{ID: "up-a", Name: "primary", BaseURL: failingUpstream(t, 500).URL, Enabled: true,
			Connections: []config.UpstreamConnection{{ID: "c1", Name: "Key 1", ApiKey: "k1", Enabled: false}}},
		{ID: "up-b", Name: "backup", BaseURL: backup.URL, ApiKey: "s", Enabled: true},
	}
	route := config.ModelRoute{ID: "r1", Model: "m", Enabled: true, Targets: []config.RouteTarget{
		{UpstreamID: "up-a", Priority: 0, Weight: 1, Enabled: true},
		{UpstreamID: "up-b", Priority: 1, Weight: 1, Enabled: true},
	}}
	if err := config.UpdateUpstreamConfig(ups, []config.ModelRoute{route}); err != nil {
		t.Fatal(err)
	}
	got := outcomesAfter(t, func() {
		if rec := forwardOnce(t, "m", false); rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
	})
	if (got != metrics.RouteOutcomeCounts{FirstAttempt: 1}) {
		t.Fatalf("outcomes = %+v, want one first-attempt success", got)
	}
}

// A forwarded attempt that fails before the route reaches the Kiro pool is
// counted as an attempt, but the logical request belongs to the pool and
// records no forwarded outcome.
func TestForwardRouteOutcomeNoneWhenFailingOverToPool(t *testing.T) {
	if err := config.Init(filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatal(err)
	}
	ups := []config.UpstreamProvider{{ID: "up-a", Name: "primary", BaseURL: failingUpstream(t, 503).URL, ApiKey: "s", Enabled: true}}
	route := config.ModelRoute{ID: "r1", Model: "m", Enabled: true, Targets: []config.RouteTarget{
		{UpstreamID: "up-a", Priority: 0, Weight: 1, Enabled: true},
		{UpstreamID: config.KiroPoolTargetID, Priority: 1, Weight: 1, Enabled: true},
	}}
	if err := config.UpdateUpstreamConfig(ups, []config.ModelRoute{route}); err != nil {
		t.Fatal(err)
	}
	got := outcomesAfter(t, func() {
		body := `{"model":"m","messages":[]}`
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		if (&Handler{}).tryForwardUpstream(r, httptest.NewRecorder(), []byte(body), "m", false, "/messages", true, "") {
			t.Fatal("a failed primary followed by the pool must fall through to the pool")
		}
	})
	if (got != metrics.RouteOutcomeCounts{}) {
		t.Fatalf("outcomes = %+v, want none", got)
	}
	if n := metrics.Overall().Requests; n != 1 {
		t.Fatalf("attempts = %d, want the primary's one", n)
	}
}

// panicWriter is a client connection whose write fails hard, standing in for
// a fault inside the relay.
type panicWriter struct{ header http.Header }

func (p *panicWriter) Header() http.Header { return p.header }
func (p *panicWriter) WriteHeader(int)     {}
func (p *panicWriter) Write([]byte) (int, error) {
	panic(errRelayFault)
}

var errRelayFault = errors.New("relay fault")

// A panic in the relay still records exactly one outcome, and the panic
// reaches the caller unchanged.
func TestForwardRouteOutcomeRecordedOnPanic(t *testing.T) {
	setupMultiTargetRoute(t, "m", okUpstream(t).URL)
	var recovered interface{}
	got := outcomesAfter(t, func() {
		defer func() { recovered = recover() }()
		body := `{"model":"m","messages":[]}`
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		(&Handler{}).tryForwardUpstream(r, &panicWriter{header: http.Header{}}, []byte(body), "m", false, "/messages", true, "")
	})
	if recovered != errRelayFault {
		t.Fatalf("recovered %v, want the relay's own panic value", recovered)
	}
	if (got != metrics.RouteOutcomeCounts{FinalFailed: 1}) {
		t.Fatalf("outcomes = %+v, want one final failure", got)
	}
}

// Streams: a complete stream is a first attempt; a truncated stream and an
// upstream-reported failure are final failures even though the client already
// had bytes; a client that leaves mid-stream is a cancellation.
func TestForwardRouteOutcomeStreams(t *testing.T) {
	stream := func(frames ...string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			for _, f := range frames {
				_, _ = w.Write([]byte(f))
			}
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	const (
		start = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":9}}}\n\n"
		delta = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"
		end   = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	)
	for _, tc := range []struct {
		name string
		url  string
		want metrics.RouteOutcomeCounts
	}{
		{"complete", stream(start, delta, end), metrics.RouteOutcomeCounts{FirstAttempt: 1}},
		{"truncated", stream(start, delta), metrics.RouteOutcomeCounts{FinalFailed: 1}},
		{"upstream failure frame", stream(delta, responsesFailedFrame), metrics.RouteOutcomeCounts{FinalFailed: 1}},
	} {
		resetConnectionHealthForTest()
		setupMultiTargetRoute(t, "m", tc.url, okUpstream(t).URL)
		got := outcomesAfter(t, func() { forwardStreamOnce(t, "m") })
		if got != tc.want {
			t.Errorf("%s: outcomes = %+v, want %+v", tc.name, got, tc.want)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leaving := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		f := w.(http.Flusher)
		_, _ = w.Write([]byte(delta))
		f.Flush()
		cancel()
		for i := 0; i < 200; i++ {
			if _, err := w.Write([]byte(delta)); err != nil {
				return
			}
			f.Flush()
		}
	}))
	defer leaving.Close()
	setupMultiTargetRoute(t, "m", leaving.URL, okUpstream(t).URL)
	got := outcomesAfter(t, func() {
		body := `{"model":"m","messages":[],"stream":true}`
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(ctx)
		(&Handler{}).tryForwardUpstream(r, httptest.NewRecorder(), []byte(body), "m", true, "/messages", true, "")
	})
	if (got != metrics.RouteOutcomeCounts{Cancelled: 1}) {
		t.Fatalf("client left mid-stream: outcomes = %+v, want one cancellation", got)
	}
}

// A client that leaves while a local web_search round is in flight cancels
// the request: the round fails as a 502, but the outcome is a cancellation.
func TestForwardRouteOutcomeLocalWebSearchClientLeavesMidRound(t *testing.T) {
	provider := config.UpstreamProvider{ID: "prov-x", Name: "provider-x", WebSearchStrategy: "local"}
	rt := config.ResolvedTarget{Provider: provider, Target: config.RouteTarget{UpstreamID: "prov-x"}}
	route := &config.ModelRoute{ID: "route-1", Model: "client-model"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := outcomesAfter(t, func() {
		(&Handler{}).finishForwardLocalFailure(ctx, threeRoundConsumption(provider), KiroRunResult{}, provider, rt, route,
			"client-model", "key-1", "req-1", http.StatusBadGateway, "upstream request failed")
	})
	if (got != metrics.RouteOutcomeCounts{Cancelled: 1}) {
		t.Fatalf("outcomes = %+v, want one cancellation", got)
	}

	// End to end: the upstream holds the round until the client gives up.
	searxng := newFakeSearxng(t, nil)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server notices a closed connection only once the body is read.
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer upstream.Close()
	defer close(release)
	setupLocalStrategyRoute(t, "claude-local-cancel", upstream.URL, searxng.server.URL, "upstream-model")
	got = outcomesAfter(t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		body := nativeWebSearchRequestBody("claude-local-cancel", "What changed?")
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		r = r.WithContext(context.WithValue(ctx, apiKeyContextKey{}, ""))
		(&Handler{}).handleClaudeMessagesInternal(httptest.NewRecorder(), r)
	})
	if (got != metrics.RouteOutcomeCounts{Cancelled: 1}) {
		t.Fatalf("end to end: outcomes = %+v, want one cancellation", got)
	}
}
