package proxy

import (
	"net/http"
	"strings"
	"testing"
)

// ptr returns a pointer to v — the canonical presence encoding every usage
// field now uses. Test totals use it wherever the wire carried the figure.
func ptr(v int64) *int64 { return &v }

// tot dereferences a canonical total for numeric comparison, reading nil as 0.
// For assertions about the NUMBER; presence assertions check the pointer
// against nil explicitly.
func tot(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// newRespWithHeaders builds a bare response carrying only the given headers,
// which is all forwardedUsageCharge inspects.
func newRespWithHeaders(hdrs map[string]string) *http.Response {
	resp := &http.Response{Header: make(http.Header)}
	for k, v := range hdrs {
		resp.Header.Set(k, v)
	}
	return resp
}

func TestUsageFromJSONBodyAnthropic(t *testing.T) {
	body := []byte(`{"id":"msg_1","content":[{"type":"text","text":"hi"}],
		"usage":{"input_tokens":120,"output_tokens":45}}`)
	got := usageFromJSONBody(body)
	if tot(got.Input) != 120 || tot(got.Output) != 45 {
		t.Fatalf("got %+v, want 120/45", got)
	}
}

func TestUsageFromJSONBodyAnthropicCountsCacheTokens(t *testing.T) {
	// Cached input is still input the upstream billed for; excluding it would
	// under-report a cached request against an uncached one.
	body := []byte(`{"usage":{"input_tokens":10,"cache_creation_input_tokens":100,
		"cache_read_input_tokens":900,"output_tokens":5}}`)
	got := usageFromJSONBody(body)
	if tot(got.Input) != 1010 || tot(got.Output) != 5 {
		t.Fatalf("got %+v, want 1010/5", got)
	}
}

func TestUsageFromJSONBodyOpenAI(t *testing.T) {
	body := []byte(`{"id":"chatcmpl-1","choices":[{"message":{"content":"hi"}}],
		"usage":{"prompt_tokens":300,"completion_tokens":80,"total_tokens":380}}`)
	got := usageFromJSONBody(body)
	if tot(got.Input) != 300 || tot(got.Output) != 80 {
		t.Fatalf("got %+v, want 300/80", got)
	}
}

func TestUsageFromJSONBodyTolerantOfJunk(t *testing.T) {
	for _, body := range []string{"", "not json", "{}", `{"usage":null}`, `{"usage":{}}`, "[1,2,3]"} {
		got := usageFromJSONBody([]byte(body))
		if got.known() {
			t.Fatalf("body %q yielded usage %+v, want none", body, got)
		}
	}
}

// feed writes s to the scanner in chunks of size n, exercising the partial-line
// buffering that a real network read pattern produces.
func feed(t *testing.T, s *usageScanner, data string, chunk int) {
	t.Helper()
	for i := 0; i < len(data); i += chunk {
		end := i + chunk
		if end > len(data) {
			end = len(data)
		}
		if _, err := s.Write([]byte(data[i:end])); err != nil {
			t.Fatalf("scanner write: %v", err)
		}
	}
}

const anthropicStream = "event: message_start\n" +
	`data: {"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":25,"output_tokens":1}}}` + "\n\n" +
	"event: content_block_delta\n" +
	`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}` + "\n\n" +
	"event: message_delta\n" +
	`data: {"type":"message_delta","usage":{"output_tokens":99}}` + "\n\n" +
	"event: message_stop\n" +
	`data: {"type":"message_stop"}` + "\n\n"

func TestUsageScannerAnthropicStream(t *testing.T) {
	s := &usageScanner{}
	feed(t, s, anthropicStream, 4096)
	got := s.Counts()
	// input from message_start, output from the final message_delta
	if tot(got.Input) != 25 || tot(got.Output) != 99 {
		t.Fatalf("got %+v, want 25/99", got)
	}
}

func TestUsageScannerHandlesChunkBoundaries(t *testing.T) {
	// The usage frame must be found no matter where TCP splits the bytes.
	for _, chunk := range []int{1, 3, 7, 13, 64, 1024} {
		s := &usageScanner{}
		feed(t, s, anthropicStream, chunk)
		got := s.Counts()
		if tot(got.Input) != 25 || tot(got.Output) != 99 {
			t.Fatalf("chunk=%d: got %+v, want 25/99", chunk, got)
		}
	}
}

func TestUsageScannerOpenAIStream(t *testing.T) {
	stream := `data: {"choices":[{"delta":{"content":"hi"}}]}` + "\n\n" +
		`data: {"choices":[],"usage":{"prompt_tokens":500,"completion_tokens":150}}` + "\n\n" +
		"data: [DONE]\n\n"
	s := &usageScanner{}
	feed(t, s, stream, 8)
	got := s.Counts()
	if tot(got.Input) != 500 || tot(got.Output) != 150 {
		t.Fatalf("got %+v, want 500/150", got)
	}
}

func TestUsageScannerCRLFLineEndings(t *testing.T) {
	stream := "event: message_delta\r\n" +
		`data: {"usage":{"input_tokens":7,"output_tokens":8}}` + "\r\n\r\n"
	s := &usageScanner{}
	feed(t, s, stream, 5)
	got := s.Counts()
	if tot(got.Input) != 7 || tot(got.Output) != 8 {
		t.Fatalf("got %+v, want 7/8", got)
	}
}

func TestUsageScannerNoTrailingNewline(t *testing.T) {
	// A stream that ends without a final newline must still be inspected, which
	// is what the flush inside Counts() is for.
	s := &usageScanner{}
	feed(t, s, `data: {"usage":{"input_tokens":3,"output_tokens":4}}`, 512)
	got := s.Counts()
	if tot(got.Input) != 3 || tot(got.Output) != 4 {
		t.Fatalf("got %+v, want 3/4", got)
	}
}

func TestUsageScannerIgnoresNonDataLines(t *testing.T) {
	stream := ": ping\n" +
		"event: usage\n" + // an event NAME containing "usage" is not a payload
		`data: {"choices":[{"delta":{"content":"usage"}}]}` + "\n\n"
	s := &usageScanner{}
	feed(t, s, stream, 16)
	if s.Counts().known() {
		t.Fatalf("got %+v, want no usage", s.Counts())
	}
}

func TestUsageScannerLastFrameWins(t *testing.T) {
	// Cumulative reporting: a later output count replaces an earlier one.
	stream := `data: {"usage":{"output_tokens":10}}` + "\n" +
		`data: {"usage":{"output_tokens":250}}` + "\n"
	s := &usageScanner{}
	feed(t, s, stream, 32)
	if got := s.Counts(); tot(got.Output) != 250 {
		t.Fatalf("got %+v, want output 250", got)
	}
}

func TestUsageScannerBoundedMemory(t *testing.T) {
	// A pathological upstream that never emits a newline must not grow the
	// scanner without bound.
	s := &usageScanner{}
	huge := strings.Repeat("x", maxUsageScanBuffer*3)
	feed(t, s, "data: "+huge, 8192)
	if len(s.partial) > maxUsageScanBuffer {
		t.Fatalf("partial buffer = %d bytes, want <= %d", len(s.partial), maxUsageScanBuffer)
	}
}

func TestUsageScannerStillFindsUsageAfterOverflow(t *testing.T) {
	// After discarding an oversized content line, a subsequent usage frame must
	// still be picked up.
	s := &usageScanner{}
	feed(t, s, "data: "+strings.Repeat("x", maxUsageScanBuffer*2)+"\n", 8192)
	feed(t, s, `data: {"usage":{"input_tokens":11,"output_tokens":22}}`+"\n", 64)
	got := s.Counts()
	if tot(got.Input) != 11 || tot(got.Output) != 22 {
		t.Fatalf("got %+v, want 11/22", got)
	}
}

func TestUsageScannerWriteReportsFullLength(t *testing.T) {
	// The scanner sits on the relay path as an io.Writer; a short write would be
	// interpreted as an error by generic copy helpers.
	s := &usageScanner{}
	p := []byte("data: {}\n")
	n, err := s.Write(p)
	if err != nil || n != len(p) {
		t.Fatalf("Write = (%d, %v), want (%d, nil)", n, err, len(p))
	}
}

func TestForwardedUsageChargePrefersParsedUsage(t *testing.T) {
	resp := newRespWithHeaders(map[string]string{
		"X-Usage-Input-Tokens":  "1",
		"X-Usage-Output-Tokens": "2",
	})
	in, out, est := forwardedUsageCharge(resp, usageCounts{Input: ptr(900), Output: ptr(300)}, 5000, 70)
	if in != 900 || out != 300 || est {
		t.Fatalf("got %d/%d estimated=%v, want 900/300 (parsed usage must win)", in, out, est)
	}
}

func TestForwardedUsageChargeFallsBackToHeaders(t *testing.T) {
	resp := newRespWithHeaders(map[string]string{
		"X-Usage-Input-Tokens":  "40",
		"X-Usage-Output-Tokens": "60",
	})
	in, out, est := forwardedUsageCharge(resp, usageCounts{}, 5000, 70)
	if in != 40 || out != 60 || est {
		t.Fatalf("got %d/%d estimated=%v, want 40/60", in, out, est)
	}
}

// No usage from the upstream: the request body's prompt estimate is charged as
// estimated input, not a single output token.
func TestForwardedUsageChargeEstimatesPromptWhenUnknown(t *testing.T) {
	resp := newRespWithHeaders(nil)
	in, out, est := forwardedUsageCharge(resp, usageCounts{Input: ptr(0), Output: ptr(0)}, 1234, 0)
	if in != 1234 || out != 0 || !est {
		t.Fatalf("got %d/%d estimated=%v, want 1234/0 estimated", in, out, est)
	}
}

// No usage from the upstream, but content was relayed: the output estimate is
// charged as estimated output beside the prompt estimate.
func TestForwardedUsageChargeEstimatesOutputWhenUnknown(t *testing.T) {
	resp := newRespWithHeaders(nil)
	in, out, est := forwardedUsageCharge(resp, usageCounts{}, 1234, 56)
	if in != 1234 || out != 56 || !est {
		t.Fatalf("got %d/%d estimated=%v, want 1234/56 estimated", in, out, est)
	}
	in, out, est = forwardedUsageCharge(resp, usageCounts{}, 0, 56)
	if in != 0 || out != 56 || !est {
		t.Fatalf("got %d/%d estimated=%v, want 0/56 estimated", in, out, est)
	}
}

// The scanner estimates generated output from every content delta kind, in
// both stream dialects, and ignores signatures and role-only chunks.
func TestUsageScannerEstimatesRelayedOutput(t *testing.T) {
	anthropic := strings.Join([]string{
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me think about this carefully."}}`,
		``,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + strings.Repeat("s", 400) + `"}}`,
		``,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello there, this is the answer."}}`,
		``,
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"/tmp/a.txt\"}"}}`,
		``,
	}, "\n")
	s := &usageScanner{}
	_, _ = s.Write([]byte(anthropic))
	want := estimateApproxTokens("Let me think about this carefully." + "Hello there, this is the answer." + `{"path":"/tmp/a.txt"}`)
	if got := s.OutputEstimate(); got != want || got == 0 {
		t.Fatalf("anthropic OutputEstimate = %d, want %d (signatures must not count)", got, want)
	}

	openai := strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"role":"assistant"}}]}`,
		``,
		`data: {"choices":[{"index":0,"delta":{"reasoning_content":"The user wants a file read."}}]}`,
		``,
		`data: {"choices":[{"index":0,"delta":{"reasoning":"Pick the read tool."}}]}`,
		``,
		`data: {"choices":[{"index":0,"delta":{"reasoning":{"summary":"not a string"},"content":"Sure, "}}]}`,
		``,
		`data: {"choices":[{"index":0,"delta":{"content":"calling the tool now."}}]}`,
		``,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"read","arguments":"{\"file\":"}}]}}]}`,
		``,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"main.go\"}"}}]}}]}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	s = &usageScanner{}
	_, _ = s.Write([]byte(openai))
	want = estimateApproxTokens("The user wants a file read." + "Pick the read tool." + "Sure, calling the tool now." + `{"file":` + `"main.go"}`)
	if got := s.OutputEstimate(); got != want || got == 0 {
		t.Fatalf("openai OutputEstimate = %d, want %d", got, want)
	}
}

func TestOutputEstimateFromJSONBody(t *testing.T) {
	anthropic := `{"content":[{"type":"thinking","thinking":"Plan the reply."},{"type":"text","text":"Here is the reply."},{"type":"tool_use","id":"t1","name":"read","input":{"path":"a.go"}}]}`
	want := estimateApproxTokens("Plan the reply." + "Here is the reply." + `{"path":"a.go"}`)
	if got := outputEstimateFromJSONBody([]byte(anthropic)); got != want || got == 0 {
		t.Fatalf("anthropic body estimate = %d, want %d", got, want)
	}
	openai := `{"choices":[{"message":{"role":"assistant","reasoning_content":"Check b.go first.","reasoning":"Then answer.","content":"Done.","tool_calls":[{"function":{"name":"read","arguments":"{\"path\":\"b.go\"}"}}]}}]}`
	want = estimateApproxTokens("Done." + "Check b.go first." + "Then answer." + `{"path":"b.go"}`)
	if got := outputEstimateFromJSONBody([]byte(openai)); got != want || got == 0 {
		t.Fatalf("openai body estimate = %d, want %d", got, want)
	}
	if got := outputEstimateFromJSONBody([]byte("not json")); got != 0 {
		t.Fatalf("undecodable body estimate = %d, want 0", got)
	}
}

func TestForwardedUsageChargesOneUnitWithoutEstimate(t *testing.T) {
	resp := newRespWithHeaders(nil)
	in, out, est := forwardedUsageCharge(resp, usageCounts{}, 0, 0)
	if in != 0 || out != 1 || !est {
		t.Fatalf("got %d/%d estimated=%v, want 0/1 estimated", in, out, est)
	}
}

func TestForwardEndpointKind(t *testing.T) {
	if got := forwardEndpointKind(true); got != "claude" {
		t.Fatalf("got %q, want claude", got)
	}
	if got := forwardEndpointKind(false); got != "openai" {
		t.Fatalf("got %q, want openai", got)
	}
}
