package proxy

import (
	"context"
	"kiro-go/apikey"
	"kiro-go/billing"
	"kiro-go/config"
	"kiro-go/logger"
	"net/http"
	"sync"
	"time"
)

// apiKeyLease is the single reservation lifecycle for one inference request.
//
// Invariant: every successful Authenticate(..., reserve=true) that binds a
// lease produces exactly one terminal Commit, even if the handler returns
// early, the client disconnects, or the process panics (defer still runs).
//
// Outcome (success/failed/cancelled/rejected) is independent of resource
// consumption. Handlers Note an outcome and may separately Note usage;
// settle() is the only Commit writer.
type apiKeyLease struct {
	keyID    string
	endpoint string
	start    time.Time

	mu      sync.Mutex
	noted   bool
	settled bool
	input   apikey.CommitInput

	// held is everything this request reserved: the request slot taken at
	// authentication and any strict-mode credits and tokens, all on the row of
	// the period it was admitted in. settle passes it to Commit, which
	// releases exactly that whatever the outcome, including panic, client
	// cancel and failover.
	held apikey.Reservation
	// promptEstimate is the request body's estimated prompt size, set at
	// admission and computed at most once, on first use.
	promptEstimate func() int
	// book is the price book active when the request was admitted. Settle
	// prices with it, so a save while the request runs neither reprices it
	// nor leaves it unpriced. Nil when admission never ran; settle then uses
	// the active book.
	book *billing.Book
}

type apiKeyLeaseContextKey struct{}

// serveInference authenticates, binds a reservation lease, and guarantees
// settlement when the handler returns. Used for /v1/messages, /chat/completions
// and /responses — the only paths that reserve a request slot.
func (h *Handler) serveInference(
	w http.ResponseWriter,
	r *http.Request,
	endpoint string,
	authenticate func(http.ResponseWriter, *http.Request) *http.Request,
	handle func(http.ResponseWriter, *http.Request),
) {
	ar := authenticate(w, r)
	if ar == nil {
		return
	}
	// Authenticated: allow a slow body upload. Done before wrapLeaseWriter so the
	// controller reaches the server's own ResponseWriter.
	extendBodyReadDeadline(w, inferenceBodyReadTimeout)
	// This is the logical request boundary, shared by all three inference
	// endpoints, so it is where the one generated session identity a request may
	// use is attached. Attaching is free: the value is minted only if managed
	// issuance or some provider's missing-session policy actually asks for it, and
	// then exactly once for every attempt, failover and tool round beneath this
	// call.
	//
	// w.Header() is captured here so a managed session can be published before the
	// handler runs — leaseResponseWriter does not override Header(), so this is the
	// same map every writer beneath sees, and no status line or body byte has been
	// written yet. Being after authenticate() is also the auth boundary: a request
	// that failed authentication returned above and is never offered a token.
	ar = withRequestGeneratedSession(ar, w.Header(), config.GetManagedSessionsEnabled())
	ar = h.bindAPIKeyLease(ar, endpoint)
	w = wrapLeaseWriter(w, ar.Context())
	defer h.settleAPIKeyLease(ar.Context())
	defer func() {
		if rec := recover(); rec != nil {
			noteAPIKeyOutcome(ar.Context(), apikey.CommitInput{
				Outcome:        apikey.OutcomeFailed,
				StatusCode:     http.StatusInternalServerError,
				ErrorCode:      apikey.ErrorInternal,
				SanitizedError: "internal error",
			})
			panic(rec)
		}
	}()
	handle(w, ar)
}

func (h *Handler) bindAPIKeyLease(r *http.Request, endpoint string) *http.Request {
	if h.keys == nil || !shouldReserveRequest(r) {
		return r
	}
	id := apiKeyIDFromContext(r.Context())
	if id == "" {
		return r
	}
	lease := &apiKeyLease{
		keyID:    id,
		endpoint: endpoint,
		start:    time.Now(),
	}
	if a := apiKeyAdmissionFromContext(r.Context()); a != nil {
		lease.held = a.held
	}
	return r.WithContext(context.WithValue(r.Context(), apiKeyLeaseContextKey{}, lease))
}

func leaseFromContext(ctx context.Context) *apiKeyLease {
	if ctx == nil {
		return nil
	}
	l, _ := ctx.Value(apiKeyLeaseContextKey{}).(*apiKeyLease)
	return l
}

// noteAPIKeyOutcome records the terminal classification for a leased request.
// Success is sticky: a later failure note cannot overwrite a committed-to-client
// success. Usage fields merge monotonically so a later observe cannot drop
// tokens. Notes after settle are ignored.
func noteAPIKeyOutcome(ctx context.Context, in apikey.CommitInput) bool {
	l := leaseFromContext(ctx)
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.settled {
		return true
	}
	if in.RequestID == "" {
		in.RequestID = requestIDFromContext(ctx)
	}
	if in.Endpoint == "" {
		in.Endpoint = l.endpoint
	}
	if l.noted && l.input.Outcome == apikey.OutcomeSuccess {
		mergeCommitUsage(&l.input, in)
		return true
	}
	prev := l.input
	mergeCommitInput(&prev, in)
	if in.Outcome != "" {
		prev.Outcome = in.Outcome
		l.noted = true
	}
	l.input = prev
	return true
}

// noteAPIKeyMeta fills request identity fields without changing outcome.
func noteAPIKeyMeta(ctx context.Context, endpoint, clientModel, effectiveModel string, stream bool) {
	if leaseFromContext(ctx) == nil {
		return
	}
	in := apikey.CommitInput{
		Endpoint:       endpoint,
		ClientModel:    clientModel,
		EffectiveModel: effectiveModel,
		Stream:         stream,
	}
	l := leaseFromContext(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.settled {
		return
	}
	if in.Endpoint == "" {
		in.Endpoint = l.endpoint
	}
	mergeCommitInput(&l.input, in)
	if !l.noted {
		// Meta alone is not a terminal Note; settle still requires an outcome.
	}
}

// noteAPIKeyUsage merges known resource consumption without forcing an outcome.
func noteAPIKeyUsage(ctx context.Context, inputTokens, outputTokens int64, credits float64, source string, estimated bool) {
	if leaseFromContext(ctx) == nil {
		return
	}
	noteAPIKeyOutcome(ctx, apikey.CommitInput{
		InputTokens:    inputTokens,
		OutputTokens:   outputTokens,
		Credits:        credits,
		UsageSource:    source,
		UsageEstimated: estimated,
	})
}

// noteAPIKeyCache records the prompt-cache figures the upstream reported for
// this request (nil = not reported), so the key's history can show what the
// cache served and the price book can weight them. They are part of the input
// already noted, never added to it. write1h is the one-hour part of write.
func noteAPIKeyCache(ctx context.Context, read, write, write1h *int64) {
	if leaseFromContext(ctx) == nil || (read == nil && write == nil && write1h == nil) {
		return
	}
	noteAPIKeyOutcome(ctx, apikey.CommitInput{CacheReadTokens: read, CacheWriteTokens: write, CacheWrite1hTokens: write1h})
}

// leaseReservation returns what the request currently holds.
func leaseReservation(ctx context.Context) apikey.Reservation {
	l := leaseFromContext(ctx)
	if l == nil {
		return apikey.Reservation{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held
}

// setLeaseReservation records the request's updated reservation (what Reserve
// returned) so settle releases all of it.
func setLeaseReservation(ctx context.Context, held apikey.Reservation) {
	l := leaseFromContext(ctx)
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held = held
}

// setLeaseBook records the price book the request was admitted under. The
// book is immutable once published, so holding the pointer is safe.
func setLeaseBook(ctx context.Context, book *billing.Book) {
	l := leaseFromContext(ctx)
	if l == nil || book == nil {
		return
	}
	l.mu.Lock()
	l.book = book
	l.mu.Unlock()
}

// setLeasePromptEstimate attaches a lazily computed prompt estimate to the
// request. The estimate runs at most once, and only if something asks for it.
func setLeasePromptEstimate(ctx context.Context, estimate func() int) {
	l := leaseFromContext(ctx)
	if l == nil || estimate == nil {
		return
	}
	var once sync.Once
	var n int
	memo := func() int {
		once.Do(func() { n = estimate() })
		return n
	}
	l.mu.Lock()
	l.promptEstimate = memo
	l.mu.Unlock()
}

// leasePromptEstimate returns the request's estimated prompt tokens, or 0 when
// the request has no lease or no estimate.
func leasePromptEstimate(ctx context.Context) int {
	l := leaseFromContext(ctx)
	if l == nil {
		return 0
	}
	l.mu.Lock()
	f := l.promptEstimate
	l.mu.Unlock()
	if f == nil {
		return 0
	}
	return f()
}

// noteAPIKeyHTTPStatus maps an HTTP error that escaped after Reserve onto an
// outcome. 503 (no accounts) and ordinary 4xx never consume request quota so
// repeated failures cannot fake-exhaust the key. 5xx / 429 consume as failed.
func noteAPIKeyHTTPStatus(ctx context.Context, status int, errType, message string) {
	if leaseFromContext(ctx) == nil {
		return
	}
	in := apikey.CommitInput{
		Outcome:        outcomeForHTTPStatus(status),
		StatusCode:     status,
		ErrorCode:      apikey.ClassifyPublicError(status, errType, message),
		SanitizedError: message,
	}
	noteAPIKeyOutcome(ctx, in)
}

func outcomeForHTTPStatus(status int) string {
	switch {
	case status == 499 || status == http.StatusRequestTimeout:
		return apikey.OutcomeCancelled
	case status == http.StatusServiceUnavailable:
		return apikey.OutcomeRejected
	case status == http.StatusTooManyRequests:
		return apikey.OutcomeFailed
	case status >= 400 && status < 500:
		return apikey.OutcomeRejected
	default:
		return apikey.OutcomeFailed
	}
}

func mergeCommitInput(dst *apikey.CommitInput, src apikey.CommitInput) {
	if src.RequestID != "" {
		dst.RequestID = src.RequestID
	}
	if src.Endpoint != "" {
		dst.Endpoint = src.Endpoint
	}
	if src.ClientModel != "" {
		dst.ClientModel = src.ClientModel
	}
	if src.EffectiveModel != "" {
		dst.EffectiveModel = src.EffectiveModel
	}
	if src.StatusCode != 0 {
		dst.StatusCode = src.StatusCode
	}
	if src.LatencyMs != 0 {
		dst.LatencyMs = src.LatencyMs
	}
	if src.TTFBKnown && !dst.TTFBKnown {
		dst.TTFBMs = src.TTFBMs
		dst.TTFBKnown = true
	}
	if src.Stream {
		dst.Stream = true
	}
	if src.ErrorCode != "" {
		dst.ErrorCode = src.ErrorCode
	}
	if src.SanitizedError != "" {
		dst.SanitizedError = src.SanitizedError
	}
	mergeCommitUsage(dst, src)
}

func mergeCommitUsage(dst *apikey.CommitInput, src apikey.CommitInput) {
	if src.InputTokens > dst.InputTokens {
		dst.InputTokens = src.InputTokens
	}
	if src.OutputTokens > dst.OutputTokens {
		dst.OutputTokens = src.OutputTokens
	}
	if src.Credits > dst.Credits {
		dst.Credits = src.Credits
	}
	if src.UsageSource != "" {
		dst.UsageSource = preferUsageSource(dst.UsageSource, src.UsageSource)
	}
	if src.UsageEstimated {
		dst.UsageEstimated = true
	}
	if dst.UsageSource == apikey.UsageSourceUpstream && src.UsageSource == apikey.UsageSourceUpstream {
		dst.UsageEstimated = src.UsageEstimated && dst.UsageEstimated
	}
	dst.CacheReadTokens = maxInt64Ptr(dst.CacheReadTokens, src.CacheReadTokens)
	dst.CacheWriteTokens = maxInt64Ptr(dst.CacheWriteTokens, src.CacheWriteTokens)
	dst.CacheWrite1hTokens = maxInt64Ptr(dst.CacheWrite1hTokens, src.CacheWrite1hTokens)
	// The end-of-turn signal merges like usage: a later note (a sticky
	// success merging in its finish) fills it, and a refusal is never undone.
	mergeFinish(&dst.Finish, src.Finish)
}

// noteAPIKeyFinish records how the model ended the request's turn, without
// changing its outcome. Settlement reads it to store the model result.
func noteAPIKeyFinish(ctx context.Context, f apikey.Finish) {
	if !f.Known() || leaseFromContext(ctx) == nil {
		return
	}
	noteAPIKeyOutcome(ctx, apikey.CommitInput{Finish: f})
}

// maxInt64Ptr keeps the larger reported figure, like the token totals above;
// a reported figure always beats an unreported one.
func maxInt64Ptr(cur, next *int64) *int64 {
	if next == nil {
		return cur
	}
	if cur == nil || *next > *cur {
		v := *next
		return &v
	}
	return cur
}

func preferUsageSource(cur, next string) string {
	rank := map[string]int{
		"":                               0,
		apikey.UsageSourceNone:           1,
		apikey.UsageSourceEstimator:      2,
		apikey.UsageSourceStreamObserved: 3,
		apikey.UsageSourceMetering:       4,
		apikey.UsageSourceUpstream:       5,
	}
	if rank[next] >= rank[cur] {
		return next
	}
	return cur
}

func (h *Handler) settleAPIKeyLease(ctx context.Context) {
	l := leaseFromContext(ctx)
	if l == nil || h.keys == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.settled {
		return
	}
	l.settled = true
	in := l.input
	if !l.noted {
		if ctx != nil && ctx.Err() != nil {
			in.Outcome = apikey.OutcomeCancelled
			in.StatusCode = 499
			in.ErrorCode = apikey.ErrorClientCancelled
			in.SanitizedError = "client canceled"
		} else {
			in.Outcome = apikey.OutcomeRejected
			in.ErrorCode = apikey.ErrorUnsettledReservation
			in.SanitizedError = "request ended without an explicit outcome"
			apikey.IncUnsettledReservation()
			logger.Warnf("[ApiKey] unsettled_reservation key=%s request=%s — handler forgot Note()",
				l.keyID, requestIDFromContext(ctx))
		}
	}
	if in.RequestID == "" {
		in.RequestID = requestIDFromContext(ctx)
	}
	if in.Endpoint == "" {
		in.Endpoint = l.endpoint
	}
	if in.LatencyMs == 0 && !l.start.IsZero() {
		in.LatencyMs = time.Since(l.start).Milliseconds()
	}
	in.Reservation = l.held
	book := l.book
	if book == nil {
		book = h.priceBook()
	}
	settleCommit(book, &in)
	if err := h.keys.Commit(l.keyID, in); err != nil {
		logger.Warnf("[ApiKey] settle %s for key %s: %v", in.Outcome, l.keyID, err)
	}
}

// leaseResponseWriter carries the lease context so sendClaudeError / sendOpenAIError
// can Note without threading context through every renderer signature.
type leaseResponseWriter struct {
	http.ResponseWriter
	ctx context.Context
}

func wrapLeaseWriter(w http.ResponseWriter, ctx context.Context) http.ResponseWriter {
	if findLeaseWriter(w) != nil {
		return w
	}
	if ctx == nil {
		return w
	}
	return &leaseResponseWriter{ResponseWriter: w, ctx: ctx}
}

func (w *leaseResponseWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		noteAPIKeyTTFB(w.ctx)
	}
	return w.ResponseWriter.Write(p)
}

// noteAPIKeyTTFB records time from lease start to first client output.
// 0 ms is a valid measurement and is stored as known.
func noteAPIKeyTTFB(ctx context.Context) {
	l := leaseFromContext(ctx)
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.settled || l.input.TTFBKnown {
		return
	}
	l.input.TTFBMs = time.Since(l.start).Milliseconds()
	l.input.TTFBKnown = true
}

func (w *leaseResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *leaseResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func leaseContextFromWriter(w http.ResponseWriter) context.Context {
	if lw := findLeaseWriter(w); lw != nil {
		return lw.ctx
	}
	return nil
}

// findLeaseWriter returns the lease writer in w's wrapper chain, looking through
// writers that expose Unwrap (such as the SSE heartbeat writer), or nil.
func findLeaseWriter(w http.ResponseWriter) *leaseResponseWriter {
	for w != nil {
		if lw, ok := w.(*leaseResponseWriter); ok {
			return lw
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = u.Unwrap()
	}
	return nil
}
