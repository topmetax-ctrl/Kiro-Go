// Package metrics tracks outcomes of every request this proxy serves, both the
// upstream-forwarding path (requests relayed to external OpenAI/Anthropic-compatible
// providers) and the Kiro account pool, which is recorded under the synthetic
// provider id KiroPoolID so both appear side by side in the admin dashboard.
//
// It aggregates per-provider, per-route, per-model and per-account counters,
// retains a bounded ring buffer of recent events for the log view, keeps rolling
// per-minute buckets (global and per-provider) plus per-provider hourly rollups
// for long-term history, and fans live events out to SSE subscribers.
//
// The package depends only on the standard library and never imports config or
// proxy, so callers pass all identity (provider/route/account ids and names) into
// Record. Record is non-blocking and never panics into the caller: a slow SSE
// consumer drops events rather than stalling the proxy response path, mirroring
// the logger broadcast hub.
package metrics

import (
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// EventRingCapacity is how many recent events the log view and its export
	// retain. At about 1.7 KB an event (a cache trace included) the ring costs
	// roughly 20 MB when full; the size holds about two days of the traffic this
	// gateway has seen, so a one-day measurement window is never overwritten.
	EventRingCapacity = 12000
	bucketWindowMins  = 120 // per-minute time-series buckets kept (rolling)
	hourWindowHours   = 720 // per-provider hourly rollups kept (30 days)
	subscriberBuffer  = 256 // per-subscriber channel depth before dropping
	recentErrorsKept  = 10  // most recent error samples retained per provider
	topStatusCodes    = 12  // distinct status codes retained per provider

	// KiroPoolID is the synthetic provider id under which Kiro account-pool
	// traffic is recorded, so the pool appears alongside forwarding providers.
	// It is a fixed sentinel, never a real UpstreamProvider UUID.
	KiroPoolID   = "__kiro_pool__"
	KiroPoolName = "Kiro Pool"
)

// Usage-source labels for Event.Usage.Source. Forwarded traffic records what
// the upstream itself reported; the estimator value is reserved for callers
// that substitute a local estimate (none do today — estimated numbers never
// masquerade as upstream telemetry).
const (
	UsageSourceUpstream  = "upstream"
	UsageSourceEstimated = "estimated"
)

// EventUsage carries the usage detail the flat Event totals cannot express:
// the canonical per-figure presence plus the cache/reasoning breakdown and
// where the figures came from. Every token field is a pointer so nil (upstream
// did not report it) stays distinct from an explicit zero (upstream reported
// "no cache hits") — the difference between "—" and "0 · 0%" on the activity
// table.
//
// The flat Event.InputTokens/OutputTokens remain the counters' source (0 there
// means "nothing to add", which is true for both unknown and a reported zero),
// while the pointer fields here are the canonical presence record: nil means
// the upstream did not report the figure, a non-nil zero means it reported an
// exact zero. The two are written together by the same call site, so they
// cannot drift.
//
// Every token field here is a full tri-state. For totals this rests on verified
// per-dialect reporting: all supported dialects report cumulative totals on
// their usage-bearing frames (see the parser's mergeUsage), so an explicit zero
// is the upstream's real answer whenever it says one — placeholder suppression
// happens in the stream merge, which sees whole frames, never here. Cache and
// reasoning keep the same semantics because there the distinction between
// "0 · 0%" and "—" is the whole point.
type EventUsage struct {
	// InputTokens/OutputTokens are the canonical totals: nil = not reported,
	// non-nil = exactly what the upstream reported (zero included).
	InputTokens              *int64 `json:"inputTokens,omitempty"`
	OutputTokens             *int64 `json:"outputTokens,omitempty"`
	CacheReadInputTokens     *int64 `json:"cacheReadInputTokens,omitempty"`
	CacheCreationInputTokens *int64 `json:"cacheCreationInputTokens,omitempty"`
	// CacheCreation5mTokens and CacheCreation1hTokens split the cache-creation
	// total by the TTL tier the upstream wrote, from usage.cache_creation
	// (ephemeral_5m_input_tokens / ephemeral_1h_input_tokens). Nil means the
	// upstream sent no breakdown — the tier is then unknown, never inferred.
	CacheCreation5mTokens *int64 `json:"cacheCreation5mTokens,omitempty"`
	CacheCreation1hTokens *int64 `json:"cacheCreation1hTokens,omitempty"`
	ReasoningOutputTokens *int64 `json:"reasoningOutputTokens,omitempty"`
	// Source names where the figures came from ("upstream" today).
	Source string `json:"source,omitempty"`
	// Protocol names the response dialect the usage was read from
	// ("anthropic" | "openai" | "responses" | "gemini"), detected from the wire
	// shape — never from a provider display name.
	Protocol string `json:"protocol,omitempty"`
}

// EventReasoning records the reasoning depth a request ran with, in a fixed
// low-cardinality vocabulary. It never carries request content.
//
// What it describes depends on the backend, because the two backends receive
// reasoning settings differently:
//
//   - Forwarded requests: the settings in the body this gateway relayed.
//     Effort comes from output_config.effort (Messages), reasoning_effort (Chat
//     Completions) or reasoning.effort (Responses); Thinking and Budget come
//     from thinking.type and thinking.budget_tokens (Messages only). When a
//     compat rule rewrote thinking for the target model, this is the rewritten
//     value and Event.Compat names the rule.
//   - Kiro pool: the level the gateway resolved from the request, the model
//     name and the admin default. Kiro's API has no effort parameter, so this
//     level only reaches it as a <max_thinking_length> hint in the system
//     prompt, which the model is not bound by. Thinking and Budget stay empty.
type EventReasoning struct {
	// Effort is one of low, medium, high, xhigh, max; auto (thinking without a
	// named level); none or minimal (OpenAI-format levels, forwarded only); or
	// other (a value the gateway does not recognize). Aliases the gateway
	// accepts, such as x-high, are recorded under their canonical name.
	Effort string `json:"effort,omitempty"`
	// Thinking is the thinking mode: enabled, adaptive, disabled,
	// between_tools, or other.
	Thinking string `json:"thinking,omitempty"`
	// Budget is thinking.budget_tokens when the body set one.
	Budget int `json:"budget,omitempty"`
}

// Event is a single request outcome. It is retained in the ring buffer and
// broadcast to live subscribers. TimeMs is Unix milliseconds.
//
// For forwarded requests ProviderID is the UpstreamProvider id; for Kiro-pool
// requests it is KiroPoolID and AccountID/AccountLabel identify the account that
// served the request.
// ResultRefused is the Event.Result of a request the model declined.
const ResultRefused = "refused"

type Event struct {
	TimeMs         int64  `json:"time"`
	ClientModel    string `json:"clientModel"`
	TargetModel    string `json:"targetModel,omitempty"`
	RouteID        string `json:"routeId,omitempty"`
	ProviderID     string `json:"providerId,omitempty"`
	ProviderName   string `json:"providerName,omitempty"`
	ConnectionID   string `json:"connectionId,omitempty"`
	ConnectionName string `json:"connectionName,omitempty"`
	AccountID      string `json:"accountId,omitempty"`
	AccountLabel   string `json:"accountLabel,omitempty"`
	Endpoint       string `json:"endpoint,omitempty"` // claude/openai/responses/websearch
	ClientIP       string `json:"clientIp,omitempty"` // caller's source IP; empty when not resolved
	// UserAgent is the caller's User-Agent header, normalized and length-capped
	// by Record (NormalizeUserAgent). Empty when the caller sent none.
	UserAgent string `json:"userAgent,omitempty"`
	RequestID string `json:"requestId,omitempty"`
	ApiKeyID  string `json:"apiKeyId,omitempty"`
	// ApiKeyName is the human label of the authenticating key, snapshotted at
	// request time so the event survives a later rename or deletion of the key.
	// Denormalized alongside ApiKeyID exactly as ProviderName sits beside
	// ProviderID; resolved cheaply from the auth context (no extra key lookup).
	ApiKeyName   string  `json:"apiKeyName,omitempty"`
	Status       int     `json:"status"`
	LatencyMs    int64   `json:"latencyMs"`
	TTFBMs       int64   `json:"ttfbMs,omitempty"` // time to first response byte; 0 when unknown
	InputTokens  int64   `json:"inputTokens,omitempty"`
	OutputTokens int64   `json:"outputTokens,omitempty"`
	CostUSD      float64 `json:"costUsd,omitempty"`
	// Usage carries the cache/reasoning breakdown and its provenance when the
	// upstream reported it. Nil means no usage telemetry was observed at all;
	// the flat totals above stay the canonical IN/OUT figures.
	Usage    *EventUsage `json:"usage,omitempty"`
	Stream   bool        `json:"stream"`
	Canceled bool        `json:"canceled,omitempty"` // client disconnected mid-flight
	// ProxyFault marks a failure the gateway caused after the upstream answered
	// (e.g. the relay withheld a frame it could not classify). Like Canceled it
	// carries no reliability signal about the provider: it never breaks or
	// extends a failure streak and never counts as a provider success or
	// failure. Ok stays false, so the request still shows as failed.
	ProxyFault bool `json:"proxyFault,omitempty"`
	// Heartbeats is how many SSE heartbeats the gateway wrote into this stream
	// while it was idle. Transport only: never output, usage or progress.
	Heartbeats int `json:"heartbeats,omitempty"`
	// MaxUpstreamGapMs is the longest the upstream went without sending a
	// byte once its response had started. With heartbeats keeping the client
	// side alive, this is what tells a quiet upstream from a stuck one.
	MaxUpstreamGapMs int64  `json:"maxUpstreamGapMs,omitempty"`
	Ok               bool   `json:"ok"`
	ErrorMsg         string `json:"errorMsg,omitempty"`
	// StreamOutcome is the generation outcome the upstream's terminal SSE
	// frame itself reported: "completed", "failed", or "incomplete" (a
	// configured limit ended the turn, e.g. max_output_tokens). Empty for
	// non-stream requests and for streams that ended with no terminal frame at
	// all (truncation), so it never states an outcome the wire did not. It
	// exists because terminal is not success: an HTTP 200 stream the upstream
	// ended with response.failed records Ok=false, and this field says why.
	// Low cardinality by construction — three wire-defined values plus empty.
	StreamOutcome string `json:"streamOutcome,omitempty"`
	// Result is what the model did with an answered request: "success",
	// "incomplete" (a limit ended the turn) or "refused" (the model declined
	// under a content policy). It is the same classification the key history
	// stores, from the same parsers. Ok stays the technical dimension: a
	// refused request is Ok, because the provider served it correctly, and it
	// never counts against provider health. Empty for requests that failed and
	// for events recorded before the field existed.
	Result string `json:"result,omitempty"`
	// StopReason and RefusalCategory are the provider's own end-of-turn
	// signal ("end_turn", "refusal", "content_filter"; "cyber", ...), short
	// sanitized tokens. Empty when the response did not say.
	StopReason      string `json:"stopReason,omitempty"`
	RefusalCategory string `json:"refusalCategory,omitempty"`
	// Attempt is the zero-based index of this try within a route's ranked target
	// list. 0 means the route's preferred provider served it; >0 means a failover
	// happened, which is the signal that a higher-priority target is unhealthy.
	Attempt int `json:"attempt,omitempty"`
	// ModelRounds is how many upstream model rounds this ONE request/attempt
	// consumed. It exists so a multi-round tool loop (a local web_search strategy
	// runs the model, executes the search, then runs the model again) can report
	// its real provider consumption WITHOUT filing one Event per round — which
	// would break the invariant that one Event is one request/attempt outcome and
	// would show a single client request as N requests on the dashboard.
	//
	// 0 means unset and is read as 1, so every existing caller keeps its meaning
	// and "model rounds" equals "requests" for ordinary traffic. Set it only to
	// the real count (>1) from a loop that genuinely ran several rounds.
	ModelRounds int `json:"modelRounds,omitempty"`
	// Compat names the adjustments the gateway made so the request fits the
	// target model (e.g. "tool_choice_server_tool_to_auto", "thinking_removed").
	// Empty for a request relayed as the client sent it. A fixed, low-cardinality
	// set of rule names; never request content.
	Compat []string `json:"compat,omitempty"`
	// Reasoning is the effort level and thinking mode this attempt ran with.
	// Nil when the request named neither, and on events recorded before the
	// field existed. See EventReasoning for what it means per backend.
	Reasoning *EventReasoning `json:"reasoning,omitempty"`

	// SessionSource, SessionScope and SessionMapped explain the session identity
	// this attempt presented upstream, and exist because a production
	// MissingSessionID previously left no way to see WHY a request arrived
	// sessionless.
	//
	// SessionSource is a closed low-cardinality label naming the carrier
	// ("claude-code", "opencode", "generic-affinity", "generic-session",
	// "claude-metadata", "kiro-managed", "kiro-issued", "synthetic-request",
	// "none"); SessionScope is "conversation" | "request" | "". SessionMapped says
	// whether the provider's configured session header was actually written.
	//
	// "kiro-issued" and "kiro-managed" are one pair on purpose, and reading them
	// together is how an operator learns whether managed sessions are doing
	// anything: "kiro-issued" alone means the gateway offered a token and the
	// client never sent it back, which is behaviorally identical to
	// "synthetic-request" — hence its request scope. Only "kiro-managed" is
	// evidence of cross-turn identity. Labeling a freshly issued token
	// "conversation" would make this field claim continuity that has not happened.
	//
	// The session ID ITSELF is never recorded raw, and these three labels never
	// carry it. A per-session value would make an unbounded metric dimension out
	// of something these labels already answer, so no counter or series is keyed
	// on one. The one exception is CacheTrace.Sess/Parent: a keyed digest of the
	// body's session id, scoped to the API key, held only on the event ring so a
	// child session can be tied to its parent when a cache write is explained.
	SessionSource string `json:"sessionSource,omitempty"`
	SessionScope  string `json:"sessionScope,omitempty"`
	SessionMapped bool   `json:"sessionMapped,omitempty"`

	// UpstreamModel is the model the upstream's own response named, which can
	// differ from TargetModel when a gateway in between remaps it.
	UpstreamModel string `json:"upstreamModel,omitempty"`
	// Cache is the request-side evidence for explaining this request's cache
	// outcome. Nil when tracing is off or the body is not a Messages request.
	Cache *CacheTrace `json:"cache,omitempty"`
}

// CacheTrace is keyed-digest evidence about what a request asked the upstream
// to cache, so a cache write can be explained after the fact (expired, prefix
// changed, concurrent, other) without storing any prompt text.
//
// Every digest is a truncated HMAC-SHA256 under a per-install key: two digests
// compare equal across requests, and say nothing else. Digests ignore
// cache_control markers, because a marker moving between turns does not change
// what the upstream hashes — the content up to a breakpoint.
//
// It describes the body this gateway sent. A gateway further upstream may still
// rewrite the body, so a digest that stays equal proves the client side was
// stable, not that the final upstream request was.
type CacheTrace struct {
	// Conv anchors a conversation: the digest of its first message. Requests of
	// one conversation share it until the client rewrites history (compaction).
	Conv string `json:"conv,omitempty"`
	// Tools and System digest the tool definitions and the system prompt.
	Tools  string `json:"tools,omitempty"`
	System string `json:"system,omitempty"`
	// Settings digests the fields that invalidate cached messages when they
	// change: model, thinking, output_config and tool_choice.
	Settings string `json:"settings,omitempty"`
	// Msgs is the number of messages in the request.
	Msgs int `json:"msgs,omitempty"`
	// Prefix lists "k:digest" checkpoints, where the digest covers tools, system
	// and the first k messages and ignores cache markers. The last few messages
	// are always listed, plus a sparse stride over the rest, so two requests of a
	// conversation can be compared down to a window of messages where their
	// histories diverge. The boundary after every message that carries a
	// breakpoint is always listed too: that digest is the content the breakpoint
	// asks the upstream to cache.
	Prefix []string `json:"prefix,omitempty"`
	// Marks is the breakpoint signature, kept apart from the content digests:
	// "t<i>" for a tool, "s<i>" for a system block, "m<i>" for a message,
	// suffixed ":<ttl>" and "@<scope>" when the body names them. Only top-level
	// blocks are listed. Equal content digests do not mean equal cache entries:
	// the upstream also keys on where the breakpoint sits, so compare marks as
	// well. A ttl or scope that is not a short plain token is recorded as "?".
	Marks []string `json:"marks,omitempty"`
	// Policy labels the Token Optimization settings in force, since they change
	// what the prompt contains.
	Policy string `json:"policy,omitempty"`
	// Sess and Parent are keyed digests of the session id and the parent session
	// id the body's metadata.user_id names. Both are scoped to the API key and
	// hashed the same way, so a child's Parent equals its parent's Sess when, and
	// only when, both came through one key. Omitted when the body names none or
	// it could not be parsed: unknown, never a made-up id.
	Sess   string `json:"sess,omitempty"`
	Parent string `json:"parent,omitempty"`
	// Signals is what the request carried that could classify it, as enums.
	Signals *CacheSignals `json:"signals,omitempty"`
}

// Values of a CacheSignals field. present: the signal was in the data checked.
// absent: the data was checked in full, in a form that can carry the signal, and
// it is not there. not-observable: this gateway cannot tell (the form cannot
// carry it, it could not be parsed, or the data was not available).
const (
	SignalPresent       = "present"
	SignalAbsent        = "absent"
	SignalNotObservable = "not-observable"
)

// CacheSignals records facts about a request that a gateway further upstream
// may use to classify it, for instance to decide how long its cache lives. They
// are what this gateway observed, not what that gateway decided: a signal this
// gateway does not forward is recorded as seen, and the event says nothing about
// whether anyone downstream acted on it. Every field is an enum; no header,
// metadata or prompt text is copied.
//
// Where each is read: UserID, ParentSession, SubagentMarker, Probe and
// TitleHelper from the body sent upstream; AgentHeader from the client's request
// headers (it is never forwarded); ExtendedTTLBeta from the Anthropic-Beta value
// as forwarded.
type CacheSignals struct {
	// UserID is the shape of metadata.user_id: "json" (the envelope gateways
	// write, which can carry a parent session), "native" (Claude Code's own
	// user_<hex>_account_<uuid>_session_<uuid>, which cannot), "invalid" (present
	// but neither) or "none". Empty when it was not read.
	UserID string `json:"userId,omitempty"`
	// ParentSession: metadata.user_id names a parent_session_id.
	ParentSession string `json:"parentSession"`
	// SubagentMarker: system[0] (or a string system) holds "cc_is_subagent=true".
	SubagentMarker string `json:"subagentMarker"`
	// AgentHeader: the client sent X-Claude-Code-Agent-Id or
	// X-Claude-Code-Parent-Agent-Id.
	AgentHeader string `json:"agentHeader"`
	// Probe: a one-token request of the shape a client uses to test a key.
	Probe string `json:"probe"`
	// TitleHelper: a request that asks for a session title.
	TitleHelper string `json:"titleHelper"`
	// ExtendedTTLBeta: Anthropic-Beta lists extended-cache-ttl-2025-04-11.
	ExtendedTTLBeta string `json:"extendedTtlBeta"`
}

// eventModelRounds is the number of model rounds an Event represents. Unset (0)
// is one round, so ordinary single-round traffic needs no change at its call site.
func eventModelRounds(ev Event) int64 {
	if ev.ModelRounds > 1 {
		return int64(ev.ModelRounds)
	}
	return 1
}

// cacheAgg is the population-bounded cache aggregate shared by the request
// counters and the time-series buckets. A provider that reports no cache
// fields contributes nothing here — missing telemetry must never dilute the
// ratio into a fake 0%, and an explicit "0 cached" report must still join the
// population (it is a real observation, not a gap).
type cacheAgg struct {
	cacheReadInputTokens     int64 // sum of reported cache-read tokens
	cacheCreationInputTokens int64 // sum of reported cache-creation tokens
	// cacheObservedInputTokens is the input-total sum over exactly the events
	// folded into the numerator — those that reported a positive cache-read
	// figure AND a known input total. It is deliberately separate from the
	// unbounded inputTokens sum, which counts every event.
	cacheObservedInputTokens int64
	cacheObservedRequests    int64 // events folded into the ratio (read + input both known)
}

// addUsage folds ev.Usage into the cache aggregates. The hit-ratio population
// is exactly the events with COMPLETE observations: a REPORTED cache-read
// figure (explicit zero included — it is a real observation, not a gap) AND a
// known, positive input total. Anything less is excluded rather than partially
// folded — a read with an unknown input total would join the numerator while
// contributing nothing to the denominator, inflating the ratio, and a
// write-only event (read not reported) would dilute it with a denominator the
// numerator never saw. Missing telemetry must never distort the ratio in
// either direction. Cache-creation tokens are a raw total with no ratio, so
// they fold whenever reported.
func (a *cacheAgg) addUsage(ev Event) {
	u := ev.Usage
	if u == nil {
		return
	}
	if u.CacheReadInputTokens != nil && u.InputTokens != nil && *u.InputTokens > 0 {
		if *u.CacheReadInputTokens > 0 {
			a.cacheReadInputTokens += *u.CacheReadInputTokens
		}
		a.cacheObservedInputTokens += *u.InputTokens
		a.cacheObservedRequests++
	}
	if u.CacheCreationInputTokens != nil && *u.CacheCreationInputTokens > 0 {
		a.cacheCreationInputTokens += *u.CacheCreationInputTokens
	}
}

// hitRate returns the token-weighted cache-hit share (0..100) over the
// cache-observable population, or -1 when nothing observable was recorded.
// Weighted — sum(reads)/sum(inputs) — never an average of per-request
// percentages, which would let a 1k-token 100% hit outweigh a 100k-token miss.
func (a cacheAgg) hitRate() float64 {
	if a.cacheObservedInputTokens <= 0 {
		return -1
	}
	return float64(a.cacheReadInputTokens) * 100 / float64(a.cacheObservedInputTokens)
}

// sub removes another aggregate's totals from this one (provider reset).
func (a *cacheAgg) sub(o cacheAgg) {
	a.cacheReadInputTokens -= o.cacheReadInputTokens
	a.cacheCreationInputTokens -= o.cacheCreationInputTokens
	a.cacheObservedInputTokens -= o.cacheObservedInputTokens
	a.cacheObservedRequests -= o.cacheObservedRequests
}

func (a *cacheAgg) clampNonNegative() {
	if a.cacheReadInputTokens < 0 {
		a.cacheReadInputTokens = 0
	}
	if a.cacheCreationInputTokens < 0 {
		a.cacheCreationInputTokens = 0
	}
	if a.cacheObservedInputTokens < 0 {
		a.cacheObservedInputTokens = 0
	}
	if a.cacheObservedRequests < 0 {
		a.cacheObservedRequests = 0
	}
}

// counter aggregates outcomes for the overall stream or one provider/route/model.
//
// Latency and token totals are running sums; averages are derived on read. TTFB
// keeps its own count because it is only known for a subset of requests (streams
// and non-stream relays where the caller measured it), so averaging it over
// `requests` would understate it.
type counter struct {
	requests       int64
	success        int64
	failed         int64
	canceled       int64
	streamed       int64
	totalLatencyMs int64
	totalTTFBMs    int64
	ttfbCount      int64
	inputTokens    int64
	outputTokens   int64
	costUSD        float64
	lastUsed       int64
	// modelRounds is the number of upstream model rounds these requests consumed.
	// It equals requests for ordinary traffic and exceeds it when a multi-round
	// tool loop served a request. Kept as its own total rather than folded into
	// requests so provider consumption is observable without inflating volume.
	modelRounds int64

	// Cache telemetry over the reporting population (see cacheAgg).
	cacheAgg
}

func (c *counter) add(ev Event) {
	c.requests++
	switch {
	case ev.Canceled:
		// A client disconnect is neither an upstream success nor an upstream
		// failure. Counting it as failed would blame the provider for the
		// client's choice and drag down its success rate, so cancellations are
		// tracked as their own third category.
		c.canceled++
	case ev.ProxyFault:
		// The gateway's own fault: volume only, like a cancellation, so the
		// provider's success rate is not dragged down by it.
	case ev.Ok:
		c.success++
	default:
		c.failed++
	}
	if ev.Stream {
		c.streamed++
	}
	c.totalLatencyMs += ev.LatencyMs
	if ev.TTFBMs > 0 {
		c.totalTTFBMs += ev.TTFBMs
		c.ttfbCount++
	}
	c.inputTokens += ev.InputTokens
	c.outputTokens += ev.OutputTokens
	c.costUSD += ev.CostUSD
	c.modelRounds += eventModelRounds(ev)
	c.cacheAgg.addUsage(ev)
	if ev.TimeMs > c.lastUsed {
		c.lastUsed = ev.TimeMs
	}
}

// sub removes another counter's totals from this one. Used when a single
// provider is reset: its lifetime contribution must come out of the aggregate,
// which spans more history than the bounded event ring can replay.
func (c *counter) sub(o counter) {
	c.requests -= o.requests
	c.success -= o.success
	c.failed -= o.failed
	c.canceled -= o.canceled
	c.streamed -= o.streamed
	c.totalLatencyMs -= o.totalLatencyMs
	c.totalTTFBMs -= o.totalTTFBMs
	c.ttfbCount -= o.ttfbCount
	c.inputTokens -= o.inputTokens
	c.outputTokens -= o.outputTokens
	c.costUSD -= o.costUSD
	c.modelRounds -= o.modelRounds
	c.cacheAgg.sub(o.cacheAgg)
	// lastUsed is a max, not a sum: it cannot be un-mixed, so it is left as is
	// rather than guessed at.
	c.clampNonNegative()
	c.cacheAgg.clampNonNegative()
}

// clampNonNegative guards against drift: counters loaded from an older on-disk
// file may not perfectly account for every per-provider total, and a negative
// request count would render as nonsense.
func (c *counter) clampNonNegative() {
	if c.requests < 0 {
		c.requests = 0
	}
	if c.success < 0 {
		c.success = 0
	}
	if c.failed < 0 {
		c.failed = 0
	}
	if c.canceled < 0 {
		c.canceled = 0
	}
	if c.streamed < 0 {
		c.streamed = 0
	}
	if c.totalLatencyMs < 0 {
		c.totalLatencyMs = 0
	}
	if c.totalTTFBMs < 0 {
		c.totalTTFBMs = 0
	}
	if c.ttfbCount < 0 {
		c.ttfbCount = 0
	}
	if c.inputTokens < 0 {
		c.inputTokens = 0
	}
	if c.outputTokens < 0 {
		c.outputTokens = 0
	}
	if c.costUSD < 0 {
		c.costUSD = 0
	}
	if c.modelRounds < 0 {
		c.modelRounds = 0
	}
}

func (c *counter) avg() int64 {
	if c.requests == 0 {
		return 0
	}
	return c.totalLatencyMs / c.requests
}

func (c *counter) avgTTFB() int64 {
	if c.ttfbCount == 0 {
		return 0
	}
	return c.totalTTFBMs / c.ttfbCount
}

// providerAgg holds a provider's counters plus the dimensions that only make
// sense per provider: status-code histogram, health/streak tracking, recent
// error samples, live concurrency, and its own minute/hour time series.
type providerAgg struct {
	counter
	name       string
	byStatus   map[int]int64
	byModel    map[string]*counter
	byAccount  map[string]*accountAgg
	recentErrs []ErrorSample
	curStreak  int64 // consecutive failures right now
	maxStreak  int64
	lastOkMs   int64
	lastFailMs int64
	inFlight   int64
	peakFlight int64
	minutes    map[int64]*Bucket
	hours      map[int64]*Bucket
}

func newProviderAgg() *providerAgg {
	return &providerAgg{
		byStatus:  make(map[int]int64),
		byModel:   make(map[string]*counter),
		byAccount: make(map[string]*accountAgg),
		minutes:   make(map[int64]*Bucket),
		hours:     make(map[int64]*Bucket),
	}
}

type accountAgg struct {
	counter
	label string
}

type routeAgg struct {
	counter
	clientModel string
	targetModel string
	providerID  string
}

// ErrorSample is one retained failure, shown in the provider detail panel so an
// operator can see what is actually failing without grepping logs.
type ErrorSample struct {
	TimeMs  int64  `json:"time"`
	Status  int    `json:"status"`
	Model   string `json:"model,omitempty"`
	Message string `json:"message,omitempty"`
}

// Bucket is one minute (or one hour) of a time series. Minute is the Unix epoch
// minute (TimeMs / 60000); for hourly buckets it is the Unix epoch hour.
// SumLatencyMs is internal; AvgLatencyMs is derived for output.
type Bucket struct {
	Minute       int64 `json:"minute"`
	Requests     int64 `json:"requests"`
	Success      int64 `json:"success"`
	Failed       int64 `json:"failed"`
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
	// CostUSD lets spend be summed over an arbitrary window (the Stats tab's
	// range filter) rather than only all-time from the provider counter.
	CostUSD float64 `json:"costUsd"`
	// ModelRounds is upstream model rounds in this bucket; equals Requests for
	// ordinary traffic and exceeds it when a multi-round tool loop ran.
	ModelRounds int64 `json:"modelRounds,omitempty"`
	// Cache telemetry over exactly the events in this bucket that reported a
	// breakdown (same population rule as the lifetime counters), so a windowed
	// view can show a real ratio instead of falling back to "unknown".
	// omitempty: buckets persisted before this field existed load as zero and
	// simply read as "nothing observable" for their windows.
	CacheReadInputTokens     int64 `json:"cacheReadInputTokens,omitempty"`
	CacheCreationInputTokens int64 `json:"cacheCreationInputTokens,omitempty"`
	CacheObservedInputTokens int64 `json:"cacheObservedInputTokens,omitempty"`
	CacheObservedRequests    int64 `json:"cacheObservedRequests,omitempty"`
	SumLatencyMs             int64 `json:"-"`
	AvgLatencyMs             int64 `json:"avgLatencyMs"`
}

func (b *Bucket) add(ev Event) {
	b.Requests++
	// Cancellations count toward volume but toward neither outcome, matching
	// counter.add: the error band of a sparkline should show upstream failures,
	// not the user closing a tab. Requests may therefore exceed Success+Failed.
	switch {
	case ev.Canceled, ev.ProxyFault:
	case ev.Ok:
		b.Success++
	default:
		b.Failed++
	}
	b.InputTokens += ev.InputTokens
	b.OutputTokens += ev.OutputTokens
	b.CostUSD += ev.CostUSD
	b.ModelRounds += eventModelRounds(ev)
	b.SumLatencyMs += ev.LatencyMs
	b.addUsage(ev)
}

// addUsage folds the event's cache breakdown into the bucket's population
// (same rule as the lifetime counter's cacheAgg.addUsage).
func (b *Bucket) addUsage(ev Event) {
	var a cacheAgg
	a.addUsage(ev)
	b.CacheReadInputTokens += a.cacheReadInputTokens
	b.CacheCreationInputTokens += a.cacheCreationInputTokens
	b.CacheObservedInputTokens += a.cacheObservedInputTokens
	b.CacheObservedRequests += a.cacheObservedRequests
}

// cacheHitRate derives the weighted cache ratio from this bucket's summed
// population (a windowed aggregate is a big virtual bucket), or -1 when the
// window saw no cache telemetry.
func (b Bucket) cacheHitRate() float64 {
	if b.CacheObservedInputTokens <= 0 {
		return -1
	}
	return float64(b.CacheReadInputTokens) * 100 / float64(b.CacheObservedInputTokens)
}

// derive fills AvgLatencyMs on a copy for output.
func (b Bucket) derive() Bucket {
	if b.Requests > 0 {
		b.AvgLatencyMs = b.SumLatencyMs / b.Requests
	}
	return b
}

type store struct {
	mu   sync.Mutex
	ring []Event
	next int
	full bool
	// wrapped records that the ring has overwritten events at some point, so
	// history before the oldest survivor is gone for good. full cannot say this:
	// ResetProvider rebuilds the ring and may leave it with room, but the
	// overwritten events do not come back. Only Reset clears it.
	wrapped     bool
	overall     counter
	byProvider  map[string]*providerAgg
	byRoute     map[string]*routeAgg
	byIP        map[string]*ipAgg
	byKey       *topTable
	byModel     *topTable
	buckets     map[int64]*Bucket
	subscribers map[chan Event]struct{}
	// sinceMs is when the in-memory views (event ring, per-minute buckets)
	// started collecting: process start, or the last Reset. Everything memory-only
	// is empty before it, which is not the same as "no traffic".
	sinceMs int64
	// rollupsResetMs is when provider hourly rollups were last cleared, by
	// Reset or ResetProvider (0: never). The hour it fell in, and every hour
	// before it, may have lost attempts, so attempt coverage restarts at the
	// first whole hour after it (see ForwardAttemptHours). Persisted.
	rollupsResetMs int64
}

var s = newStore()

func newStore() *store {
	return &store{
		ring:        make([]Event, EventRingCapacity),
		byProvider:  make(map[string]*providerAgg),
		byRoute:     make(map[string]*routeAgg),
		byIP:        make(map[string]*ipAgg),
		byKey:       newKeyTable(),
		byModel:     newModelTable(),
		buckets:     make(map[int64]*Bucket),
		subscribers: make(map[chan Event]struct{}),
		sinceMs:     time.Now().UnixMilli(),
	}
}

// BeginInFlight marks one request as in flight against a provider and returns a
// done func that must be called when the request finishes. It powers the live
// concurrency and peak-concurrency figures. Safe to call with an empty id (no-op).
func BeginInFlight(providerID, providerName string) func() {
	if providerID == "" {
		return func() {}
	}
	s.mu.Lock()
	p := s.providerLocked(providerID, providerName)
	p.inFlight++
	if p.inFlight > p.peakFlight {
		p.peakFlight = p.inFlight
	}
	s.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			if pa := s.byProvider[providerID]; pa != nil && pa.inFlight > 0 {
				pa.inFlight--
			}
			s.mu.Unlock()
		})
	}
}

// providerLocked fetches or creates a provider aggregate. Caller holds s.mu.
func (s *store) providerLocked(id, name string) *providerAgg {
	p := s.byProvider[id]
	if p == nil {
		p = newProviderAgg()
		s.byProvider[id] = p
	}
	if name != "" {
		p.name = name
	}
	return p
}

// Record ingests one request outcome: it updates the aggregate counters, the
// per-provider breakdowns and time series, appends to the ring buffer, and
// broadcasts to live subscribers. Safe to call from the request path; sends to
// subscribers are non-blocking.
func Record(ev Event) {
	if ev.TimeMs == 0 {
		ev.TimeMs = time.Now().UnixMilli()
	}
	// Bounded here rather than at each call site: the header is caller-controlled
	// and this is the one door into the ring, the IP table and the state file.
	ev.UserAgent = NormalizeUserAgent(ev.UserAgent)

	s.mu.Lock()

	s.ring[s.next] = ev
	s.next = (s.next + 1) % EventRingCapacity
	if s.next == 0 {
		s.full = true
		s.wrapped = true
	}

	s.overall.add(ev)

	minute := ev.TimeMs / 60000
	hour := ev.TimeMs / 3600000

	if ev.ProviderID != "" {
		p := s.providerLocked(ev.ProviderID, ev.ProviderName)
		p.add(ev)

		if ev.Status != 0 {
			// Bound the histogram so a pathological upstream emitting many distinct
			// codes cannot grow this map without limit.
			if _, seen := p.byStatus[ev.Status]; seen || len(p.byStatus) < topStatusCodes {
				p.byStatus[ev.Status]++
			}
		}

		if m := strings.TrimSpace(ev.ClientModel); m != "" {
			mc := p.byModel[m]
			if mc == nil {
				mc = &counter{}
				p.byModel[m] = mc
			}
			mc.add(ev)
		}

		if ev.AccountID != "" {
			ac := p.byAccount[ev.AccountID]
			if ac == nil {
				ac = &accountAgg{}
				p.byAccount[ev.AccountID] = ac
			}
			if ev.AccountLabel != "" {
				ac.label = ev.AccountLabel
			}
			ac.add(ev)
		}

		// Health and the recent-error list track upstream behaviour only. A client
		// disconnect leaves both untouched: it must not break a success streak,
		// mark a working provider dead, or occupy a slot in the error list (where
		// it would surface as a confusing "200 error").
		switch {
		case ev.Canceled, ev.ProxyFault:
			// no reliability signal either way: the client left, or the
			// gateway itself failed an answer the upstream delivered
		case ev.Ok:
			p.curStreak = 0
			p.lastOkMs = ev.TimeMs
		default:
			p.curStreak++
			if p.curStreak > p.maxStreak {
				p.maxStreak = p.curStreak
			}
			p.lastFailMs = ev.TimeMs
			p.recentErrs = append(p.recentErrs, ErrorSample{
				TimeMs:  ev.TimeMs,
				Status:  ev.Status,
				Model:   ev.ClientModel,
				Message: ev.ErrorMsg,
			})
			if len(p.recentErrs) > recentErrorsKept {
				p.recentErrs = p.recentErrs[len(p.recentErrs)-recentErrorsKept:]
			}
		}

		pb := p.minutes[minute]
		if pb == nil {
			pb = &Bucket{Minute: minute}
			p.minutes[minute] = pb
		}
		pb.add(ev)
		pruneBuckets(p.minutes, minute-bucketWindowMins)

		ph := p.hours[hour]
		if ph == nil {
			ph = &Bucket{Minute: hour}
			p.hours[hour] = ph
		}
		ph.add(ev)
		pruneBuckets(p.hours, hour-hourWindowHours)
	}

	if ev.RouteID != "" {
		r := s.byRoute[ev.RouteID]
		if r == nil {
			r = &routeAgg{}
			s.byRoute[ev.RouteID] = r
		}
		r.clientModel = ev.ClientModel
		r.targetModel = ev.TargetModel
		r.providerID = ev.ProviderID
		r.add(ev)
	}

	if ev.ClientIP != "" {
		ic := s.byIP[ev.ClientIP]
		// Bound the map so a flood of distinct source IPs (e.g. a scan) cannot
		// grow it without limit. Once full, only already-tracked IPs update.
		if ic == nil && len(s.byIP) < maxTrackedIPs {
			ic = newIPAgg()
			s.byIP[ev.ClientIP] = ic
		}
		if ic != nil {
			ic.add(ev)
			ic.noteAgent(ev.UserAgent, ev.TimeMs)
			// Same minute/hour series the provider path keeps above, so the
			// callers tab can rank IPs inside a selected window.
			ib := ic.minutes[minute]
			if ib == nil {
				ib = &Bucket{Minute: minute}
				ic.minutes[minute] = ib
			}
			ib.add(ev)
			pruneBuckets(ic.minutes, minute-bucketWindowMins)

			ih := ic.hours[hour]
			if ih == nil {
				ih = &Bucket{Minute: hour}
				ic.hours[hour] = ih
			}
			ih.add(ev)
			pruneBuckets(ic.hours, hour-hourWindowHours)
		}
	}

	// The Top page's key and model leaderboards (top_table.go).
	s.recordKeyLocked(ev, minute, hour)
	s.recordModelLocked(ev, minute, hour)

	b := s.buckets[minute]
	if b == nil {
		b = &Bucket{Minute: minute}
		s.buckets[minute] = b
	}
	b.add(ev)
	pruneBuckets(s.buckets, minute-bucketWindowMins)

	for ch := range s.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}

	s.mu.Unlock()
}

// pruneBuckets drops buckets older than cutoff (exclusive).
func pruneBuckets(m map[int64]*Bucket, cutoff int64) {
	for k := range m {
		if k < cutoff {
			delete(m, k)
		}
	}
}

// OverallStat is the aggregate across all requests.
type OverallStat struct {
	Requests     int64   `json:"requests"`
	Success      int64   `json:"success"`
	Failed       int64   `json:"failed"`
	Canceled     int64   `json:"canceled"`
	AvgLatencyMs int64   `json:"avgLatencyMs"`
	AvgTTFBMs    int64   `json:"avgTtfbMs"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	CostUSD      float64 `json:"costUsd"`
	// ModelRounds is total upstream model rounds. It equals Requests for ordinary
	// traffic; a multi-round tool loop makes it larger while Requests stays at the
	// number of client requests.
	ModelRounds int64 `json:"modelRounds"`
	LastUsed    int64 `json:"lastUsed"`
	// Cache telemetry, weighted over the events that reported it.
	CacheReadInputTokens     int64 `json:"cacheReadInputTokens,omitempty"`
	CacheCreationInputTokens int64 `json:"cacheCreationInputTokens,omitempty"`
	// CacheHitRate is sum(cacheRead)/sum(input over cache-observable events) as
	// a percentage, -1 when no event reported cache telemetry. Not omitempty: a
	// genuine 0% must serialize, only -1 means "nothing observable".
	CacheHitRate          float64 `json:"cacheHitRate"`
	CacheObservedRequests int64   `json:"cacheObservedRequests,omitempty"`
}

// Overall returns the aggregate across every recorded request.
func Overall() OverallStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.overall
	return OverallStat{
		Requests:                 c.requests,
		Success:                  c.success,
		Failed:                   c.failed,
		Canceled:                 c.canceled,
		AvgLatencyMs:             c.avg(),
		AvgTTFBMs:                c.avgTTFB(),
		InputTokens:              c.inputTokens,
		OutputTokens:             c.outputTokens,
		CostUSD:                  c.costUSD,
		ModelRounds:              c.modelRounds,
		LastUsed:                 c.lastUsed,
		CacheReadInputTokens:     c.cacheReadInputTokens,
		CacheCreationInputTokens: c.cacheCreationInputTokens,
		CacheHitRate:             c.cacheAgg.hitRate(),
		CacheObservedRequests:    c.cacheObservedRequests,
	}
}

// ProviderStat pairs a provider's identity with its aggregated counters and the
// derived health/throughput figures shown in the comparison table.
type ProviderStat struct {
	ProviderID   string  `json:"providerId"`
	ProviderName string  `json:"providerName"`
	Requests     int64   `json:"requests"`
	Success      int64   `json:"success"`
	Failed       int64   `json:"failed"`
	Canceled     int64   `json:"canceled"`
	Streamed     int64   `json:"streamed"`
	SuccessRate  float64 `json:"successRate"` // 0..100, -1 when no requests
	AvgLatencyMs int64   `json:"avgLatencyMs"`
	AvgTTFBMs    int64   `json:"avgTtfbMs"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	CostUSD      float64 `json:"costUsd"`
	// ModelRounds is upstream model rounds served for this provider. Larger than
	// Requests when a multi-round tool loop (local web_search) ran against it.
	ModelRounds  int64   `json:"modelRounds,omitempty"`
	RPM          float64 `json:"rpm"`          // requests/min over the last 5 min
	TPM          float64 `json:"tpm"`          // tokens/min over the last 5 min
	TokensPerSec float64 `json:"tokensPerSec"` // output tokens per second of latency
	InFlight     int64   `json:"inFlight"`
	PeakInFlight int64   `json:"peakInFlight"`
	FailStreak   int64   `json:"failStreak"`
	MaxStreak    int64   `json:"maxFailStreak"`
	LastOk       int64   `json:"lastOk"`
	LastFail     int64   `json:"lastFail"`
	LastUsed     int64   `json:"lastUsed"`
	Healthy      bool    `json:"healthy"`
	// Cache telemetry, weighted over this provider's events that reported it.
	CacheReadInputTokens     int64 `json:"cacheReadInputTokens,omitempty"`
	CacheCreationInputTokens int64 `json:"cacheCreationInputTokens,omitempty"`
	// CacheHitRate is the token-weighted cache-read share of input, in percent,
	// -1 when no event reported cache telemetry (so the UI renders "—"). Not
	// omitempty: a genuine 0% must serialize, only -1 means "nothing observable".
	CacheHitRate          float64 `json:"cacheHitRate"`
	CacheObservedRequests int64   `json:"cacheObservedRequests,omitempty"`
}

// successRate returns the success percentage, or -1 when there is no traffic so
// the UI can render "—" instead of a misleading 0%.
//
// Cancellations are excluded from the denominator: they measure client
// behaviour, not provider reliability, so a user who habitually aborts long
// answers must not make a perfectly healthy provider look like it is failing.
// A provider whose only traffic was canceled therefore reports -1 (unknown)
// rather than 0%.
func (c *counter) successRate() float64 {
	// Decided means success or failed: cancellations and proxy faults count
	// toward volume only, so neither moves the rate.
	return rateOf(c.success, c.success+c.failed)
}

// rateOf is the shared success-percentage formula: -1 when nothing was decided,
// otherwise success as a percentage of the decided requests. Bucket-derived
// stats reuse it so a window-scoped rate is defined identically to an all-time
// one; buckets have no canceled counter, so their decided count is success+failed.
func rateOf(success, decided int64) float64 {
	if decided <= 0 {
		return -1
	}
	return float64(success) * 100 / float64(decided)
}

// tokensPerSec is output tokens divided by total latency seconds — a throughput
// figure comparable across providers regardless of response length.
//
// It is reported only once there is enough measured latency for the ratio to
// mean anything: with a sub-100ms total (a local or mocked upstream, where each
// request rounds to 0ms) the division yields millions of tokens/sec, which is
// arithmetically correct and completely misleading.
func (c *counter) tokensPerSec() float64 {
	const minLatencyMsForRate = 100
	if c.totalLatencyMs < minLatencyMsForRate {
		return 0
	}
	return float64(c.outputTokens) / (float64(c.totalLatencyMs) / 1000)
}

// rateWindowMins is the trailing window used for the live RPM/TPM figures.
const rateWindowMins = 5

// ratesLocked computes requests/min and tokens/min over the trailing window.
func ratesLocked(minutes map[int64]*Bucket, nowMinute int64) (rpm, tpm float64) {
	var reqs, toks int64
	for i := int64(0); i < rateWindowMins; i++ {
		if b := minutes[nowMinute-i]; b != nil {
			reqs += b.Requests
			toks += b.InputTokens + b.OutputTokens
		}
	}
	return float64(reqs) / rateWindowMins, float64(toks) / rateWindowMins
}

func (s *store) providerStatLocked(id string, p *providerAgg, nowMinute int64) ProviderStat {
	rpm, tpm := ratesLocked(p.minutes, nowMinute)
	return ProviderStat{
		ProviderID:   id,
		ProviderName: p.name,
		Requests:     p.requests,
		Success:      p.success,
		Failed:       p.failed,
		Canceled:     p.canceled,
		Streamed:     p.streamed,
		SuccessRate:  p.successRate(),
		AvgLatencyMs: p.avg(),
		AvgTTFBMs:    p.avgTTFB(),
		InputTokens:  p.inputTokens,
		OutputTokens: p.outputTokens,
		CostUSD:      p.costUSD,
		ModelRounds:  p.modelRounds,
		RPM:          rpm,
		TPM:          tpm,
		TokensPerSec: p.tokensPerSec(),
		InFlight:     p.inFlight,
		PeakInFlight: p.peakFlight,
		FailStreak:   p.curStreak,
		MaxStreak:    p.maxStreak,
		LastOk:       p.lastOkMs,
		LastFail:     p.lastFailMs,
		LastUsed:     p.lastUsed,
		// Healthy is a live signal, not a historical one: three consecutive
		// failures with no success since marks a provider as down.
		Healthy:                  p.curStreak < 3,
		CacheReadInputTokens:     p.cacheReadInputTokens,
		CacheCreationInputTokens: p.cacheCreationInputTokens,
		CacheHitRate:             p.cacheAgg.hitRate(),
		CacheObservedRequests:    p.cacheObservedRequests,
	}
}

// ProviderFailureStreak returns a provider's current consecutive-failure count
// and the timestamp (Unix ms) of its most recent failure, plus whether the
// provider is known at all.
//
// This is the same curStreak/lastFailMs pair behind ProviderStat.FailStreak and
// ProviderStat.Healthy, exposed on its own so the forwarder can consult it per
// request without building a full ProviderStat (which computes rates and walks
// the minute buckets). Keeping one source of truth is deliberate: a provider the
// panel shows as unhealthy is exactly the one the forwarder deprioritizes — see
// proxy/forward_cooldown.go.
//
// ok is false for a provider with no recorded traffic, which callers should read
// as "no evidence against it", not "unhealthy".
func ProviderFailureStreak(providerID string) (streak int64, lastFailMs int64, ok bool) {
	if providerID == "" {
		return 0, 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.byProvider[providerID]
	if p == nil {
		return 0, 0, false
	}
	return p.curStreak, p.lastFailMs, true
}

// ProviderStats returns per-provider aggregates, busiest first.
func ProviderStats() []ProviderStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	nowMinute := time.Now().UnixMilli() / 60000
	out := make([]ProviderStat, 0, len(s.byProvider))
	for id, p := range s.byProvider {
		out = append(out, s.providerStatLocked(id, p, nowMinute))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Requests > out[j].Requests })
	return out
}

// ProviderStatsWindow returns per-provider aggregates restricted to the last
// `hours`, busiest first. It backs the Stats tab's range filter, where the
// all-time counters of ProviderStats would make the selector look inert.
//
// Volume, outcome, token, cost and latency figures are summed from the retained
// time-series buckets. Everything else a ProviderStat carries is a live signal
// rather than a windowed total — in-flight, failure streak, last-used — and is
// copied from the provider as-is; ranking a provider "unhealthy an hour ago" is
// not what those fields mean.
//
// Sub-window granularity follows the same rule as apiGetForwardHistory: ranges
// up to bucketWindowMins are served from the per-minute buckets, longer ones
// from the hourly rollups. Per-minute buckets are memory-only, so a short window
// reads empty for a while after a restart.
//
// AvgTTFBMs, Canceled, Streamed and TokensPerSec are left zero: buckets do not
// record them, and a windowed view must not silently substitute all-time values.
// The cache ratio, by contrast, is derived strictly from the buckets inside the
// window (buckets carry the same population-bounded cache sums the lifetime
// counter does): a window that saw no cache telemetry reports -1 ("unknown"),
// never a figure summed outside the window.
func ProviderStatsWindow(hours int) []ProviderStat {
	if hours <= 0 {
		return ProviderStats()
	}
	useMinutes := hours*60 <= bucketWindowMins
	now := time.Now().UnixMilli()

	var cutoff int64
	var windowMins float64
	if useMinutes {
		cutoff = now/60000 - int64(hours*60) + 1
		windowMins = float64(hours * 60)
	} else {
		if hours > hourWindowHours {
			hours = hourWindowHours
		}
		cutoff = now/3600000 - int64(hours) + 1
		windowMins = float64(hours) * 60
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]ProviderStat, 0, len(s.byProvider))
	for id, p := range s.byProvider {
		src := p.hours
		if useMinutes {
			src = p.minutes
		}
		var agg Bucket
		for k, b := range src {
			if k < cutoff {
				continue
			}
			agg.Requests += b.Requests
			agg.Success += b.Success
			agg.Failed += b.Failed
			agg.InputTokens += b.InputTokens
			agg.OutputTokens += b.OutputTokens
			agg.CostUSD += b.CostUSD
			agg.ModelRounds += b.ModelRounds
			agg.SumLatencyMs += b.SumLatencyMs
			agg.CacheReadInputTokens += b.CacheReadInputTokens
			agg.CacheCreationInputTokens += b.CacheCreationInputTokens
			agg.CacheObservedInputTokens += b.CacheObservedInputTokens
			agg.CacheObservedRequests += b.CacheObservedRequests
		}

		st := ProviderStat{
			ProviderID:   id,
			ProviderName: p.name,
			Requests:     agg.Requests,
			Success:      agg.Success,
			Failed:       agg.Failed,
			SuccessRate:  rateOf(agg.Success, agg.Success+agg.Failed),
			InputTokens:  agg.InputTokens,
			OutputTokens: agg.OutputTokens,
			CostUSD:      agg.CostUSD,
			ModelRounds:  agg.ModelRounds,
			// Cache ratio derived from exactly the buckets in the window, over the
			// reporting population — never the lifetime figure, never an average
			// of per-bucket rates. -1 when the window saw no cache telemetry.
			CacheReadInputTokens:     agg.CacheReadInputTokens,
			CacheCreationInputTokens: agg.CacheCreationInputTokens,
			CacheHitRate:             agg.cacheHitRate(),
			CacheObservedRequests:    agg.CacheObservedRequests,
			// Live signals, deliberately not windowed.
			InFlight:     p.inFlight,
			PeakInFlight: p.peakFlight,
			FailStreak:   p.curStreak,
			MaxStreak:    p.maxStreak,
			LastOk:       p.lastOkMs,
			LastFail:     p.lastFailMs,
			LastUsed:     p.lastUsed,
			Healthy:      p.curStreak < 3,
		}
		if agg.Requests > 0 {
			st.AvgLatencyMs = agg.SumLatencyMs / agg.Requests
		}
		if windowMins > 0 {
			// Average rate across the window, not the 5-minute live rate: mixing
			// the two would put a 30-day column next to a 5-minute one.
			st.RPM = float64(agg.Requests) / windowMins
			st.TPM = float64(agg.InputTokens+agg.OutputTokens) / windowMins
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Requests > out[j].Requests })
	return out
}

// rangeBucketBounds resolves an arbitrary [fromMs, toMs] window (Unix ms;
// toMs <= 0 means now) into the granularity to read and the inclusive
// bucket-key bounds that cover it, clamped to what retention keeps. It backs
// the custom-range pickers on the Stats tab the way ProviderStatsWindow backs
// the hour presets.
//
// A window lying entirely inside the per-minute coverage (the last
// bucketWindowMins) is served exactly from the minute buckets. Anything older
// can only come from the hourly rollups, whose edge buckets are counted in
// full — a window cutting an hour part-way widens by up to an hour per side
// rather than silently dropping the partial edge, so lo floors the window
// start and hi keeps the last bucket that begins before the window end.
// Windows reaching past the hourly retention clamp forward instead of
// quietly reading as empty.
func rangeBucketBounds(fromMs, toMs int64) (useMinutes bool, lo, hi int64, windowMins float64) {
	now := time.Now().UnixMilli()
	if toMs <= 0 || toMs > now {
		toMs = now
	}
	if fromMs > toMs {
		fromMs = toMs
	}
	if minFrom := (now/3600000 - hourWindowHours) * 3600000; fromMs < minFrom {
		fromMs = minFrom
	}
	if fromMs >= now-int64(bucketWindowMins)*60000 {
		return true, fromMs / 60000, (toMs - 1) / 60000, float64(toMs-fromMs) / 60000
	}
	return false, fromMs / 3600000, (toMs - 1) / 3600000, float64(toMs-fromMs) / 60000
}

// sumBucketsBetween folds the buckets whose keys lie in [lo, hi] into one
// aggregate. Caller holds s.mu.
func sumBucketsBetween(src map[int64]*Bucket, lo, hi int64) Bucket {
	var agg Bucket
	for k, b := range src {
		if k < lo || k > hi {
			continue
		}
		agg.Requests += b.Requests
		agg.Success += b.Success
		agg.Failed += b.Failed
		agg.InputTokens += b.InputTokens
		agg.OutputTokens += b.OutputTokens
		agg.CostUSD += b.CostUSD
		agg.ModelRounds += b.ModelRounds
		agg.SumLatencyMs += b.SumLatencyMs
		agg.CacheReadInputTokens += b.CacheReadInputTokens
		agg.CacheCreationInputTokens += b.CacheCreationInputTokens
		agg.CacheObservedInputTokens += b.CacheObservedInputTokens
		agg.CacheObservedRequests += b.CacheObservedRequests
	}
	return agg
}

// ProviderStatsRange returns per-provider aggregates over the arbitrary
// [fromMs, toMs] window (Unix ms; toMs <= 0 means now), busiest first. It
// backs the Stats tab's custom range, where the presets' "last N hours"
// anchoring cannot express a frozen window.
//
// Granularity and edge rounding follow rangeBucketBounds. The same live-signal
// rule as ProviderStatsWindow applies: in-flight, failure streaks and
// last-used are current rather than historical, and TTFB, canceled and
// streamed stay zero because buckets do not record them. RPM and TPM are the
// average over the requested span (after the retention clamp), not the
// five-minute live rate.
func ProviderStatsRange(fromMs, toMs int64) []ProviderStat {
	useMinutes, lo, hi, windowMins := rangeBucketBounds(fromMs, toMs)

	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]ProviderStat, 0, len(s.byProvider))
	for id, p := range s.byProvider {
		src := p.hours
		if useMinutes {
			src = p.minutes
		}
		agg := sumBucketsBetween(src, lo, hi)
		st := ProviderStat{
			ProviderID:   id,
			ProviderName: p.name,
			Requests:     agg.Requests,
			Success:      agg.Success,
			Failed:       agg.Failed,
			SuccessRate:  rateOf(agg.Success, agg.Success+agg.Failed),
			InputTokens:  agg.InputTokens,
			OutputTokens: agg.OutputTokens,
			CostUSD:      agg.CostUSD,
			ModelRounds:  agg.ModelRounds,
			// Cache ratio derived from exactly the buckets in the window, over the
			// reporting population — matching ProviderStatsWindow.
			CacheReadInputTokens:     agg.CacheReadInputTokens,
			CacheCreationInputTokens: agg.CacheCreationInputTokens,
			CacheHitRate:             agg.cacheHitRate(),
			CacheObservedRequests:    agg.CacheObservedRequests,
			// Live signals, deliberately not windowed.
			InFlight:     p.inFlight,
			PeakInFlight: p.peakFlight,
			FailStreak:   p.curStreak,
			MaxStreak:    p.maxStreak,
			LastOk:       p.lastOkMs,
			LastFail:     p.lastFailMs,
			LastUsed:     p.lastUsed,
			Healthy:      p.curStreak < 3,
		}
		if agg.Requests > 0 {
			st.AvgLatencyMs = agg.SumLatencyMs / agg.Requests
		}
		if windowMins > 0 {
			st.RPM = float64(agg.Requests) / windowMins
			st.TPM = float64(agg.InputTokens+agg.OutputTokens) / windowMins
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Requests > out[j].Requests })
	return out
}

// ProviderFailureState reports one provider's CURRENT consecutive-failure streak
// and the timestamp of the most recent failure (UnixMilli, 0 when none).
//
// This exists so a caller can implement a cooldown policy without keeping its own
// streak counter. The streak maintained by Record is already the authoritative
// one — it is what ProviderStat.Healthy is derived from and what persist.go saves
// and restores — so a second copy elsewhere would inevitably disagree with the
// number the admin panel shows.
//
// Both values are zero for an unknown provider, which reads naturally as "no
// failures on record".
//
// Note that cancellations move neither value: Record deliberately leaves the
// streak untouched for a client disconnect, so a user who habitually aborts long
// answers cannot cool down a perfectly healthy provider.
func ProviderFailureState(id string) (streak int64, lastFailMs int64) {
	if id == "" {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.byProvider[id]
	if p == nil {
		return 0, 0
	}
	return p.curStreak, p.lastFailMs
}

// ModelStat is one model's traffic within a provider.
type ModelStat struct {
	Model        string  `json:"model"`
	Requests     int64   `json:"requests"`
	Success      int64   `json:"success"`
	Failed       int64   `json:"failed"`
	SuccessRate  float64 `json:"successRate"`
	AvgLatencyMs int64   `json:"avgLatencyMs"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	CostUSD      float64 `json:"costUsd"`
	LastUsed     int64   `json:"lastUsed"`
}

// AccountStat is one Kiro account's traffic within a provider. It is only
// populated for the Kiro pool, where Record receives an AccountID.
type AccountStat struct {
	AccountID    string  `json:"accountId"`
	AccountLabel string  `json:"accountLabel,omitempty"`
	Requests     int64   `json:"requests"`
	Success      int64   `json:"success"`
	Failed       int64   `json:"failed"`
	SuccessRate  float64 `json:"successRate"`
	AvgLatencyMs int64   `json:"avgLatencyMs"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	LastUsed     int64   `json:"lastUsed"`
}

// StatusStat is one HTTP status code's count within a provider.
type StatusStat struct {
	Status int   `json:"status"`
	Count  int64 `json:"count"`
}

// ProviderDetail is the full drill-down for one provider.
type ProviderDetail struct {
	ProviderStat
	Percentiles Percentiles   `json:"percentiles"`
	Models      []ModelStat   `json:"models"`
	Accounts    []AccountStat `json:"accounts"`
	Statuses    []StatusStat  `json:"statuses"`
	RecentErrs  []ErrorSample `json:"recentErrors"`
	Minutes     []Bucket      `json:"minutes"`
	// WindowHours is 0 for all-time, >0 when the headline ProviderStat numbers
	// are scoped to a time window (matching the Stats tab's range selector).
	// Models/Accounts/Statuses are always all-time because buckets do not carry
	// per-model or per-account breakdowns; live signals (InFlight etc.) are
	// always current.
	WindowHours int `json:"windowHours,omitempty"`
	// WindowFrom/WindowTo echo the effective coverage of a custom [from, to]
	// window in Unix ms — the rounded-out bucket bounds, not the raw request —
	// so the UI can label exactly what the numbers cover. Zero for preset and
	// all-time views.
	WindowFrom int64 `json:"windowFrom,omitempty"`
	WindowTo   int64 `json:"windowTo,omitempty"`
}

// ProviderDetailFor returns the drill-down for one provider. found is false when
// the provider has no recorded traffic.
func ProviderDetailFor(id string, minutes int) (ProviderDetail, bool) {
	if minutes <= 0 || minutes > bucketWindowMins {
		minutes = 60
	}
	s.mu.Lock()
	p := s.byProvider[id]
	if p == nil {
		s.mu.Unlock()
		return ProviderDetail{}, false
	}
	nowMinute := time.Now().UnixMilli() / 60000
	d := ProviderDetail{ProviderStat: s.providerStatLocked(id, p, nowMinute)}

	for m, c := range p.byModel {
		d.Models = append(d.Models, ModelStat{
			Model:        m,
			Requests:     c.requests,
			Success:      c.success,
			Failed:       c.failed,
			SuccessRate:  c.successRate(),
			AvgLatencyMs: c.avg(),
			InputTokens:  c.inputTokens,
			OutputTokens: c.outputTokens,
			CostUSD:      c.costUSD,
			LastUsed:     c.lastUsed,
		})
	}
	for aid, a := range p.byAccount {
		d.Accounts = append(d.Accounts, AccountStat{
			AccountID:    aid,
			AccountLabel: a.label,
			Requests:     a.requests,
			Success:      a.success,
			Failed:       a.failed,
			SuccessRate:  a.successRate(),
			AvgLatencyMs: a.avg(),
			InputTokens:  a.inputTokens,
			OutputTokens: a.outputTokens,
			LastUsed:     a.lastUsed,
		})
	}
	for code, n := range p.byStatus {
		d.Statuses = append(d.Statuses, StatusStat{Status: code, Count: n})
	}
	d.RecentErrs = append([]ErrorSample(nil), p.recentErrs...)
	// Newest error first, matching the event log's ordering.
	for i, j := 0, len(d.RecentErrs)-1; i < j; i, j = i+1, j-1 {
		d.RecentErrs[i], d.RecentErrs[j] = d.RecentErrs[j], d.RecentErrs[i]
	}
	d.Minutes = seriesLocked(p.minutes, nowMinute, minutes, 1)
	s.mu.Unlock()

	sort.Slice(d.Models, func(i, j int) bool { return d.Models[i].Requests > d.Models[j].Requests })
	sort.Slice(d.Accounts, func(i, j int) bool { return d.Accounts[i].Requests > d.Accounts[j].Requests })
	sort.Slice(d.Statuses, func(i, j int) bool { return d.Statuses[i].Count > d.Statuses[j].Count })

	d.Percentiles = percentilesFor(id, 0)
	return d, true
}

// ProviderDetailWindow is like ProviderDetailFor but scopes the headline
// ProviderStat numbers to the given time window (same bucket logic as
// ProviderStatsWindow). Models/Accounts/Statuses remain all-time because
// buckets do not carry per-dimension breakdowns; live signals (InFlight,
// FailStreak, LastOk, Healthy) are always current.
//
// hours <= 0 falls through to ProviderDetailFor (all-time). minutes controls
// the per-minute sparkline width, same as ProviderDetailFor.
func ProviderDetailWindow(id string, hours, minutes int) (ProviderDetail, bool) {
	if hours <= 0 {
		return ProviderDetailFor(id, minutes)
	}
	if minutes <= 0 || minutes > bucketWindowMins {
		minutes = 60
	}

	useMinutes := hours*60 <= bucketWindowMins
	now := time.Now().UnixMilli()

	var cutoff int64
	var windowMins float64
	if useMinutes {
		nowMinute := now / 60000
		cutoff = nowMinute - int64(hours*60) + 1
		windowMins = float64(hours * 60)
	} else {
		if hours > hourWindowHours {
			hours = hourWindowHours
		}
		nowHour := now / 3600000
		cutoff = nowHour - int64(hours) + 1
		windowMins = float64(hours) * 60
	}

	s.mu.Lock()
	p := s.byProvider[id]
	if p == nil {
		s.mu.Unlock()
		return ProviderDetail{}, false
	}
	nowMinute := now / 60000

	// Aggregate the windowed buckets into a synthetic ProviderStat. Live
	// signals come from the live counters, not the historical buckets.
	src := p.hours
	if useMinutes {
		src = p.minutes
	}
	var agg Bucket
	for k, b := range src {
		if k < cutoff {
			continue
		}
		agg.Requests += b.Requests
		agg.Success += b.Success
		agg.Failed += b.Failed
		agg.InputTokens += b.InputTokens
		agg.OutputTokens += b.OutputTokens
		agg.CostUSD += b.CostUSD
		agg.SumLatencyMs += b.SumLatencyMs
		agg.CacheReadInputTokens += b.CacheReadInputTokens
		agg.CacheCreationInputTokens += b.CacheCreationInputTokens
		agg.CacheObservedInputTokens += b.CacheObservedInputTokens
		agg.CacheObservedRequests += b.CacheObservedRequests
	}
	rpm, tpm := ratesLocked(p.minutes, nowMinute)
	windowed := ProviderStat{
		ProviderID:   id,
		ProviderName: p.name,
		Requests:     agg.Requests,
		Success:      agg.Success,
		Failed:       agg.Failed,
		SuccessRate:  rateOf(agg.Success, agg.Success+agg.Failed),
		InputTokens:  agg.InputTokens,
		OutputTokens: agg.OutputTokens,
		CostUSD:      agg.CostUSD,
		// Cache ratio derived from exactly the buckets in the window (same
		// population rule as ProviderStatsWindow), never the lifetime figure.
		CacheReadInputTokens:     agg.CacheReadInputTokens,
		CacheCreationInputTokens: agg.CacheCreationInputTokens,
		CacheHitRate:             agg.cacheHitRate(),
		CacheObservedRequests:    agg.CacheObservedRequests,
		// Live signals.
		InFlight:     p.inFlight,
		PeakInFlight: p.peakFlight,
		FailStreak:   p.curStreak,
		MaxStreak:    p.maxStreak,
		LastOk:       p.lastOkMs,
		LastFail:     p.lastFailMs,
		LastUsed:     p.lastUsed,
		Healthy:      p.curStreak < 3,
		RPM:          rpm,
		TPM:          tpm,
	}
	if agg.Requests > 0 {
		windowed.AvgLatencyMs = agg.SumLatencyMs / agg.Requests
	}
	if windowMins > 0 {
		// Override RPM/TPM with the window average, matching ProviderStatsWindow.
		windowed.RPM = float64(agg.Requests) / windowMins
		windowed.TPM = float64(agg.InputTokens+agg.OutputTokens) / windowMins
	}

	d := ProviderDetail{ProviderStat: windowed, WindowHours: hours}

	// Models/Accounts/Statuses are all-time. The bucket maps do not carry
	// per-dimension breakdowns, and reconstructing them from the event ring
	// would be partial for windows longer than the ring covers.
	fillDetailBreakdownLocked(&d, p)
	d.Minutes = seriesLocked(p.minutes, nowMinute, minutes, 1)
	s.mu.Unlock()

	sort.Slice(d.Models, func(i, j int) bool { return d.Models[i].Requests > d.Models[j].Requests })
	sort.Slice(d.Accounts, func(i, j int) bool { return d.Accounts[i].Requests > d.Accounts[j].Requests })
	sort.Slice(d.Statuses, func(i, j int) bool { return d.Statuses[i].Count > d.Statuses[j].Count })

	d.Percentiles = percentilesFor(id, 0)
	return d, true
}

// fillDetailBreakdownLocked attaches the all-time breakdown (models, accounts,
// statuses, recent errors) to a detail under construction. Caller holds s.mu.
func fillDetailBreakdownLocked(d *ProviderDetail, p *providerAgg) {
	for m, c := range p.byModel {
		d.Models = append(d.Models, ModelStat{
			Model:        m,
			Requests:     c.requests,
			Success:      c.success,
			Failed:       c.failed,
			SuccessRate:  c.successRate(),
			AvgLatencyMs: c.avg(),
			InputTokens:  c.inputTokens,
			OutputTokens: c.outputTokens,
			CostUSD:      c.costUSD,
			LastUsed:     c.lastUsed,
		})
	}
	for aid, a := range p.byAccount {
		d.Accounts = append(d.Accounts, AccountStat{
			AccountID:    aid,
			AccountLabel: a.label,
			Requests:     a.requests,
			Success:      a.success,
			Failed:       a.failed,
			SuccessRate:  a.successRate(),
			AvgLatencyMs: a.avg(),
			InputTokens:  a.inputTokens,
			OutputTokens: a.outputTokens,
			LastUsed:     a.lastUsed,
		})
	}
	for code, n := range p.byStatus {
		d.Statuses = append(d.Statuses, StatusStat{Status: code, Count: n})
	}
	d.RecentErrs = append([]ErrorSample(nil), p.recentErrs...)
	for i, j := 0, len(d.RecentErrs)-1; i < j; i, j = i+1, j-1 {
		d.RecentErrs[i], d.RecentErrs[j] = d.RecentErrs[j], d.RecentErrs[i]
	}
}

// rangeSeriesLocked materialises the buckets with keys in [lo, hi], oldest
// first, gaps filled by empty buckets. Caller holds s.mu.
func rangeSeriesLocked(m map[int64]*Bucket, lo, hi int64) []Bucket {
	if hi < lo {
		return []Bucket{}
	}
	out := make([]Bucket, 0, hi-lo+1)
	for k := lo; k <= hi; k++ {
		if b := m[k]; b != nil {
			out = append(out, b.derive())
		} else {
			out = append(out, Bucket{Minute: k})
		}
	}
	return out
}

// ProviderDetailRange is ProviderDetailWindow for an arbitrary [fromMs, toMs]
// window (Unix ms; toMs <= 0 means now), backing the Stats tab's custom range.
// Granularity and edge rounding follow ProviderStatsRange: minute buckets when
// the whole window is covered by memory, hourly rollups otherwise with edge
// buckets counted in full. The sparkline plots the window's own buckets rather
// than a fixed-width recent slice, and WindowFrom/WindowTo echo the effective
// rounded-out coverage. Models/Accounts/Statuses stay all-time for the same
// reason as every other window.
func ProviderDetailRange(id string, fromMs, toMs int64) (ProviderDetail, bool) {
	useMinutes, lo, hi, windowMins := rangeBucketBounds(fromMs, toMs)
	unitMs := int64(3600000)
	if useMinutes {
		unitMs = 60000
	}

	s.mu.Lock()
	p := s.byProvider[id]
	if p == nil {
		s.mu.Unlock()
		return ProviderDetail{}, false
	}
	src := p.hours
	if useMinutes {
		src = p.minutes
	}
	agg := sumBucketsBetween(src, lo, hi)

	windowed := ProviderStat{
		ProviderID:               id,
		ProviderName:             p.name,
		Requests:                 agg.Requests,
		Success:                  agg.Success,
		Failed:                   agg.Failed,
		SuccessRate:              rateOf(agg.Success, agg.Success+agg.Failed),
		InputTokens:              agg.InputTokens,
		OutputTokens:             agg.OutputTokens,
		CostUSD:                  agg.CostUSD,
		CacheReadInputTokens:     agg.CacheReadInputTokens,
		CacheCreationInputTokens: agg.CacheCreationInputTokens,
		CacheHitRate:             agg.cacheHitRate(),
		CacheObservedRequests:    agg.CacheObservedRequests,
		InFlight:                 p.inFlight,
		PeakInFlight:             p.peakFlight,
		FailStreak:               p.curStreak,
		MaxStreak:                p.maxStreak,
		LastOk:                   p.lastOkMs,
		LastFail:                 p.lastFailMs,
		LastUsed:                 p.lastUsed,
		Healthy:                  p.curStreak < 3,
	}
	if agg.Requests > 0 {
		windowed.AvgLatencyMs = agg.SumLatencyMs / agg.Requests
	}
	if windowMins > 0 {
		// Override RPM/TPM with the window average, matching ProviderDetailWindow.
		windowed.RPM = float64(agg.Requests) / windowMins
		windowed.TPM = float64(agg.InputTokens+agg.OutputTokens) / windowMins
	}

	d := ProviderDetail{ProviderStat: windowed, WindowFrom: lo * unitMs, WindowTo: (hi + 1) * unitMs}
	fillDetailBreakdownLocked(&d, p)
	d.Minutes = rangeSeriesLocked(src, lo, hi)
	s.mu.Unlock()

	sort.Slice(d.Models, func(i, j int) bool { return d.Models[i].Requests > d.Models[j].Requests })
	sort.Slice(d.Accounts, func(i, j int) bool { return d.Accounts[i].Requests > d.Accounts[j].Requests })
	sort.Slice(d.Statuses, func(i, j int) bool { return d.Statuses[i].Count > d.Statuses[j].Count })

	d.Percentiles = percentilesFor(id, 0)
	return d, true
}

// seriesLocked materialises the last n buckets ending at now, oldest first, with
// gaps filled by empty buckets. step is 1 for both minute and hour maps (the key
// unit differs, not the stride). Caller holds s.mu.
func seriesLocked(m map[int64]*Bucket, now int64, n int, step int64) []Bucket {
	out := make([]Bucket, 0, n)
	for i := int64(n) - 1; i >= 0; i -= step {
		k := now - i
		if b := m[k]; b != nil {
			out = append(out, b.derive())
		} else {
			out = append(out, Bucket{Minute: k})
		}
	}
	return out
}

// MinuteHistoryFor returns the last `minutes` per-minute buckets for one
// provider, oldest first. An empty id aggregates across all providers.
//
// This exists because HistoryFor is hour-granular: asking it for one hour yields
// a single bar, which is not a trend. Short ranges therefore read the per-minute
// buckets instead.
//
// Unlike the hourly rollups, per-minute buckets are in-memory only (they are not
// written to the persisted snapshot) and are pruned after bucketWindowMins, so
// this series restarts empty after a process restart.
func MinuteHistoryFor(id string, minutes int) []Bucket {
	if minutes <= 0 || minutes > bucketWindowMins {
		minutes = 60
	}
	nowMinute := time.Now().UnixMilli() / 60000

	s.mu.Lock()
	defer s.mu.Unlock()

	if id != "" {
		p := s.byProvider[id]
		if p == nil {
			return []Bucket{}
		}
		return seriesLocked(p.minutes, nowMinute, minutes, 1)
	}
	// s.buckets is the global per-minute series, already aggregated on write, so
	// there is nothing to merge here.
	return seriesLocked(s.buckets, nowMinute, minutes, 1)
}

// HistoryFor returns the last `hours` hourly buckets for one provider, oldest
// first. An empty id returns the aggregate across all providers.
func HistoryFor(id string, hours int) []Bucket {
	if hours <= 0 || hours > hourWindowHours {
		hours = 24
	}
	nowHour := time.Now().UnixMilli() / 3600000

	s.mu.Lock()
	defer s.mu.Unlock()

	if id != "" {
		p := s.byProvider[id]
		if p == nil {
			return []Bucket{}
		}
		return seriesLocked(p.hours, nowHour, hours, 1)
	}

	// Aggregate every provider's hourly buckets into one series.
	merged := make(map[int64]*Bucket, hours)
	for _, p := range s.byProvider {
		for k, b := range p.hours {
			if k < nowHour-int64(hours) {
				continue
			}
			t := merged[k]
			if t == nil {
				t = &Bucket{Minute: k}
				merged[k] = t
			}
			t.Requests += b.Requests
			t.Success += b.Success
			t.Failed += b.Failed
			t.InputTokens += b.InputTokens
			t.OutputTokens += b.OutputTokens
			t.CostUSD += b.CostUSD
			t.SumLatencyMs += b.SumLatencyMs
			t.CacheReadInputTokens += b.CacheReadInputTokens
			t.CacheCreationInputTokens += b.CacheCreationInputTokens
			t.CacheObservedInputTokens += b.CacheObservedInputTokens
			t.CacheObservedRequests += b.CacheObservedRequests
		}
	}
	return seriesLocked(merged, nowHour, hours, 1)
}

// HistoryRangeFor returns the buckets covering the arbitrary [fromMs, toMs]
// window for one provider (an empty id aggregates across all providers),
// oldest first, with gaps filled by empty buckets. Granularity follows
// rangeBucketBounds, and the returned unit names it so clients can label the
// axis. Bucket.Minute carries the raw bucket key in its own unit (epoch
// minutes or epoch hours), matching HistoryFor.
func HistoryRangeFor(id string, fromMs, toMs int64) (unit string, buckets []Bucket) {
	useMinutes, lo, hi, _ := rangeBucketBounds(fromMs, toMs)
	unit = "hour"
	if useMinutes {
		unit = "minute"
	}
	if hi < lo {
		return unit, []Bucket{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	merged := make(map[int64]*Bucket, hi-lo+1)
	if id != "" {
		p := s.byProvider[id]
		if p == nil {
			return unit, []Bucket{}
		}
		src := p.hours
		if useMinutes {
			src = p.minutes
		}
		for k, b := range src {
			if k < lo || k > hi {
				continue
			}
			merged[k] = b
		}
	} else {
		for _, p := range s.byProvider {
			src := p.hours
			if useMinutes {
				src = p.minutes
			}
			for k, b := range src {
				if k < lo || k > hi {
					continue
				}
				t := merged[k]
				if t == nil {
					t = &Bucket{Minute: k}
					merged[k] = t
				}
				t.Requests += b.Requests
				t.Success += b.Success
				t.Failed += b.Failed
				t.InputTokens += b.InputTokens
				t.OutputTokens += b.OutputTokens
				t.CostUSD += b.CostUSD
				t.SumLatencyMs += b.SumLatencyMs
				t.CacheReadInputTokens += b.CacheReadInputTokens
				t.CacheCreationInputTokens += b.CacheCreationInputTokens
				t.CacheObservedInputTokens += b.CacheObservedInputTokens
				t.CacheObservedRequests += b.CacheObservedRequests
			}
		}
	}

	out := make([]Bucket, 0, hi-lo+1)
	for k := lo; k <= hi; k++ {
		if b := merged[k]; b != nil {
			out = append(out, b.derive())
		} else {
			out = append(out, Bucket{Minute: k})
		}
	}
	return unit, out
}

// RouteStat pairs a route's identity with its aggregated counters.
type RouteStat struct {
	RouteID      string `json:"routeId"`
	ClientModel  string `json:"clientModel"`
	TargetModel  string `json:"targetModel,omitempty"`
	ProviderID   string `json:"providerId"`
	Requests     int64  `json:"requests"`
	Success      int64  `json:"success"`
	Failed       int64  `json:"failed"`
	AvgLatencyMs int64  `json:"avgLatencyMs"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	LastUsed     int64  `json:"lastUsed"`
}

// RouteStats returns per-route aggregates, busiest first.
func RouteStats() []RouteStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]RouteStat, 0, len(s.byRoute))
	for id, r := range s.byRoute {
		out = append(out, RouteStat{
			RouteID:      id,
			ClientModel:  r.clientModel,
			TargetModel:  r.targetModel,
			ProviderID:   r.providerID,
			Requests:     r.requests,
			Success:      r.success,
			Failed:       r.failed,
			AvgLatencyMs: r.avg(),
			InputTokens:  r.inputTokens,
			OutputTokens: r.outputTokens,
			LastUsed:     r.lastUsed,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Requests > out[j].Requests })
	return out
}

// EventFilter selects and paginates events for the log view. Status is
// "success", "error", "canceled", or "" (any). Model is a case-insensitive
// substring matched against both client and target model names, or the whole
// name when ModelExact is set (picking "glm-5" from a list must not also return
// "glm-5.1"). SinceMs/UntilMs
// bound the time range (0 = unbounded). StatusCode filters on the exact HTTP
// status when non-zero.
type EventFilter struct {
	ProviderID string
	// ProviderIDs narrows to any of several providers (used with ProviderID empty).
	ProviderIDs []string
	AccountID   string
	Status      string
	StatusCode  int
	Model       string
	ModelExact  bool
	SinceMs     int64
	UntilMs     int64
	// CacheEligible keeps only the requests the cache analytics counts: usage the
	// upstream reported (not estimated, not the Kiro pool) with a cache figure
	// and an input total. MinCacheWrite additionally keeps those that wrote at
	// least that many tokens (0 = no minimum). Both therefore select exactly the
	// population a cache chart bar was drawn from.
	CacheEligible bool
	MinCacheWrite int64
	Offset        int
	Limit         int
}

func (f EventFilter) matches(e Event, model string) bool {
	if f.ProviderID != "" && e.ProviderID != f.ProviderID {
		return false
	}
	if len(f.ProviderIDs) > 0 {
		in := false
		for _, id := range f.ProviderIDs {
			if e.ProviderID == id {
				in = true
				break
			}
		}
		if !in {
			return false
		}
	}
	if f.AccountID != "" && e.AccountID != f.AccountID {
		return false
	}
	switch f.Status {
	case "success":
		// A refusal was served (Ok) but is not a success for the client; it
		// has its own filter value.
		if !e.Ok || e.Result == ResultRefused {
			return false
		}
	case ResultRefused:
		if e.Result != ResultRefused {
			return false
		}
	case "error":
		// "canceled" is a separate filter value and a separate counter, so the
		// error view must not double-count client disconnects as upstream errors.
		if e.Ok || e.Canceled {
			return false
		}
	case "canceled":
		if !e.Canceled {
			return false
		}
	}
	if f.StatusCode != 0 && e.Status != f.StatusCode {
		return false
	}
	if f.SinceMs != 0 && e.TimeMs < f.SinceMs {
		return false
	}
	if f.UntilMs != 0 && e.TimeMs > f.UntilMs {
		return false
	}
	if f.CacheEligible || f.MinCacheWrite > 0 {
		parts, _, ok := cacheEligibleParts(e)
		if !ok || parts.Write < f.MinCacheWrite {
			return false
		}
	}
	if model != "" {
		client, target := strings.ToLower(e.ClientModel), strings.ToLower(e.TargetModel)
		if f.ModelExact {
			if client != model && target != model {
				return false
			}
		} else if !strings.Contains(client, model) && !strings.Contains(target, model) {
			return false
		}
	}
	return true
}

// ModelCount is one client model in the event log: how many events it has
// there, and the target model it was usually rewritten to (empty when most of
// its requests went upstream under their own name).
type ModelCount struct {
	Model  string `json:"model"`
	Target string `json:"target,omitempty"`
	Count  int    `json:"count"`
}

// eventModelsLimit caps the model list: clients choose model names, so a stream
// of junk names must not turn the filter into thousands of options. Names past
// the cap stay reachable through the filter's free-text match.
const eventModelsLimit = 200

// EventModels lists the client models in the event log, most frequent first,
// so the log's model filter offers exactly the names it can find. Like the log
// itself it covers only the in-memory ring.
func EventModels() []ModelCount {
	type tally struct {
		count   int
		targets map[string]int
	}
	byModel := map[string]*tally{}
	s.mu.Lock()
	n := s.next
	if s.full {
		n = EventRingCapacity
	}
	for i := 0; i < n; i++ {
		e := &s.ring[i]
		if e.ClientModel == "" {
			continue
		}
		t := byModel[e.ClientModel]
		if t == nil {
			t = &tally{targets: map[string]int{}}
			byModel[e.ClientModel] = t
		}
		t.count++
		if e.TargetModel != "" && e.TargetModel != e.ClientModel {
			t.targets[e.TargetModel]++
		}
	}
	s.mu.Unlock()

	out := make([]ModelCount, 0, len(byModel))
	for model, t := range byModel {
		mc := ModelCount{Model: model, Count: t.count}
		best := 0
		for target, c := range t.targets {
			if c > best || (c == best && target < mc.Target) {
				mc.Target, best = target, c
			}
		}
		// A rewrite seen on a minority of requests is not "the" target.
		if best*2 <= t.count {
			mc.Target = ""
		}
		out = append(out, mc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Model < out[j].Model
	})
	if len(out) > eventModelsLimit {
		out = out[:eventModelsLimit]
	}
	return out
}

// Events returns events newest-first after applying the filter, plus the total
// number of matches before pagination.
func Events(f EventFilter) ([]Event, int) {
	s.mu.Lock()
	all := s.snapshotEventsLocked()
	s.mu.Unlock()

	model := strings.ToLower(f.Model)
	matched := make([]Event, 0, len(all))
	for _, e := range all {
		if f.matches(e, model) {
			matched = append(matched, e)
		}
	}

	total := len(matched)
	start := f.Offset
	if start < 0 {
		start = 0
	}
	if start > total {
		start = total
	}
	end := total
	if f.Limit > 0 && start+f.Limit < end {
		end = start + f.Limit
	}
	return matched[start:end], total
}

// snapshotEventsLocked returns a copy of the ring in newest-first order.
func (s *store) snapshotEventsLocked() []Event {
	var out []Event
	if !s.full {
		out = make([]Event, s.next)
		copy(out, s.ring[:s.next])
	} else {
		out = make([]Event, 0, EventRingCapacity)
		out = append(out, s.ring[s.next:]...)
		out = append(out, s.ring[:s.next]...)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Subscribe registers a live event subscriber and returns its channel plus a
// cancel function that must be called to release resources.
func Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, subscriberBuffer)
	s.mu.Lock()
	s.subscribers[ch] = struct{}{}
	s.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.subscribers, ch)
			s.mu.Unlock()
			close(ch)
		})
	}
	return ch, cancel
}

// TimeSeries returns the last `minutes` per-minute buckets ending at the
// current minute, oldest first, with gaps filled by empty buckets.
func TimeSeries(minutes int) []Bucket {
	if minutes <= 0 || minutes > bucketWindowMins {
		minutes = 60
	}
	nowMinute := time.Now().UnixMilli() / 60000

	s.mu.Lock()
	defer s.mu.Unlock()
	return seriesLocked(s.buckets, nowMinute, minutes, 1)
}

// Percentiles reports latency percentiles computed from successful events in
// the ring buffer.
type Percentiles struct {
	P50   int64 `json:"p50"`
	P95   int64 `json:"p95"`
	P99   int64 `json:"p99"`
	Count int   `json:"count"`
}

// LatencyPercentilesSince computes p50/p95/p99 over successful events in the
// ring that finished at or after sinceMs, so a "last 60 minutes" view can show
// percentiles for the same window as its request counts.
func LatencyPercentilesSince(sinceMs int64) Percentiles { return percentilesFor("", sinceMs) }

// percentilesFor computes latency percentiles over successful events in the
// ring, optionally restricted to one provider and to events at or after sinceMs
// (0 = the whole ring). Because the ring is bounded and in-memory, these are
// recent-window figures that reset on restart.
func percentilesFor(providerID string, sinceMs int64) Percentiles {
	s.mu.Lock()
	all := s.snapshotEventsLocked()
	s.mu.Unlock()

	lat := make([]int64, 0, len(all))
	for _, e := range all {
		if !e.Ok {
			continue
		}
		if providerID != "" && e.ProviderID != providerID {
			continue
		}
		if sinceMs != 0 && e.TimeMs < sinceMs {
			continue
		}
		lat = append(lat, e.LatencyMs)
	}
	if len(lat) == 0 {
		return Percentiles{}
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	pick := func(p float64) int64 {
		idx := int(float64(len(lat)-1) * p)
		return lat[idx]
	}
	return Percentiles{P50: pick(0.50), P95: pick(0.95), P99: pick(0.99), Count: len(lat)}
}

// RetentionStat says how much history the memory-only views cover, so a client
// can label a figure "since 11:03" instead of implying a longer window. The
// lifetime counters and hourly rollups are persisted and not described here.
type RetentionStat struct {
	// EventRingCapacity is the most events the log keeps; EventRingSize is how
	// many it holds now.
	EventRingCapacity int `json:"eventRingCapacity"`
	EventRingSize     int `json:"eventRingSize"`
	// EventRingOldestMs is the time of the oldest retained event, 0 when empty.
	EventRingOldestMs int64 `json:"eventRingOldestMs"`
	// MemorySinceMs is when the event ring and per-minute buckets began
	// collecting (process start or last reset).
	MemorySinceMs int64 `json:"memorySinceMs"`
	// MinuteSinceMs is how far back the per-minute series can answer: the later
	// of MemorySinceMs and the rolling two-hour window it is pruned to. Minutes
	// before it have no data, as opposed to zero requests.
	MinuteSinceMs int64 `json:"minuteSinceMs"`
	// EventLogSinceMs is the earliest moment the event log can answer for: the
	// oldest retained event once the ring has wrapped (older ones were
	// overwritten), otherwise when collection began — a quiet start is covered,
	// it just had no events.
	EventLogSinceMs int64 `json:"eventLogSinceMs"`
}

// MinuteSince is the earliest minute the per-minute series can answer for. The
// buckets are memory only and pruned after bucketWindowMins, so coverage starts
// at the later of when collection began and that rolling window; minutes before
// it have no data, which is not the same as zero requests.
func MinuteSince() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.minuteSinceLocked(time.Now().UnixMilli())
}

func (s *store) minuteSinceLocked(nowMs int64) int64 {
	since := s.sinceMs
	if floor := nowMs - int64(bucketWindowMins)*60_000; floor > since {
		since = floor
	}
	return since
}

// Retention reports the current coverage of the memory-only views.
func Retention() RetentionStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	size := s.next
	if s.full {
		size = EventRingCapacity
	}
	oldest := ringOldestLocked()
	logSince := s.sinceMs
	if s.wrapped && oldest > 0 {
		logSince = oldest
	}
	return RetentionStat{
		EventRingCapacity: EventRingCapacity,
		EventRingSize:     size,
		EventRingOldestMs: oldest,
		MemorySinceMs:     s.sinceMs,
		MinuteSinceMs:     s.minuteSinceLocked(time.Now().UnixMilli()),
		EventLogSinceMs:   logSince,
	}
}

// ProviderNames returns id -> display name for every provider with recorded
// traffic, so the UI can label filters without a separate config lookup.
func ProviderNames() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.byProvider))
	for id, p := range s.byProvider {
		out[id] = p.name
	}
	return out
}

// Reset clears all counters, events, and time-series data. Subscribers stay
// connected and will receive subsequent events. In-flight counts are preserved
// so requests still running do not underflow the gauge when they finish.
func Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	inflight := make(map[string]int64, len(s.byProvider))
	names := make(map[string]string, len(s.byProvider))
	for id, p := range s.byProvider {
		if p.inFlight > 0 {
			inflight[id] = p.inFlight
		}
		names[id] = p.name
	}

	s.ring = make([]Event, EventRingCapacity)
	s.next = 0
	s.full = false
	s.wrapped = false
	s.overall = counter{}
	s.byProvider = make(map[string]*providerAgg)
	s.byRoute = make(map[string]*routeAgg)
	s.byIP = make(map[string]*ipAgg)
	s.byKey = newKeyTable()
	s.byModel = newModelTable()
	s.buckets = make(map[int64]*Bucket)
	s.sinceMs = time.Now().UnixMilli()
	s.rollupsResetMs = s.sinceMs
	routeOutcomes.reset()

	// Re-seed provider entries so names survive the reset (the filter dropdown
	// would otherwise empty until traffic resumes) and in-flight stays balanced.
	for id, name := range names {
		p := newProviderAgg()
		p.name = name
		p.inFlight = inflight[id]
		p.peakFlight = inflight[id]
		s.byProvider[id] = p
	}
}

// ResetProvider clears counters, history and retained errors for one provider,
// leaving every other provider untouched. Events already in the shared ring are
// dropped for that provider so the log view agrees with the counters.
func ResetProvider(id string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	p := s.byProvider[id]
	if p == nil {
		return false
	}

	// Subtract this provider's lifetime totals from the aggregate. The ring holds
	// only the most recent events, so rebuilding the overall counter from it would
	// silently discard every older request — including all persisted history.
	s.overall.sub(p.counter)

	fresh := newProviderAgg()
	fresh.name = p.name
	fresh.inFlight = p.inFlight
	fresh.peakFlight = p.inFlight
	s.byProvider[id] = fresh
	s.rollupsResetMs = time.Now().UnixMilli()

	for rid, r := range s.byRoute {
		if r.providerID == id {
			delete(s.byRoute, rid)
		}
	}

	// Rebuild the ring and the per-minute series without this provider's events.
	// Both are recent-window views, so reconstructing them from the ring is exact.
	kept := s.snapshotEventsLocked()
	s.ring = make([]Event, EventRingCapacity)
	s.next = 0
	s.full = false
	s.buckets = make(map[int64]*Bucket)
	for i := len(kept) - 1; i >= 0; i-- {
		e := kept[i]
		if e.ProviderID == id {
			continue
		}
		s.ring[s.next] = e
		s.next = (s.next + 1) % EventRingCapacity
		if s.next == 0 {
			s.full = true
		}
		minute := e.TimeMs / 60000
		b := s.buckets[minute]
		if b == nil {
			b = &Bucket{Minute: minute}
			s.buckets[minute] = b
		}
		b.add(e)
	}
	return true
}
