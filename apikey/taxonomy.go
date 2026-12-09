package apikey

import (
	"strconv"
	"strings"
)

// Public error codes persisted on request_events.error_code and exposed on
// portal/admin events. Internal provider/account identifiers never appear here.
const (
	ErrorValidation           = "validation_error"
	ErrorAuthenticationFailed = "authentication_failed"
	ErrorAPIKeyDisabled       = "api_key_disabled"
	ErrorAPIKeyExpired        = "api_key_expired"
	ErrorModelNotAllowed      = "model_not_allowed"
	ErrorModelNotPriced       = "model_not_priced"
	ErrorInsufficientQuota    = "insufficient_quota"
	ErrorRequestQuota         = "request_quota_exceeded"
	ErrorTokenQuota           = "token_quota_exceeded"
	ErrorCreditQuota          = "credit_quota_exceeded"
	ErrorNoAvailableAccounts  = "no_available_accounts"
	ErrorProviderRateLimited  = "provider_rate_limited"
	ErrorProviderError        = "provider_error"
	ErrorProviderTimeout      = "provider_timeout"
	ErrorProviderUnavailable  = "provider_unavailable"
	ErrorProviderRejected     = "provider_rejected"
	ErrorClientCancelled      = "client_cancelled"
	ErrorServerTimeout        = "server_timeout"
	ErrorInternal             = "internal_error"
	ErrorUnsettledReservation = "unsettled_reservation"
)

var knownErrorCodes = map[string]struct{}{
	ErrorValidation:           {},
	ErrorAuthenticationFailed: {},
	ErrorAPIKeyDisabled:       {},
	ErrorAPIKeyExpired:        {},
	ErrorModelNotAllowed:      {},
	ErrorModelNotPriced:       {},
	ErrorInsufficientQuota:    {},
	ErrorRequestQuota:         {},
	ErrorTokenQuota:           {},
	ErrorCreditQuota:          {},
	ErrorNoAvailableAccounts:  {},
	ErrorProviderRateLimited:  {},
	ErrorProviderError:        {},
	ErrorProviderTimeout:      {},
	ErrorProviderUnavailable:  {},
	ErrorProviderRejected:     {},
	ErrorClientCancelled:      {},
	ErrorServerTimeout:        {},
	ErrorInternal:             {},
	ErrorUnsettledReservation: {},
}

// ModelNotAllowedPhrase is the fixed, lower-cased part of the client message for
// a model the key may not call. ClassifyPublicError keys on it, so the proxy
// must build its message with ModelNotAllowedMessage.
const ModelNotAllowedPhrase = "is not enabled for this api key"

// ModelNotAllowedMessage is the client-facing text for a model outside the key's
// list. It tells the caller the fix is on the administrator's side.
func ModelNotAllowedMessage(model string) string {
	return "Model \"" + strings.TrimSpace(model) + "\" is not enabled for this API key. " +
		"Ask the administrator to grant this key access to it."
}

// ModelNotPricedPhrase is the fixed, lower-cased part of the client message for
// a credit-limited key calling a model the price book does not list.
// ClassifyPublicError keys on it, so the proxy must build its message with
// ModelNotPricedMessage.
const ModelNotPricedPhrase = "has no price yet, so this credit-limited key cannot use it"

// ModelNotPricedMessage is the client-facing text for a model without a price.
// A credit-limited key cannot be charged for it, so the call is refused.
func ModelNotPricedMessage(model string) string {
	return "Model \"" + strings.TrimSpace(model) + "\" has no price yet, so this credit-limited key cannot use it. " +
		"Ask the administrator to add it to the price list."
}

// InsufficientQuotaPhrase is the fixed, lower-cased part of the client message
// for a strict key whose remaining balance cannot cover a request.
const InsufficientQuotaPhrase = "but the key has"

// InsufficientQuotaMessage is the client-facing text for a strict key that
// cannot cover a request's worst-case cost. kind is "credits" or "tokens".
func InsufficientQuotaMessage(kind string, needed, remaining int64) string {
	if kind != "tokens" {
		kind = "credits"
	}
	if remaining < 0 {
		remaining = 0
	}
	return "This request may cost up to " + strconv.FormatInt(needed, 10) + " " + kind +
		" but the key has " + strconv.FormatInt(remaining, 10) + " left."
}

func KnownErrorCode(code string) bool {
	_, ok := knownErrorCodes[code]
	return ok
}

// ClassifyPublicError maps an HTTP status plus a client-facing type/message
// onto the public taxonomy. Messages are matched on sanitized text only.
func ClassifyPublicError(status int, errType, message string) string {
	msg := strings.ToLower(strings.TrimSpace(message))
	typ := strings.ToLower(strings.TrimSpace(errType))

	switch {
	// First: the message quotes the model name, which may itself contain a word
	// the cases below look for ("disabled", "expired").
	case strings.Contains(msg, ModelNotAllowedPhrase):
		return ErrorModelNotAllowed
	case strings.Contains(msg, ModelNotPricedPhrase):
		return ErrorModelNotPriced
	case strings.Contains(msg, InsufficientQuotaPhrase):
		return ErrorInsufficientQuota
	case strings.Contains(msg, "no available account"):
		return ErrorNoAvailableAccounts
	case strings.Contains(msg, "token limit"):
		return ErrorTokenQuota
	case strings.Contains(msg, "credit limit"):
		return ErrorCreditQuota
	case strings.Contains(msg, "request limit"):
		return ErrorRequestQuota
	case strings.Contains(msg, "disabled"):
		return ErrorAPIKeyDisabled
	case strings.Contains(msg, "expired"):
		return ErrorAPIKeyExpired
	}

	if status == 401 || typ == "authentication_error" {
		return ErrorAuthenticationFailed
	}
	if status == 499 || typ == "canceled" || typ == "quota" || typ == "overage" || strings.Contains(msg, "cancel") {
		if typ == "quota" || typ == "overage" {
			return ErrorProviderRateLimited
		}
		return ErrorClientCancelled
	}
	if status == 408 {
		return ErrorServerTimeout
	}
	if status == 429 {
		return ErrorProviderRateLimited
	}
	if typ == "invalid_request_error" || status == 400 || status == 404 || status == 422 {
		return ErrorValidation
	}
	if status == 504 || strings.Contains(msg, "timeout") || strings.Contains(typ, "timeout") {
		return ErrorProviderTimeout
	}
	if status == 503 {
		return ErrorProviderUnavailable
	}
	if status >= 500 {
		return ErrorProviderError
	}
	if status >= 400 && status < 500 {
		return ErrorValidation
	}
	return ErrorInternal
}

// TokenCreditEnforcementFor reports how a key's token and credit limits are
// applied: "strict" (reserved at admission) or "soft".
func TokenCreditEnforcementFor(mode string) string {
	if mode == EnforceStrict {
		return EnforceStrict
	}
	return EnforceSoft
}

// V1RequestEnforcement is exact reservation when a request limit is set.
const V1RequestEnforcementReserved = "reserved"
const V1RequestEnforcementNone = "none"

func RequestEnforcementFor(requestLimit int64) string {
	if requestLimit > 0 {
		return V1RequestEnforcementReserved
	}
	return V1RequestEnforcementNone
}
