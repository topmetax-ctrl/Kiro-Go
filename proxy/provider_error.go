package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"kiro-go/apikey"
	"kiro-go/logger"
	"kiro-go/providererr"
	"kiro-go/search"
	"net/http"
	"strings"
)

func classifyGoError(err error, requestID, source, endpoint, model, accountID, providerID, providerName string) providererr.InternalError {
	var in providererr.InternalError
	var ke *KiroUpstreamError
	var pe *search.ProviderError
	switch {
	case errors.As(err, &ke):
		in = providererr.FromHTTP(ke.StatusCode, []byte(ke.Body), nil)
		in.Source = "kiro"
		in.Endpoint = ke.Endpoint
	case errors.As(err, &pe):
		var body []byte
		if pe.Err != nil {
			body = []byte(pe.Err.Error())
		}
		status := pe.StatusCode
		if status == 0 {
			switch pe.Kind {
			case search.ErrAuth:
				status = 403
			case search.ErrRateLimit:
				status = 429
			case search.ErrTimeout:
				status = 504
			case search.ErrInvalid:
				status = 400
			default:
				status = 502
			}
		}
		in = providererr.FromHTTP(status, body, nil)
		in.Source = "search"
	case errors.Is(err, errUpstreamTruncatedResponse):
		in = providererr.InternalError{
			Category:  providererr.CategoryError,
			Retryable: true,
			Detail:    "truncated response",
		}
		in.Source = source
	case err != nil:
		in = providererr.FromNetwork(err)
		in.Source = source
	default:
		in.Category = providererr.CategoryInternal
		in.Source = source
	}
	in.RequestID = requestID
	if in.Endpoint == "" {
		in.Endpoint = endpoint
	}
	in.ClientModel = model
	in.EffectiveModel = model
	in.AccountID = accountID
	in.ProviderID = providerID
	in.ProviderName = providerName
	if in.Source == "" {
		in.Source = source
	}
	return in
}

func (h *Handler) persistProviderError(in providererr.InternalError) {
	if h == nil || h.keys == nil || strings.TrimSpace(in.RequestID) == "" {
		return
	}
	pub := in.Public()
	if err := h.keys.PutProviderErrorDetail(apikey.ProviderErrorDetail{
		RequestID:         in.RequestID,
		Attempt:           in.Attempt,
		ProviderID:        in.ProviderID,
		ProviderName:      in.ProviderName,
		ConnectionID:      in.ConnectionID,
		ConnectionName:    in.ConnectionName,
		AccountID:         in.AccountID,
		Endpoint:          in.Endpoint,
		ClientModel:       in.ClientModel,
		EffectiveModel:    in.EffectiveModel,
		UpstreamStatus:    in.UpstreamStatus,
		UpstreamCode:      in.UpstreamCode,
		UpstreamMessage:   in.UpstreamMessage,
		UpstreamRequestID: in.UpstreamRequestID,
		RetryAfter:        in.RetryAfter,
		Category:          string(in.Category),
		PublicCode:        pub.Code,
		Detail:            in.Detail,
		DetailTruncated:   in.DetailTruncated,
		CreatedAt:         in.Timestamp,
	}); err != nil {
		providererr.IncPersistFailed()
		logger.Warnf("[ProviderErr] persist request=%s: %v", in.RequestID, err)
	}
}

func requestIDFromWriter(w http.ResponseWriter) string {
	if ctx := leaseContextFromWriter(w); ctx != nil {
		return requestIDFromContext(ctx)
	}
	return ""
}

func setRequestIDHeader(w http.ResponseWriter, id string) {
	if id != "" && w.Header().Get("X-Request-Id") == "" {
		w.Header().Set("X-Request-Id", id)
	}
}

func (h *Handler) sendPublicClaudeError(w http.ResponseWriter, pub providererr.PublicError) {
	if pub.RequestID == "" {
		pub.RequestID = requestIDFromWriter(w)
	}
	if ctx := leaseContextFromWriter(w); ctx != nil {
		noteAPIKeyPublicError(ctx, pub)
	}
	setRequestIDHeader(w, pub.RequestID)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(pub.HTTPStatus)
	body := map[string]interface{}{
		"type": "error",
		"error": map[string]string{
			"type":    providererr.EnvelopeType(pub.Code, true),
			"message": pub.MessageOrDefault(),
		},
	}
	if pub.RequestID != "" {
		body["request_id"] = pub.RequestID
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (h *Handler) sendPublicOpenAIError(w http.ResponseWriter, pub providererr.PublicError) {
	if pub.RequestID == "" {
		pub.RequestID = requestIDFromWriter(w)
	}
	if ctx := leaseContextFromWriter(w); ctx != nil {
		noteAPIKeyPublicError(ctx, pub)
	}
	setRequestIDHeader(w, pub.RequestID)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(pub.HTTPStatus)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"error": map[string]interface{}{
			"type":       providererr.EnvelopeType(pub.Code, false),
			"message":    pub.MessageOrDefault(),
			"code":       pub.Code,
			"request_id": pub.RequestID,
		},
	})
}

func (h *Handler) sendPublicForwardError(w http.ResponseWriter, isClaude bool, pub providererr.PublicError) {
	if isClaude {
		h.sendPublicClaudeError(w, pub)
		return
	}
	h.sendPublicOpenAIError(w, pub)
}

func noteAPIKeyPublicError(ctx context.Context, pub providererr.PublicError) {
	if leaseFromContext(ctx) == nil {
		return
	}
	noteAPIKeyOutcome(ctx, apikey.CommitInput{
		Outcome:        outcomeForHTTPStatus(pub.HTTPStatus),
		StatusCode:     pub.HTTPStatus,
		ErrorCode:      pub.Code,
		SanitizedError: pub.MessageOrDefault(),
	})
}

func (h *Handler) recordUpstreamFailure(ctx context.Context, endpoint, model, accountID, providerID, providerName string, err error) providererr.PublicError {
	in := classifyGoError(err, requestIDFromContext(ctx), endpoint, endpoint, model, accountID, providerID, providerName)
	h.persistProviderError(in)
	return in.Public()
}

func publicSSEMessage(err error, requestID string, claude bool) (string, providererr.PublicError) {
	in := classifyGoError(err, requestID, "stream", "", "", "", "", "")
	pub := in.Public()
	pub.RequestID = requestID
	d := providererr.DialectOpenAI
	if claude {
		d = providererr.DialectClaude
	}
	return string(providererr.EncodeSSEError(pub, d)), pub
}

// ssePublicFilter rewrites provider error frames on an already-committed stream.
//
// FRAME-BOUND POLICY. The filter's job is two-sided, and the second side is
// easy to get wrong:
//
//   - Error frames (any dialect's shape, including response.failed) are
//     replaced with the public error so upstream internals never reach the
//     client.
//   - LEGITIMATE frames must pass through BYTE-FOR-BYTE, whatever their size.
//     Claude thinking signatures (signature_delta), redacted_thinking blocks,
//     whole tool inputs, Responses' in_progress/output_item.done/completed
//     events and chat tool_calls chunks routinely exceed any sane frame buffer,
//     and they are the only copy the client ever gets.
//
// Frames up to providererr.MaxParseBytes are buffered whole and classified by
// providererr.RewriteSSEFrame. A frame that outgrows the buffer is classified
// from its head instead (classifyOversizedFrame), then handled in one of three
// ways for the rest of its bytes:
//
//   - content: streamed through verbatim (pass mode);
//   - error: replaced with the public error, the rest of the frame discarded
//     up to its terminator (drop mode), and the stream continues as the
//     upstream sends it;
//   - unclassified: same replacement, but the relay ends — the proxy could not
//     tell what it withheld, so nothing after it can be trusted to make sense.
//
// The buffer never holds more than one frame head, so memory stays bounded no
// matter how large a frame grows.
type ssePublicFilter struct {
	dst       io.Writer
	flusher   http.Flusher
	dialect   providererr.Dialect
	pub       providererr.PublicError
	onRewrite func(raw, reason string)
	// onStreamEnd, when set, runs once after a frame that ends the stream
	// (OpenAI [DONE], Claude message_stop, a Responses terminal event, or an
	// error event) has been written.
	onStreamEnd func()
	// dropFrame, when set, withholds a whole buffered frame it matches (the
	// usage chunk the proxy asked for on the client's behalf). Error frames
	// and oversized frames are never offered to it.
	dropFrame func(frame []byte) bool
	buf       []byte
	// mode says what happens to the bytes of an oversized frame still in flight.
	mode sseFrameMode
	// held is the withheld tail ("\n" or "\n\r") of a pass/drop run that may be
	// the first half of the frame terminator; never more than two bytes.
	held []byte
	// passEnds marks the frame in pass mode as a stream-end frame (a giant
	// response.completed, say), so onStreamEnd fires after its terminator.
	passEnds bool
	ended    bool
	aborted  bool
}

type sseFrameMode uint8

const (
	sseFrameBuffer sseFrameMode = iota // inspecting whole frames
	sseFramePass                       // oversized content frame: verbatim
	sseFrameDrop                       // oversized frame already replaced: discard
)

// errUnclassifiedLargeFrame ends a relay whose upstream sent an oversized frame
// the filter could classify neither as content nor as an error. The client has
// already received the public error in the stream's dialect.
var errUnclassifiedLargeFrame = errors.New("unclassified oversized SSE frame")

// reasonUnclassifiedLargeFrame tags the stored record of such a frame so it is
// never mistaken for an error the upstream reported.
const reasonUnclassifiedLargeFrame = "unclassified_large_frame"

func (f *ssePublicFilter) Write(p []byte) (int, error) {
	n := len(p)
	if f.aborted {
		return n, errUnclassifiedLargeFrame
	}
	if f.mode != sseFrameBuffer {
		used, err := f.continueFrame(p)
		if err != nil {
			return n, err
		}
		p = p[used:]
		if len(p) == 0 {
			return n, nil
		}
	}
	f.buf = append(f.buf, p...)
	for {
		end := sseFrameEnd(f.buf)
		if end < 0 {
			if len(f.buf) > providererr.MaxParseBytes {
				return n, f.handleOversized()
			}
			return n, nil
		}
		frame := f.buf[:end]
		f.buf = f.buf[end:]
		out, rewritten := providererr.RewriteSSEFrame(frame, f.pub, f.dialect)
		if rewritten && f.onRewrite != nil {
			f.onRewrite(string(frame), "")
		}
		if !rewritten && f.dropFrame != nil && f.dropFrame(frame) {
			continue
		}
		ends := rewritten || frameEndsStream(frame)
		if err := f.emit(out); err != nil {
			return n, err
		}
		if ends {
			f.markEnded()
		}
	}
}

// handleOversized decides the fate of a frame that outgrew the buffer without a
// terminator, using only its head (everything buffered so far).
func (f *ssePublicFilter) handleOversized() error {
	class, ends := classifyOversizedFrame(f.buf)
	if class == oversizedContent {
		head := f.buf
		f.buf = f.buf[:0]
		f.mode = sseFramePass
		f.passEnds = ends
		f.held = f.held[:0]
		// The head holds no terminator (that is why it is oversized), so this
		// only writes it, withholding a possible first half of the terminator.
		_, err := f.continueFrame(head)
		return err
	}
	reason := ""
	if class == oversizedUnclassified {
		reason = reasonUnclassifiedLargeFrame
	}
	if f.onRewrite != nil {
		f.onRewrite(string(f.buf), reason)
	}
	// The head may end with the first half of its own terminator ("\n" or
	// "\n\r"); keep it, or drop mode would miss a terminator split across
	// reads and swallow the next frame too.
	keep := partialFrameEnd(f.buf)
	f.held = append(f.held[:0], f.buf[len(f.buf)-keep:]...)
	f.buf = f.buf[:0]
	f.mode = sseFrameDrop
	if err := f.emit(providererr.EncodeSSEError(f.pub, f.dialect)); err != nil {
		return err
	}
	f.markEnded()
	if class == oversizedUnclassified {
		f.aborted = true
		return errUnclassifiedLargeFrame
	}
	return nil
}

// continueFrame feeds p to the oversized frame in flight and returns how many
// bytes of p belonged to it. In pass mode the bytes go to the client verbatim;
// in drop mode they are discarded. The EARLIEST terminator ends the frame and
// returns the filter to buffering, so anything after it is inspected as a new
// frame and never rides along inside the passed or dropped one.
func (f *ssePublicFilter) continueFrame(p []byte) (int, error) {
	prev := len(f.held)
	data := p
	if prev > 0 {
		data = append(append(make([]byte, 0, prev+len(p)), f.held...), p...)
	}
	if end := sseFrameEnd(data); end >= 0 {
		pass := f.mode == sseFramePass
		ends := pass && f.passEnds
		f.mode = sseFrameBuffer
		f.held = f.held[:0]
		f.passEnds = false
		if pass {
			if err := f.emit(data[:end]); err != nil {
				return 0, err
			}
		}
		if ends {
			f.markEnded()
		}
		return end - prev, nil
	}
	keep := partialFrameEnd(data)
	if f.mode == sseFramePass {
		if err := f.emit(data[:len(data)-keep]); err != nil {
			return 0, err
		}
	}
	f.held = append(f.held[:0], data[len(data)-keep:]...)
	return len(p), nil
}

func (f *ssePublicFilter) emit(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if _, err := f.dst.Write(b); err != nil {
		return err
	}
	if f.flusher != nil {
		f.flusher.Flush()
	}
	return nil
}

func (f *ssePublicFilter) markEnded() {
	if f.ended {
		return
	}
	f.ended = true
	if f.onStreamEnd != nil {
		f.onStreamEnd()
	}
}

func (f *ssePublicFilter) Close() error {
	switch f.mode {
	case sseFramePass:
		// A passed frame that never saw its terminator (the upstream cut it
		// off): flush the withheld bytes and end the event, so whatever the
		// relay writes next — the truncation error — is parsed as an event of
		// its own instead of being glued onto the broken one.
		f.mode = sseFrameBuffer
		end := []byte("\n\n")
		if len(f.held) > 0 {
			// The withheld "\n" or "\n\r" already starts the terminator.
			end = append(f.held, '\n')
		}
		f.held = nil
		return f.emit(end)
	case sseFrameDrop:
		f.mode = sseFrameBuffer
		f.held = nil
		return nil
	}
	if f.aborted || len(f.buf) == 0 {
		return nil
	}
	out, rewritten := providererr.RewriteSSEFrame(append(f.buf, '\n', '\n'), f.pub, f.dialect)
	if rewritten && f.onRewrite != nil {
		f.onRewrite(string(f.buf), "")
	}
	drop := !rewritten && f.dropFrame != nil && f.dropFrame(f.buf)
	f.buf = f.buf[:0]
	if drop {
		return nil
	}
	return f.emit(out)
}

// sseFrameEnd returns the index just past the first SSE event terminator (a
// blank line) in b, or -1 when b holds none. A blank line is a line feed
// followed by another line feed or by CRLF, which covers LF, CRLF and mixed
// line endings. Bare-CR line endings are not recognized.
func sseFrameEnd(b []byte) int {
	for i := 0; i < len(b); {
		j := bytes.IndexByte(b[i:], '\n')
		if j < 0 {
			return -1
		}
		k := i + j + 1
		if k < len(b) && b[k] == '\n' {
			return k + 1
		}
		if k+1 < len(b) && b[k] == '\r' && b[k+1] == '\n' {
			return k + 2
		}
		i = k
	}
	return -1
}

// partialFrameEnd returns how many trailing bytes of b could be the first half
// of an event terminator that the next write completes: "\n" or "\n\r".
func partialFrameEnd(b []byte) int {
	n := len(b)
	switch {
	case n >= 1 && b[n-1] == '\n':
		return 1
	case n >= 2 && b[n-1] == '\r' && b[n-2] == '\n':
		return 2
	}
	return 0
}

type oversizedClass uint8

const (
	oversizedUnclassified oversizedClass = iota
	oversizedContent
	oversizedError
)

// classifyOversizedFrame classifies a frame that outgrew the buffer from its
// head, with the same rule providererr applies to whole frames
// (providererr.IsErrorEnvelope) evaluated on the root keys the head shows:
//
//   - an error envelope (event "error" or "response.failed"; a root "error"
//     outside a chat chunk or Claude content event; root type error or
//     response.failed) is an error;
//   - otherwise a root "type" or "choices" makes it content — message_start,
//     content_block_* (signatures, redacted_thinking, tool input),
//     message_delta, any response.* event, chat chunks, and event types added
//     later — as does a non-error event name when the payload head decides
//     nothing (the event name already says what the frame is);
//   - anything else is unclassified.
//
// Keys are read with a JSON decoder that skips nested values whole, so text
// inside model output is never mistaken for an envelope key. The one limit is
// inherent to deciding before the frame ends: a deciding key that only appears
// after the first 64 KiB is not seen, and a root "error" whose value runs past
// the head is treated as an error (fail-closed). It also reports whether the
// frame ends the stream, for the heartbeat.
func classifyOversizedFrame(head []byte) (oversizedClass, bool) {
	event, payload := sseHeadFields(head)
	env := scanFrameEnvelope(payload)
	if event == "response.failed" || providererr.IsErrorEnvelope(event, env.hasError, env.hasChoices, env.typ) {
		return oversizedError, true
	}
	if env.typ != "" || env.hasChoices || event != "" {
		return oversizedContent, streamEndName(env.typ) || streamEndName(event)
	}
	return oversizedUnclassified, false
}

// sseHeadFields returns the event name and the first data payload of a frame
// head. The payload runs from the first "data:" value to the end of the head:
// for an oversized frame that is the truncated start of its JSON.
func sseHeadFields(head []byte) (event string, payload []byte) {
	for off := 0; off < len(head); {
		lineEnd, next := len(head), len(head)
		if i := bytes.IndexByte(head[off:], '\n'); i >= 0 {
			lineEnd, next = off+i, off+i+1
		}
		line := head[off:lineEnd]
		if bytes.HasPrefix(line, []byte("data:")) {
			return event, bytes.TrimLeft(head[off+len("data:"):], " ")
		}
		if v, ok := bytes.CutPrefix(line, []byte("event:")); ok {
			event = strings.TrimSpace(string(v))
		}
		off = next
	}
	return event, nil
}

// frameEndsStream reports whether a complete frame ends the stream: OpenAI's
// [DONE] sentinel, or an event/type naming a terminal event. Only the event
// line and the payload's leading "type" are read; no JSON is decoded.
func frameEndsStream(frame []byte) bool {
	event, payload := sseHeadFields(frame)
	if streamEndName(event) {
		return true
	}
	payload = bytes.TrimRight(payload, "\r\n")
	if bytes.Equal(payload, []byte("[DONE]")) {
		return true
	}
	if rest, ok := bytes.CutPrefix(payload, []byte(`{"type":"`)); ok {
		if i := bytes.IndexByte(rest, '"'); i >= 0 {
			return streamEndName(string(rest[:i]))
		}
	}
	return false
}

func streamEndName(name string) bool {
	switch name {
	case "message_stop", "response.completed", "response.failed", "response.incomplete", "error":
		return true
	}
	return false
}
