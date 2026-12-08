package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"kiro-go/config"
	"kiro-go/metrics"
)

func TestEventEffortLabel(t *testing.T) {
	cases := map[string]string{
		"":         "",
		"  ":       "",
		"low":      "low",
		"HIGH":     "high",
		" xhigh ":  "xhigh",
		"x-high":   "xhigh",
		"maximum":  "max",
		"med":      "medium",
		"adaptive": "auto",
		"auto":     "auto",
		"(max)":    "max",
		"none":     "none",
		"Minimal":  "minimal",
		"turbo":    "other",
		"()":       "other",
	}
	for in, want := range cases {
		if got := eventEffortLabel(in); got != want {
			t.Errorf("eventEffortLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEventThinkingLabel(t *testing.T) {
	cases := map[string]string{
		"":              "",
		"adaptive":      "adaptive",
		"Enabled":       "enabled",
		"disabled":      "disabled",
		"between_tools": "between_tools",
		"sometimes":     "other",
	}
	for in, want := range cases {
		if got := eventThinkingLabel(in); got != want {
			t.Errorf("eventThinkingLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClaudeEventReasoning(t *testing.T) {
	if got := claudeEventReasoning(nil, nil); got != nil {
		t.Errorf("no reasoning fields must record nil, got %+v", got)
	}
	if got := claudeEventReasoning(&ClaudeThinkingConfig{}, &ClaudeOutputConfig{}); got != nil {
		t.Errorf("empty reasoning fields must record nil, got %+v", got)
	}
	got := claudeEventReasoning(&ClaudeThinkingConfig{Type: "enabled", BudgetTokens: 32000}, &ClaudeOutputConfig{Effort: "max"})
	want := metrics.EventReasoning{Effort: "max", Thinking: "enabled", Budget: 32000}
	if got == nil || *got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestKiroEventReasoningRecordsNothingWhenThinkingIsOff(t *testing.T) {
	if got := kiroEventReasoning(EffortUnset); got != nil {
		t.Errorf("thinking off must record nil, got %+v", got)
	}
	if got := kiroEventReasoning(EffortAuto); got == nil || got.Effort != "auto" {
		t.Errorf("auto = %+v", got)
	}
}

// Without a compat rule the client's settings stand and the body is not read
// again; with one, the adapted body is what the target received.
func TestEventReasoningForTarget(t *testing.T) {
	base := &metrics.EventReasoning{Effort: "high", Thinking: "enabled", Budget: 4096}
	if got := eventReasoningForTarget(base, nil, []byte(`not json`)); got != base {
		t.Errorf("no compat must keep the client's settings, got %+v", got)
	}
	adapted := []byte(`{"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}}`)
	got := eventReasoningForTarget(base, []string{compatThinkingToAdaptive}, adapted)
	if want := (metrics.EventReasoning{Effort: "high", Thinking: "adaptive"}); got == nil || *got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := eventReasoningForTarget(base, []string{compatThinkingRemoved}, []byte(`{"messages":[]}`)); got != nil {
		t.Errorf("a body with no reasoning fields must record nil, got %+v", got)
	}
}

func reasoningOf(t *testing.T, providerID string) metrics.EventReasoning {
	t.Helper()
	ev := eventFor(t, providerID)
	if ev.Reasoning == nil {
		return metrics.EventReasoning{}
	}
	return *ev.Reasoning
}

func TestForwardEventRecordsClientReasoning(t *testing.T) {
	metrics.Reset()
	upstream := newFakeUpstream(t, fakeUpstreamRound{body: compatOKMessage})
	setupCompatRoute(t, "claude-opus-5-thinking",
		compatTarget{providerID: "prov-plain", baseURL: upstream.server.URL, targetModel: "claude-opus-5-5"})

	body := `{"model":"claude-opus-5-thinking","max_tokens":64000,` +
		`"messages":[{"role":"user","content":"hi"}],` +
		`"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"}}`
	rec := serve(t, (&Handler{}).handleClaudeMessagesInternal, "/v1/messages", body)
	if rec.Code != 200 {
		t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
	}
	if got, want := reasoningOf(t, "prov-plain"), (metrics.EventReasoning{Effort: "xhigh", Thinking: "adaptive"}); got != want {
		t.Errorf("reasoning = %+v, want %+v", got, want)
	}
}

func TestForwardEventWithoutReasoningFieldsRecordsNil(t *testing.T) {
	metrics.Reset()
	upstream := newFakeUpstream(t, fakeUpstreamRound{body: compatOKMessage})
	setupCompatRoute(t, "claude-opus-5-thinking",
		compatTarget{providerID: "prov-plain", baseURL: upstream.server.URL, targetModel: "claude-opus-5-5"})

	body := `{"model":"claude-opus-5-thinking","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`
	if rec := serve(t, (&Handler{}).handleClaudeMessagesInternal, "/v1/messages", body); rec.Code != 200 {
		t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
	}
	if ev := eventFor(t, "prov-plain"); ev.Reasoning != nil {
		t.Errorf("reasoning = %+v, want nil", ev.Reasoning)
	}
}

// The event must describe what the target received: a compat rule that removed
// or replaced thinking shows on the event, while effort passes through.
func TestForwardEventRecordsReasoningAfterCompat(t *testing.T) {
	cases := []struct {
		name    string
		catalog string
		body    string
		want    metrics.EventReasoning
	}{
		{
			name:    "disabled thinking removed for the target",
			catalog: "anthropic",
			body:    sideQueryFor("claude-opus-5-thinking"),
			want:    metrics.EventReasoning{Effort: "high"},
		},
		{
			name: "no catalog relays disabled thinking",
			body: sideQueryFor("claude-opus-5-thinking"),
			want: metrics.EventReasoning{Effort: "high", Thinking: "disabled"},
		},
		{
			name:    "budgeted thinking becomes adaptive",
			catalog: "anthropic",
			body: `{"model":"claude-opus-5-thinking","max_tokens":8192,` +
				`"messages":[{"role":"user","content":"hi"}],` +
				`"thinking":{"type":"enabled","budget_tokens":4096},"output_config":{"effort":"medium"}}`,
			want: metrics.EventReasoning{Effort: "medium", Thinking: "adaptive"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metrics.Reset()
			upstream := newFakeUpstream(t, fakeUpstreamRound{body: compatOKMessage})
			setupCompatRoute(t, "claude-opus-5-thinking",
				compatTarget{providerID: "prov-cpa", baseURL: upstream.server.URL, catalog: tc.catalog, targetModel: "claude-opus-5-5"})
			if rec := serve(t, (&Handler{}).handleClaudeMessagesInternal, "/v1/messages", tc.body); rec.Code != 200 {
				t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
			}
			if got := reasoningOf(t, "prov-cpa"); got != tc.want {
				t.Errorf("reasoning = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Each failover attempt records the settings its own target received, so an
// adapted first target does not lend its rewrite to an unadapted backup.
func TestForwardFailoverRecordsReasoningPerTarget(t *testing.T) {
	metrics.Reset()
	primary := newFakeUpstream(t, fakeUpstreamRound{status: 503, body: `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`})
	backup := newFakeUpstream(t, fakeUpstreamRound{body: compatOKMessage})
	setupCompatRoute(t, "claude-opus-5-thinking",
		compatTarget{providerID: "prov-adapted", baseURL: primary.server.URL, catalog: "anthropic", targetModel: "claude-opus-5-5", priority: 0},
		compatTarget{providerID: "prov-plain", baseURL: backup.server.URL, targetModel: "claude-opus-5-5", priority: 1})

	body := `{"model":"claude-opus-5-thinking","max_tokens":8192,` +
		`"messages":[{"role":"user","content":"hi"}],` +
		`"thinking":{"type":"enabled","budget_tokens":4096},"output_config":{"effort":"low"}}`
	if rec := serve(t, (&Handler{}).handleClaudeMessagesInternal, "/v1/messages", body); rec.Code != 200 {
		t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
	}
	if got, want := reasoningOf(t, "prov-adapted"), (metrics.EventReasoning{Effort: "low", Thinking: "adaptive"}); got != want {
		t.Errorf("adapted target reasoning = %+v, want %+v", got, want)
	}
	if got, want := reasoningOf(t, "prov-plain"), (metrics.EventReasoning{Effort: "low", Thinking: "enabled", Budget: 4096}); got != want {
		t.Errorf("backup target reasoning = %+v, want %+v", got, want)
	}
}

func TestForwardOpenAIEventsRecordEffort(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		handler func(h *Handler) func(http.ResponseWriter, *http.Request)
		body    string
		want    string
	}{
		{
			name:    "chat completions reasoning_effort",
			path:    "/v1/chat/completions",
			handler: func(h *Handler) func(http.ResponseWriter, *http.Request) { return h.handleOpenAIChat },
			body:    `{"model":"gpt-route","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"minimal"}`,
			want:    "minimal",
		},
		{
			name:    "responses reasoning.effort",
			path:    "/v1/responses",
			handler: func(h *Handler) func(http.ResponseWriter, *http.Request) { return h.handleOpenAIResponses },
			body:    `{"model":"gpt-route","input":"hi","reasoning":{"effort":"high","summary":"auto"}}`,
			want:    "high",
		},
		{
			// A malformed reasoning member is not the gateway's to reject: the
			// request is still relayed, and nothing is recorded for it.
			name:    "responses malformed reasoning",
			path:    "/v1/responses",
			handler: func(h *Handler) func(http.ResponseWriter, *http.Request) { return h.handleOpenAIResponses },
			body:    `{"model":"gpt-route","input":"hi","reasoning":"high"}`,
			want:    "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metrics.Reset()
			upstream := newFakeUpstream(t, fakeUpstreamRound{body: `{"id":"x","object":"chat.completion","choices":[]}`})
			setupCompatRoute(t, "gpt-route", compatTarget{providerID: "prov-openai", baseURL: upstream.server.URL})
			if rec := serve(t, tc.handler(&Handler{}), tc.path, tc.body); rec.Code != 200 {
				t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
			}
			if len(upstream.requests()) != 1 {
				t.Fatalf("upstream calls = %d, want 1", len(upstream.requests()))
			}
			if got := reasoningOf(t, "prov-openai"); got.Effort != tc.want || got.Thinking != "" {
				t.Errorf("reasoning = %+v, want effort %q only", got, tc.want)
			}
		})
	}
}

func TestForwardLocalWebSearchEventRecordsReasoning(t *testing.T) {
	metrics.Reset()
	metrics.ResetToolStats()
	searxng := newFakeSearxng(t, []map[string]interface{}{
		{"url": "https://example.org/x", "title": "X", "content": "result", "engine": "e", "score": 1},
	})
	upstream := newFakeUpstream(t,
		fakeUpstreamRound{body: `{"id":"m1","type":"message","role":"assistant",
			"content":[{"type":"tool_use","id":"toolu_a","name":"web_search","input":{"query":"q"}}],
			"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}`},
		fakeUpstreamRound{body: `{"id":"m2","type":"message","role":"assistant",
			"content":[{"type":"text","text":"answered"}],
			"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":5}}`},
	)
	setupLocalStrategyRoute(t, "claude-local-effort", upstream.server.URL, searxng.server.URL, "upstream-model")

	body := `{"model":"claude-local-effort","max_tokens":4096,` +
		`"messages":[{"role":"user","content":"q"}],` +
		`"thinking":{"type":"adaptive"},"output_config":{"effort":"max"},` +
		`"tools":[{"name":"web_search","type":"web_search_20250305"}]}`
	if rec := serve(t, (&Handler{}).handleClaudeMessagesInternal, "/v1/messages", body); rec.Code != 200 {
		t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
	}
	if got, want := reasoningOf(t, "prov-local"), (metrics.EventReasoning{Effort: "max", Thinking: "adaptive"}); got != want {
		t.Errorf("reasoning = %+v, want %+v", got, want)
	}
}

// kiroCapture is a fake Kiro endpoint that answers every call and keeps the
// request bodies, so a test can compare the event with the injected hint.
type kiroCapture struct {
	mu     sync.Mutex
	bodies []string
}

func newKiroCapture(t *testing.T) (*kiroCapture, *httptest.Server) {
	t.Helper()
	c := &kiroCapture{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.bodies = append(c.bodies, string(b))
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(awsEventStreamFrame(t, "assistantResponseEvent", map[string]interface{}{"content": "answer"}))
		_, _ = w.Write(awsEventStreamFrame(t, "metadataEvent", map[string]interface{}{"stopReason": "end_turn"}))
	}))
	t.Cleanup(server.Close)
	return c, server
}

func (c *kiroCapture) last() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.bodies) == 0 {
		return ""
	}
	return c.bodies[len(c.bodies)-1]
}

var thinkingHintRe = regexp.MustCompile(`max_thinking_length(?:>|\\u003e)(\d+)`)

// thinkingHint returns the <max_thinking_length> value a Kiro body carries, or
// "" when it has none.
func thinkingHint(body string) string {
	if m := thinkingHintRe.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

// On the Kiro pool the event records the level the translator turned into the
// prompt hint, so the two must agree, including when thinking is off.
func TestKiroPoolEventRecordsAppliedEffort(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		openAI   bool
		body     string
		want     string
		wantHint string
	}{
		{
			name:     "claude effort with adaptive thinking",
			path:     "/v1/messages",
			body:     `{"model":"claude-sonnet-4.5","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive"},"output_config":{"effort":"medium"}}`,
			want:     "medium",
			wantHint: "32000",
		},
		{
			name:     "claude thinking suffix without a level",
			path:     "/v1/messages",
			body:     `{"model":"claude-sonnet-4.5-thinking","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`,
			want:     "auto",
			wantHint: "200000",
		},
		{
			// Kiro applies no level when thinking is off, whatever the body says.
			name: "claude effort without thinking",
			path: "/v1/messages",
			body: `{"model":"claude-sonnet-4.5","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"max"}}`,
		},
		{
			name:     "openai reasoning_effort with thinking suffix",
			path:     "/v1/chat/completions",
			openAI:   true,
			body:     `{"model":"claude-sonnet-4.5-thinking","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"low"}`,
			want:     "low",
			wantHint: "8000",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metrics.Reset()
			capture, server := newKiroCapture(t)
			h := setupIntegrityPathTest(t, server)
			handler := h.handleClaudeMessages
			if tc.openAI {
				handler = h.handleOpenAIChat
			}
			rec := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			r = r.WithContext(context.WithValue(r.Context(), apiKeyContextKey{}, ""))
			handler(rec, r)
			if rec.Code != 200 {
				t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
			}
			if got := thinkingHint(capture.last()); got != tc.wantHint {
				t.Errorf("Kiro hint = %q, want %q", got, tc.wantHint)
			}
			ev := eventFor(t, metrics.KiroPoolID)
			got := ""
			if ev.Reasoning != nil {
				got = ev.Reasoning.Effort
				if ev.Reasoning.Thinking != "" || ev.Reasoning.Budget != 0 {
					t.Errorf("Kiro events carry only the effort, got %+v", ev.Reasoning)
				}
			}
			if got != tc.want {
				t.Errorf("event effort = %q, want %q", got, tc.want)
			}
		})
	}
}

// The admin default fills a silent request on the Kiro path, so the event shows
// it: that is the level the prompt carried.
func TestKiroPoolEventRecordsAdminDefaultEffort(t *testing.T) {
	metrics.Reset()
	capture, server := newKiroCapture(t)
	h := setupIntegrityPathTest(t, server)
	tc := config.GetThinkingConfig()
	if err := config.UpdateThinkingConfig(tc.Suffix, tc.OpenAIFormat, tc.ClaudeFormat, "xhigh", tc.AdvertiseEffortModels); err != nil {
		t.Fatalf("UpdateThinkingConfig: %v", err)
	}

	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(
		`{"model":"claude-sonnet-4.5-thinking","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`))
	h.handleClaudeMessages(rec, r)
	if rec.Code != 200 {
		t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
	}
	if got := thinkingHint(capture.last()); got != "400000" {
		t.Errorf("Kiro hint = %q, want 400000", got)
	}
	if got := reasoningOf(t, metrics.KiroPoolID); got.Effort != "xhigh" {
		t.Errorf("event effort = %q, want xhigh", got.Effort)
	}
}
