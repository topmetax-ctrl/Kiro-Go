package proxy

// End-to-end coverage of target-model request compatibility through the real
// handlers: what the upstream actually receives on each path, and which paths
// must keep relaying the client's bytes untouched.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"kiro-go/config"
	"kiro-go/metrics"
)

const compatOKMessage = `{"id":"msg_ok","type":"message","role":"assistant","model":"m",` +
	`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`

// compatTarget is one provider plus the route target that points at it.
type compatTarget struct {
	providerID  string
	baseURL     string
	catalog     string
	targetModel string
	priority    int
}

func setupCompatRoute(t *testing.T, clientModel string, targets ...compatTarget) {
	t.Helper()
	if err := config.Init(t.TempDir() + "/config.json"); err != nil {
		t.Fatalf("config.Init: %v", err)
	}
	var providers []config.UpstreamProvider
	route := config.ModelRoute{ID: "route-compat", Model: clientModel, Enabled: true}
	for _, tg := range targets {
		providers = append(providers, config.UpstreamProvider{
			ID: tg.providerID, Name: tg.providerID, BaseURL: tg.baseURL, ApiKey: "k",
			Enabled: true, CapabilityCatalog: tg.catalog,
		})
		route.Targets = append(route.Targets, config.RouteTarget{
			UpstreamID: tg.providerID, TargetModel: tg.targetModel,
			Priority: tg.priority, Weight: 1, Enabled: true,
		})
	}
	if err := config.UpdateUpstreamConfig(providers, []config.ModelRoute{route}); err != nil {
		t.Fatalf("UpdateUpstreamConfig: %v", err)
	}
}

// sideQueryFor is Claude Code's WebSearch side-query, non-streamed, as sent for
// the given client model.
func sideQueryFor(model string) string {
	b := strings.Replace(claudeCodeWebSearchSideQuery, `"model":"claude-opus-5-5"`, `"model":"`+model+`"`, 1)
	return strings.Replace(b, `"stream":true`, `"stream":false`, 1)
}

func serve(t *testing.T, handler func(http.ResponseWriter, *http.Request), path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), apiKeyContextKey{}, ""))
	handler(rec, r)
	return rec
}

func eventFor(t *testing.T, providerID string) metrics.Event {
	t.Helper()
	evs, _ := metrics.Events(metrics.EventFilter{ProviderID: providerID})
	if len(evs) == 0 {
		t.Fatalf("no event recorded for %s", providerID)
	}
	return evs[0]
}

func TestForwardAdaptsWebSearchSideQueryForTargetModel(t *testing.T) {
	metrics.Reset()
	upstream := newFakeUpstream(t, fakeUpstreamRound{body: compatOKMessage})
	setupCompatRoute(t, "claude-opus-5-thinking",
		compatTarget{providerID: "prov-cpa", baseURL: upstream.server.URL, catalog: "anthropic", targetModel: "claude-opus-5-5"})

	h := &Handler{}
	rec := serve(t, h.handleClaudeMessagesInternal, "/v1/messages", sideQueryFor("claude-opus-5-thinking"))
	if rec.Code != 200 {
		t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
	}
	reqs := upstream.requests()
	if len(reqs) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(reqs))
	}
	sent := decodeTop(t, reqs[0])
	if sent["model"] != "claude-opus-5-5" {
		t.Errorf("model = %v", sent["model"])
	}
	if !reflect.DeepEqual(sent["tool_choice"], map[string]interface{}{"type": "auto"}) {
		t.Errorf("tool_choice = %v, want {type:auto}", sent["tool_choice"])
	}
	if _, present := sent["thinking"]; present {
		t.Errorf("thinking must not reach the upstream, got %v", sent["thinking"])
	}
	if !strings.Contains(string(reqs[0]), `"type":"web_search_20250305"`) {
		t.Errorf("the native web_search tool must be kept: %s", reqs[0])
	}
	ev := eventFor(t, "prov-cpa")
	if want := []string{compatToolChoiceServerToolToAuto, compatThinkingRemoved}; !reflect.DeepEqual(ev.Compat, want) {
		t.Errorf("event compat = %v, want %v", ev.Compat, want)
	}
}

func TestForwardWithoutCatalogRelaysUnchanged(t *testing.T) {
	metrics.Reset()
	upstream := newFakeUpstream(t, fakeUpstreamRound{body: compatOKMessage})
	setupCompatRoute(t, "claude-opus-5-thinking",
		compatTarget{providerID: "prov-plain", baseURL: upstream.server.URL, targetModel: "claude-opus-5-5"})

	h := &Handler{}
	serve(t, h.handleClaudeMessagesInternal, "/v1/messages", sideQueryFor("claude-opus-5-thinking"))
	sent := decodeTop(t, upstream.requests()[0])
	if !reflect.DeepEqual(sent["tool_choice"], map[string]interface{}{"type": "tool", "name": "web_search"}) {
		t.Errorf("a provider without a catalog must get the client's tool_choice, got %v", sent["tool_choice"])
	}
	if !reflect.DeepEqual(sent["thinking"], map[string]interface{}{"type": "disabled"}) {
		t.Errorf("a provider without a catalog must get the client's thinking, got %v", sent["thinking"])
	}
	if ev := eventFor(t, "prov-plain"); ev.Compat != nil {
		t.Errorf("no adjustment may be recorded, got %v", ev.Compat)
	}
}

// A model the catalog does not list (here a GPT model on the same opted-in
// provider, with no model rewrite) must receive the client's exact bytes.
func TestForwardUnlistedModelOnCatalogProviderIsByteIdentical(t *testing.T) {
	metrics.Reset()
	upstream := newFakeUpstream(t, fakeUpstreamRound{body: compatOKMessage})
	setupCompatRoute(t, "gpt-5.6-sol",
		compatTarget{providerID: "prov-cpa", baseURL: upstream.server.URL, catalog: "anthropic"})

	body := sideQueryFor("gpt-5.6-sol")
	h := &Handler{}
	serve(t, h.handleClaudeMessagesInternal, "/v1/messages", body)
	if got := upstream.requests()[0]; !bytes.Equal(got, []byte(body)) {
		t.Errorf("unlisted model must be relayed byte for byte:\n got %s\nwant %s", got, body)
	}
}

// Each failover target is built from the client's body: a backup whose model
// accepts the original fields must not inherit the primary's adjustments.
func TestForwardFailoverRebuildsFromClientBody(t *testing.T) {
	metrics.Reset()
	primary := newFakeUpstream(t, fakeUpstreamRound{status: 500, body: `{"type":"error","error":{"type":"api_error","message":"boom"}}`})
	backup := newFakeUpstream(t, fakeUpstreamRound{body: compatOKMessage})
	setupCompatRoute(t, "claude-opus-5-thinking",
		compatTarget{providerID: "prov-a", baseURL: primary.server.URL, catalog: "anthropic", targetModel: "claude-opus-5-5", priority: 0},
		compatTarget{providerID: "prov-b", baseURL: backup.server.URL, catalog: "anthropic", targetModel: "claude-opus-5", priority: 1})

	h := &Handler{}
	rec := serve(t, h.handleClaudeMessagesInternal, "/v1/messages", sideQueryFor("claude-opus-5-thinking"))
	if rec.Code != 200 {
		t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
	}
	first := decodeTop(t, primary.requests()[0])
	if !reflect.DeepEqual(first["tool_choice"], map[string]interface{}{"type": "auto"}) {
		t.Errorf("primary (Opus 5.5) tool_choice = %v", first["tool_choice"])
	}
	second := decodeTop(t, backup.requests()[0])
	if second["model"] != "claude-opus-5" {
		t.Errorf("backup model = %v", second["model"])
	}
	if !reflect.DeepEqual(second["tool_choice"], map[string]interface{}{"type": "tool", "name": "web_search"}) {
		t.Errorf("backup (Opus 5 accepts forced tools) must get the client's tool_choice, got %v", second["tool_choice"])
	}
	if !reflect.DeepEqual(second["thinking"], map[string]interface{}{"type": "disabled"}) {
		t.Errorf("backup (Opus 5 accepts disabled thinking) must get the client's thinking, got %v", second["thinking"])
	}
}

// OpenAI-format endpoints (GPT clients, Codex) are never adapted, even when
// they are routed to a catalog model on an opted-in provider.
func TestForwardOpenAIEndpointsAreNotAdapted(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		body    string
		handler func(h *Handler) func(http.ResponseWriter, *http.Request)
	}{
		{
			name: "chat completions",
			path: "/v1/chat/completions",
			body: `{"model":"claude-opus-5-thinking","messages":[{"role":"user","content":"hi"}],` +
				`"tool_choice":"required","tools":[{"type":"function","function":{"name":"web_search","parameters":{"type":"object"}}}]}`,
			handler: func(h *Handler) func(http.ResponseWriter, *http.Request) { return h.handleOpenAIChat },
		},
		{
			name:    "responses",
			path:    "/v1/responses",
			body:    `{"model":"claude-opus-5-thinking","input":"hi","tool_choice":"required","tools":[{"type":"web_search"}]}`,
			handler: func(h *Handler) func(http.ResponseWriter, *http.Request) { return h.handleOpenAIResponses },
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			metrics.Reset()
			upstream := newFakeUpstream(t, fakeUpstreamRound{body: compatOKMessage})
			setupCompatRoute(t, "claude-opus-5-thinking",
				compatTarget{providerID: "prov-cpa", baseURL: upstream.server.URL, catalog: "anthropic", targetModel: "claude-opus-5-5"})

			h := &Handler{}
			serve(t, c.handler(h), c.path, c.body)
			reqs := upstream.requests()
			if len(reqs) != 1 {
				t.Fatalf("upstream calls = %d, want 1", len(reqs))
			}
			sent := decodeTop(t, reqs[0])
			if sent["tool_choice"] != "required" {
				t.Errorf("tool_choice = %v, want the client's \"required\"", sent["tool_choice"])
			}
			var orig map[string]interface{}
			_ = json.Unmarshal([]byte(c.body), &orig)
			orig["model"] = "claude-opus-5-5"
			if !reflect.DeepEqual(sent, orig) {
				t.Errorf("only the model may change on an OpenAI endpoint:\n got %v\nwant %v", sent, orig)
			}
			if ev := eventFor(t, "prov-cpa"); ev.Compat != nil {
				t.Errorf("no adjustment may be recorded, got %v", ev.Compat)
			}
		})
	}
}

// The local web_search loop re-serializes the parsed request on later rounds;
// the adjustment must hold on every round, not only the first.
func TestForwardLocalWebSearchAdaptsEveryRound(t *testing.T) {
	metrics.Reset()
	metrics.ResetToolStats()
	searxng := newFakeSearxng(t, []map[string]interface{}{
		{"url": "https://example.com/a", "title": "A", "content": "kiro go", "engine": "duckduckgo", "score": 1.0},
	})
	upstream := newFakeUpstream(t,
		fakeUpstreamRound{body: `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5",
			"content":[{"type":"tool_use","id":"toolu_1","name":"web_search","input":{"query":"kiro"}}],
			"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}`},
		fakeUpstreamRound{body: compatOKMessage},
	)
	setupLocalStrategyRoute(t, "claude-opus-5-thinking", upstream.server.URL, searxng.server.URL, "claude-opus-5-5")
	providers, routes := config.GetUpstreamConfig()
	providers[0].CapabilityCatalog = "anthropic"
	if err := config.UpdateUpstreamConfig(providers, routes); err != nil {
		t.Fatal(err)
	}

	h := &Handler{}
	rec := serve(t, h.handleClaudeMessagesInternal, "/v1/messages", sideQueryFor("claude-opus-5-thinking"))
	if rec.Code != 200 {
		t.Fatalf("status = %d; body = %s", rec.Code, rec.Body.String())
	}
	reqs := upstream.requests()
	if len(reqs) != 2 {
		t.Fatalf("upstream rounds = %d, want 2", len(reqs))
	}
	for i, raw := range reqs {
		sent := decodeTop(t, raw)
		if !reflect.DeepEqual(sent["tool_choice"], map[string]interface{}{"type": "auto"}) {
			t.Errorf("round %d tool_choice = %v, want {type:auto}", i, sent["tool_choice"])
		}
		if _, present := sent["thinking"]; present {
			t.Errorf("round %d still carries thinking: %v", i, sent["thinking"])
		}
	}
	if ev := eventFor(t, "prov-local"); !reflect.DeepEqual(ev.Compat, []string{compatToolChoiceServerToolToAuto, compatThinkingRemoved}) {
		t.Errorf("event compat = %v", ev.Compat)
	}
}
