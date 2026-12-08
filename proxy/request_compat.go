package proxy

import (
	"encoding/json"
	"strings"

	"kiro-go/config"
)

// Target-model request compatibility.
//
// A forward route may send a request to a different model than the one the
// client named (claude-opus-5-thinking -> claude-opus-5-5). The client shapes its
// request for the model it believes it is talking to, so a field that model
// accepts can be one the real target answers with a 400. Claude Code's WebSearch
// side-query is the case that motivated this: for an Opus 5 name it forces the
// web_search tool and disables thinking, and Opus 5.5 rejects both. The gateway
// that rewrote the model owns reconciling the request with the new model.
//
// The rules below are protocol-level. Every model-specific fact comes from the
// provider's capability catalog (config/model_capabilities.json), so no model name
// appears here, and a rule only fires on a field the target is documented to
// reject. A request the target would accept as sent is relayed byte for byte.
//
// Only Claude Messages bodies are adapted. OpenAI-format endpoints carry
// different fields and are relayed unchanged.

// Names of the adjustments, recorded on the forward event and in the log. They
// are a fixed, low-cardinality set.
const (
	compatToolChoiceServerToolToAuto = "tool_choice_server_tool_to_auto"
	compatThinkingRemoved            = "thinking_removed"
	compatThinkingToAdaptive         = "thinking_to_adaptive"
)

// effectiveTargetModel is the model id the upstream will receive: the target's
// rewrite when it has one, otherwise the client's own model.
func effectiveTargetModel(rt config.ResolvedTarget, clientModel string) string {
	if tm := strings.TrimSpace(rt.Target.TargetModel); tm != "" {
		return tm
	}
	return clientModel
}

// adaptClaudeRequestForTarget returns body adjusted for targetModel as served by
// provider, plus the names of the adjustments applied. It returns body itself
// and nil when the provider has no capability catalog, the catalog does not list
// the model, or nothing in the request is rejected by it.
func adaptClaudeRequestForTarget(body []byte, provider config.UpstreamProvider, targetModel string) ([]byte, []string) {
	catalog := provider.CapabilityCatalogResolved()
	if catalog == "" {
		return body, nil
	}
	caps, ok := config.LookupModelCapabilities(catalog, targetModel)
	if !ok {
		return body, nil
	}
	return applyClaudeCompat(body, caps)
}

func applyClaudeCompat(body []byte, caps config.TargetCapabilities) ([]byte, []string) {
	if !caps.Model.RejectsForcedToolChoice() && len(caps.Model.RejectedThinkingTypes) == 0 {
		return body, nil
	}
	// Top-level members stay raw, so messages, tools and unknown fields are
	// carried through untouched; only the adjusted members are rebuilt.
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return body, nil
	}
	var applied []string
	if caps.Model.RejectsForcedToolChoice() {
		if choice, ok := relaxForcedServerToolChoice(top["tool_choice"], top["tools"], caps.ServerToolTypePrefixes); ok {
			top["tool_choice"] = choice
			applied = append(applied, compatToolChoiceServerToolToAuto)
		}
	}
	if raw, present := top["thinking"]; present {
		if next, rule, changed := thinkingForTarget(raw, caps.Model); changed {
			if next == nil {
				delete(top, "thinking")
			} else {
				top["thinking"] = next
			}
			applied = append(applied, rule)
		}
	}
	if len(applied) == 0 {
		return body, nil
	}
	out := marshalRawJSON(top)
	if out == nil {
		return body, nil
	}
	return out, applied
}

// relaxForcedServerToolChoice turns tool_choice {"type":"tool","name":N} into
// {"type":"auto"} when N is a tool the provider executes itself (its tools[].type
// has one of the catalog's server-tool prefixes). Every other member of the
// choice, such as disable_parallel_tool_use, is kept.
//
// Forcing a client-executed tool, or "any", is left alone: relaxing it would let
// the model skip a step the application requires, which is a silent change of
// meaning rather than a compatibility fix. Those requests keep failing with the
// upstream's explicit error.
func relaxForcedServerToolChoice(rawChoice, rawTools json.RawMessage, serverToolPrefixes []string) (json.RawMessage, bool) {
	if len(rawChoice) == 0 || len(serverToolPrefixes) == 0 {
		return nil, false
	}
	var choice map[string]json.RawMessage
	if json.Unmarshal(rawChoice, &choice) != nil {
		return nil, false
	}
	var choiceType, name string
	if json.Unmarshal(choice["type"], &choiceType) != nil || choiceType != "tool" {
		return nil, false
	}
	if json.Unmarshal(choice["name"], &name) != nil || name == "" {
		return nil, false
	}
	if !isServerTool(rawTools, name, serverToolPrefixes) {
		return nil, false
	}
	delete(choice, "name")
	choice["type"] = json.RawMessage(`"auto"`)
	out := marshalRawJSON(choice)
	if out == nil {
		return nil, false
	}
	return out, true
}

// isServerTool reports whether the request declares a tool called name whose
// type marks it as executed by the provider.
func isServerTool(rawTools json.RawMessage, name string, serverToolPrefixes []string) bool {
	var tools []json.RawMessage
	if json.Unmarshal(rawTools, &tools) != nil {
		return false
	}
	for _, raw := range tools {
		var tool struct {
			Name string `json:"name"`
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &tool) != nil || tool.Name != name {
			continue
		}
		toolType := strings.TrimSpace(tool.Type)
		for _, prefix := range serverToolPrefixes {
			if strings.HasPrefix(toolType, prefix) {
				return true
			}
		}
	}
	return false
}

// thinkingForTarget replaces a thinking mode the target rejects with the nearest
// one it accepts. next is nil when the field should be removed.
//
//   - "disabled" and "between_tools" ask for no up-front thinking. Removing the
//     field asks for the model's own default, the least thinking the target
//     allows without the rejected value. It is also what Claude Code itself sends
//     to the models that reject "disabled".
//   - "enabled" asks for thinking with a caller-set budget. "adaptive" keeps the
//     thinking on and keeps display, so visible thinking stays visible.
//
// A mode the code does not know, or a target that also rejects "adaptive", is
// left alone: there is no documented equivalent to substitute.
func thinkingForTarget(raw json.RawMessage, caps config.ModelCapabilities) (json.RawMessage, string, bool) {
	var thinking map[string]json.RawMessage
	if json.Unmarshal(raw, &thinking) != nil {
		return nil, "", false
	}
	var mode string
	if json.Unmarshal(thinking["type"], &mode) != nil {
		return nil, "", false
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if !caps.RejectsThinkingType(mode) {
		return nil, "", false
	}
	switch mode {
	case "disabled", "between_tools":
		return nil, compatThinkingRemoved, true
	case "enabled":
		if caps.RejectsThinkingType("adaptive") {
			return nil, "", false
		}
		next := map[string]json.RawMessage{"type": json.RawMessage(`"adaptive"`)}
		if display, ok := thinking["display"]; ok {
			next["display"] = display
		}
		out := marshalRawJSON(next)
		if out == nil {
			return nil, "", false
		}
		return out, compatThinkingToAdaptive, true
	default:
		return nil, "", false
	}
}

// syncCompatFields copies tool_choice and thinking from an adapted body onto
// req, for a loop that re-serializes the parsed request on later rounds and
// would otherwise send the client's original values again.
func syncCompatFields(req *ClaudeRequest, adaptedBody []byte) {
	var adapted struct {
		ToolChoice interface{}           `json:"tool_choice"`
		Thinking   *ClaudeThinkingConfig `json:"thinking"`
	}
	if json.Unmarshal(adaptedBody, &adapted) != nil {
		return
	}
	req.ToolChoice = adapted.ToolChoice
	req.Thinking = adapted.Thinking
}
