package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kiro-go/metrics"
)

// An OpenAI chat stream reports a mid-stream failure as a type-less root error
// object. It must settle the turn as failed even when finish_reason and [DONE]
// follow, so the relay never records that turn as a success.
func TestScannerChatRootErrorIsFailed(t *testing.T) {
	cases := map[string]string{
		"error then finish and done": "data: {\"error\":{\"message\":\"x\",\"type\":\"server_error\"}}\n\n" +
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
		"error without type or code": "data: {\"error\":{\"message\":\"x\"}}\n\ndata: [DONE]\n\n",
		"error only":                 "data: {\"error\":{\"code\":\"rate_limit\"}}\n\n",
	}
	for name, sse := range cases {
		s := scanSSE(t, sse)
		if got := s.Terminal().String(); got != "failed" {
			t.Errorf("%s: terminal = %q, want failed", name, got)
		}
		if s.Truncated() {
			t.Errorf("%s: a reported failure is not a truncation", name)
		}
	}
	// Usage-only and content chunks with choices are never failures.
	ok := scanSSE(t, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n"+
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n")
	if got := ok.Terminal().String(); got != "completed" {
		t.Errorf("healthy chat stream: terminal = %q, want completed", got)
	}
	if code := scanSSE(t, cases["error then finish and done"]).ErrCode(); code != "server_error" {
		t.Errorf("error code = %q, want server_error", code)
	}
}

// End to end: the chat error frame reaches the client sanitized, and the
// attempt records as an upstream failure (the provider's, so it counts).
func TestForwardChatErrorThenDoneNotSuccess(t *testing.T) {
	metrics.Reset()
	t.Cleanup(metrics.Reset)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n" +
			"data: {\"error\":{\"message\":\"" + upstreamSecretCanary + "\",\"type\":\"server_error\"}}\n\n" +
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer upstream.Close()
	setupForwardRoute(t, upstream.URL, "gpt-chat-error", "")
	rec := httptest.NewRecorder()
	body := `{"model":"gpt-chat-error","messages":[],"stream":true}`
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	h := &Handler{}
	if !h.tryForwardUpstream(r, rec, []byte(body), "gpt-chat-error", true, "/chat/completions", false, "") {
		t.Fatal("expected forward")
	}
	if strings.Contains(rec.Body.String(), upstreamSecretCanary) {
		t.Fatal("upstream error detail leaked")
	}
	evs, _ := metrics.Events(metrics.EventFilter{ProviderID: "up-1"})
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	if e := evs[0]; e.Ok || e.StreamOutcome != "failed" || e.ProxyFault {
		t.Fatalf("event = ok:%v outcome:%q proxyFault:%v, want false/failed/false", e.Ok, e.StreamOutcome, e.ProxyFault)
	}
	if streak, _, _ := metrics.ProviderFailureStreak("up-1"); streak != 1 {
		t.Fatalf("streak = %d, want 1: an upstream-reported failure is the provider's", streak)
	}
}

// A chat error frame too large for the line buffer fails the turn too.
func TestScannerOversizedChatErrorIsFailed(t *testing.T) {
	s := scanSSE(t, "data: {\"error\":{\"type\":\"server_error\",\"message\":\""+strings.Repeat("x", 100<<10)+"\"}}\n\ndata: [DONE]\n\n")
	if got := s.Terminal().String(); got != "failed" {
		t.Fatalf("terminal = %q, want failed", got)
	}
}
