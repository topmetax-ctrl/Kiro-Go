package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"kiro-go/apikey"
	"kiro-go/billing"
	"kiro-go/metrics"
)

// scanStream feeds a whole SSE stream to a fresh scanner in chunks of size n
// (n <= 0: one write), so frame boundaries land anywhere.
func scanStream(stream string, n int) *usageScanner {
	s := &usageScanner{}
	b := []byte(stream)
	if n <= 0 {
		n = len(b)
	}
	for len(b) > 0 {
		k := min(n, len(b))
		_, _ = s.Write(b[:k])
		b = b[k:]
	}
	return s
}

const (
	anthropicStart = "event: message_start\n" +
		`data: {"type":"message_start","message":{"model":"claude-opus-5-5","usage":{"input_tokens":4000,"cache_creation_input_tokens":120000,"output_tokens":0}}}` + "\n\n"
	anthropicStop = "event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
)

func anthropicDelta(stopReason, stopDetails string, output int) string {
	d := `{"stop_reason":"` + stopReason + `","stop_sequence":null`
	if stopDetails != "" {
		d += `,"stop_details":` + stopDetails
	}
	d += `}`
	return "event: message_delta\n" +
		`data: {"type":"message_delta","delta":` + d + `,"usage":{"output_tokens":` + strconv.Itoa(output) + `}}` + "\n\n"
}

func anthropicText(text string) string {
	return "event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + text + `"}}` + "\n\n"
}

func TestScannerReadsEndOfTurnPerDialect(t *testing.T) {
	cases := []struct {
		name   string
		stream string
		want   apikey.Finish
	}{
		{
			name:   "anthropic pre-output refusal",
			stream: anthropicStart + anthropicDelta("refusal", `{"type":"refusal","category":"cyber","explanation":"x"}`, 0) + anthropicStop,
			want:   apikey.Finish{Protocol: "anthropic", StopReason: "refusal", Category: "cyber", Refused: true},
		},
		{
			name:   "anthropic refusal with null category",
			stream: anthropicStart + anthropicDelta("refusal", `{"type":"refusal","category":null}`, 0) + anthropicStop,
			want:   apikey.Finish{Protocol: "anthropic", StopReason: "refusal", Refused: true},
		},
		{
			name:   "anthropic refusal without stop_details",
			stream: anthropicStart + anthropicDelta("refusal", "", 0) + anthropicStop,
			want:   apikey.Finish{Protocol: "anthropic", StopReason: "refusal", Refused: true},
		},
		{
			name:   "anthropic unknown category is kept",
			stream: anthropicStart + anthropicDelta("refusal", `{"category":"Some New Policy"}`, 0) + anthropicStop,
			want:   apikey.Finish{Protocol: "anthropic", StopReason: "refusal", Category: "some_new_policy", Refused: true},
		},
		{
			name:   "anthropic mid-stream refusal",
			stream: anthropicStart + anthropicText("partial") + anthropicDelta("refusal", `{"category":"bio"}`, 3) + anthropicStop,
			want:   apikey.Finish{Protocol: "anthropic", StopReason: "refusal", Category: "bio", Refused: true},
		},
		{
			name:   "anthropic answer",
			stream: anthropicStart + anthropicText("hi") + anthropicDelta("end_turn", "", 1) + anthropicStop,
			want:   apikey.Finish{Protocol: "anthropic", StopReason: "end_turn"},
		},
		{
			name:   "anthropic max_tokens",
			stream: anthropicStart + anthropicText("hi") + anthropicDelta("max_tokens", "", 1) + anthropicStop,
			want:   apikey.Finish{Protocol: "anthropic", StopReason: "max_tokens"},
		},
		{
			name: "openai content filter",
			stream: `data: {"choices":[{"index":0,"delta":{"content":"","refusal":null},"finish_reason":null}]}` + "\n\n" +
				`data: {"choices":[{"index":0,"delta":{},"finish_reason":"content_filter"}],"usage":{"prompt_tokens":10,"completion_tokens":0}}` + "\n\n" +
				"data: [DONE]\n\n",
			want: apikey.Finish{Protocol: "openai", StopReason: "content_filter", Refused: true},
		},
		{
			name: "openai refusal text then stop",
			stream: `data: {"choices":[{"index":0,"delta":{"refusal":"I can't help"},"finish_reason":null}]}` + "\n\n" +
				`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
				"data: [DONE]\n\n",
			want: apikey.Finish{Protocol: "openai", StopReason: "stop", Refused: true},
		},
		{
			name: "openai one choice filtered beside an answer",
			stream: `data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"},{"index":1,"delta":{},"finish_reason":"content_filter"}]}` + "\n\n" +
				"data: [DONE]\n\n",
			want: apikey.Finish{Protocol: "openai", StopReason: "stop"},
		},
		{
			// The scanner reuses one decode buffer across frames: a refusal
			// on an earlier frame must not carry over to a later choice.
			name: "openai refusal on one frame does not leak into the next",
			stream: `data: {"choices":[{"index":0,"delta":{"refusal":"I can't help"},"finish_reason":null}]}` + "\n\n" +
				`data: {"choices":[{"index":1,"delta":{"content":"ok"},"finish_reason":"stop"}]}` + "\n\n" +
				`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
				"data: [DONE]\n\n",
			want: apikey.Finish{Protocol: "openai", StopReason: "stop"},
		},
		{
			name: "openai every choice filtered",
			stream: `data: {"choices":[{"index":1,"delta":{},"finish_reason":"content_filter"}]}` + "\n\n" +
				`data: {"choices":[{"index":0,"delta":{},"finish_reason":"content_filter"}]}` + "\n\n" +
				"data: [DONE]\n\n",
			want: apikey.Finish{Protocol: "openai", StopReason: "content_filter", Refused: true},
		},
		{
			name: "responses refusal events then completed",
			stream: "event: response.refusal.delta\n" + `data: {"type":"response.refusal.delta","delta":"I can't"}` + "\n\n" +
				"event: response.refusal.done\n" + `data: {"type":"response.refusal.done","refusal":"I can't"}` + "\n\n" +
				"event: response.completed\n" + `data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":5,"output_tokens":3}}}` + "\n\n",
			want: apikey.Finish{Protocol: "responses", StopReason: "completed", Refused: true},
		},
		{
			name:   "responses incomplete by content filter",
			stream: "event: response.incomplete\n" + `data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"content_filter"}}}` + "\n\n",
			want:   apikey.Finish{Protocol: "responses", StopReason: "content_filter", Refused: true},
		},
		{
			name:   "responses incomplete by output limit",
			stream: "event: response.incomplete\n" + `data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}` + "\n\n",
			want:   apikey.Finish{Protocol: "responses", StopReason: "max_output_tokens"},
		},
		{
			name:   "gemini safety",
			stream: `data: {"candidates":[{"content":{"parts":[{"text":""}]},"finishReason":"SAFETY","index":0}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":0}}` + "\n\n",
			want:   apikey.Finish{Protocol: "gemini", StopReason: "safety", Category: "safety", Refused: true},
		},
		{
			name:   "gemini blocked prompt",
			stream: `data: {"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"promptTokenCount":9}}` + "\n\n",
			want:   apikey.Finish{Protocol: "gemini", StopReason: "blocked", Category: "prohibited_content", Refused: true},
		},
		{
			name:   "gemini answer",
			stream: `data: {"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP","index":0}]}` + "\n\n",
			want:   apikey.Finish{Protocol: "gemini", StopReason: "stop"},
		},
		{
			name:   "no end of turn",
			stream: anthropicStart + anthropicText("hi"),
			want:   apikey.Finish{},
		},
	}
	for _, c := range cases {
		for _, n := range []int{0, 1, 7} {
			got := scanStream(c.stream, n).Counts().Finish
			if got != c.want {
				t.Errorf("%s (chunk %d): finish = %+v, want %+v", c.name, n, got, c.want)
			}
		}
	}
}

// A refusal settles the transport like any other end of turn: the stream is
// not truncated and its terminal is completed, so nothing downgrades the
// provider. A message_stop after it never undoes the refusal.
func TestScannerRefusalIsCleanTerminal(t *testing.T) {
	s := scanStream(anthropicStart+anthropicDelta("refusal", `{"category":"cyber"}`, 0)+anthropicStop, 0)
	if s.Truncated() || s.Terminal() != terminalCompleted {
		t.Fatalf("truncated=%v terminal=%v", s.Truncated(), s.Terminal())
	}
	c := s.Counts()
	if !c.Finish.Refused || c.Input == nil || *c.Input != 124000 {
		t.Fatalf("counts = %+v", c)
	}
}

func TestBodyReadsEndOfTurnPerDialect(t *testing.T) {
	cases := []struct {
		name string
		body string
		want apikey.Finish
	}{
		{"anthropic refusal",
			`{"type":"message","model":"m","content":[],"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber"},"usage":{"input_tokens":10,"output_tokens":0}}`,
			apikey.Finish{Protocol: "anthropic", StopReason: "refusal", Category: "cyber", Refused: true}},
		{"anthropic answer",
			`{"type":"message","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":2}}`,
			apikey.Finish{Protocol: "anthropic", StopReason: "end_turn"}},
		{"openai content filter",
			`{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":null},"finish_reason":"content_filter"}],"usage":{"prompt_tokens":10,"completion_tokens":0}}`,
			apikey.Finish{Protocol: "openai", StopReason: "content_filter", Refused: true}},
		{"openai refusal message",
			`{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":null,"refusal":"no"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`,
			apikey.Finish{Protocol: "openai", StopReason: "stop", Refused: true}},
		{"openai answer",
			`{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"hi","refusal":null},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`,
			apikey.Finish{Protocol: "openai", StopReason: "length"}},
		{"responses refusal part",
			`{"object":"response","status":"completed","output":[{"type":"message","content":[{"type":"refusal","refusal":"no"}]}],"usage":{"input_tokens":10,"output_tokens":2}}`,
			apikey.Finish{Protocol: "responses", StopReason: "completed", Refused: true}},
		{"responses incomplete",
			`{"object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[],"usage":{"input_tokens":10,"output_tokens":2}}`,
			apikey.Finish{Protocol: "responses", StopReason: "max_output_tokens"}},
		{"gemini safety",
			`{"candidates":[{"finishReason":"SAFETY","index":0}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":0}}`,
			apikey.Finish{Protocol: "gemini", StopReason: "safety", Category: "safety", Refused: true}},
		{"not json", `oops`, apikey.Finish{}},
	}
	for _, c := range cases {
		if got := usageFromJSONBody([]byte(c.body)).Finish; got != c.want {
			t.Errorf("%s: finish = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestKiroFinish(t *testing.T) {
	for _, c := range []struct {
		reason string
		tools  int
		want   apikey.Finish
	}{
		{"", 0, apikey.Finish{}},
		{"end_turn", 0, apikey.Finish{Protocol: "kiro", StopReason: "end_turn"}},
		{"CONTENT_FILTERED", 0, apikey.Finish{Protocol: "kiro", StopReason: "content_filtered", Refused: true}},
		{"guardrail_intervened", 0, apikey.Finish{Protocol: "kiro", StopReason: "guardrail_intervened", Refused: true}},
		{"refusal", 2, apikey.Finish{Protocol: "kiro", StopReason: "refusal"}},
	} {
		if got := kiroFinish(c.reason, c.tools); got != c.want {
			t.Errorf("kiroFinish(%q, %d) = %+v, want %+v", c.reason, c.tools, got, c.want)
		}
	}
}

func testBook(t *testing.T) *billing.Book {
	t.Helper()
	book := billing.Default()
	book.Version = 4
	book.Prepare()
	return &book
}

// Settlement decides the stored result and the charge in one place. Only an
// Anthropic refusal the provider's policy does not bill is waived; usage and
// the price version stay, and every other request is charged exactly as
// before.
func TestSettleCommitRefusalResultAndWaiver(t *testing.T) {
	book := testBook(t)
	base := func(outcome string, out int64, f apikey.Finish) apikey.CommitInput {
		return apikey.CommitInput{Outcome: outcome, ClientModel: "claude-sonnet-5", InputTokens: 1000, OutputTokens: out,
			ErrorCode: "x", SanitizedError: "y", Finish: f}
	}
	plain := base(apikey.OutcomeSuccess, 0, apikey.Finish{})
	applyPricing(book, &plain)
	if plain.Credits <= 0 {
		t.Fatalf("baseline charge %+v", plain)
	}
	anth := func(cat string) apikey.Finish {
		return apikey.Finish{Protocol: "anthropic", StopReason: "refusal", Category: cat, Refused: true}
	}
	for _, c := range []struct {
		name    string
		in      apikey.CommitInput
		outcome string
		waived  bool
	}{
		{"anthropic cyber before output", base(apikey.OutcomeSuccess, 0, anth("cyber")), apikey.OutcomeRefused, true},
		{"anthropic general harms", base(apikey.OutcomeSuccess, 0, anth("general_harms")), apikey.OutcomeRefused, true},
		{"anthropic null category", base(apikey.OutcomeSuccess, 0, anth("")), apikey.OutcomeRefused, true},
		{"anthropic bio is billed", base(apikey.OutcomeSuccess, 0, anth("bio")), apikey.OutcomeRefused, false},
		{"anthropic frontier_llm is billed", base(apikey.OutcomeSuccess, 0, anth("frontier_llm")), apikey.OutcomeRefused, false},
		{"anthropic reasoning_extraction is billed", base(apikey.OutcomeSuccess, 0, anth("reasoning_extraction")), apikey.OutcomeRefused, false},
		{"anthropic unknown category is billed", base(apikey.OutcomeSuccess, 0, anth("something_new")), apikey.OutcomeRefused, false},
		{"anthropic refusal after output is billed", base(apikey.OutcomeSuccess, 40, anth("cyber")), apikey.OutcomeRefused, false},
		{"cancel after the refusal arrived", base(apikey.OutcomeCancelled, 0, anth("cyber")), apikey.OutcomeRefused, true},
		{"failed stays failed", base(apikey.OutcomeFailed, 0, anth("cyber")), apikey.OutcomeFailed, false},
		{"openai content filter is billed", base(apikey.OutcomeSuccess, 0,
			apikey.Finish{Protocol: "openai", StopReason: "content_filter", Refused: true}), apikey.OutcomeRefused, false},
		{"kiro refusal is billed", base(apikey.OutcomeSuccess, 0,
			apikey.Finish{Protocol: "kiro", StopReason: "refusal", Refused: true}), apikey.OutcomeRefused, false},
		{"answer is unchanged", base(apikey.OutcomeSuccess, 0,
			apikey.Finish{Protocol: "anthropic", StopReason: "end_turn"}), apikey.OutcomeSuccess, false},
	} {
		in := c.in
		settleCommit(book, &in)
		if in.Outcome != c.outcome {
			t.Errorf("%s: outcome %s, want %s", c.name, in.Outcome, c.outcome)
			continue
		}
		if in.PriceVersion != 4 || in.InputTokens != 1000 {
			t.Errorf("%s: price version or usage changed: %+v", c.name, in)
		}
		if c.outcome == apikey.OutcomeRefused && (in.ErrorCode != "" || in.SanitizedError != "") {
			t.Errorf("%s: a refusal kept error fields: %+v", c.name, in)
		}
		switch {
		case c.waived && in.Credits != 0:
			t.Errorf("%s: credits %v, want waived", c.name, in.Credits)
		case !c.waived && in.Credits == 0:
			t.Errorf("%s: credits waived, want charged", c.name)
		case !c.waived && in.OutputTokens == 0 && in.Credits != plain.Credits:
			t.Errorf("%s: credits %v, want the same charge as an answer %v", c.name, in.Credits, plain.Credits)
		}
	}
}

func TestRefusalWaivedPolicy(t *testing.T) {
	for _, c := range []struct {
		protocol, category string
		out                int64
		want               bool
	}{
		{"anthropic", "cyber", 0, true},
		{"anthropic", "", 0, true},
		{"anthropic", "general_harms", 0, true},
		{"anthropic", "bio", 0, false},
		{"anthropic", "frontier_llm", 0, false},
		{"anthropic", "reasoning_extraction", 0, false},
		{"anthropic", "brand_new", 0, false},
		{"anthropic", "cyber", 1, false},
		{"openai", "", 0, false},
		{"responses", "", 0, false},
		{"gemini", "safety", 0, false},
		{"kiro", "", 0, false},
		{"", "cyber", 0, false},
	} {
		if got := billing.RefusalWaived(c.protocol, c.category, c.out); got != c.want {
			t.Errorf("RefusalWaived(%q, %q, %d) = %v, want %v", c.protocol, c.category, c.out, got, c.want)
		}
	}
}

// The lease merges the end of turn into a sticky success, so a finish noted
// after the success (the Kiro paths note it at the end) still settles the
// request as refused, exactly once.
func TestLeaseMergesFinishIntoStickySuccess(t *testing.T) {
	env := newReservationEnv(t, 10)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req = req.WithContext(context.WithValue(req.Context(), apiKeyContextKey{}, env.rec.Key.ID))
	req = env.h.bindAPIKeyLease(req, "claude")
	ctx := req.Context()
	if leaseFromContext(ctx) == nil {
		t.Fatal("no lease bound")
	}
	noteAPIKeyOutcome(ctx, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, ClientModel: "m", InputTokens: 10})
	noteAPIKeyFinish(ctx, apikey.Finish{Protocol: "kiro", StopReason: "end_turn"})
	noteAPIKeyFinish(ctx, apikey.Finish{Protocol: "kiro", StopReason: "content_filtered", Refused: true})
	// A later ordinary stop does not undo the refusal.
	noteAPIKeyFinish(ctx, apikey.Finish{Protocol: "kiro", StopReason: "end_turn"})
	env.h.settleAPIKeyLease(ctx)
	env.h.settleAPIKeyLease(ctx)
	evs := env.events()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want one commit", len(evs))
	}
	if ev := evs[0]; ev.Status != apikey.OutcomeRefused || ev.StopReason != "content_filtered" {
		t.Fatalf("event %+v", ev)
	}
	if u := env.usage(); u.RequestsRefused != 1 || u.RequestsSuccess != 0 || u.RequestsTotal != 1 {
		t.Fatalf("usage %+v", u)
	}
}

// refusalUsageJSON is pricedUsageJSON for a turn refused before any output:
// the same prompt, no output tokens. Charged, it costs sonnetQuote minus the
// 300 output tokens at weight 5.
const refusalUsageJSON = `"usage":{"input_tokens":1000,"output_tokens":0,` +
	`"cache_read_input_tokens":100000,"cache_creation_input_tokens":2000,` +
	`"cache_creation":{"ephemeral_5m_input_tokens":1500,"ephemeral_1h_input_tokens":500}}`

const sonnetRefusalQuote = sonnetQuote - 1500

func refusalUpstream(t *testing.T, stream bool, category string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(anthropicStart +
				anthropicDelta("refusal", `{"type":"refusal","category":"`+category+`"}`, 0) + anthropicStop))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_r","type":"message","role":"assistant","model":"claude-sonnet-5","content":[],` +
			`"stop_reason":"refusal","stop_details":{"type":"refusal","category":"` + category + `"},` + refusalUsageJSON + `}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A forwarded Anthropic refusal is stored as refused with its category, keeps
// the usage it reported, counts as a served request, and is charged per the
// provider's policy: a pre-output cyber refusal is free, a bio refusal is
// charged like an answer. The provider is not penalized either way.
func TestForwardRefusalIsRefusedAndBilledByPolicy(t *testing.T) {
	for _, c := range []struct {
		name     string
		stream   bool
		category string
		credits  float64
	}{
		{"stream cyber", true, "cyber", 0},
		{"non-stream cyber", false, "cyber", 0},
		{"non-stream bio", false, "bio", sonnetRefusalQuote},
	} {
		t.Run(c.name, func(t *testing.T) {
			metrics.Reset()
			up := refusalUpstream(t, c.stream, c.category)
			env, book := newPricedEnv(t, up.URL, map[string]string{"claude-sonnet-5": ""})
			body := `{"model":"claude-sonnet-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
			if c.stream {
				body = `{"model":"claude-sonnet-5","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
			}
			rec := env.post("/v1/messages", body)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"refusal"`) {
				t.Fatalf("the client did not get the refusal verbatim: %s", rec.Body.String())
			}
			ev := keyEventFor(t, env, "claude-sonnet-5")
			if ev.Status != apikey.OutcomeRefused || ev.Result != apikey.OutcomeRefused || ev.RefusalCategory != c.category ||
				ev.StopReason != "refusal" || ev.ErrorCode != "" {
				t.Fatalf("event %+v", ev)
			}
			if ev.Credits != c.credits || ev.PriceVersion != book.Version || ev.CreditsWaived != (c.credits == 0) {
				t.Fatalf("credits %v (waived %v) version %d, want %v", ev.Credits, ev.CreditsWaived, ev.PriceVersion, c.credits)
			}
			if c.stream {
				if ev.InputTokens != 124000 || ev.OutputTokens != 0 {
					t.Fatalf("usage not kept as reported: %+v", ev)
				}
			} else if ev.InputTokens != 103000 || ev.OutputTokens != 0 {
				t.Fatalf("usage not kept as reported: %+v", ev)
			}
			u := env.usage()
			if u.RequestsTotal != 1 || u.RequestsRefused != 1 || u.RequestsSuccess != 0 || u.RequestsReserved != 0 || u.Credits != c.credits {
				t.Fatalf("usage %+v", u)
			}
			evs, _ := metrics.Events(metrics.EventFilter{ProviderID: "up-priced"})
			if len(evs) != 1 || !evs[0].Ok || evs[0].Result != metrics.ResultRefused || evs[0].RefusalCategory != c.category {
				t.Fatalf("activity events %+v", evs)
			}
			if streak, _, _ := metrics.ProviderFailureStreak("up-priced"); streak != 0 {
				t.Fatalf("a refusal counted against the provider: streak %d", streak)
			}
			if got, _ := metrics.Events(metrics.EventFilter{Status: "success"}); len(got) != 0 {
				t.Fatalf("a refusal is listed as a success: %+v", got)
			}
			if got, _ := metrics.Events(metrics.EventFilter{Status: metrics.ResultRefused}); len(got) != 1 {
				t.Fatalf("refused filter = %d events", len(got))
			}
		})
	}
}

// An ordinary answer through the same path is still a success at the same
// charge, and an answer cut by max_tokens reads as incomplete.
func TestForwardAnswerResultUnchanged(t *testing.T) {
	metrics.Reset()
	up := newPricedUpstream(t)
	env, _ := newPricedEnv(t, up.server.URL, map[string]string{"claude-sonnet-5": ""})
	if rec := env.post("/v1/messages", pricedClaudeBody("claude-sonnet-5")); rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	ev := keyEventFor(t, env, "claude-sonnet-5")
	if ev.Status != apikey.OutcomeSuccess || ev.Result != apikey.OutcomeSuccess || ev.StopReason != "end_turn" ||
		ev.Credits != sonnetQuote || ev.CreditsWaived {
		t.Fatalf("event %+v", ev)
	}
	evs, _ := metrics.Events(metrics.EventFilter{ProviderID: "up-priced"})
	if len(evs) != 1 || evs[0].Result != "success" || evs[0].StopReason != "end_turn" {
		t.Fatalf("activity %+v", evs)
	}
}
