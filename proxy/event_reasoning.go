package proxy

// Reasoning settings on the metrics event (metrics.EventReasoning), so the
// activity log can show the effort level and thinking mode a request ran with.
//
// The values come from fields the handlers have already parsed, so recording
// them costs no extra pass over the body. The one exception is a target whose
// compat rule rewrote the body: only the rewritten body says what that target
// received, so it is read again there (see eventReasoningForTarget).
//
// The settings travel in the request context, set by the handler twice at most:
// once before the forward fork, describing the body a relay would send, and once
// on the Kiro-pool path, replacing it with the level Kiro is given. A context
// carrier reaches every place that records an event (forward attempts,
// preflight failures and the Kiro-pool helpers) without threading a parameter
// through each of them.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"kiro-go/metrics"
)

type eventReasoningKey struct{}

// withEventReasoning returns r carrying rs as the reasoning settings its events
// record. A later call replaces an earlier one.
func withEventReasoning(r *http.Request, rs *metrics.EventReasoning) *http.Request {
	return r.WithContext(contextWithEventReasoning(r.Context(), rs))
}

// contextWithEventReasoning is withEventReasoning for code that holds only a
// context. A nil rs clears the settings, for a path that runs no model turn.
func contextWithEventReasoning(ctx context.Context, rs *metrics.EventReasoning) context.Context {
	return context.WithValue(ctx, eventReasoningKey{}, rs)
}

// eventReasoningFromContext returns the settings attached to ctx, or nil. A nil
// ctx is allowed, as on the record helpers' paths with no request scope.
func eventReasoningFromContext(ctx context.Context) *metrics.EventReasoning {
	if ctx == nil {
		return nil
	}
	rs, _ := ctx.Value(eventReasoningKey{}).(*metrics.EventReasoning)
	return rs
}

// eventEffortLabel maps a client effort value onto the event vocabulary. Every
// level the gateway accepts keeps its canonical name. "none" and "minimal" are
// kept as sent: they are real OpenAI-format levels that a forwarded request
// carries upstream as-is, even though the Kiro path has no equivalent for them.
// Anything else becomes "other", so a client cannot put free text on the event.
func eventEffortLabel(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "":
		return ""
	case "none", "minimal":
		return v
	}
	if level, ok := NormalizeThinkingEffort(v); ok && level != EffortUnset {
		return string(level)
	}
	return "other"
}

// eventThinkingLabel maps a thinking.type value onto the event vocabulary: the
// modes the Anthropic API defines, or "other".
func eventThinkingLabel(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "enabled", "adaptive", "disabled", "between_tools":
		return v
	}
	return "other"
}

// claudeEventReasoning describes the reasoning fields of a Messages body.
func claudeEventReasoning(thinking *ClaudeThinkingConfig, output *ClaudeOutputConfig) *metrics.EventReasoning {
	var rs metrics.EventReasoning
	if output != nil {
		rs.Effort = eventEffortLabel(output.Effort)
	}
	if thinking != nil {
		rs.Thinking = eventThinkingLabel(thinking.Type)
		if thinking.BudgetTokens > 0 {
			rs.Budget = thinking.BudgetTokens
		}
	}
	return eventReasoningOrNil(rs)
}

// openAIEventReasoning describes an OpenAI-format body, which carries only an
// effort level: reasoning_effort (Chat Completions) or reasoning.effort
// (Responses).
func openAIEventReasoning(effort string) *metrics.EventReasoning {
	return eventReasoningOrNil(metrics.EventReasoning{Effort: eventEffortLabel(effort)})
}

// kiroEventReasoning describes a Kiro-pool request by the level the translator
// turns into its <max_thinking_length> hint. Callers pass the same
// resolveEffortForPayload result the translator computes, so the event and the
// prompt cannot disagree. EffortUnset (thinking off) records nothing.
func kiroEventReasoning(effort ThinkingEffort) *metrics.EventReasoning {
	return eventReasoningOrNil(metrics.EventReasoning{Effort: string(effort)})
}

// eventReasoningForTarget returns the settings one forward target receives.
// Without a compat rule that is the client's body, already described by base.
// With one, the adapted body is described instead: the rules can replace or
// remove thinking, and the event must say what the target actually got.
func eventReasoningForTarget(base *metrics.EventReasoning, compat []string, targetBody []byte) *metrics.EventReasoning {
	if len(compat) == 0 {
		return base
	}
	var adapted struct {
		Thinking     *ClaudeThinkingConfig `json:"thinking"`
		OutputConfig *ClaudeOutputConfig   `json:"output_config"`
	}
	if json.Unmarshal(targetBody, &adapted) != nil {
		return base
	}
	return claudeEventReasoning(adapted.Thinking, adapted.OutputConfig)
}

func eventReasoningOrNil(rs metrics.EventReasoning) *metrics.EventReasoning {
	if rs == (metrics.EventReasoning{}) {
		return nil
	}
	return &rs
}
