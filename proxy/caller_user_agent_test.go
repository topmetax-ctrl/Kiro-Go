package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kiro-go/metrics"
)

// The caller context set at the auth entry is what every event reads its
// source IP and User-Agent from. Going through authenticateForClaude (rather
// than calling the internal handler directly) is the point: that is the only
// place either value is captured.
func TestForwardEventRecordsCallerUserAgent(t *testing.T) {
	metrics.Reset()
	upstream := newFakeUpstream(t, fakeUpstreamRound{body: compatOKMessage})
	setupCompatRoute(t, "claude-opus-5-thinking",
		compatTarget{providerID: "prov-plain", baseURL: upstream.server.URL, targetModel: "claude-opus-5-5"})

	body := `{"model":"claude-opus-5-thinking","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	r.Header.Set("User-Agent", "claude-cli/2.1.280 (external, cli)")
	h := &Handler{}
	r = h.authenticateForClaude(rec, r)
	if r == nil {
		t.Fatalf("auth rejected: %d %s", rec.Code, rec.Body.String())
	}
	h.handleClaudeMessagesInternal(rec, r)
	if rec.Code != 200 {
		t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
	}

	ev := eventFor(t, "prov-plain")
	if ev.UserAgent != "claude-cli/2.1.280 (external, cli)" {
		t.Errorf("event UA = %q", ev.UserAgent)
	}
	ips := metrics.TopIPs(0)
	if len(ips) != 1 || ips[0].IP != ev.ClientIP || len(ips[0].Agents) != 1 ||
		ips[0].Agents[0].UserAgent != ev.UserAgent {
		t.Fatalf("top IPs = %+v, want %s with the event's agent", ips, ev.ClientIP)
	}
}
