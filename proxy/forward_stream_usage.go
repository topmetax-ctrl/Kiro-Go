package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// Forwarded OpenAI chat streams report token usage only when the client sets
// stream_options.include_usage. A client that sends no stream_options at all
// still has to be charged for what it used, so the proxy asks the upstream for
// usage on its behalf and keeps the extra usage-only chunk out of the client's
// stream. The key is then charged the upstream's own figures instead of an
// estimate. The client's chunks are relayed as the upstream sent them, so a
// provider that adds fields once usage is on (OpenAI's "usage":null on every
// chunk, or usage on the last content chunk) shows those fields to the client.

// streamUsageMember is the member the proxy adds to a body without
// stream_options.
var streamUsageMember = []byte(`"stream_options":{"include_usage":true}`)

// requestStreamUsage adds "stream_options":{"include_usage":true} to an OpenAI
// chat request body that has no top-level stream_options key. It reports
// whether it changed the body; the caller then hides the usage-only chunk the
// upstream adds (see isUsageOnlyChunk).
//
// A body that names stream_options in any form, null or false included, is
// the client's choice and is returned byte-identical. The member is spliced in
// right after the opening brace, so every byte the client sent is kept. The
// handler has already parsed the body as a JSON object; a body that does not
// start with "{" is returned unchanged.
func requestStreamUsage(payload []byte) ([]byte, bool) {
	open := firstNonSpace(payload, 0)
	if open < 0 || payload[open] != '{' {
		return payload, false
	}
	if bytes.Contains(payload, []byte(`"stream_options"`)) && hasTopLevelStreamOptions(payload) {
		return payload, false
	}
	member := streamUsageMember
	if next := firstNonSpace(payload, open+1); next < 0 || payload[next] != '}' {
		member = append(append([]byte(nil), streamUsageMember...), ',')
	}
	return splice(payload, open+1, open+1, member), true
}

// hasTopLevelStreamOptions reports whether the body's top-level object has a
// stream_options key, whatever its value. It runs only when the key's text
// appears somewhere in the body (it may sit inside a message instead), and
// decodes nothing but that one member. A body that does not decode counts as
// having it, so it is left alone.
func hasTopLevelStreamOptions(payload []byte) bool {
	var probe struct {
		StreamOptions json.RawMessage `json:"stream_options"`
	}
	if json.Unmarshal(payload, &probe) != nil {
		return true
	}
	return probe.StreamOptions != nil
}

// firstNonSpace returns the index of the first byte at or after from that is
// not JSON whitespace, or -1.
func firstNonSpace(b []byte, from int) int {
	for i := from; i < len(b); i++ {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
		default:
			return i
		}
	}
	return -1
}

// splice returns a new slice holding b with b[start:end] replaced by repl.
func splice(b []byte, start, end int, repl []byte) []byte {
	out := make([]byte, 0, len(b)-(end-start)+len(repl))
	out = append(out, b[:start]...)
	out = append(out, repl...)
	return append(out, b[end:]...)
}

// isUsageOnlyChunk reports whether a whole SSE frame is the chunk an OpenAI
// chat stream adds for include_usage: a non-null usage object beside choices
// that are empty, null or missing. Content chunks, chunks that carry usage
// beside choices, error frames, [DONE] and anything that does not decode are
// not.
func isUsageOnlyChunk(frame []byte) bool {
	if !bytes.Contains(frame, []byte(`"usage"`)) {
		return false
	}
	var data []byte
	for _, line := range bytes.Split(frame, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		rest, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			continue
		}
		rest = bytes.TrimPrefix(rest, []byte(" "))
		if data != nil {
			data = append(data, '\n')
		}
		data = append(data, rest...)
	}
	var chunk struct {
		Choices *[]json.RawMessage `json:"choices"`
		Usage   json.RawMessage    `json:"usage"`
		Error   json.RawMessage    `json:"error"`
	}
	if len(data) == 0 || json.Unmarshal(data, &chunk) != nil {
		return false
	}
	if isJSONNullOrEmpty(chunk.Usage) || !isJSONNullOrEmpty(chunk.Error) {
		return false
	}
	return chunk.Choices == nil || len(*chunk.Choices) == 0
}

// isJSONNullOrEmpty reports whether a raw member is absent or null.
func isJSONNullOrEmpty(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

// A provider may refuse the stream_options the proxy added, by name, with a
// generic "Bad Request", or behind a bridge that turns it into a 500. The
// proxy added the field, so such a refusal must not fail a request that works
// without it: an attempt that carried the field and was answered 400, 422 or
// 500 before anything reached the client is retried once on the same
// connection with the client's own body, whatever the error said. When that
// retry succeeds, the provider and model are remembered for a while so later
// requests skip the field; those requests are charged from the output
// estimate instead.

// streamUsageRejectTTL is how long a provider and model that refused
// stream_options are sent requests without it. One that starts accepting the
// field is asked again after this.
const streamUsageRejectTTL = 6 * time.Hour

var streamUsageRejects = struct {
	sync.Mutex
	until map[streamUsageTarget]time.Time
}{until: map[streamUsageTarget]time.Time{}}

// streamUsageTarget scopes a refusal to one provider and the model it was
// asked for, so a refusing channel or model does not switch every model of
// the provider to estimates.
type streamUsageTarget struct {
	providerID string
	model      string
}

// streamUsageRejectedBy reports whether target refused stream_options within
// the last streamUsageRejectTTL.
func streamUsageRejectedBy(target streamUsageTarget, now time.Time) bool {
	streamUsageRejects.Lock()
	defer streamUsageRejects.Unlock()
	until, ok := streamUsageRejects.until[target]
	if ok && now.After(until) {
		delete(streamUsageRejects.until, target)
		return false
	}
	return ok
}

// noteStreamUsageRejected remembers that target refused stream_options. It
// reports whether the target was not already remembered, so the caller logs
// the change once per target rather than once per request.
func noteStreamUsageRejected(target streamUsageTarget, now time.Time) bool {
	streamUsageRejects.Lock()
	defer streamUsageRejects.Unlock()
	until, ok := streamUsageRejects.until[target]
	streamUsageRejects.until[target] = now.Add(streamUsageRejectTTL)
	return !ok || now.After(until)
}

// mayRefuseStreamUsage reports whether an upstream status can be a refusal of
// the added stream_options: a 400 or 422, or a 500 from a bridge that masks
// the upstream's error.
func mayRefuseStreamUsage(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnprocessableEntity ||
		status == http.StatusInternalServerError
}
