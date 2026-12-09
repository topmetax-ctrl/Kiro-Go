package apikey

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Sentinel errors for repository / service control flow.
var (
	ErrNotFound     = errors.New("api key not found")
	ErrDuplicate    = errors.New("api key already exists")
	ErrEmptySecret  = errors.New("api key value must not be empty")
	ErrInvalidInput = errors.New("invalid input")
	ErrSession      = errors.New("portal session expired")
	ErrPortalToken  = errors.New("invalid portal token")
	ErrUnavailable  = errors.New("api key store unavailable")
	ErrBatchCount   = errors.New("batch count must be between 1 and 100")
)

// Model group errors. ErrModelGroupInUse and ErrWouldUnrestrict are wrapped by
// typed errors that carry the details the admin API reports.
var (
	ErrModelGroupNotFound  = errors.New("model group not found")
	ErrModelGroupNameTaken = errors.New("a model group with this name already exists")
	ErrModelGroupInUse     = errors.New("model group is in use")
	ErrWouldUnrestrict     = errors.New("change would leave a key with access to every model")
)

// ModelGroupInUseError refuses deleting a group that keys still hold.
type ModelGroupInUseError struct {
	KeyCount int
}

func (e *ModelGroupInUseError) Error() string {
	return fmt.Sprintf("model group is used by %d API key(s); remove it from them first", e.KeyCount)
}

func (e *ModelGroupInUseError) Unwrap() error { return ErrModelGroupInUse }

// WouldUnrestrictError refuses a bulk assignment that would leave restricted
// keys with no group and no individually allowed model, which means every
// model. KeyIDs lists those keys.
type WouldUnrestrictError struct {
	KeyIDs []string
}

func (e *WouldUnrestrictError) Error() string {
	return fmt.Sprintf("%d API key(s) would be left with no model group and no extra model, which allows every model", len(e.KeyIDs))
}

func (e *WouldUnrestrictError) Unwrap() error { return ErrWouldUnrestrict }

// UnknownKeysError refuses a bulk assignment naming keys that no longer exist,
// typically deleted elsewhere after they were selected. KeyIDs lists them so
// the caller can drop them and retry. It wraps ErrInvalidInput.
type UnknownKeysError struct {
	KeyIDs []string
}

func (e *UnknownKeysError) Error() string {
	return fmt.Sprintf("%d selected API key(s) no longer exist", len(e.KeyIDs))
}

func (e *UnknownKeysError) Unwrap() error { return ErrInvalidInput }

// LimitError refuses a token, credit or request limit outside 0..MaxLimit, or
// a credit limit that is not a finite number. Field names the request field
// (tokenLimit, creditLimit or requestLimit). It wraps ErrInvalidInput.
type LimitError struct {
	Field string
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("%s must be a number from 0 to 1e15 (0 means no limit)", e.Field)
}

func (e *LimitError) Unwrap() error { return ErrInvalidInput }

// ConflictError refuses an update whose expected values no longer match the
// stored key: it changed since the caller loaded it. Fields lists the
// differing fields in a fixed order. Nothing was written.
type ConflictError struct {
	Fields []string
}

func (e *ConflictError) Error() string {
	return "the API key was changed since it was loaded: " + strings.Join(e.Fields, ", ")
}

// AdminError is an admin write refused for a reason the admin API reports
// with a machine code. Status is the HTTP status to answer with.
type AdminError struct {
	Status  int
	Code    string
	Message string
}

func (e *AdminError) Error() string { return e.Message }

// AuthError is returned by Authenticate / OpenSession. Status and Code match
// the existing /v1 Claude and OpenAI envelopes.
type AuthError struct {
	Status  int
	Code    string
	Machine string
	Message string
}

func (e *AuthError) Error() string { return e.Message }

func errInvalidKey() *AuthError {
	return &AuthError{Status: http.StatusUnauthorized, Code: "authentication_error", Machine: "invalid_api_key", Message: "Invalid or missing API key"}
}

func errDisabled() *AuthError {
	return &AuthError{Status: http.StatusUnauthorized, Code: "authentication_error", Machine: "api_key_disabled", Message: "API key disabled"}
}

func errExpired() *AuthError {
	return &AuthError{Status: http.StatusUnauthorized, Code: "authentication_error", Machine: "api_key_expired", Message: "API key expired"}
}

func errTokenQuota() *AuthError {
	return &AuthError{Status: http.StatusTooManyRequests, Code: "rate_limit_error", Machine: "token_quota_exceeded", Message: "token limit exceeded"}
}

func errCreditQuota() *AuthError {
	return &AuthError{Status: http.StatusTooManyRequests, Code: "rate_limit_error", Machine: "credit_quota_exceeded", Message: "credit limit exceeded"}
}

func errRequestQuota() *AuthError {
	return &AuthError{Status: http.StatusTooManyRequests, Code: "rate_limit_error", Machine: "request_quota_exceeded", Message: "request limit exceeded"}
}

// InsufficientQuotaError is returned by Reserve when a strict key's remaining
// balance cannot cover a request's worst-case cost. Kind is "credits" or
// "tokens"; Needed is what the request may cost and Remaining what is left
// after other in-flight reservations.
type InsufficientQuotaError struct {
	Kind      string
	Needed    int64
	Remaining int64
}

func (e *InsufficientQuotaError) Error() string {
	return InsufficientQuotaMessage(e.Kind, e.Needed, e.Remaining)
}

const noKeysConfiguredMessage = "API key authentication is required but no keys are configured"

func errNoKeysConfigured() *AuthError {
	return &AuthError{Status: http.StatusUnauthorized, Code: "authentication_error", Machine: "invalid_api_key", Message: noKeysConfiguredMessage}
}

// IsNoKeysConfigured reports whether err means the store holds no keys at all,
// as opposed to rejecting the presented one. A caller with another key source
// for an empty store (the single legacy key) falls back to it.
func IsNoKeysConfigured(err error) bool {
	var ae *AuthError
	return errors.As(err, &ae) && ae.Message == noKeysConfiguredMessage
}

// ErrNegativeReservation is returned by Reserve for a negative amount: a
// caller whose estimate went negative has a bug, and treating it as zero
// would admit the request with nothing held.
var ErrNegativeReservation = errors.New("apikey: negative reservation amount")

// QueryError is a 4xx portal data-plane error. It is never used as an
// authentication failure.
type QueryError struct {
	Status  int
	Code    string
	Message string
}

func (e *QueryError) Error() string { return e.Message }

func errInvalidRange(msg string) *QueryError {
	return &QueryError{Status: http.StatusBadRequest, Code: "invalid_range", Message: msg}
}

func errRangeTooLarge(msg string) *QueryError {
	return &QueryError{Status: http.StatusBadRequest, Code: "range_too_large", Message: msg}
}

func errInvalidCursor(msg string) *QueryError {
	return &QueryError{Status: http.StatusBadRequest, Code: "invalid_cursor", Message: msg}
}

func errInvalidMetric(msg string) *QueryError {
	return &QueryError{Status: http.StatusBadRequest, Code: "invalid_metric", Message: msg}
}

func errInvalidFilter(msg string) *QueryError {
	return &QueryError{Status: http.StatusBadRequest, Code: "invalid_filter", Message: msg}
}
