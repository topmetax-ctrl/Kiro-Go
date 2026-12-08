package proxy

// Frame integrity of the relay's public-error filter for frames of any size.
//
// Legitimate frames routinely outgrow the filter's 64 KiB frame buffer: Claude
// thinking signatures (signature_delta), redacted_thinking blocks, whole tool
// inputs, Responses' in_progress/output_item.done events and chat tool_calls
// chunks. They must reach the client byte-for-byte. Error frames of any size
// must still be replaced with the public error, with nothing of the original
// leaking — including the tail of a frame that was replaced mid-flight.

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kiro-go/metrics"
	"kiro-go/providererr"
)

func newDialectFilter(d providererr.Dialect) *ssePublicFilter {
	return &ssePublicFilter{
		dst:     &captureWriter{},
		flusher: nopFlusher{},
		dialect: d,
		pub:     providererr.PublicError{Code: providererr.CodeError, Message: providererr.MsgError},
	}
}

// filler returns n bytes of JSON-string-safe text that looks like real payload:
// base64 for signatures, HTML-escaped markup for tool arguments.
func filler(kind string, n int) string {
	unit := "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo0NTY3ODkrLw=="
	if kind == "html" {
		unit = `<div class=\"row\"><td>\"error\":1 \\n event: error</td></div>`
	}
	var b strings.Builder
	for b.Len() < n {
		b.WriteString(unit)
	}
	return b.String()[:n]
}

// oversizedContentFrames are real-shaped frames of every dialect whose payload
// is sized so the whole frame is about `size` bytes.
func oversizedContentFrames(size int) map[string]string {
	return map[string]string{
		"claude signature_delta": "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"" +
			filler("b64", size) + "\"}}\n\n",
		"claude redacted_thinking start": "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"redacted_thinking\",\"data\":\"" +
			filler("b64", size) + "\"}}\n\n",
		"claude message_start": "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"content\":[],\"note\":\"" +
			filler("b64", size) + "\"}}\n\n",
		"claude input_json_delta": "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"" +
			filler("html", size) + "\"}}\n\n",
		"responses in_progress": "event: response.in_progress\ndata: {\"type\":\"response.in_progress\",\"response\":{\"id\":\"resp_1\",\"instructions\":\"" +
			filler("html", size) + "\"}}\n\n",
		"responses output_item.done data-only": "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"reasoning\",\"encrypted_content\":\"" +
			filler("b64", size) + "\"}}\n\n",
		"chat tool_calls chunk": "data: {\"id\":\"msg_1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"t1\",\"type\":\"function\",\"function\":{\"name\":\"Write\",\"arguments\":\"" +
			filler("html", size) + "\"}}]}}]}\n\n",
	}
}

func TestSSEFrameEnd(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", -1},
		{"data: x\n", -1},
		{"data: x\n\n", 9},
		{"data: x\r\n\r\n", 11},
		{"data: x\r\n\n", 10},
		{"data: x\n\r\n", 10},
		{"data: x\n\r", -1},
		{"event: a\ndata: x\n\nrest", 18},
		{"data: x\r\ndata: y\r\n\r\nnext\r\n\r\n", 20},
	}
	for _, c := range cases {
		if got := sseFrameEnd([]byte(c.in)); got != c.want {
			t.Errorf("sseFrameEnd(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

// Every legitimate oversized frame passes byte-for-byte at the buffer edge and
// far beyond it, however the reads split it, and the stream after it is intact.
func TestSSEFilterOversizedContentFramesVerbatim(t *testing.T) {
	limit := providererr.MaxParseBytes
	for _, size := range []int{limit - 1024, limit, limit + 1024, 150 << 10, 1 << 20} {
		for name, frame := range oversizedContentFrames(size) {
			stream := "event: ping\ndata: {\"type\":\"ping\"}\n\n" + frame + "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
			chunks := []int{16 * 1024, 4093}
			if size <= 150<<10 {
				chunks = append(chunks, 7)
			}
			for _, chunk := range chunks {
				f := newDialectFilter(providererr.DialectClaude)
				var rewrites int
				f.onRewrite = func(string, string) { rewrites++ }
				got := writeFilterInChunks(t, f, []byte(stream), chunk)
				if !bytes.Equal(got, []byte(stream)) {
					t.Fatalf("%s size=%d chunk=%d: stream changed (got %d bytes, want %d, public error: %v)",
						name, size, chunk, len(got), len(stream), bytes.Contains(got, []byte(providererr.MsgError)))
				}
				if rewrites != 0 {
					t.Fatalf("%s size=%d chunk=%d: %d frames recorded as rewritten", name, size, chunk, rewrites)
				}
			}
		}
	}
}

// The tool arguments a client decodes from a giant chat chunk are exactly the
// ones the upstream sent.
func TestSSEFilterGiantToolCallArgumentsDecodeEqual(t *testing.T) {
	frame := oversizedContentFrames(300 << 10)["chat tool_calls chunk"]
	got := writeFilterInChunks(t, newDialectFilter(providererr.DialectOpenAI), []byte(frame), 16*1024)
	args := func(b []byte) string {
		var chunk struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Function struct{ Arguments string } `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		payload := bytes.TrimSuffix(bytes.TrimPrefix(b, []byte("data: ")), []byte("\n\n"))
		if err := json.Unmarshal(payload, &chunk); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return chunk.Choices[0].Delta.ToolCalls[0].Function.Arguments
	}
	if want := args([]byte(frame)); args(got) != want || len(want) < 200<<10 {
		t.Fatalf("decoded tool arguments differ (len got %d want %d)", len(args(got)), len(want))
	}
}

// CRLF-terminated streams are split on the same event boundaries: small frames
// pass or are rewritten individually, and a giant CRLF frame passes whole.
func TestSSEFilterCRLFStreams(t *testing.T) {
	giant := strings.ReplaceAll(oversizedContentFrames(150 << 10)["claude signature_delta"], "\n", "\r\n")
	ok := "event: content_block_stop\r\ndata: {\"type\":\"content_block_stop\",\"index\":0}\r\n\r\n"
	stream := ok + giant + ok
	for _, chunk := range []int{16 * 1024, 1} {
		got := writeFilterInChunks(t, newDialectFilter(providererr.DialectClaude), []byte(stream), chunk)
		if !bytes.Equal(got, []byte(stream)) {
			t.Fatalf("chunk=%d: CRLF stream changed (got %d bytes, want %d)", chunk, len(got), len(stream))
		}
	}

	errFrame := "event: error\r\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"upstream-secret\"}}\r\n\r\n"
	got := writeFilterInChunks(t, newDialectFilter(providererr.DialectClaude), []byte(ok+errFrame+ok), 5)
	if bytes.Contains(got, []byte("upstream-secret")) || bytes.Count(got, []byte(providererr.MsgError)) != 1 {
		t.Fatalf("CRLF error frame not rewritten exactly once: %q", got)
	}
	if bytes.Count(got, []byte("content_block_stop")) != 4 {
		t.Fatalf("frames around the CRLF error frame were damaged: %q", got)
	}
}

// An oversized error frame of any dialect is replaced once; neither its detail
// nor any byte of its tail reaches the client; the stream continues after it.
func TestSSEFilterOversizedErrorDroppedWhole(t *testing.T) {
	const canary = "upstream-secret-canary"
	next := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"after\"}}]}\n\n"
	frames := map[string]func(int) string{
		"claude event error": func(n int) string {
			return "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"" + canary + filler("b64", n) + "\"}}\n\n"
		},
		"chat root error": func(n int) string {
			return "data: {\"error\":{\"message\":\"" + canary + filler("b64", n) + "\",\"type\":\"server_error\"}}\n\n"
		},
		"responses type error": func(n int) string {
			return "data: {\"type\":\"error\",\"message\":\"" + canary + filler("b64", n) + "\"}\n\n"
		},
		"error event name wins over content payload": func(n int) string {
			return "event: error\ndata: {\"choices\":[{\"delta\":{\"content\":\"" + canary + filler("b64", n) + "\"}}]}\n\n"
		},
		"crlf error": func(n int) string {
			return "event: error\r\ndata: {\"type\":\"error\",\"error\":{\"message\":\"" + canary + filler("b64", n) + "\"}}\r\n\r\n"
		},
	}
	for name, mk := range frames {
		for _, size := range []int{70 << 10, 150 << 10, 1 << 20} {
			for _, chunk := range []int{16 * 1024, 4093} {
				f := newDialectFilter(providererr.DialectOpenAI)
				var reasons []string
				f.onRewrite = func(_ string, reason string) { reasons = append(reasons, reason) }
				got := writeFilterInChunks(t, f, []byte(mk(size)+next), chunk)
				if bytes.Contains(got, []byte(canary)) || bytes.Contains(got, []byte("QUJD")) {
					t.Fatalf("%s size=%d chunk=%d: upstream detail or frame tail leaked", name, size, chunk)
				}
				if n := bytes.Count(got, []byte(providererr.MsgError)); n != 1 {
					t.Fatalf("%s size=%d chunk=%d: %d public errors, want 1", name, size, chunk, n)
				}
				if !bytes.HasSuffix(got, []byte(next)) {
					t.Fatalf("%s size=%d chunk=%d: the frame after the error was not relayed intact: %.200q", name, size, chunk, got)
				}
				if len(reasons) != 1 || reasons[0] != "" {
					t.Fatalf("%s size=%d chunk=%d: rewrite records %q, want one upstream-error record", name, size, chunk, reasons)
				}
			}
		}
	}
}

// Classification reads root keys in wire order and never mistakes text inside a
// value for an envelope key.
func TestSSEFilterOversizedRootKeyOrder(t *testing.T) {
	big := filler("html", 100<<10)
	cases := []struct {
		name  string
		frame string
		want  string // "pass", "replace", "abort"
	}{
		{"choices first, late root error", `data: {"choices":[{"delta":{"content":"` + big + `"}}],"error":{"message":"x"}}` + "\n\n", "pass"},
		{"type first, error text in value", `data: {"type":"response.output_text.done","text":"` + big + `\"error\":{}"}` + "\n\n", "pass"},
		{"nested type is not the root type", `event: message_delta` + "\n" + `data: {"delta":{"type":"error","x":"` + big + `"}}` + "\n\n", "pass"},
		{"unknown head with event name", `event: response.reasoning_summary_text.done` + "\n" + `data: {"text":"` + big + `"}` + "\n\n", "pass"},
		{"unknown head, no event name", `data: {"blob":"` + big + `","type":"message_start"}` + "\n\n", "abort"},
		{"nested error key is not a root error", `data: {"type":"response.output_item.done","item":{"error":"` + big + `"}}` + "\n\n", "pass"},
		// Fail-closed: the late "choices" cannot be seen from the head. (A frame
		// small enough to buffer whole follows providererr's full-frame rule.)
		{"error key first, choices late", `data: {"error":{"message":"` + big + `"},"choices":[]}` + "\n\n", "replace"},
		{"root type error late after unknown key", `data: {"id":"x","type":"error","error":{"message":"` + big + `"}}` + "\n\n", "replace"},
	}
	for _, c := range cases {
		f := newDialectFilter(providererr.DialectResponses)
		var reason string
		f.onRewrite = func(_ string, r string) { reason = r }
		var err error
		for p := []byte(c.frame); len(p) > 0 && err == nil; {
			n := min(16*1024, len(p))
			_, err = f.Write(p[:n])
			p = p[n:]
		}
		if err == nil {
			err = f.Close()
		}
		got := f.dst.(*captureWriter).b.Bytes()
		switch c.want {
		case "pass":
			if err != nil || !bytes.Equal(got, []byte(c.frame)) {
				t.Errorf("%s: want verbatim pass, got err=%v len=%d", c.name, err, len(got))
			}
		case "replace":
			if err != nil || bytes.Count(got, []byte(providererr.MsgError)) != 1 || bytes.Contains(got, []byte("row")) {
				t.Errorf("%s: want one public error and no leak, got err=%v %.120q", c.name, err, got)
			}
		case "abort":
			if !errors.Is(err, errUnclassifiedLargeFrame) || reason != reasonUnclassifiedLargeFrame ||
				bytes.Count(got, []byte(providererr.MsgError)) != 1 || bytes.Contains(got, []byte("row")) {
				t.Errorf("%s: want public error + abort + reason, got err=%v reason=%q %.120q", c.name, err, reason, got)
			}
		}
	}
}

// onStreamEnd fires exactly once, after the frame that ends the stream, and not
// for end-of-turn signals that still have frames behind them.
func TestSSEFilterStreamEndCallback(t *testing.T) {
	cases := []struct {
		name   string
		stream string
		want   int
	}{
		{"openai done", "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{}}\n\ndata: [DONE]\n\n", 1},
		{"claude message_stop", "event: content_block_stop\ndata: {\"type\":\"content_block_stop\"}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", 1},
		{"finish_reason only", "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n", 0},
		{"giant responses completed", "data: {\"type\":\"response.completed\",\"response\":{\"output\":\"" + filler("b64", 100<<10) + "\"}}\n\n", 1},
		{"data-only incomplete", "data: {\"type\":\"response.incomplete\",\"response\":{}}\n\n", 1},
		{"error then done", "data: {\"error\":{\"message\":\"x\"}}\n\ndata: [DONE]\n\n", 1},
	}
	for _, c := range cases {
		for _, chunk := range []int{1 << 20, 3} {
			f := newDialectFilter(providererr.DialectOpenAI)
			n := 0
			endedBeforeLastFrame := false
			f.onStreamEnd = func() { n++ }
			p := []byte(c.stream)
			for len(p) > 0 {
				k := min(chunk, len(p))
				if _, err := f.Write(p[:k]); err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				p = p[k:]
				if n > 0 && len(p) > 0 && c.want == 1 && !strings.HasPrefix(c.name, "error") {
					endedBeforeLastFrame = true
				}
			}
			if n != c.want {
				t.Errorf("%s chunk=%d: onStreamEnd fired %d times, want %d", c.name, chunk, n, c.want)
			}
			if endedBeforeLastFrame {
				t.Errorf("%s chunk=%d: stream end signalled before the final frame was written", c.name, chunk)
			}
		}
	}
}

// Chunk-boundary property: a mixed LF/CRLF stream with giant frames comes out
// byte-for-byte for any read pattern.
func TestSSEFilterRandomChunkingVerbatim(t *testing.T) {
	frames := oversizedContentFrames(90 << 10)
	stream := "event: message_start\ndata: {\"type\":\"message_start\"}\n\n" +
		frames["claude signature_delta"] +
		strings.ReplaceAll(frames["claude input_json_delta"], "\n", "\r\n") +
		"event: content_block_stop\r\ndata: {\"type\":\"content_block_stop\"}\r\n\r\n" +
		frames["responses output_item.done data-only"] +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	rng := rand.New(rand.NewSource(1))
	for round := 0; round < 40; round++ {
		f := newDialectFilter(providererr.DialectClaude)
		p := []byte(stream)
		for len(p) > 0 {
			k := min(1+rng.Intn(20000), len(p))
			if rng.Intn(4) == 0 {
				k = min(1+rng.Intn(3), len(p))
			}
			if _, err := f.Write(p[:k]); err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
			p = p[k:]
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if got := f.dst.(*captureWriter).b.Bytes(); !bytes.Equal(got, []byte(stream)) {
			t.Fatalf("round %d: stream changed (got %d bytes, want %d)", round, len(got), len(stream))
		}
	}
}

// An unclassified oversized frame ends the relay with the public error and is
// recorded as a proxy fault: failed for the request, neutral for the provider.
func TestForwardUnclassifiedFrameIsProxyFault(t *testing.T) {
	metrics.Reset()
	t.Cleanup(metrics.Reset)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5}}}\n\n"))
		_, _ = w.Write([]byte("data: {\"blob\":\"" + filler("b64", 100<<10) + "\"}\n\n"))
		_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	defer upstream.Close()
	setupForwardRoute(t, upstream.URL, "m-unclassified", "")
	// A real upstream failure first, so the streak has something to keep.
	metrics.Record(metrics.Event{ProviderID: "up-1", ProviderName: "test-upstream", Status: 500, ErrorMsg: "earlier failure"})

	rec := forwardStreamOnce(t, "m-unclassified")
	body := rec.Body.String()
	if !strings.Contains(body, providererr.MsgError) {
		t.Fatalf("client must receive the public error, got %.200q", body)
	}
	if strings.Contains(body, "QUJD") || strings.Contains(body, "message_stop") {
		t.Fatalf("withheld frame or frames after it reached the client: %.300q", body)
	}

	evs, _ := metrics.Events(metrics.EventFilter{ProviderID: "up-1"})
	var e *metrics.Event
	for i := range evs {
		if evs[i].ErrorMsg != "earlier failure" {
			e = &evs[i]
		}
	}
	if e == nil {
		t.Fatal("no event recorded for the forwarded request")
	}
	if e.Ok || !e.ProxyFault || e.StreamOutcome != "failed" || e.Status != 200 {
		t.Fatalf("event = ok:%v proxyFault:%v outcome:%q status:%d, want false/true/failed/200", e.Ok, e.ProxyFault, e.StreamOutcome, e.Status)
	}
	if streak, _, _ := metrics.ProviderFailureStreak("up-1"); streak != 1 {
		t.Fatalf("provider streak = %d, want 1 (the proxy fault must neither extend nor reset it)", streak)
	}
}

// benchSmallStream is a typical relay stream: many small chat chunks.
func benchSmallStream() []byte {
	var b strings.Builder
	for i := 0; i < 2000; i++ {
		b.WriteString(`data: {"id":"msg_1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"hello world, some streamed text"},"finish_reason":null}]}` + "\n\n")
	}
	return []byte(b.String())
}

func benchFeed(b *testing.B, stream []byte, d providererr.Dialect) {
	b.SetBytes(int64(len(stream)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		f := &ssePublicFilter{dst: discardWriter{}, dialect: d}
		for p := stream; len(p) > 0; {
			n := min(16*1024, len(p))
			if _, err := f.Write(p[:n]); err != nil {
				b.Fatal(err)
			}
			p = p[n:]
		}
		_ = f.Close()
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

func BenchmarkSSEFilterSmallFrames(b *testing.B) {
	benchFeed(b, benchSmallStream(), providererr.DialectOpenAI)
}

func BenchmarkSSEFilterGiantSignature1MiB(b *testing.B) {
	benchFeed(b, []byte(oversizedContentFrames(1 << 20)["claude signature_delta"]), providererr.DialectClaude)
}

// A dropped oversized error frame whose terminator is split across reads must
// not take the next frame with it (LF, CRLF and the "\n\r" split).
func TestSSEFilterDropKeepsSplitTerminator(t *testing.T) {
	next := "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	for _, c := range []struct{ name, body, firstEnd, secondStart string }{
		{"LF", "event: response.failed\ndata: {\"type\":\"response.failed\",\"x\":\"" + filler("b64", 70<<10) + "\"}", "\n", "\n"},
		{"CRLF", "event: response.failed\r\ndata: {\"type\":\"response.failed\",\"x\":\"" + filler("b64", 70<<10) + "\"}", "\r\n", "\r\n"},
		{"split inside CRLF", "event: response.failed\r\ndata: {\"type\":\"response.failed\",\"x\":\"" + filler("b64", 70<<10) + "\"}", "\r\n\r", "\n"},
	} {
		f := newDialectFilter(providererr.DialectResponses)
		if _, err := f.Write([]byte(c.body + c.firstEnd)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(c.secondStart + next)); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		got := f.dst.(*captureWriter).b.String()
		if !strings.HasSuffix(got, next) || strings.Contains(got, "QUJD") {
			t.Errorf("%s: next frame lost or tail leaked: %.200q", c.name, got)
		}
	}
}

// Whether a large frame passes or is replaced must not depend on how the reads
// split it: the head rule and the whole-frame rule agree whenever the deciding
// keys are within the head.
func TestSSEFilterChunkingDoesNotChangeVerdict(t *testing.T) {
	big := filler("b64", 70<<10)
	frames := []string{
		`data: {"error":null,"id":"c","choices":[{"index":0,"delta":{"content":"` + big + `"}}]}` + "\n\n",
		`event: message_start` + "\n" + `data: {"type":"message_start","error":{"message":"upstream-secret"},"message":{"note":"` + big + `"}}` + "\n\n",
		`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","error":{"x":1},"delta":{"type":"text_delta","text":"` + big + `"}}` + "\n\n",
		`data: {"error":{"message":"x"},"type":"content_block_start","content_block":{"type":"redacted_thinking","data":"` + big + `"}}` + "\n\n",
		`data: {"error":{"message":"upstream-secret"},"id":"x","detail":"` + big + `"}` + "\n\n",
	}
	for i, frame := range frames {
		var outs []string
		for _, chunk := range []int{len(frame), 16 * 1024, 4093, 1} {
			f := newDialectFilter(providererr.DialectOpenAI)
			outs = append(outs, string(writeFilterInChunks(t, f, []byte(frame), chunk)))
		}
		for j := 1; j < len(outs); j++ {
			if outs[j] != outs[0] {
				t.Errorf("frame %d: verdict depends on chunking (whole-frame %d bytes vs chunked %d bytes)", i, len(outs[0]), len(outs[j]))
			}
		}
		if strings.Contains(outs[0], "upstream-secret") {
			t.Errorf("frame %d: error detail leaked", i)
		}
	}
}

// An upstream that cuts a passed frame off leaves no unterminated event behind:
// the relay's own truncation error must parse as an event of its own.
func TestSSEFilterCloseTerminatesCutFrame(t *testing.T) {
	head := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"signature_delta\",\"signature\":\"" + filler("b64", 90<<10)
	f := newDialectFilter(providererr.DialectClaude)
	if _, err := f.Write([]byte(head + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	got := f.dst.(*captureWriter).b.String()
	if !strings.HasPrefix(got, head) || sseFrameEnd([]byte(got)) != len(got) {
		t.Fatalf("cut frame not terminated exactly once at its end (len %d, end %d)", len(got), sseFrameEnd([]byte(got)))
	}
}
