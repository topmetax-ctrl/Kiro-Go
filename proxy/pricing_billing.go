package proxy

import (
	"encoding/json"
	"errors"
	"net/http"

	"kiro-go/apikey"
	"kiro-go/billing"
	"kiro-go/logger"
	"kiro-go/metrics"
)

// defaultMaxOutputEstimate is the output budget a strict reservation assumes
// when the request does not cap its output (max_tokens, max_completion_tokens
// or max_output_tokens).
const defaultMaxOutputEstimate = 32000

// maxOutputEstimate and maxPromptEstimate bound what a strict reservation
// takes from client-controlled figures. No model generates or reads more than
// this in one request, and the bound keeps the estimate far from int64
// overflow whatever max_tokens says.
const (
	maxOutputEstimate = 1_000_000
	maxPromptEstimate = 10_000_000
)

// initPricing loads the active price book into the handler's catalog. A fresh
// store is seeded with billing.Default() (unpublished) so the administrator has
// a book to review. A store that cannot be read must not stop the proxy from
// serving: the default book is then used from memory, unpublished, and is
// replaced by the first successful save.
func (h *Handler) initPricing() {
	fallback := func(err error) {
		if err != nil {
			logger.Errorf("[Pricing] no saved price book can be loaded; charging from the built-in default in memory (unpublished) until the next save: %v", err)
		}
		def := billing.Default()
		def.Published = false
		h.pricing = billing.NewCatalog(def)
	}
	if h.keys == nil {
		fallback(nil)
		return
	}
	book, ok, err := h.keys.ActivePriceBook()
	if err != nil {
		// The newest version is unreadable (a damaged row, say). Keep charging
		// the administrator's prices from the newest version that still
		// decodes rather than the seed prices.
		older, found, oerr := h.keys.NewestDecodablePriceBook()
		if oerr != nil || !found {
			if oerr != nil {
				err = errors.Join(err, oerr)
			}
			fallback(err)
			return
		}
		logger.Warnf("[Pricing] the newest price book cannot be loaded (%v); using version %d, the newest that decodes", err, older.Version)
		h.pricing = billing.NewCatalog(older)
		return
	}
	if !ok {
		if _, err := h.keys.SavePriceBook(billing.Default(), "system", "initial price book"); err != nil {
			fallback(err)
			return
		}
		if book, ok, err = h.keys.ActivePriceBook(); err != nil || !ok {
			if err == nil {
				err = errors.New("seeded price book not found")
			}
			fallback(err)
			return
		}
		logger.Infof("[Pricing] seeded price book version %d (unpublished)", book.Version)
	}
	h.pricing = billing.NewCatalog(book)
}

// priceBook returns the active book, or nil when pricing is not set up (unit
// tests that build a bare Handler). Callers must treat it as read-only.
func (h *Handler) priceBook() *billing.Book {
	if h == nil {
		return nil
	}
	return h.pricing.Book()
}

// settleCommit decides what a finished request is stored as and what it is
// charged, in that order. It is the one step every commit path runs (the
// lease settle and both direct commits), so the result and the charge are
// decided the same way whatever the protocol or endpoint.
func settleCommit(book *billing.Book, in *apikey.CommitInput) {
	finalizeOutcome(in)
	applyPricing(book, in)
}

// finalizeOutcome turns a delivered answer whose turn the model ended with a
// refusal into OutcomeRefused. A cancel after the refusal arrived counts too:
// the end-of-turn signal reached the gateway before the client left, so the
// model's answer is known. Failed and rejected requests keep their outcome;
// a refusal is not an error, so the stored error fields are cleared.
func finalizeOutcome(in *apikey.CommitInput) {
	if !in.Finish.Refused {
		return
	}
	switch in.Outcome {
	case apikey.OutcomeSuccess, apikey.OutcomeCancelled, "":
		in.Outcome = apikey.OutcomeRefused
		in.ErrorCode = ""
		in.SanitizedError = ""
	}
}

// eventResult is the model result an Activity event shows for an attempt:
// empty when the attempt failed (Ok false), else the result the key history
// stores for the same finish (refused, incomplete or success).
func eventResult(ok bool, f apikey.Finish) string {
	if !ok {
		return ""
	}
	if f.Refused {
		return apikey.OutcomeRefused
	}
	return apikey.ResultFor(apikey.OutcomeSuccess, apikey.SanitizeFinishToken(f.StopReason))
}

// setEventFinish copies an attempt's end of turn onto its Activity event.
func setEventFinish(ev *metrics.Event, f apikey.Finish) {
	ev.Result = eventResult(ev.Ok, f)
	ev.StopReason = apikey.SanitizeFinishToken(f.StopReason)
	if f.Refused {
		ev.RefusalCategory = apikey.SanitizeFinishToken(f.Category)
	}
}

// applyPricing is the single point where a key's charge is decided. It prices
// the request's usage from the book by the model the client asked for (the
// name routes and allowlists match), so a fallback target is billed at the
// requested model's price. Credits become the book's integer charge and
// PriceVersion records which book produced it. A model the book does not list
// is charged 0 credits and left unpriced; a credit-limited key never reaches
// that point because admission refuses it.
//
// Rejected admissions are never charged and are left untouched, as is
// everything when there is no book. Kiro metering credits that the handler
// noted are replaced here, so a key is always charged in price-book credits
// while pool and global stats keep the metering figure.
//
// A refusal the provider's own policy does not bill (billing.RefusalWaived)
// is charged 0 credits. Its usage stays as received and PriceVersion stays
// set, so the waiver is visible and the waived amount can be explained. The
// request still counts against request, token and rate limits.
func applyPricing(book *billing.Book, in *apikey.CommitInput) {
	if book == nil || in == nil || in.Outcome == apikey.OutcomeRejected {
		return
	}
	usage := billing.UsageFromTotals(in.InputTokens, in.OutputTokens, in.CacheReadTokens, in.CacheWriteTokens, in.CacheWrite1hTokens)
	charge, err := book.Quote(in.ClientModel, usage)
	if err != nil {
		in.Credits = 0
		in.PriceVersion = 0
		return
	}
	in.Credits = float64(charge.Credits)
	in.PriceVersion = charge.Version
	if in.Outcome == apikey.OutcomeRefused &&
		billing.RefusalWaived(in.Finish.Protocol, apikey.SanitizeFinishToken(in.Finish.Category), in.OutputTokens) {
		in.Credits = 0
	}
}

// admitBilling applies the price book at admission, right after the model
// allowlist check. It returns true when it refused the request and wrote the
// response. A refusal is recorded as a rejected outcome that consumes no quota.
//
//   - A credit-limited key asking for a model the book does not price gets
//     403 model_not_priced: it could not be charged for it.
//   - A strict key with a credit or token limit reserves the request's worst
//     case (every prompt token at the dearest prompt weight plus the whole
//     output budget). When the remaining balance cannot cover it the request
//     gets 429 insufficient_quota. A successful reservation is recorded on
//     the lease, so settle releases it whatever happens next.
//
// promptTokens and maxOutput are evaluated only when needed. promptTokens is
// also kept on the lease (computed at most once) for paths that must estimate
// usage the upstream did not report.
func (h *Handler) admitBilling(w http.ResponseWriter, r *http.Request, endpoint, model string, stream bool, promptTokens func() int, maxOutput func() int64) bool {
	ctx := r.Context()
	setLeasePromptEstimate(ctx, promptTokens)
	book := h.priceBook()
	// The request is priced at settle by the book it was admitted under, so a
	// save while it runs changes neither its price nor its recorded version.
	setLeaseBook(ctx, book)
	q := apiKeyQuotaFromContext(ctx)
	if q == nil || book == nil {
		return false
	}
	if q.CreditLimit > 0 {
		if _, ok := book.Lookup(model); !ok {
			noteAPIKeyMeta(ctx, endpoint, model, "", stream)
			h.sendAdmissionError(w, endpoint, http.StatusForbidden, "permission_error", apikey.ModelNotPricedMessage(model))
			return true
		}
	}
	if !q.Strict || (q.CreditLimit <= 0 && q.TokenLimit <= 0) || h.keys == nil || leaseFromContext(ctx) == nil {
		return false
	}

	prompt := int64(leasePromptEstimate(ctx))
	if prompt < 0 {
		prompt = 0
	}
	if prompt > maxPromptEstimate {
		prompt = maxPromptEstimate
	}
	out := int64(0)
	if maxOutput != nil {
		out = maxOutput()
	}
	if out <= 0 {
		out = defaultMaxOutputEstimate
	}
	if out > maxOutputEstimate {
		out = maxOutputEstimate
	}
	var credits, tokens int64
	if q.CreditLimit > 0 {
		if c, err := book.Estimate(model, prompt, out); err == nil {
			credits = c.Credits
		}
	}
	if q.TokenLimit > 0 {
		tokens = prompt + out
	}
	held, err := h.keys.Reserve(apiKeyIDFromContext(ctx), leaseReservation(ctx), credits, tokens)
	if err == nil {
		setLeaseReservation(ctx, held)
		return false
	}

	status, errType, code := http.StatusServiceUnavailable, "api_error", apikey.ErrorInternal
	msg := "The API key quota check is temporarily unavailable. Try again shortly."
	var iq *apikey.InsufficientQuotaError
	var ae *apikey.AuthError
	switch {
	case errors.As(err, &iq):
		status, errType, code = http.StatusTooManyRequests, "rate_limit_error", apikey.ErrorInsufficientQuota
		msg = apikey.InsufficientQuotaMessage(iq.Kind, iq.Needed, iq.Remaining)
		apikey.IncQuotaReject(iq.Kind)
	case errors.As(err, &ae):
		status, errType, code, msg = ae.Status, ae.Code, ae.Machine, ae.Message
		if code == apikey.ErrorTokenQuota {
			apikey.IncQuotaReject("tokens")
		} else {
			apikey.IncQuotaReject("credits")
		}
	default:
		logger.Warnf("[Pricing] strict reservation failed for key %s request=%s: %v",
			apiKeyIDFromContext(ctx), requestIDFromContext(ctx), err)
	}
	noteAPIKeyMeta(ctx, endpoint, model, "", stream)
	h.sendAdmissionError(w, endpoint, status, errType, msg)
	// The error renderer classifies by HTTP status (429 would count as a
	// failed, quota-consuming request). The request never executed.
	noteAPIKeyOutcome(ctx, apikey.CommitInput{
		Outcome:        apikey.OutcomeRejected,
		StatusCode:     status,
		ErrorCode:      code,
		SanitizedError: msg,
	})
	return true
}

func (h *Handler) sendAdmissionError(w http.ResponseWriter, endpoint string, status int, errType, msg string) {
	if endpoint == "claude" {
		h.sendClaudeError(w, status, errType, msg)
	} else {
		h.sendOpenAIError(w, status, errType, msg)
	}
}

// openAIMaxOutput is the output cap of a chat completions request: max_tokens,
// else max_completion_tokens (read from the raw body; the parsed request does
// not carry it), else 0.
func openAIMaxOutput(body []byte, req *OpenAIRequest) int64 {
	if req != nil && req.MaxTokens > 0 {
		return int64(req.MaxTokens)
	}
	var caps struct {
		MaxCompletionTokens int64 `json:"max_completion_tokens"`
	}
	if json.Unmarshal(body, &caps) == nil && caps.MaxCompletionTokens > 0 {
		return caps.MaxCompletionTokens
	}
	return 0
}

// estimateResponsesPromptTokens estimates the prompt a Responses request sends
// in its own body (instructions, input items, tools). History pulled in by
// previous_response_id is not counted: it is loaded later and the estimate
// only bounds what admission can see.
func estimateResponsesPromptTokens(req *ResponsesRequest) int {
	if req == nil {
		return 0
	}
	msgs, err := parseResponsesInput(req.Input)
	if err != nil {
		return estimateApproxTokens(string(req.Input)) + estimateApproxTokens(req.Instructions)
	}
	return estimateOpenAIRequestInputTokens(&OpenAIRequest{Messages: msgs, Tools: req.Tools}) +
		estimateApproxTokens(req.Instructions)
}
