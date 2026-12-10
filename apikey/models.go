package apikey

import (
	"strings"
	"time"
)

const (
	StatusActive    = "active"
	StatusDisabled  = "disabled"
	StatusExpired   = "expired"
	StatusExhausted = "exhausted"

	ResetLifetime = "lifetime"
	ResetDaily    = "daily"
	ResetWeekly   = "weekly"
	ResetMonthly  = "monthly"

	EnforceSoft   = "soft"
	EnforceStrict = "strict"

	PeriodLifetime = "lifetime"

	OutcomeSuccess   = "success"
	OutcomeFailed    = "failed"
	OutcomeCancelled = "cancelled"
	OutcomeRejected  = "rejected"
	// OutcomeRefused is a request the provider answered (the transport and the
	// provider worked) but whose model declined it under a content policy. It
	// consumes the request like a success; it is not a success for the client.
	OutcomeRefused = "refused"

	// ResultIncomplete is a display result, never a stored outcome: a success
	// whose turn ended at a limit (max tokens, context window). It counts as a
	// success everywhere rates are computed.
	ResultIncomplete = "incomplete"

	// UsageSource identifies how token counts were obtained. Credits, when
	// present, always come from an upstream metering event.
	UsageSourceNone           = "none"
	UsageSourceUpstream       = "upstream"
	UsageSourceMetering       = "metering_event"
	UsageSourceStreamObserved = "stream_observed"
	UsageSourceEstimator      = "estimator"
)

// Key is the durable identity of a client API key. The secret itself is never stored.
type Key struct {
	ID         string
	Name       string
	KeyPrefix  string
	KeyLast4   string
	Enabled    bool
	Migrated   bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
	LastUsedAt *time.Time
	ExpiresAt  *time.Time

	// AllowedModels limits which client model names this key may call. Empty
	// means every model. Listing (/v1/models) is not filtered; only use is.
	// For a key with model groups it is the materialized union of the groups'
	// models and ExtraModels.
	AllowedModels []string
	// ModelGroups are the ids of the model groups the key holds, sorted.
	ModelGroups []string
	// ExtraModels are the individually allowed model names, sorted. A key
	// without groups has ExtraModels equal to AllowedModels.
	ExtraModels []string
}

// Quota is the current limit set and reset window for a key.
type Quota struct {
	TokenLimit   int64
	CreditLimit  float64
	RequestLimit int64
	ResetPolicy  string
	PeriodStart  time.Time
	PeriodEnd    *time.Time
	// EnforcementMode decides how token and credit limits are applied.
	// "soft" (the default) checks them at the next request, so requests already
	// in flight may overrun the limit a little. "strict" also reserves each
	// request's worst-case cost at admission and refuses a request the
	// remaining balance cannot cover. Request limits are always reserved exactly.
	EnforcementMode string
}

// Usage is a counter row (lifetime or the current reset period).
type Usage struct {
	Period            string
	RequestsTotal     int64
	RequestsSuccess   int64
	RequestsFailed    int64
	RequestsCancelled int64
	RequestsRejected  int64
	RequestsRefused   int64
	RequestsReserved  int64
	InputTokens       int64
	OutputTokens      int64
	TotalTokens       int64
	Credits           float64
	// CreditsReserved and TokensReserved are held by in-flight strict-mode
	// requests and released when they settle. Reset to zero on open.
	CreditsReserved float64
	TokensReserved  int64
	LastUsedAt      *time.Time
}

// RequestsAttempted is every terminal classification, including admissions
// that never executed (rejected). Distinct from RequestsTotal.
func (u Usage) RequestsAttempted() int64 {
	return u.RequestsSuccess + u.RequestsRefused + u.RequestsFailed + u.RequestsCancelled + u.RequestsRejected
}

// RequestsQuotaConsumed is the request-limit counter: success + refused +
// failed + cancelled. Rejected admissions are not consumed. Equal to
// RequestsTotal.
func (u Usage) RequestsQuotaConsumed() int64 {
	return u.RequestsTotal
}

// Reservation is what one admitted request holds on its key until Commit
// releases it: a request slot, credits and tokens, all on the usage row of
// Period and mirrored on the lifetime row. Period is the period the request was
// admitted in, so a request that crosses a reset boundary is charged and
// released where it was admitted, never on the next period's row.
type Reservation struct {
	Period  string
	Request bool
	Credits int64
	Tokens  int64
}

// Holds reports whether anything is reserved.
func (r Reservation) Holds() bool {
	return r.Request || r.Credits > 0 || r.Tokens > 0
}

// Record is a key plus its quota and the usage row that enforcement reads.
type Record struct {
	Key   Key
	Quota Quota
	Usage Usage
}

func (r Record) Status(now time.Time) string {
	if !r.Key.Enabled {
		return StatusDisabled
	}
	if r.Key.ExpiresAt != nil && !r.Key.ExpiresAt.IsZero() && !r.Key.ExpiresAt.After(now) {
		return StatusExpired
	}
	if overToken, overCredit, overRequest := r.OverLimit(); overToken || overCredit || overRequest {
		return StatusExhausted
	}
	return StatusActive
}

func (r Record) OverLimit() (overToken, overCredit, overRequest bool) {
	if r.Quota.TokenLimit > 0 && r.Usage.TotalTokens >= r.Quota.TokenLimit {
		overToken = true
	}
	if r.Quota.CreditLimit > 0 && r.Usage.Credits >= r.Quota.CreditLimit {
		overCredit = true
	}
	if r.Quota.RequestLimit > 0 && r.Usage.RequestsTotal+r.Usage.RequestsReserved >= r.Quota.RequestLimit {
		overRequest = true
	}
	return
}

// Strict reports whether the key reserves token and credit costs at admission.
func (r Record) Strict() bool {
	return r.Quota.EnforcementMode == EnforceStrict
}

// overLimitForAdmission is OverLimit as the authentication gate applies it. A
// strict key also counts what in-flight requests hold: a balance that is fully
// reserved cannot admit another request.
func (r Record) overLimitForAdmission() (overToken, overCredit, overRequest bool) {
	overToken, overCredit, overRequest = r.OverLimit()
	if !r.Strict() {
		return
	}
	if r.Quota.TokenLimit > 0 && r.Usage.TotalTokens+r.Usage.TokensReserved >= r.Quota.TokenLimit {
		overToken = true
	}
	if r.Quota.CreditLimit > 0 && r.Usage.Credits+r.Usage.CreditsReserved >= r.Quota.CreditLimit {
		overCredit = true
	}
	return
}

func (r Record) RemainingTokens() *int64 {
	if r.Quota.TokenLimit <= 0 {
		return nil
	}
	left := r.Quota.TokenLimit - r.Usage.TotalTokens
	if left < 0 {
		left = 0
	}
	return &left
}

func (r Record) RemainingCredits() *float64 {
	if r.Quota.CreditLimit <= 0 {
		return nil
	}
	left := r.Quota.CreditLimit - r.Usage.Credits
	if left < 0 {
		left = 0
	}
	return &left
}

func (r Record) RemainingRequests() *int64 {
	if r.Quota.RequestLimit <= 0 {
		return nil
	}
	left := r.Quota.RequestLimit - r.Usage.RequestsTotal - r.Usage.RequestsReserved
	if left < 0 {
		left = 0
	}
	return &left
}

func (r Record) Masked() string {
	return MaskFromParts(r.Key.KeyPrefix, r.Key.KeyLast4)
}

// MaxBatchCreate is the hard cap for POST /admin/api/api-keys/batch.
const MaxBatchCreate = 100

// IssuedKey is a newly created key plus the plaintext secret (shown once).
type IssuedKey struct {
	Record Record
	Secret string
}

// CreateInput is the admin create payload. Empty Key generates a new secret.
type CreateInput struct {
	Name            string
	Key             string
	Enabled         bool
	TokenLimit      int64
	CreditLimit     float64
	RequestLimit    int64
	ExpiresAt       *time.Time
	ResetPolicy     string
	EnforcementMode string
	// ModelGroups and ExtraModels select the key's models: the union of the
	// groups' models plus the extras. AllowedModels is the older single list,
	// used (as the extras, with no groups) only when both new fields are nil.
	// Everything empty means every model.
	ModelGroups   []string
	ExtraModels   []string
	AllowedModels []string
	// By is recorded on the key's create event.
	By AdminMeta
}

// UpdateInput is a sparse admin patch. Nil pointer means "leave unchanged".
type UpdateInput struct {
	Name            *string
	Enabled         *bool
	TokenLimit      *int64
	CreditLimit     *float64
	RequestLimit    *int64
	ExpiresAt       *time.Time
	ClearExpires    bool
	ResetPolicy     *string
	EnforcementMode *string
	// ModelGroups and ExtraModels replace that part of the key's model
	// selection when non-nil; a nil one keeps its current value. When both are
	// nil and AllowedModels is non-nil, the key's groups are cleared and
	// AllowedModels becomes its extra models. A selection with no group and no
	// model lifts the restriction.
	ModelGroups   *[]string
	ExtraModels   *[]string
	AllowedModels *[]string
	// Expect, when set, holds the values the caller loaded; the update is
	// refused with *ConflictError when a set one no longer matches.
	Expect *UpdateExpect
	// Reason (at most 500 characters) and By are recorded on the update event.
	Reason string
	By     AdminMeta
}

// UpdateExpect holds the values an admin client loaded before editing a key.
// A nil field is not compared. ExpiresAt is unix seconds, 0 for no expiry.
// Usage counters are never compared.
type UpdateExpect struct {
	Name            *string
	Enabled         *bool
	ExpiresAt       *int64
	TokenLimit      *int64
	CreditLimit     *float64
	RequestLimit    *int64
	ResetPolicy     *string
	EnforcementMode *string
}

// ListQuery filters and pages the admin key list.
type ListQuery struct {
	Q      string
	Status string // active|disabled|expired|exhausted
	Quota  string // unlimited|credits|tokens|requests
	Usage  string // high|never|recent
	// ModelGroup keeps only keys that hold this model group id.
	ModelGroup string
	// Mode is fixed (some limit, never resets), recurring (some limit, resets
	// each period) or unlimited (no limit).
	Mode   string
	Sort   string
	Offset int
	Limit  int
}

// LegacyKey is the config.json shape imported on startup.
type LegacyKey struct {
	ID            string
	Name          string
	Key           string
	Enabled       bool
	Migrated      bool
	CreatedAt     int64
	LastUsedAt    int64
	TokenLimit    int64
	CreditLimit   float64
	TokensUsed    int64
	CreditsUsed   float64
	RequestsCount int64
}

type ImportResult struct {
	Imported       int
	AlreadyPresent int
	Skipped        int
}

type CommitInput struct {
	RequestID      string
	Outcome        string
	InputTokens    int64
	OutputTokens   int64
	Credits        float64
	Endpoint       string
	ClientModel    string
	EffectiveModel string
	StatusCode     int
	LatencyMs      int64
	TTFBMs         int64
	TTFBKnown      bool // true even when TTFBMs is 0; unknown must stay unset
	Stream         bool
	ErrorCode      string
	SanitizedError string
	UsageSource    string
	UsageEstimated bool
	// CacheReadTokens and CacheWriteTokens are the parts of InputTokens the
	// upstream reported as served from / written to its prompt cache. Nil means
	// the upstream did not say; zero means it said zero.
	CacheReadTokens  *int64
	CacheWriteTokens *int64
	// CacheWrite1hTokens is the part of CacheWriteTokens written with a
	// one-hour TTL. Nil means the upstream did not report the tier.
	CacheWrite1hTokens *int64
	// Reservation is what admission holds for this request (from Admit and
	// Reserve). Commit releases exactly that, on the row it was taken on,
	// whatever the outcome, and charges the request to that row's period. The
	// zero value holds nothing and charges the current period.
	Reservation Reservation
	// PriceVersion is the price book version that priced Credits; 0 means the
	// request was not priced (stored as NULL).
	PriceVersion int64
	// Finish is how the model ended its turn, as the provider reported it.
	// Settlement turns a delivered answer with a refusal finish into
	// OutcomeRefused, and billing may waive its credits.
	Finish Finish
}

// Finish is the provider's own end-of-turn signal, normalized by the parser of
// the protocol it arrived in. The zero value means "not reported".
type Finish struct {
	// Protocol is the dialect the signal came in ("anthropic", "openai",
	// "responses", "gemini", "kiro"). Billing policy is per protocol.
	Protocol string
	// StopReason is the provider's raw stop / finish reason ("end_turn",
	// "max_tokens", "refusal", "content_filter", ...), sanitized and short.
	StopReason string
	// Category is the refusal category when the provider names one
	// (Anthropic stop_details.category: "cyber", "bio", ...). Empty otherwise.
	Category string
	// Refused is set when the signal is a content-policy refusal.
	Refused bool
}

// Known reports whether the provider said anything about how the turn ended.
func (f Finish) Known() bool { return f.StopReason != "" || f.Refused }

// limitStopReasons are stop reasons that end a delivered answer at a limit the
// caller or the model's context set. Such a success displays as incomplete.
var limitStopReasons = map[string]bool{
	"max_tokens": true, "length": true, "max_output_tokens": true,
	"model_context_window_exceeded": true, "context_window_exceeded": true,
}

// ResultFor is the one display rule for a stored request: the outcome, except
// a success that stopped at a limit reads as incomplete. Every page uses it
// through PublicEvent.Result instead of interpreting stop reasons itself.
func ResultFor(status, stopReason string) string {
	if status == OutcomeSuccess && limitStopReasons[stopReason] {
		return ResultIncomplete
	}
	return status
}

// SanitizeFinishToken keeps a provider-reported reason or category to a short
// lowercase token of [a-z0-9_.-], so nothing a provider writes there can carry
// free text into storage or the UI.
func SanitizeFinishToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '.', r == '-':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('_')
		}
		if b.Len() >= 48 {
			break
		}
	}
	return b.String()
}

type EventQuery struct {
	Range     string
	From      *time.Time
	To        *time.Time
	Model     string
	Endpoint  string
	Status    string
	Stream    *bool
	ErrorCode string
	Cursor    string
	Metric    string
	SortAsc   bool
	Offset    int // ignored; cursor pagination is the contract
	Limit     int
}

type PublicEvent struct {
	EventID        int64     `json:"eventId,omitempty"`
	RequestID      string    `json:"requestId"`
	ApiKeyID       string    `json:"apiKeyId,omitempty"`
	Timestamp      time.Time `json:"timestamp"`
	Endpoint       string    `json:"endpoint"`
	ClientModel    string    `json:"clientModel,omitempty"`
	EffectiveModel string    `json:"effectiveModel,omitempty"`
	Model          string    `json:"model"`
	StatusCode     int       `json:"statusCode"`
	Status         string    `json:"status"`
	InputTokens    int64     `json:"inputTokens"`
	OutputTokens   int64     `json:"outputTokens"`
	TotalTokens    int64     `json:"totalTokens"`
	Credits        float64   `json:"credits"`
	LatencyMs      int64     `json:"latencyMs"`
	TTFBMs         *int64    `json:"ttfbMs"`
	Streaming      bool      `json:"streaming"`
	ErrorCode      string    `json:"errorCode,omitempty"`
	UsageSource    string    `json:"usageSource,omitempty"`
	UsageEstimated bool      `json:"usageEstimated,omitempty"`
	// Result is Status as the pages show it (see ResultFor): the stored
	// outcome, or "incomplete" for a success that stopped at a limit.
	Result string `json:"result"`
	// StopReason and RefusalCategory are the provider's own end-of-turn
	// signal; empty when it was not reported (every row before schema v8).
	StopReason      string `json:"stopReason,omitempty"`
	RefusalCategory string `json:"refusalCategory,omitempty"`
	// CreditsWaived marks a refusal whose credits the billing policy waived:
	// Credits is 0 although the usage was priced (PriceVersion is set).
	CreditsWaived bool `json:"creditsWaived,omitempty"`
	// Cache figures are part of inputTokens. Absent = not reported upstream.
	CacheReadTokens  *int64 `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens *int64 `json:"cacheWriteTokens,omitempty"`
	// CacheWrite1hTokens and PriceVersion are what explaining Credits needs:
	// the 1-hour part of CacheWriteTokens (nil = tier not reported, billed at
	// the 5-minute rate) and the price book version that priced the request
	// (0 = not priced). They stay out of the JSON; the portal turns them into
	// its own credit breakdown.
	CacheWrite1hTokens *int64 `json:"-"`
	PriceVersion       int64  `json:"-"`
}

// PortalView strips identity that the session already implies so a captured
// payload cannot be replayed as a cross-key locator.
func (e PublicEvent) PortalView() PublicEvent {
	e.ApiKeyID = ""
	return e
}

const (
	Resolution1m  = "1m"
	Resolution5m  = "5m"
	Resolution15m = "15m"
	Resolution1h  = "1h"
	ResolutionRaw = "raw"

	SourceEvents = "request_events"
	SourceHourly = "usage_hourly"

	MaxPortalRange   = 365 * 24 * time.Hour
	MaxEventReplay   = 500
	portalSubBuffer  = 64
	DefaultEventPage = 50
	MaxEventPage     = 200
)

// AllowedSeriesMetrics is the chart allowlist. The query planner never
// interpolates a client metric string into SQL.
var AllowedSeriesMetrics = []string{
	"requests_attempted",
	"requests_quota_consumed",
	"input_tokens",
	"output_tokens",
	"total_tokens",
	"credits",
	"success_rate",
	"latency",
	"ttfb",
}

type RetentionMeta struct {
	RawEventsDays int `json:"rawEventsDays"`
	HourlyDays    int `json:"hourlyDays"`
}

type QueryMeta struct {
	From             int64         `json:"from"`
	To               int64         `json:"to"`
	Resolution       string        `json:"resolution"`
	BucketSeconds    int64         `json:"bucketSeconds,omitempty"`
	Source           string        `json:"source,omitempty"`
	Truncated        bool          `json:"truncated"`
	RawAvailableFrom int64         `json:"rawAvailableFrom"`
	DataRetention    RetentionMeta `json:"dataRetention"`
}

type EventPage struct {
	Items      []PublicEvent `json:"items"`
	NextCursor string        `json:"nextCursor,omitempty"`
	HasMore    bool          `json:"hasMore"`
	QueryMeta
}

type SeriesPoint struct {
	T                     int64    `json:"t"`
	RequestsAttempted     int64    `json:"requestsAttempted"`
	RequestsQuotaConsumed int64    `json:"requestsQuotaConsumed"`
	RequestsSuccess       int64    `json:"requestsSuccess"`
	RequestsFailed        int64    `json:"requestsFailed"`
	RequestsCancelled     int64    `json:"requestsCancelled"`
	RequestsRejected      int64    `json:"requestsRejected"`
	RequestsRefused       int64    `json:"requestsRefused"`
	InputTokens           int64    `json:"inputTokens"`
	OutputTokens          int64    `json:"outputTokens"`
	TotalTokens           int64    `json:"totalTokens"`
	Credits               float64  `json:"credits"`
	SuccessRate           *float64 `json:"successRate"`
	AvgLatencyMs          *float64 `json:"avgLatencyMs"`
	AvgTtfbMs             *float64 `json:"avgTtfbMs"`
	// TTFBSamples is how many requests AvgTtfbMs averages over.
	TTFBSamples int64 `json:"ttfbSamples"`
	// CacheReadTokens and CacheWriteTokens sum the reported cache figures.
	// CacheInputTokens is the input of the requests that reported them, the
	// base a cache hit rate is taken over.
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
	CacheInputTokens int64 `json:"cacheInputTokens"`
}

type SeriesResult struct {
	Points  []SeriesPoint `json:"points"`
	Metrics []string      `json:"metrics"`
	QueryMeta
}

type HourBucket struct {
	Hour              time.Time `json:"hour"`
	Requests          int64     `json:"requests"`
	RequestsSuccess   int64     `json:"requestsSuccess"`
	RequestsFailed    int64     `json:"requestsFailed"`
	RequestsCancelled int64     `json:"requestsCancelled"`
	InputTokens       int64     `json:"inputTokens"`
	OutputTokens      int64     `json:"outputTokens"`
	TotalTokens       int64     `json:"totalTokens"`
	Credits           float64   `json:"credits"`
	LatencyMsAvg      float64   `json:"latencyMsAvg"`
	TTFBMsAvg         float64   `json:"ttfbMsAvg"`
}

type Summary struct {
	Record         Record
	Status         string
	SuccessRate    float64
	AvgLatencyMs   float64
	AvgTTFBMs      *float64
	HasPortalToken bool
	NextReset      *time.Time
}

type PortalTokenInfo struct {
	Prefix    string
	CreatedAt time.Time
	ExpiresAt *time.Time
}

type Options struct {
	Retention time.Duration
	Now       func() time.Time
}
