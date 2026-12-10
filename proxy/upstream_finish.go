package proxy

// End-of-turn extraction: how the model ended its turn, read from the same
// frames and bodies the usage parsers already decode (no extra pass, no extra
// buffering, no relayed byte changed). Each dialect's own signal is
// normalized into one apikey.Finish, which settlement turns into the stored
// result and billing reads for its refusal policy.
//
//   - Anthropic Messages: stop_reason ("end_turn", "max_tokens", "refusal",
//     ...) with stop_details.category on a refusal. Streamed on message_delta.
//   - OpenAI Chat Completions: choices[].finish_reason ("stop", "length",
//     "content_filter", ...) and a non-empty refusal on the delta or message.
//   - OpenAI Responses: response.incomplete's incomplete_details.reason
//     ("max_output_tokens", "content_filter"), refusal content parts and the
//     response.refusal.* stream events.
//   - Gemini generateContent: candidates[].finishReason ("STOP",
//     "MAX_TOKENS", "SAFETY", ...) and promptFeedback.blockReason.
//   - Kiro native: the stopReason of the metadata event (see kiroFinish).

import (
	"strings"

	"kiro-go/apikey"
)

// finishProtocolKiro labels end-of-turn signals read from the Kiro pool.
const finishProtocolKiro = "kiro"

// anthropicStopDetails is the part of Anthropic's stop_details the proxy
// keeps: the refusal category. Category is a pointer because null is a valid,
// documented category.
type anthropicStopDetails struct {
	Category *string `json:"category"`
}

func (d *anthropicStopDetails) category() string {
	if d == nil || d.Category == nil {
		return ""
	}
	return *d.Category
}

// anthropicFinish normalizes an Anthropic stop_reason. Anthropic says to
// branch on stop_reason, never on stop_details: stop_details is informational
// and may be absent even on a refusal.
func anthropicFinish(stopReason string, details *anthropicStopDetails) apikey.Finish {
	reason := apikey.SanitizeFinishToken(stopReason)
	if reason == "" {
		return apikey.Finish{}
	}
	f := apikey.Finish{Protocol: protocolAnthropic, StopReason: reason}
	if reason == "refusal" {
		f.Refused = true
		f.Category = apikey.SanitizeFinishToken(details.category())
	}
	return f
}

// openAIRefusalFinish is the finish_reason OpenAI Chat uses when a content
// filter withheld the answer.
const openAIRefusalFinish = "content_filter"

// geminiRefusalReasons are the Gemini finish and block reasons that mean a
// policy withheld the answer, not that the model finished or hit a limit.
var geminiRefusalReasons = map[string]bool{
	"safety": true, "recitation": true, "blocklist": true,
	"prohibited_content": true, "spii": true, "image_safety": true,
}

// kiroRefusalReasons are the Kiro stop reasons the renderers already map to a
// refusal (mapClaudeStopReason, mapOpenAIFinishReason, mapResponsesCompletion).
var kiroRefusalReasons = map[string]bool{
	"refusal": true, "content_filter": true, "content_filtered": true, "guardrail_intervened": true,
}

// kiroFinish normalizes the stop reason the Kiro pool reported for a turn. A
// turn that ended with tool calls is a tool turn whatever the stop reason
// says, exactly as the renderers treat it.
func kiroFinish(stopReason string, toolCount int) apikey.Finish {
	reason := apikey.SanitizeFinishToken(stopReason)
	if reason == "" {
		return apikey.Finish{}
	}
	f := apikey.Finish{Protocol: finishProtocolKiro, StopReason: reason}
	if toolCount == 0 && kiroRefusalReasons[reason] {
		f.Refused = true
	}
	return f
}

// mergeFinish folds a later end-of-turn signal into what is already known. A
// refusal is sticky: once a signal said the model refused, a later ordinary
// stop ([DONE], message_stop, a "stop" finish after a refusal delta) cannot
// turn it back into an answer; it only fills a stop reason that was missing.
// Otherwise the later signal wins.
func mergeFinish(dst *apikey.Finish, src apikey.Finish) {
	if !src.Known() {
		return
	}
	switch {
	case dst.Refused && !src.Refused:
		if dst.StopReason == "" {
			dst.StopReason = src.StopReason
		}
	case dst.Refused && src.Refused:
		if src.StopReason != "" {
			dst.StopReason = src.StopReason
		}
		if src.Category != "" {
			dst.Category = src.Category
		}
		if src.Protocol != "" {
			dst.Protocol = src.Protocol
		}
	default:
		*dst = src
	}
}

// choiceFinish tracks the end of turn of a dialect that answers with several
// parallel choices (OpenAI Chat choices, Gemini candidates). The request is a
// refusal only when every choice that finished was refused: one filtered
// choice beside delivered ones is still a delivered answer. Indexes beyond 63
// share the last bit, which only matters for n > 64.
type choiceFinish struct {
	protocol string
	// stop is the finish reason of the lowest-indexed finished choice.
	stop      string
	stopIndex int
	done      uint64
	refused   uint64
}

func choiceBit(index int) uint64 {
	if index < 0 {
		index = 0
	}
	if index > 63 {
		index = 63
	}
	return 1 << uint(index)
}

// note records one choice's signal. reason is its finish reason ("" while it
// is still streaming); refused marks a refusal seen on it in any form.
func (c *choiceFinish) note(protocol string, index int, reason string, refused bool) {
	bit := choiceBit(index)
	if refused {
		c.refused |= bit
		c.protocol = protocol
	}
	reason = apikey.SanitizeFinishToken(reason)
	if reason == "" {
		return
	}
	c.protocol = protocol
	if c.done == 0 || index < c.stopIndex {
		c.stop, c.stopIndex = reason, index
	}
	c.done |= bit
}

// finish is the request's end of turn from its choices; zero when no choice
// finished.
func (c *choiceFinish) finish() apikey.Finish {
	if c.done == 0 {
		return apikey.Finish{}
	}
	return apikey.Finish{
		Protocol:   c.protocol,
		StopReason: c.stop,
		Refused:    c.refused&c.done == c.done,
	}
}

// openAIChoiceRefused reports whether an OpenAI Chat choice refused: its
// finish reason is the content filter, or it carried refusal text.
func openAIChoiceRefused(finishReason string, refusal *string) bool {
	return strings.TrimSpace(finishReason) == openAIRefusalFinish || (refusal != nil && *refusal != "")
}

// geminiReasonRefused reports whether a Gemini finish or block reason is a
// policy refusal.
func geminiReasonRefused(reason string) bool {
	return geminiRefusalReasons[apikey.SanitizeFinishToken(reason)]
}

// geminiBlockFinish is the finish of a Gemini prompt blocked before any
// candidate was generated (promptFeedback.blockReason).
func geminiBlockFinish(blockReason string) apikey.Finish {
	reason := apikey.SanitizeFinishToken(blockReason)
	if reason == "" || reason == "block_reason_unspecified" {
		return apikey.Finish{}
	}
	return apikey.Finish{Protocol: protocolGemini, StopReason: "blocked", Category: reason, Refused: true}
}

// responsesFinish normalizes an OpenAI Responses end of turn: status
// ("completed", "incomplete", "failed") with incomplete_details.reason, and
// whether any refusal content was produced.
func responsesFinish(status, incompleteReason string, refused bool) apikey.Finish {
	reason := apikey.SanitizeFinishToken(status)
	if r := apikey.SanitizeFinishToken(incompleteReason); r != "" {
		reason = r
	}
	if reason == "" && !refused {
		return apikey.Finish{}
	}
	return apikey.Finish{
		Protocol:   protocolResponses,
		StopReason: reason,
		Refused:    refused || reason == openAIRefusalFinish,
	}
}

// geminiCandidateFinish and geminiPromptFeedback are the end-of-turn parts of
// a Gemini response or stream chunk.
type geminiCandidateFinish struct {
	Index        int    `json:"index"`
	FinishReason string `json:"finishReason"`
}

type geminiPromptFeedback struct {
	BlockReason string `json:"blockReason"`
}

// noteGemini records a Gemini chunk's or body's end-of-turn parts.
func noteGemini(cf *choiceFinish, block *apikey.Finish, candidates []geminiCandidateFinish, feedback *geminiPromptFeedback) {
	for _, c := range candidates {
		cf.note(protocolGemini, c.Index, c.FinishReason, geminiReasonRefused(c.FinishReason))
	}
	if feedback != nil {
		mergeFinish(block, geminiBlockFinish(feedback.BlockReason))
	}
}

// finalFinish combines a turn's single signals (Anthropic, Responses, a
// Gemini prompt block) with its per-choice signals. A refused Gemini choice
// names its policy reason as the category, the way Gemini reports it.
func finalFinish(single apikey.Finish, cf *choiceFinish) apikey.Finish {
	f := single
	c := cf.finish()
	if c.Refused && c.Protocol == protocolGemini && c.Category == "" {
		c.Category = c.StopReason
	}
	mergeFinish(&f, c)
	return f
}
