package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kiro-go/apikey"
	"kiro-go/providererr"
)

func TestRequestStreamUsage(t *testing.T) {
	const added = `"stream_options":{"include_usage":true}`
	for _, tc := range []struct {
		name, in, want string
		changed        bool
	}{
		{"absent", `{"model":"m","stream":true}`, `{` + added + `,"model":"m","stream":true}`, true},
		{"absent with spacing", " {\n  \"model\" : \"m\"\n}", " {" + added + ",\n  \"model\" : \"m\"\n}", true},
		{"empty object", `{}`, `{` + added + `}`, true},
		{"empty object with space", "{ \n}", "{" + added + " \n}", true},
		{"key text inside a message", `{"model":"m","messages":[{"role":"user","content":"set \"stream_options\": 1"}]}`,
			`{` + added + `,"model":"m","messages":[{"role":"user","content":"set \"stream_options\": 1"}]}`, true},
		{"key text as a value", `{"model":"m","tags":["stream_options"]}`, `{` + added + `,"model":"m","tags":["stream_options"]}`, true},
		{"nested key", `{"model":"m","metadata":{"stream_options":{"include_usage":false}}}`,
			`{` + added + `,"model":"m","metadata":{"stream_options":{"include_usage":false}}}`, true},
		{"asked already", `{"model":"m","stream_options":{"include_usage":true}}`, `{"model":"m","stream_options":{"include_usage":true}}`, false},
		{"set false", `{"model":"m","stream_options":{"include_usage":false}}`, `{"model":"m","stream_options":{"include_usage":false}}`, false},
		{"truthy number", `{"stream_options":{"include_usage":1},"model":"m"}`, `{"stream_options":{"include_usage":1},"model":"m"}`, false},
		{"truthy string", `{"stream_options":{"include_usage":"true"}}`, `{"stream_options":{"include_usage":"true"}}`, false},
		{"other keys only", `{"stream_options" : {"continuous_usage_stats":true} ,"model":"m"}`, `{"stream_options" : {"continuous_usage_stats":true} ,"model":"m"}`, false},
		{"null", `{"stream_options": null,"model":"m"}`, `{"stream_options": null,"model":"m"}`, false},
		{"not an object option", `{"stream_options":"yes"}`, `{"stream_options":"yes"}`, false},
		{"not an object", `[1,2]`, `[1,2]`, false},
		{"empty body", ``, ``, false},
		{"malformed with key text", `{"stream_options":`, `{"stream_options":`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := requestStreamUsage([]byte(tc.in))
			if string(got) != tc.want || changed != tc.changed {
				t.Fatalf("got %s changed=%v, want %s changed=%v", got, changed, tc.want, tc.changed)
			}
			if changed && !json.Valid(got) {
				t.Fatalf("result is not valid JSON: %s", got)
			}
		})
	}
}

// largeChatBody is a chat request of at least size bytes. With nestedKey it
// also carries a stream_options key below the top level, which sends
// requestStreamUsage down its slower path: a quoted "stream_options" in a
// message is escaped in JSON and does not.
func largeChatBody(size int, nestedKey bool) []byte {
	chunk := strings.Repeat(`lorem ipsum dolor sit amet \"quoted\" `, 64)
	var msgs []map[string]string
	for total := 0; total < size; total += len(chunk) + 30 {
		msgs = append(msgs, map[string]string{"role": "user", "content": chunk})
	}
	req := map[string]interface{}{"model": "m", "stream": true, "messages": msgs}
	if nestedKey {
		req["metadata"] = map[string]string{"stream_options": "note"}
	}
	body, _ := json.Marshal(req)
	return body
}

// Adding the member costs one copy of the body: about its size in
// allocations, whatever the body holds.
func TestRequestStreamUsageCopiesALargeBodyOnce(t *testing.T) {
	body := largeChatBody(1<<20, false)
	allocs := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			requestStreamUsage(body)
		}
	}).AllocedBytesPerOp()
	if limit := int64(len(body)) * 2; allocs > limit {
		t.Fatalf("a %d-byte body allocated %d bytes per call, want at most %d", len(body), allocs, limit)
	}
	got, changed := requestStreamUsage(body)
	if !changed || !bytes.Equal(got[len(`{"stream_options":{"include_usage":true},`):], body[1:]) {
		t.Fatal("the large body was not kept byte-identical behind the added member")
	}
}

func BenchmarkRequestStreamUsage1MB(b *testing.B) {
	for _, nestedKey := range []bool{false, true} {
		body := largeChatBody(1<<20, nestedKey)
		b.Run(map[bool]string{false: "plain", true: "nested stream_options key"}[nestedKey], func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for i := 0; i < b.N; i++ {
				requestStreamUsage(body)
			}
		})
	}
}

func TestIsUsageOnlyChunk(t *testing.T) {
	for _, tc := range []struct {
		frame string
		want  bool
	}{
		{"data: {\"id\":\"c\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4}}\n\n", true},
		{"data:{\"choices\":[],\"usage\":{\"prompt_tokens\":3}}\r\n\r\n", true},
		{"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":3}}\n\n", false},
		{"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}],\"usage\":null}\n\n", false},
		{"data: {\"choices\":[],\"usage\":null}\n\n", false},
		{"data: {\"usage\":{\"prompt_tokens\":3}}\n\n", true},
		{"data: {\"choices\":null,\"usage\":{\"prompt_tokens\":3}}\n\n", true},
		{"data: {\"choices\":null,\"usage\":null}\n\n", false},
		{"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3},\"error\":{\"message\":\"x\"}}\n\n", false},
		{"data: {\"id\":\"c\"}\n\n", false},
		{"data: [DONE]\n\n", false},
	} {
		if got := isUsageOnlyChunk([]byte(tc.frame)); got != tc.want {
			t.Fatalf("isUsageOnlyChunk(%q) = %v, want %v", tc.frame, got, tc.want)
		}
	}
}

// The relay filter withholds only the whole usage-only frame, wherever the
// reads split it, including a final frame that arrives without its blank
// line; every other byte reaches the client unchanged.
func TestRelayFilterDropsOnlyTheUsageFrame(t *testing.T) {
	content := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"
	usage := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4}}\n\n"
	done := "data: [DONE]\n\n"
	for _, tc := range []struct {
		name, in, want string
	}{
		{"middle", content + usage + done, content + done},
		{"crlf", strings.ReplaceAll(content+usage+done, "\n", "\r\n"), strings.ReplaceAll(content+done, "\n", "\r\n")},
		{"unterminated tail", content + strings.TrimSuffix(usage, "\n\n"), content},
		{"choices null or missing", content + strings.Replace(usage, `"choices":[]`, `"choices":null`, 1) +
			strings.Replace(usage, `"choices":[],`, ``, 1) + done, content + done},
	} {
		for _, chunk := range []int{1, 7, 4096} {
			f := newDialectFilter(providererr.DialectOpenAI)
			f.dropFrame = isUsageOnlyChunk
			if got := string(writeFilterInChunks(t, f, []byte(tc.in), chunk)); got != tc.want {
				t.Fatalf("%s, %d-byte reads:\n got %q\nwant %q", tc.name, chunk, got, tc.want)
			}
		}
	}
}

// chatStreamUpstream is an OpenAI chat stream upstream. It records the body
// it was sent and adds the usage-only chunk only when the request asked for
// usage and reportUsage is set, as real providers do.
type chatStreamUpstream struct {
	server *httptest.Server
	body   atomic.Value // []byte
}

const chatStreamAnswer = "Hello there, this is a longer answer to count."

func newChatStreamUpstream(t *testing.T, reportUsage bool) *chatStreamUpstream {
	t.Helper()
	u := &chatStreamUpstream{}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.body.Store(body)
		var req struct {
			StreamOptions *struct {
				IncludeUsage bool `json:"include_usage"`
			} `json:"stream_options"`
		}
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "text/event-stream")
		frames := []string{
			`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"` + chatStreamAnswer + `"}}]}`,
			`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		}
		if reportUsage && req.StreamOptions != nil && req.StreamOptions.IncludeUsage {
			frames = append(frames, `{"id":"c1","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":300,"total_tokens":1300}}`)
		}
		frames = append(frames, "[DONE]")
		for _, f := range frames {
			_, _ = w.Write([]byte("data: " + f + "\n\n"))
		}
	}))
	t.Cleanup(u.server.Close)
	return u
}

func (u *chatStreamUpstream) sent() []byte {
	b, _ := u.body.Load().([]byte)
	return b
}

// A chat stream whose client did not ask for usage is still charged the
// upstream's own figures: the proxy asks for them, changing nothing else in
// the body, and keeps the usage-only chunk out of the client's stream.
func TestForwardChatStreamRequestsUsageAndHidesIt(t *testing.T) {
	resetStreamUsageRejects(t)
	up := newChatStreamUpstream(t, true)
	env, _ := newPricedEnv(t, up.server.URL, map[string]string{"claude-sonnet-5": ""})
	body := `{"model":"claude-sonnet-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`

	rec := env.post("/v1/chat/completions", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if want := `{"stream_options":{"include_usage":true},` + body[1:]; string(up.sent()) != want {
		t.Fatalf("upstream body\n got %s\nwant %s", up.sent(), want)
	}
	out := rec.Body.String()
	if strings.Contains(out, `"usage"`) || strings.Contains(out, "prompt_tokens") {
		t.Fatalf("the client stream carries the usage chunk it did not ask for:\n%s", out)
	}
	if !strings.Contains(out, chatStreamAnswer) || !strings.Contains(out, `"finish_reason":"stop"`) || !strings.Contains(out, "data: [DONE]") {
		t.Fatalf("the client stream lost content:\n%s", out)
	}
	ev := keyEventFor(t, env, "claude-sonnet-5")
	// Sonnet: 1000 input at weight 1 plus 300 output at weight 5.
	if ev.InputTokens != 1000 || ev.OutputTokens != 300 || ev.UsageEstimated || ev.Credits != 2500 {
		t.Fatalf("event %+v", ev)
	}
}

// A client that asked for usage gets the body it sent and the usage chunk,
// unchanged.
func TestForwardChatStreamKeepsUsageTheClientAskedFor(t *testing.T) {
	resetStreamUsageRejects(t)
	up := newChatStreamUpstream(t, true)
	env, _ := newPricedEnv(t, up.server.URL, map[string]string{"claude-sonnet-5": ""})
	body := `{"model":"claude-sonnet-5","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`

	rec := env.post("/v1/chat/completions", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if string(up.sent()) != body {
		t.Fatalf("upstream body changed: %s", up.sent())
	}
	if !strings.Contains(rec.Body.String(), `"choices":[],"usage":{"prompt_tokens":1000`) {
		t.Fatalf("the usage chunk the client asked for is missing:\n%s", rec.Body.String())
	}
	if ev := keyEventFor(t, env, "claude-sonnet-5"); ev.InputTokens != 1000 || ev.OutputTokens != 300 || ev.UsageEstimated {
		t.Fatalf("event %+v", ev)
	}
}

// When the upstream reports no usage at all, the key is charged the prompt
// estimate as input and the relayed content's estimate as output, flagged as
// estimated, in both stream dialects.
func TestForwardStreamWithoutUsageChargesOutputEstimate(t *testing.T) {
	t.Run("openai", func(t *testing.T) {
		up := newChatStreamUpstream(t, false)
		env, _ := newPricedEnv(t, up.server.URL, map[string]string{"claude-sonnet-5": ""})
		body := `{"model":"claude-sonnet-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`
		if rec := env.post("/v1/chat/completions", body); rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var req OpenAIRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatal(err)
		}
		ev := keyEventFor(t, env, "claude-sonnet-5")
		wantOut := int64(estimateApproxTokens(chatStreamAnswer))
		if !ev.UsageEstimated || ev.OutputTokens != wantOut || wantOut < 2 ||
			ev.InputTokens != int64(estimateOpenAIRequestInputTokens(&req)) || ev.Credits <= 0 {
			t.Fatalf("event %+v, want estimated output %d", ev, wantOut)
		}
	})
	t.Run("anthropic", func(t *testing.T) {
		thinking := "First, consider what the user wants."
		answer := "Here is a complete answer with several words."
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: message_start\n" +
				`data: {"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"claude-sonnet-5","content":[]}}` + "\n\n" +
				"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"` + thinking + `"}}` + "\n\n" +
				"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"` + answer + `"}}` + "\n\n" +
				"event: message_delta\n" +
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}` + "\n\n" +
				"event: message_stop\n" +
				`data: {"type":"message_stop"}` + "\n\n"))
		}))
		defer up.Close()
		env, _ := newPricedEnv(t, up.URL, map[string]string{"claude-sonnet-5": ""})
		body := `{"model":"claude-sonnet-5","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
		if rec := env.post("/v1/messages", body); rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		ev := keyEventFor(t, env, "claude-sonnet-5")
		wantOut := int64(estimateApproxTokens(thinking + answer))
		if !ev.UsageEstimated || ev.OutputTokens != wantOut || ev.InputTokens <= 0 || ev.Status != apikey.OutcomeSuccess {
			t.Fatalf("event %+v, want estimated output %d", ev, wantOut)
		}
	})
}

// resetStreamUsageRejects forgets every provider that refused stream_options,
// now and when the test ends, so tests sharing a provider ID stay independent.
func resetStreamUsageRejects(t *testing.T) {
	t.Helper()
	forget := func() {
		streamUsageRejects.Lock()
		streamUsageRejects.until = map[streamUsageTarget]time.Time{}
		streamUsageRejects.Unlock()
	}
	forget()
	t.Cleanup(forget)
}

// refusingChatUpstream answers a chat stream request that carries
// stream_options with refusal (a 400 body), and any other request with a
// stream that reports no usage. It records every body it was sent.
type refusingChatUpstream struct {
	server *httptest.Server
	mu     sync.Mutex
	bodies []string
}

func newRefusingChatUpstream(t *testing.T, status int, refusal string, refuseAll bool) *refusingChatUpstream {
	t.Helper()
	u := &refusingChatUpstream{}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.bodies = append(u.bodies, string(body))
		u.mu.Unlock()
		if refuseAll || strings.Contains(string(body), "stream_options") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(refusal))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"" + chatStreamAnswer + "\"}}]}\n\n" +
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"))
	}))
	t.Cleanup(u.server.Close)
	return u
}

func (u *refusingChatUpstream) sent() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.bodies...)
}

const refusingChatBody = `{"model":"claude-sonnet-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`

// sonnetUsageTarget is the refusal-memory key of the priced test route for
// claude-sonnet-5, which has no target model of its own.
var sonnetUsageTarget = streamUsageTarget{providerID: "up-priced", model: "claude-sonnet-5"}

// A provider that refuses the stream_options the proxy adds still serves the
// request, however it words the refusal: the connection is retried once with
// the client's own body, the client gets a normal stream and never sees the
// refusal, and the key is charged one successful request from the output
// estimate. The provider and model are then remembered, so the next request
// goes out once, without the field, while another model of the same provider
// is still asked for usage.
func TestForwardChatStreamRetriesWithoutRefusedStreamOptions(t *testing.T) {
	for _, tc := range []struct {
		name, refusal string
		status        int
	}{
		{"names the field", `{"error":{"message":"Unrecognized request argument supplied: stream_options","type":"invalid_request_error"}}`, http.StatusBadRequest},
		{"generic 400", `{"error":"Bad Request"}`, http.StatusBadRequest},
		{"invalid request", `{"error":{"message":"Invalid request","type":"invalid_request_error"}}`, http.StatusBadRequest},
		{"422", `{"detail":[{"type":"extra_forbidden","loc":["body","stream_options"],"msg":"Extra inputs are not permitted"}]}`, http.StatusUnprocessableEntity},
		{"500 from a bridge", `{"error":{"message":"upstream error","type":"server_error"}}`, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetStreamUsageRejects(t)
			up := newRefusingChatUpstream(t, tc.status, tc.refusal, false)
			env, _ := newPricedEnv(t, up.server.URL, map[string]string{"claude-sonnet-5": "", "claude-opus-5-thinking": ""})

			rec := env.post("/v1/chat/completions", refusingChatBody)
			out := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(out, chatStreamAnswer) || !strings.Contains(out, "data: [DONE]") {
				t.Fatalf("status=%d body=%s", rec.Code, out)
			}
			if strings.Contains(out, "stream_options") || strings.Contains(out, "error") {
				t.Fatalf("the refusal leaked to the client:\n%s", out)
			}
			sent := up.sent()
			if len(sent) != 2 || !strings.Contains(sent[0], `"stream_options"`) || sent[1] != refusingChatBody {
				t.Fatalf("upstream bodies %q, want the injected body then the client's own", sent)
			}
			evs := env.events()
			if len(evs) != 1 {
				t.Fatalf("%d key events, want one: %+v", len(evs), evs)
			}
			wantOut := int64(estimateApproxTokens(chatStreamAnswer))
			if ev := evs[0]; ev.Status != apikey.OutcomeSuccess || !ev.UsageEstimated || ev.OutputTokens != wantOut || ev.Credits <= 0 {
				t.Fatalf("event %+v, want a success charged the output estimate %d", ev, wantOut)
			}
			if u := env.usage(); u.RequestsTotal != 1 || u.RequestsSuccess != 1 || u.RequestsFailed != 0 {
				t.Fatalf("usage %+v", u)
			}
			if !streamUsageRejectedBy(sonnetUsageTarget, time.Now()) {
				t.Fatal("the provider and model that refused stream_options were not remembered")
			}

			// The next request skips the injection: one upstream call.
			if rec := env.post("/v1/chat/completions", refusingChatBody); rec.Code != http.StatusOK {
				t.Fatalf("second request: status=%d body=%s", rec.Code, rec.Body.String())
			}
			if sent := up.sent(); len(sent) != 3 || sent[2] != refusingChatBody {
				t.Fatalf("second request sent %q, want one call with the client's body", sent[2:])
			}

			// Another model of the same provider is still asked for usage.
			opus := strings.Replace(refusingChatBody, "claude-sonnet-5", "claude-opus-5-thinking", 1)
			if rec := env.post("/v1/chat/completions", opus); rec.Code != http.StatusOK {
				t.Fatalf("other model: status=%d body=%s", rec.Code, rec.Body.String())
			}
			if sent := up.sent(); len(sent) != 5 || !strings.Contains(sent[3], `"stream_options"`) || sent[4] != opus {
				t.Fatalf("other model sent %q, want its own injected attempt and retry", sent[3:])
			}
		})
	}
}

// The memory of a refusal expires, so a provider that starts accepting the
// field is asked for usage again, and it is kept per provider and model.
func TestStreamUsageRefusalExpires(t *testing.T) {
	resetStreamUsageRejects(t)
	now := time.Now()
	a := streamUsageTarget{providerID: "p", model: "a"}
	if !noteStreamUsageRejected(a, now) || noteStreamUsageRejected(a, now.Add(time.Minute)) {
		t.Fatal("a refusal must be reported new only the first time")
	}
	if streamUsageRejectedBy(streamUsageTarget{providerID: "p", model: "b"}, now) {
		t.Fatal("a refusal for one model switched another model of the provider")
	}
	if !streamUsageRejectedBy(a, now.Add(streamUsageRejectTTL)) {
		t.Fatal("forgotten before the TTL")
	}
	if streamUsageRejectedBy(a, now.Add(time.Minute+streamUsageRejectTTL+time.Second)) {
		t.Fatal("still remembered after the TTL")
	}
	if !noteStreamUsageRejected(a, now.Add(2*streamUsageRejectTTL)) {
		t.Fatal("a refusal after expiry must be reported new again")
	}
}

// A request the upstream refuses whatever the body is gets one retry with the
// client's own body, and the retry's error reaches the client through the
// normal path: one failed request, and nothing remembered. Errors that cannot
// be a refusal of the field, and requests whose client set stream_options
// itself, are passed through after a single call, as before.
func TestForwardChatStreamRefusalsThatAreNotTheField(t *testing.T) {
	clientOptions := strings.Replace(refusingChatBody, `"stream":true,`, `"stream":true,"stream_options":{"include_usage":false},`, 1)
	for _, tc := range []struct {
		name, body, refusal string
		status, wantCalls   int
		lastInjected        bool
	}{
		{"bad request either way", refusingChatBody, `{"error":{"message":"messages must alternate between user and assistant","type":"invalid_request_error"}}`, http.StatusBadRequest, 2, false},
		{"500 either way", refusingChatBody, `{"error":{"message":"internal error","type":"server_error"}}`, http.StatusInternalServerError, 2, false},
		{"forbidden", refusingChatBody, `{"error":{"message":"model not allowed","type":"permission_error"}}`, http.StatusForbidden, 1, true},
		{"client set stream_options", clientOptions, `{"error":"Bad Request"}`, http.StatusBadRequest, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetStreamUsageRejects(t)
			up := newRefusingChatUpstream(t, tc.status, tc.refusal, true)
			env, _ := newPricedEnv(t, up.server.URL, map[string]string{"claude-sonnet-5": ""})

			rec := env.post("/v1/chat/completions", tc.body)
			if rec.Code < 400 {
				t.Fatalf("status=%d body=%s, want the upstream's error", rec.Code, rec.Body.String())
			}
			sent := up.sent()
			if len(sent) != tc.wantCalls || (sent[len(sent)-1] == tc.body) == tc.lastInjected {
				t.Fatalf("upstream bodies %q, want %d calls (last injected: %v)", sent, tc.wantCalls, tc.lastInjected)
			}
			evs := env.events()
			if len(evs) != 1 || evs[0].Status != apikey.OutcomeFailed {
				t.Fatalf("key events %+v, want one failed request", evs)
			}
			if streamUsageRejectedBy(sonnetUsageTarget, time.Now()) {
				t.Fatal("remembered a refusal that the field did not cause")
			}
		})
	}
}
