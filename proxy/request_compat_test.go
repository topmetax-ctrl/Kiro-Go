package proxy

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"kiro-go/config"
)

// claudeCodeWebSearchSideQuery is the shape Claude Code's WebSearch tool sends
// when it believes the main-loop model is Opus 5 (taken from a real CLIProxyAPI
// error log, prompts shortened).
const claudeCodeWebSearchSideQuery = `{"max_tokens":64000,` +
	`"messages":[{"content":[{"text":"Perform a web search for the query: kiro","type":"text"}],"role":"user"}],` +
	`"metadata":{"user_id":"u"},"model":"claude-opus-5-5","output_config":{"effort":"high"},"stream":true,` +
	`"system":[{"text":"You are an assistant for performing a web search tool use","type":"text"}],` +
	`"thinking":{"type":"disabled"},` +
	`"tool_choice":{"name":"web_search","type":"tool"},` +
	`"tools":[{"max_uses":8,"name":"web_search","type":"web_search_20250305"}]}`

func catalogCaps(t *testing.T, model string) config.TargetCapabilities {
	t.Helper()
	caps, ok := config.LookupModelCapabilities("anthropic", model)
	if !ok {
		t.Fatalf("%s missing from the anthropic catalog", model)
	}
	return caps
}

func decodeTop(t *testing.T, body []byte) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("adapted body is not JSON: %v\n%s", err, body)
	}
	return m
}

func TestApplyClaudeCompatWebSearchSideQuery(t *testing.T) {
	in := []byte(claudeCodeWebSearchSideQuery)
	out, applied := applyClaudeCompat(in, catalogCaps(t, "claude-opus-5-5"))

	want := []string{compatToolChoiceServerToolToAuto, compatThinkingRemoved}
	if !reflect.DeepEqual(applied, want) {
		t.Fatalf("applied = %v, want %v", applied, want)
	}
	got := decodeTop(t, out)
	if !reflect.DeepEqual(got["tool_choice"], map[string]interface{}{"type": "auto"}) {
		t.Errorf("tool_choice = %v, want {type:auto}", got["tool_choice"])
	}
	if _, present := got["thinking"]; present {
		t.Errorf("thinking must be removed, got %v", got["thinking"])
	}
	// Everything else reaches the upstream exactly as the client sent it.
	orig := decodeTop(t, in)
	for _, k := range []string{"max_tokens", "messages", "metadata", "model", "output_config", "stream", "system", "tools"} {
		if !reflect.DeepEqual(got[k], orig[k]) {
			t.Errorf("%s changed: %v -> %v", k, orig[k], got[k])
		}
	}
	if len(got) != len(orig)-1 {
		t.Errorf("top-level members: got %d, want %d (only thinking removed)", len(got), len(orig)-1)
	}
}

func TestApplyClaudeCompatToolChoice(t *testing.T) {
	opus55 := catalogCaps(t, "claude-opus-5-5")
	cases := []struct {
		name       string
		body       string
		wantChoice interface{} // nil: body must be returned unchanged
	}{
		{
			name:       "server tool forced, extra members kept",
			body:       `{"tool_choice":{"type":"tool","name":"web_search","disable_parallel_tool_use":true},"tools":[{"name":"web_search","type":"web_search_20250305"}]}`,
			wantChoice: map[string]interface{}{"type": "auto", "disable_parallel_tool_use": true},
		},
		{
			name:       "newer web search version",
			body:       `{"tool_choice":{"type":"tool","name":"web_search"},"tools":[{"name":"web_search","type":"web_search_20270101"}]}`,
			wantChoice: map[string]interface{}{"type": "auto"},
		},
		{
			name:       "web fetch server tool",
			body:       `{"tool_choice":{"type":"tool","name":"web_fetch"},"tools":[{"name":"web_fetch","type":"web_fetch_20250910"}]}`,
			wantChoice: map[string]interface{}{"type": "auto"},
		},
		{name: "custom tool forced", body: `{"tool_choice":{"type":"tool","name":"record"},"tools":[{"name":"record","input_schema":{"type":"object"}}]}`},
		{name: "client tool named web_search", body: `{"tool_choice":{"type":"tool","name":"web_search"},"tools":[{"name":"web_search","input_schema":{"type":"object"}}]}`},
		{name: "client-executed anthropic tool", body: `{"tool_choice":{"type":"tool","name":"bash"},"tools":[{"name":"bash","type":"bash_20250124"}]}`},
		{name: "any", body: `{"tool_choice":{"type":"any"},"tools":[{"name":"web_search","type":"web_search_20250305"}]}`},
		{name: "forced name not declared", body: `{"tool_choice":{"type":"tool","name":"web_search"},"tools":[]}`},
		{name: "already auto", body: `{"tool_choice":{"type":"auto"},"tools":[{"name":"web_search","type":"web_search_20250305"}]}`},
		{name: "no tool_choice", body: `{"tools":[{"name":"web_search","type":"web_search_20250305"}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := []byte(c.body)
			out, applied := applyClaudeCompat(in, opus55)
			if c.wantChoice == nil {
				if applied != nil || !bytes.Equal(out, in) {
					t.Fatalf("body must be relayed unchanged; applied=%v out=%s", applied, out)
				}
				return
			}
			if !reflect.DeepEqual(applied, []string{compatToolChoiceServerToolToAuto}) {
				t.Fatalf("applied = %v", applied)
			}
			if got := decodeTop(t, out)["tool_choice"]; !reflect.DeepEqual(got, c.wantChoice) {
				t.Errorf("tool_choice = %v, want %v", got, c.wantChoice)
			}
		})
	}
}

func TestApplyClaudeCompatThinking(t *testing.T) {
	cases := []struct {
		name         string
		model        string
		thinking     string
		wantRule     string      // "" means unchanged
		wantThinking interface{} // nil with a rule means removed
	}{
		{"opus-5-5 disabled", "claude-opus-5-5", `{"type":"disabled"}`, compatThinkingRemoved, nil},
		{"opus-5-5 between_tools", "claude-opus-5-5", `{"type":"between_tools"}`, compatThinkingRemoved, nil},
		{"opus-5-5 enabled keeps display", "claude-opus-5-5", `{"type":"enabled","budget_tokens":4096,"display":"summarized"}`,
			compatThinkingToAdaptive, map[string]interface{}{"type": "adaptive", "display": "summarized"}},
		{"opus-5-5 adaptive untouched", "claude-opus-5-5", `{"type":"adaptive","display":"omitted"}`, "", nil},
		{"opus-5-5 unknown mode untouched", "claude-opus-5-5", `{"type":"future_mode"}`, "", nil},
		{"sonnet-5-5 between_tools accepted", "claude-sonnet-5-5", `{"type":"between_tools"}`, "", nil},
		{"haiku-5-5 disabled accepted", "claude-haiku-5-5", `{"type":"disabled"}`, "", nil},
		{"haiku-5-5 enabled", "claude-haiku-5-5", `{"type":"enabled","budget_tokens":2048}`,
			compatThinkingToAdaptive, map[string]interface{}{"type": "adaptive"}},
		{"opus-5 disabled accepted", "claude-opus-5", `{"type":"disabled"}`, "", nil},
		{"fable-5 disabled", "claude-fable-5", `{"type":"disabled"}`, compatThinkingRemoved, nil},
		// No documented substitute when the target also rejects adaptive.
		{"opus-4-5 adaptive has no substitute", "claude-opus-4-5", `{"type":"adaptive"}`, "", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := []byte(`{"model":"m","thinking":` + c.thinking + `}`)
			out, applied := applyClaudeCompat(in, catalogCaps(t, c.model))
			if c.wantRule == "" {
				if applied != nil || !bytes.Equal(out, in) {
					t.Fatalf("body must be relayed unchanged; applied=%v out=%s", applied, out)
				}
				return
			}
			if !reflect.DeepEqual(applied, []string{c.wantRule}) {
				t.Fatalf("applied = %v, want [%s]", applied, c.wantRule)
			}
			got, present := decodeTop(t, out)["thinking"]
			if c.wantThinking == nil {
				if present {
					t.Errorf("thinking must be removed, got %v", got)
				}
				return
			}
			if !reflect.DeepEqual(got, c.wantThinking) {
				t.Errorf("thinking = %v, want %v", got, c.wantThinking)
			}
		})
	}
}

// Fable 5 rejects disabled thinking but accepts forced tool use: the two
// capabilities are applied independently.
func TestApplyClaudeCompatCapabilitiesAreIndependent(t *testing.T) {
	out, applied := applyClaudeCompat([]byte(claudeCodeWebSearchSideQuery), catalogCaps(t, "claude-fable-5"))
	if !reflect.DeepEqual(applied, []string{compatThinkingRemoved}) {
		t.Fatalf("applied = %v, want only the thinking rule", applied)
	}
	if got := decodeTop(t, out)["tool_choice"]; !reflect.DeepEqual(got, map[string]interface{}{"name": "web_search", "type": "tool"}) {
		t.Errorf("forced tool_choice must stay for a model that accepts it, got %v", got)
	}
}

// A request a newer client already shapes correctly, the main coding loop, or
// a body the gateway cannot parse must all be relayed byte for byte.
func TestApplyClaudeCompatLeavesValidRequestsAlone(t *testing.T) {
	opus55 := catalogCaps(t, "claude-opus-5-5")
	for name, body := range map[string]string{
		"side query already valid": `{"model":"claude-opus-5-5","tool_choice":{"type":"auto"},"tools":[{"name":"web_search","type":"web_search_20250305"}]}`,
		"main loop":                `{"model":"claude-opus-5-5","thinking":{"type":"adaptive","display":"omitted"},"output_config":{"effort":"xhigh"},"tools":[{"name":"Bash","input_schema":{}}]}`,
		"malformed":                `{"model":`,
	} {
		in := []byte(body)
		if out, applied := applyClaudeCompat(in, opus55); applied != nil || !bytes.Equal(out, in) {
			t.Errorf("%s: must be unchanged, applied=%v out=%s", name, applied, out)
		}
	}
}

func TestAdaptClaudeRequestForTargetGating(t *testing.T) {
	in := []byte(claudeCodeWebSearchSideQuery)
	optedIn := config.UpstreamProvider{Name: "cpa", CapabilityCatalog: "anthropic"}
	cases := []struct {
		name     string
		provider config.UpstreamProvider
		model    string
		adapted  bool
	}{
		{"opted-in provider, documented model", optedIn, "claude-opus-5-5", true},
		{"provider without a catalog", config.UpstreamProvider{Name: "other"}, "claude-opus-5-5", false},
		{"provider naming an unknown catalog", config.UpstreamProvider{Name: "x", CapabilityCatalog: "nope"}, "claude-opus-5-5", false},
		{"provider alias, not exact", optedIn, "claude-opus-5.5[1m]", false},
		{"gpt model on the same provider", optedIn, "gpt-5.6-sol", false},
		{"gemini model on the same provider", optedIn, "gemini-3.8-flash-high", false},
	}
	for _, c := range cases {
		out, applied := adaptClaudeRequestForTarget(in, c.provider, c.model)
		if c.adapted != (applied != nil) {
			t.Errorf("%s: applied=%v, want adapted=%v", c.name, applied, c.adapted)
		}
		if !c.adapted && !bytes.Equal(out, in) {
			t.Errorf("%s: body must be relayed byte for byte", c.name)
		}
	}
}

func TestEffectiveTargetModel(t *testing.T) {
	rt := config.ResolvedTarget{Target: config.RouteTarget{TargetModel: " claude-opus-5-5 "}}
	if got := effectiveTargetModel(rt, "claude-opus-5-thinking"); got != "claude-opus-5-5" {
		t.Errorf("rewrite target: got %q", got)
	}
	if got := effectiveTargetModel(config.ResolvedTarget{}, "claude-opus-5-5"); got != "claude-opus-5-5" {
		t.Errorf("no rewrite: got %q", got)
	}
}

func TestSyncCompatFields(t *testing.T) {
	var req ClaudeRequest
	if err := json.Unmarshal([]byte(claudeCodeWebSearchSideQuery), &req); err != nil {
		t.Fatal(err)
	}
	adapted, _ := applyClaudeCompat([]byte(claudeCodeWebSearchSideQuery), catalogCaps(t, "claude-opus-5-5"))
	syncCompatFields(&req, adapted)
	if req.Thinking != nil {
		t.Errorf("thinking must be cleared, got %+v", req.Thinking)
	}
	if !reflect.DeepEqual(req.ToolChoice, map[string]interface{}{"type": "auto"}) {
		t.Errorf("tool_choice = %v", req.ToolChoice)
	}
}
