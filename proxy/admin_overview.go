package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"kiro-go/apikey"
	"kiro-go/config"
	"kiro-go/logger"
	"kiro-go/metrics"
)

// GET /admin/api/overview: one read-only answer for the admin Overview page.
//
// Sources, and what each one is trusted for:
//
//   - The key store's usage_hourly (a year of per-key hourly rollups) gives the
//     logical totals, the series and the per-key ranking.
//   - Its request_events (raw rows, 30 days) give what needs a row per
//     request: latency percentiles, the model the client asked for, the price
//     version, the 5m/1h cache-write split and the pricing coverage.
//   - The metrics store gives upstream attempts, provider health and the route
//     outcome counters. Its cost estimate (costUsd) is never read.
//
// The Kiro pool is excluded wherever the source can tell it apart.
//
// A window is cut into whole clock hours, answered by usage_hourly, and at
// most two partial edge hours, answered by raw events, so a range starts and
// ends where it was asked to. An edge hour older than raw retention cannot be
// cut: the window is widened to that whole hour instead, and range.from or
// range.to says so.
//
// Conventions: times are epoch milliseconds; null means "no data or not
// measurable", 0 a real zero; a prev figure is the previous window of equal
// length and is null unless that window is fully covered.

const (
	// overviewGapMinAttempts: an hour counts as a recording gap when the
	// metrics saw at least this many forwarded upstream attempts (Kiro pool
	// excluded) and usage_hourly holds no row for it. A few attempts can come
	// from callers the key store never records (upstream tests run from the
	// admin UI, keyless access); ten in one hour with nothing recorded means
	// the key store was not recording.
	overviewGapMinAttempts = 10

	// overviewLowSuccessRate and overviewLowSuccessMinSample: the status is
	// degraded with reason low_success when, over the last hour, fewer than
	// overviewLowSuccessRate percent of at least overviewLowSuccessMinSample
	// decided logical requests were served. A refusal counts as served: the
	// rule watches the gateway's health, not one client's prompts.
	overviewLowSuccessRate      = 90.0
	overviewLowSuccessMinSample = 20

	// overviewKeyLowQuotaFraction: a usable key is low on quota when any finite
	// limit has less than this fraction of itself left in the current period.
	overviewKeyLowQuotaFraction = 0.10
	// overviewKeyExpiringWithin: a usable key expiring within this window is
	// expiring soon.
	overviewKeyExpiringWithin = 7 * 24 * time.Hour

	// overviewHourSeriesMaxPoints: a range spanning at most this many clock
	// hours (seven days plus the open hour) is charted per hour, a longer one
	// per day.
	overviewHourSeriesMaxPoints = 7*24 + 1
	// overviewDayUTCOffset is where day buckets are cut: the operators' zone,
	// Asia/Saigon, UTC+7 all year (no daylight saving), so a fixed offset is
	// exact and needs no time zone database in the container.
	overviewDayUTCOffset = 7 * 3600

	// overviewMaxRangeHours bounds a range to what usage_hourly can hold (a
	// year), which also bounds the series and the response size.
	overviewMaxRangeHours = 366 * 24

	// List caps.
	overviewTopRows           = 5
	overviewUnpricedModelsMax = 5
	overviewAttentionKeysMax  = 10
)

// Gateway status values and reasons.
const (
	overviewStateOperational = "operational"
	overviewStateDegraded    = "degraded"
	overviewStateIdle        = "idle"
	overviewStateUnknown     = "unknown"

	overviewReasonStoreUnhealthy = "store_unhealthy"
	overviewReasonLowSuccess     = "low_success"
)

// Attention kinds and the admin UI routes they point to.
const (
	overviewAttentionProviderFailing  = "provider_failing"
	overviewAttentionProviderCooldown = "provider_cooldown"
	overviewAttentionPricingMissing   = "pricing_missing"
	overviewAttentionKeyLowQuota      = "key_low_quota"
	overviewAttentionKeyExpiring      = "key_expiring"
	overviewAttentionKeyExpired       = "key_expired"
	overviewAttentionDataPartial      = "data_partial"
	overviewAttentionStoreUnhealthy   = "store_unhealthy"

	overviewTargetProviders = "forwarding/providers"
	overviewTargetPricing   = "models/pricing"
	overviewTargetKeys      = "apikeys"
)

// ==================== provider health ====================

// Provider health on the Overview, from the runtime state the router already
// keeps (no new state). One state per configured provider, decided in this
// order so every provider lands in exactly one:
//
//	disabled   the operator turned it off: it receives no traffic by design.
//	noTraffic  enabled, but no outcome was ever recorded: nothing is known.
//	stale      the last outcome is older than providerStaleAfter: what is known
//	           is too old to call it working or broken.
//	cooldown   the forward cooldown rule holds right now (forwardTargetInCooldown:
//	           forwardCooldownThreshold failures in a row, the last one within
//	           forwardCooldownWindow): the router is trying it last.
//	failing    the same streak, but the cooldown window has passed: the router
//	           tries it again, and the last evidence is still failure.
//	degraded   no failing streak, but over the last providerDegradedWindowHours
//	           hourly rollups fewer than providerDegradedRate percent of at least
//	           providerDegradedMinAttempts decided attempts succeeded.
//	healthy    none of the above, with recent traffic.
//
// Enabled is never "healthy" by itself, and a provider without recent evidence
// (noTraffic, stale) is never "failing": both need traffic to be said.
// Cancellations and proxy faults move neither the streak nor the decided
// counts (see metrics.Record), so client behaviour cannot degrade a provider.
const (
	providerStateDisabled  = "disabled"
	providerStateNoTraffic = "noTraffic"
	providerStateStale     = "stale"
	providerStateCooldown  = "cooldown"
	providerStateFailing   = "failing"
	providerStateDegraded  = "degraded"
	providerStateHealthy   = "healthy"

	// providerStaleAfter: a week without any outcome makes the last one stale.
	providerStaleAfter = 7 * 24 * time.Hour
	// providerDegradedWindowHours is how many hourly rollups the degraded rate
	// is computed over.
	providerDegradedWindowHours = 24
	// providerDegradedRate is the success percentage below which a provider
	// with enough decided attempts is degraded.
	providerDegradedRate = 90.0
	// providerDegradedMinAttempts keeps a handful of failures on a quiet
	// provider from reading as a trend.
	providerDegradedMinAttempts = 20
	// overviewProviderAttentionMax caps the providers listed for attention.
	overviewProviderAttentionMax = 10
)

// providerHealthInput is what classifyProviderHealth needs: configuration
// and the live failure state from metrics, plus the decided attempts over the
// degraded window.
type providerHealthInput struct {
	enabled    bool
	failStreak int64
	lastOkMs   int64
	lastFailMs int64
	success    int64
	failed     int64
}

func classifyProviderHealth(in providerHealthInput, now time.Time) string {
	if !in.enabled {
		return providerStateDisabled
	}
	last := max(in.lastOkMs, in.lastFailMs)
	if last <= 0 {
		return providerStateNoTraffic
	}
	if now.Sub(time.UnixMilli(last)) >= providerStaleAfter {
		return providerStateStale
	}
	if in.failStreak >= forwardCooldownThreshold {
		// The same rule forwardTargetInCooldown applies, including its
		// fail-open reading of a streak without a failure time.
		if in.lastFailMs > 0 && now.Sub(time.UnixMilli(in.lastFailMs)) < forwardCooldownWindow {
			return providerStateCooldown
		}
		return providerStateFailing
	}
	if decided := in.success + in.failed; decided >= providerDegradedMinAttempts &&
		float64(in.success)*100 < providerDegradedRate*float64(decided) {
		return providerStateDegraded
	}
	return providerStateHealthy
}

// overviewProviderStates counts the enabled providers per state.
type overviewProviderStates struct {
	Healthy   int `json:"healthy"`
	Degraded  int `json:"degraded"`
	Cooldown  int `json:"cooldown"`
	Failing   int `json:"failing"`
	Stale     int `json:"stale"`
	NoTraffic int `json:"noTraffic"`
}

// overviewProviderRow is one provider that needs attention.
type overviewProviderRow struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	State      string `json:"state"`
	FailStreak int64  `json:"failStreak"`
	LastOk     *int64 `json:"lastOk"`
	LastFail   *int64 `json:"lastFail"`
}

type overviewProviders struct {
	Total     int                    `json:"total"`
	Enabled   int                    `json:"enabled"`
	Disabled  int                    `json:"disabled"`
	States    overviewProviderStates `json:"states"`
	Attention []overviewProviderRow  `json:"attention"`
}

// providerAttentionRank orders the attention list: a provider failing right
// now first, then one that stays failing, then a degraded one.
var providerAttentionRank = map[string]int{
	providerStateCooldown: 0,
	providerStateFailing:  1,
	providerStateDegraded: 2,
}

// buildOverviewProviders classifies every configured provider. The Kiro pool
// is not a configured upstream and is skipped should it ever appear; stats is
// the windowed metrics view (ProviderStatsWindow over the degraded window),
// which carries the live streak and last outcome times too.
func buildOverviewProviders(providers []config.UpstreamProvider, stats []metrics.ProviderStat, now time.Time) overviewProviders {
	byID := make(map[string]metrics.ProviderStat, len(stats))
	for _, st := range stats {
		byID[st.ProviderID] = st
	}
	out := overviewProviders{Attention: []overviewProviderRow{}}
	for _, up := range providers {
		if up.ID == metrics.KiroPoolID {
			continue
		}
		out.Total++
		st := byID[up.ID]
		state := classifyProviderHealth(providerHealthInput{
			enabled:    up.Enabled,
			failStreak: st.FailStreak,
			lastOkMs:   st.LastOk,
			lastFailMs: st.LastFail,
			success:    st.Success,
			failed:     st.Failed,
		}, now)
		switch state {
		case providerStateDisabled:
			out.Disabled++
			continue
		case providerStateHealthy:
			out.States.Healthy++
		case providerStateDegraded:
			out.States.Degraded++
		case providerStateCooldown:
			out.States.Cooldown++
		case providerStateFailing:
			out.States.Failing++
		case providerStateStale:
			out.States.Stale++
		case providerStateNoTraffic:
			out.States.NoTraffic++
		}
		out.Enabled++
		if _, listed := providerAttentionRank[state]; listed {
			out.Attention = append(out.Attention, overviewProviderRow{
				ID: up.ID, Name: up.Name, State: state, FailStreak: st.FailStreak,
				LastOk: optionalMs(st.LastOk), LastFail: optionalMs(st.LastFail),
			})
		}
	}
	sort.SliceStable(out.Attention, func(i, j int) bool {
		a, b := out.Attention[i], out.Attention[j]
		if ra, rb := providerAttentionRank[a.State], providerAttentionRank[b.State]; ra != rb {
			return ra < rb
		}
		if a.FailStreak != b.FailStreak {
			return a.FailStreak > b.FailStreak
		}
		return a.Name < b.Name
	})
	if len(out.Attention) > overviewProviderAttentionMax {
		out.Attention = out.Attention[:overviewProviderAttentionMax]
	}
	return out
}

// optionalMs is a timestamp that is null when it never happened.
func optionalMs(ms int64) *int64 {
	if ms <= 0 {
		return nil
	}
	return &ms
}

// ==================== response ====================

type overviewResponse struct {
	GeneratedAt int64               `json:"generatedAt"`
	Range       overviewRange       `json:"range"`
	Status      overviewStatus      `json:"status"`
	Coverage    overviewCoverage    `json:"coverage"`
	KPIs        overviewKPIs        `json:"kpis"`
	Series      overviewSeries      `json:"series"`
	Tokens      overviewTokens      `json:"tokens"`
	Performance overviewPerformance `json:"performance"`
	Top         overviewTop         `json:"top"`
	Providers   overviewProviders   `json:"providers"`
	Resources   overviewResources   `json:"resources"`
	Attention   []overviewAttention `json:"attention"`
}

type overviewRange struct {
	From  *int64 `json:"from"`
	To    int64  `json:"to"`
	Hours int    `json:"hours"`
}

type overviewStatus struct {
	State   string   `json:"state"`
	Reasons []string `json:"reasons"`
}

type overviewGap struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

type overviewLogicalCoverage struct {
	From        *int64        `json:"from"`
	Partial     bool          `json:"partial"`
	Gaps        []overviewGap `json:"gaps"`
	CheckedFrom *int64        `json:"checkedFrom"`
}

type overviewRawCoverage struct {
	From          *int64 `json:"from"`
	RetentionDays int    `json:"retentionDays"`
}

type overviewFrom struct {
	From *int64 `json:"from"`
}

type overviewCoverage struct {
	Logical  overviewLogicalCoverage `json:"logical"`
	Raw      overviewRawCoverage     `json:"raw"`
	Credits  overviewFrom            `json:"credits"`
	Outcomes overviewFrom            `json:"outcomes"`
}

type overviewCountKPI struct {
	Value *int64 `json:"value"`
	Prev  *int64 `json:"prev"`
}

type overviewTokensKPI struct {
	Value  *int64 `json:"value"`
	Input  *int64 `json:"input"`
	Output *int64 `json:"output"`
	Prev   *int64 `json:"prev"`
}

type overviewModelCount struct {
	Model    string `json:"model"`
	Requests int64  `json:"requests"`
}

type overviewCreditsKPI struct {
	Value            *float64             `json:"value"`
	Amount           *float64             `json:"amount"`
	Currency         *string              `json:"currency"`
	Prev             *float64             `json:"prev"`
	PricedRequests   *int64               `json:"pricedRequests"`
	UnpricedRequests *int64               `json:"unpricedRequests"`
	UnpricedModels   []overviewModelCount `json:"unpricedModels"`
}

// overviewSuccessKPI is the share of decided requests that succeeded for the
// client. Refused requests are decided (the model answered with a refusal), so
// they are in the denominator and not the numerator; cancelled and rejected
// requests are not decided and are reported beside it.
type overviewSuccessKPI struct {
	Value     *float64 `json:"value"`
	Success   *int64   `json:"success"`
	Refused   *int64   `json:"refused"`
	Failed    *int64   `json:"failed"`
	Cancelled *int64   `json:"cancelled"`
	Rejected  *int64   `json:"rejected"`
	Prev      *float64 `json:"prev"`
}

type overviewLatencyKPI struct {
	Value *int64 `json:"value"`
	P50   *int64 `json:"p50"`
	P99   *int64 `json:"p99"`
	Count *int64 `json:"count"`
	Prev  *int64 `json:"prev"`
}

type overviewCacheKPI struct {
	Value *float64 `json:"value"`
	Read  *int64   `json:"read"`
	Input *int64   `json:"input"`
	Prev  *float64 `json:"prev"`
}

type overviewKPIs struct {
	Requests    overviewCountKPI   `json:"requests"`
	Tokens      overviewTokensKPI  `json:"tokens"`
	Credits     overviewCreditsKPI `json:"credits"`
	SuccessRate overviewSuccessKPI `json:"successRate"`
	LatencyP95  overviewLatencyKPI `json:"latencyP95"`
	CacheRead   overviewCacheKPI   `json:"cacheRead"`
}

type overviewPoint struct {
	T        int64    `json:"t"`
	Requests *int64   `json:"requests"`
	Success  *int64   `json:"success"`
	Refused  *int64   `json:"refused"`
	Failed   *int64   `json:"failed"`
	Tokens   *int64   `json:"tokens"`
	Credits  *float64 `json:"credits"`
	Amount   *float64 `json:"amount"`
}

type overviewSeries struct {
	Unit   string          `json:"unit"`
	Points []overviewPoint `json:"points"`
}

type overviewTokens struct {
	UncachedInput *int64 `json:"uncachedInput"`
	CacheRead     *int64 `json:"cacheRead"`
	CacheWrite    *int64 `json:"cacheWrite"`
	CacheWrite5m  *int64 `json:"cacheWrite5m"`
	CacheWrite1h  *int64 `json:"cacheWrite1h"`
	TTLFrom       *int64 `json:"ttlFrom"`
	Output        *int64 `json:"output"`
}

type overviewPerformance struct {
	LogicalRequests    *int64                      `json:"logicalRequests"`
	UpstreamAttempts   *int64                      `json:"upstreamAttempts"`
	AttemptsPerRequest *float64                    `json:"attemptsPerRequest"`
	HoursFrom          *int64                      `json:"hoursFrom"`
	FinalSuccessRate   *float64                    `json:"finalSuccessRate"`
	Outcomes           *metrics.RouteOutcomeCounts `json:"outcomes"`
}

// Credits and Amount in the top blocks are null when the range ends before
// credits became price-book credits (see overviewBuilder.pricedFrom).
type overviewTopTotal struct {
	Requests int64    `json:"requests"`
	Tokens   int64    `json:"tokens"`
	Credits  *float64 `json:"credits"`
	Amount   *float64 `json:"amount"`
}

type overviewModelRow struct {
	Model    string   `json:"model"`
	Requests int64    `json:"requests"`
	Tokens   int64    `json:"tokens"`
	Credits  *float64 `json:"credits"`
	Amount   *float64 `json:"amount"`
	Share    float64  `json:"share"`
}

type overviewKeyRow struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Requests int64    `json:"requests"`
	Tokens   int64    `json:"tokens"`
	Credits  *float64 `json:"credits"`
	Amount   *float64 `json:"amount"`
	Share    float64  `json:"share"`
}

// overviewRank holds the top rows per criterion, each list already sorted;
// a row's share is its value over the total of that criterion, in percent.
type overviewRank[T any] struct {
	Requests []T `json:"requests"`
	Tokens   []T `json:"tokens"`
	Credits  []T `json:"credits"`
	Amount   []T `json:"amount"`
}

type overviewTopBlock[T any] struct {
	From  *int64            `json:"from"`
	Total *overviewTopTotal `json:"total"`
	Rank  overviewRank[T]   `json:"rank"`
}

type overviewTop struct {
	Models overviewTopBlock[overviewModelRow] `json:"models"`
	Keys   overviewTopBlock[overviewKeyRow]   `json:"keys"`
}

type overviewKeyCounts struct {
	Total        int `json:"total"`
	Active       int `json:"active"`
	LowQuota     int `json:"lowQuota"`
	ExpiringSoon int `json:"expiringSoon"`
	Expired      int `json:"expired"`
}

type overviewResources struct {
	Routes      int                `json:"routes"`
	Models      *int               `json:"models"`
	ModelGroups *int               `json:"modelGroups"`
	APIKeys     *overviewKeyCounts `json:"apiKeys"`
}

type overviewKeyRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type overviewAttention struct {
	Kind   string           `json:"kind"`
	Count  int64            `json:"count"`
	Target string           `json:"target"`
	Models []string         `json:"models,omitempty"`
	Keys   []overviewKeyRef `json:"keys,omitempty"`
}

func newOverviewResponse(nowMs int64) overviewResponse {
	return overviewResponse{
		GeneratedAt: nowMs,
		Range:       overviewRange{To: nowMs},
		Status:      overviewStatus{State: overviewStateUnknown, Reasons: []string{}},
		Coverage:    overviewCoverage{Logical: overviewLogicalCoverage{Gaps: []overviewGap{}}},
		Series:      overviewSeries{Unit: "hour", Points: []overviewPoint{}},
		Top: overviewTop{
			Models: overviewTopBlock[overviewModelRow]{Rank: emptyOverviewRank[overviewModelRow]()},
			Keys:   overviewTopBlock[overviewKeyRow]{Rank: emptyOverviewRank[overviewKeyRow]()},
		},
		Attention: []overviewAttention{},
	}
}

func emptyOverviewRank[T any]() overviewRank[T] {
	return overviewRank[T]{Requests: []T{}, Tokens: []T{}, Credits: []T{}, Amount: []T{}}
}

// ==================== handler ====================

// overviewQuery is the requested range: [from, to) in Unix seconds, or all
// time.
type overviewQuery struct {
	from, to int64
	hours    int
	allTime  bool
}

// parseOverviewQuery reads the forward-stats range vocabulary: hours=N for
// the last N hours, from/to (ms) for a custom range, neither for all time.
// A custom range also takes precedence here.
func parseOverviewQuery(r *http.Request, now time.Time) (overviewQuery, error) {
	nowSec := now.Unix()
	fromMs, toMs, hasWindow, err := windowQuery(r)
	if err != nil {
		return overviewQuery{}, err
	}
	oldest := nowSec - overviewMaxRangeHours*3600
	if hasWindow {
		from, to := fromMs/1000, (toMs+999)/1000
		if from > nowSec {
			return overviewQuery{}, errors.New("from is in the future")
		}
		from, to = max(from, oldest), overviewMin(to, nowSec+1)
		if to <= from {
			return overviewQuery{}, errors.New("range holds no retained time")
		}
		return overviewQuery{from: from, to: to}, nil
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > overviewMaxRangeHours {
			return overviewQuery{}, errors.New("invalid hours")
		}
		return overviewQuery{from: nowSec - int64(n)*3600, to: nowSec + 1, hours: n}, nil
	}
	return overviewQuery{allTime: true, to: nowSec + 1}, nil
}

// apiGetOverview answers GET /admin/api/overview. See the top of this file.
func (h *Handler) apiGetOverview(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	q, err := parseOverviewQuery(r, now)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(h.buildOverview(r.Context(), q, now))
}

// buildOverview composes the response. Runtime blocks (providers, routes,
// outcome counters) never depend on the key store; when the key store cannot
// be read its blocks stay null and the status is unknown.
func (h *Handler) buildOverview(ctx context.Context, q overviewQuery, now time.Time) overviewResponse {
	nowMs := now.UnixMilli()
	resp := newOverviewResponse(nowMs)
	resp.Range.Hours = q.hours
	resp.Range.To = overviewMin(q.to*1000, nowMs)
	if !q.allTime {
		resp.Range.From = overviewPtr(q.from * 1000)
	}

	providers, routes := config.GetUpstreamConfig()
	resp.Providers = buildOverviewProviders(providers, metrics.ProviderStatsWindow(providerDegradedWindowHours), now)
	resp.Resources.Routes = len(routes)
	if book := h.priceBook(); book != nil {
		n := len(book.Models)
		resp.Resources.Models = &n
	}

	b := &overviewBuilder{ctx: ctx, keys: h.keys, now: now, nowSec: now.Unix(), q: q, resp: &resp}
	readErr := b.run()
	if readErr != nil {
		if ctx.Err() == nil {
			logger.Warnf("[Overview] key store read failed: %v", readErr)
		}
		b.dropStoreBlocks(nowMs)
	}
	b.outcomes()

	health := apikey.StoreHealthSnapshot()
	unhealthy := readErr != nil || health.Status != apikey.StoreStatusOK
	if unhealthy {
		resp.Status.Reasons = append(resp.Status.Reasons, overviewReasonStoreUnhealthy)
	}
	if readErr == nil && b.lastHourLowSuccess() {
		resp.Status.Reasons = append(resp.Status.Reasons, overviewReasonLowSuccess)
	}
	switch {
	case readErr != nil:
		resp.Status.State = overviewStateUnknown
	case len(resp.Status.Reasons) > 0:
		resp.Status.State = overviewStateDegraded
	case !b.lastHour.Recorded():
		resp.Status.State = overviewStateIdle
	default:
		resp.Status.State = overviewStateOperational
	}

	var storeErrors int64 = 1
	if n := health.UsageErrors + health.HistoryErrors + health.CleanupErrors; n > 0 {
		storeErrors = n
	}
	b.attention(unhealthy, storeErrors)
	return resp
}

// The first overview after a start fills a month of raw-hour aggregates and
// the hourly rollup cache, which takes seconds on a busy store. warmOverview
// does it once in the background instead, shortly after the key store opens.
const (
	overviewWarmDelay   = 5 * time.Second
	overviewWarmTimeout = 2 * time.Minute
)

// warmOverview waits overviewWarmDelay, then fills keys' overview caches
// once. It never blocks startup (it runs on its own goroutine) nor inference:
// it reads through the read-only pool only and does nothing without it.
func warmOverview(keys *apikey.Service) {
	time.Sleep(overviewWarmDelay)
	ctx, cancel := context.WithTimeout(context.Background(), overviewWarmTimeout)
	defer cancel()
	start := time.Now()
	if err := warmOverviewCaches(ctx, keys, start); err != nil {
		logger.Warnf("[Overview] cache warm-up failed after %s: %v", time.Since(start).Round(time.Millisecond), err)
		return
	}
	logger.Infof("[Overview] caches warmed in %s", time.Since(start).Round(time.Millisecond))
}

// warmOverviewCaches reads what any range needs: the closed hours of the
// hourly rollup over its retention, every raw hour of the raw retention, and
// where price-book credits start.
func warmOverviewCaches(ctx context.Context, keys *apikey.Service, now time.Time) error {
	if !keys.OverviewReadable() {
		return apikey.ErrUnavailable
	}
	units, err := keys.PriceUnits()
	if err != nil {
		return err
	}
	pricing := newOverviewPricing(units)
	if _, err := keys.UsageHours(ctx, 0, now.Unix(), now); err != nil {
		return err
	}
	if _, err := keys.RawHours(ctx, keys.RawCoverageStart(now), now.Unix()+1, now, pricing.start); err != nil {
		return err
	}
	_, _, err = keys.PricedCreditsFrom(ctx, pricing.start, now)
	return err
}

// dropStoreBlocks nulls every block that depends on the key store, so a read
// that failed part-way leaves no half-built figure behind.
func (b *overviewBuilder) dropStoreBlocks(nowMs int64) {
	fresh := newOverviewResponse(nowMs)
	r := b.resp
	retention := r.Coverage.Raw.RetentionDays
	r.Coverage.Logical, r.Coverage.Raw, r.Coverage.Credits = fresh.Coverage.Logical, fresh.Coverage.Raw, fresh.Coverage.Credits
	r.Coverage.Raw.RetentionDays = retention
	r.KPIs, r.Series, r.Tokens, r.Performance, r.Top = fresh.KPIs, fresh.Series, fresh.Tokens, fresh.Performance, fresh.Top
	r.Resources.ModelGroups, r.Resources.APIKeys = nil, nil
	b.records, b.unpriced = nil, nil
}

// ==================== builder ====================

// overviewWindow is a window cut the way the key store can answer it: whole
// clock hours from usage_hourly and at most two partial edge hours from raw
// events.
type overviewWindow struct {
	from, to   int64      // Unix seconds, [from, to)
	firstWhole int64      // first whole hour's start
	lastWhole  int64      // last whole hour's start; below firstWhole when none
	edges      [][2]int64 // partial hours, [from, to) each
}

func (w overviewWindow) firstHour() int64 { return overviewFloorHour(w.from) }
func (w overviewWindow) lastHour() int64  { return overviewFloorHour(w.to - 1) }

func (w overviewWindow) edgeAt(hour int64) bool {
	for _, e := range w.edges {
		if overviewFloorHour(e[0]) == hour {
			return true
		}
	}
	return false
}

// cutOverviewWindow cuts [from, to) for the key store. A window reaching past
// now ends with the open hour, which usage_hourly holds up to now, so it is
// whole. An edge hour starting before rawStart (raw retention) is widened to
// the whole hour.
func cutOverviewWindow(from, to, nowSec, rawStart int64) overviewWindow {
	upToNow := to > nowSec
	if from%3600 != 0 && overviewFloorHour(from) < rawStart {
		from = overviewFloorHour(from)
	}
	if !upToNow && to%3600 != 0 && overviewFloorHour(to-1) < rawStart {
		to = overviewMin(overviewFloorHour(to-1)+3600, nowSec+1)
		upToNow = to > nowSec
	}
	w := overviewWindow{from: from, to: to}
	last := overviewFloorHour(to - 1)
	w.firstWhole = overviewFloorHour(from + 3599)
	w.lastWhole = last
	if !upToNow && to%3600 != 0 {
		w.lastWhole = last - 3600
	}
	if from%3600 != 0 {
		w.edges = append(w.edges, [2]int64{from, overviewMin(w.firstWhole, to)})
	}
	if !upToNow && to%3600 != 0 {
		start := max(last, from)
		if len(w.edges) == 0 || start >= w.edges[0][1] {
			w.edges = append(w.edges, [2]int64{start, to})
		}
	}
	return w
}

// overviewMin is the builtin min for int64. Package proxy's tests declare a
// min of their own, which hides the builtin in test builds.
func overviewMin(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func overviewFloorHour(sec int64) int64 {
	m := sec % 3600
	if m < 0 {
		m += 3600
	}
	return sec - m
}

func overviewDayStart(sec int64) int64 {
	local := sec + overviewDayUTCOffset
	m := local % 86400
	if m < 0 {
		m += 86400
	}
	return local - m - overviewDayUTCOffset
}

// overviewPricing values credits: a credit charged under price book version
// v is worth units[v].UnitPrice / 1e6 in the book's currency. Hours older
// than raw retention carry no version, so they are valued with the book that
// was active at the end of the hour (spans). Amounts are only stated when
// every saved version uses one currency.
type overviewPricing struct {
	units    map[int64]apikey.PriceUnit
	spans    []apikey.RateSpan
	switches []int64 // hours in which a version became active
	currency string
	start    int64 // first version's creation, Unix seconds; 0: no book yet
	known    bool
}

func newOverviewPricing(units []apikey.PriceUnit) overviewPricing {
	p := overviewPricing{units: make(map[int64]apikey.PriceUnit, len(units)), known: len(units) > 0}
	for i, u := range units {
		p.units[u.Version] = u
		if i == 0 {
			p.start = u.CreatedAt
		} else if u.Currency != units[0].Currency {
			p.known = false
		}
		p.currency = u.Currency
		from := overviewFloorHour(u.CreatedAt)
		p.switches = append(p.switches, from)
		to := int64(math.MaxInt64)
		if i+1 < len(units) {
			to = overviewFloorHour(units[i+1].CreatedAt) - 3600
		}
		if to >= from {
			p.spans = append(p.spans, apikey.RateSpan{FromHour: from, ToHour: to, Rate: u.UnitPrice / 1e6})
		}
	}
	return p
}

func (p overviewPricing) rateAt(hour int64) float64 {
	i := sort.Search(len(p.spans), func(i int) bool { return p.spans[i].ToHour >= hour })
	if i < len(p.spans) && p.spans[i].FromHour <= hour {
		return p.spans[i].Rate
	}
	return 0
}

func (p overviewPricing) value(version int64, credits float64) float64 {
	return credits * p.units[version].UnitPrice / 1e6
}

// rawAmount values one raw hour exactly, by each request's own version.
func (p overviewPricing) rawAmount(h *apikey.RawHour) float64 {
	var a float64
	for mv, t := range h.Models {
		a += p.value(mv.Version, t.Credits)
	}
	return a
}

// spansWithout returns the rate spans with the given hours priced at 0, so
// those hours can be valued exactly from raw rows instead.
func (p overviewPricing) spansWithout(holes []int64) []apikey.RateSpan {
	var out []apikey.RateSpan
	for _, s := range p.spans {
		from := s.FromHour
		for _, h := range holes {
			if h < from || h > s.ToHour {
				continue
			}
			if h > from {
				out = append(out, apikey.RateSpan{FromHour: from, ToHour: h - 3600, Rate: s.Rate})
			}
			from = h + 3600
		}
		if from <= s.ToHour {
			out = append(out, apikey.RateSpan{FromHour: from, ToHour: s.ToHour, Rate: s.Rate})
		}
	}
	return out
}

func (p overviewPricing) amount(v float64) *float64 {
	if !p.known {
		return nil
	}
	return &v
}

// overviewBuilder holds what the key-store blocks share while they are built.
type overviewBuilder struct {
	ctx    context.Context
	keys   *apikey.Service
	now    time.Time
	nowSec int64
	q      overviewQuery
	resp   *overviewResponse

	rawStart int64 // first whole hour raw retention covers
	pricing  overviewPricing
	// pricedFrom is when credits became price-book credits (Unix seconds; see
	// apikey.PricedCreditsFrom); 0 when no request was charged under a book
	// yet. Credits before it are the upstream's metering, another unit, so
	// every credit and amount figure before it is null, never 0.
	pricedFrom int64
	win        overviewWindow
	prev       overviewWindow
	hasPrev    bool

	usage       map[int64]apikey.UsageTotals // hour start -> all keys
	attempts    map[int64]int64              // hour start -> upstream attempts
	checkedFrom int64                        // first hour metrics can vouch for; 0: none
	// storeStart is the first hour usage_hourly recorded: MinInt64 when it
	// recorded before the fetched span, MaxInt64 when it recorded nothing.
	storeStart int64

	rawCur, rawPrev     []*apikey.RawHour
	rawCurBy, rawPrevBy map[int64]*apikey.RawHour

	logicalFrom  int64 // Unix seconds; 0: null
	coveredHours int   // range hours usage_hourly vouches for
	rawFrom      int64 // Unix seconds; 0: null
	lastHour     apikey.UsageTotals

	unpriced []overviewModelCount
	records  []apikey.Record
}

func (b *overviewBuilder) run() error {
	// Without the read-only pool nothing is read at all: overview scans must
	// never queue on the store's writer connection.
	if !b.keys.OverviewReadable() {
		return apikey.ErrUnavailable
	}
	units, err := b.keys.PriceUnits()
	if err != nil {
		return err
	}
	b.pricing = newOverviewPricing(units)
	if ts, ok, err := b.keys.PricedCreditsFrom(b.ctx, b.pricing.start, b.now); err != nil {
		return err
	} else if ok {
		b.pricedFrom = ts
	}
	b.rawStart = b.keys.RawCoverageStart(b.now)
	b.resp.Coverage.Raw.RetentionDays = b.keys.RawRetentionDays()

	attempts, firstMs := metrics.ForwardAttemptHours(0, (b.nowSec+1)*1000)
	b.attempts = make(map[int64]int64, len(attempts))
	for h, n := range attempts {
		b.attempts[h*3600] = n
	}
	b.checkedFrom = firstMs / 1000
	if b.checkedFrom > 0 {
		b.resp.Coverage.Logical.CheckedFrom = optionalMs(firstMs)
	}

	if err := b.window(); err != nil {
		return err
	}
	if err := b.readHours(); err != nil {
		return err
	}
	if err := b.coverage(); err != nil {
		return err
	}
	b.kpis()
	b.creditsCoverage()
	b.series()
	b.tokens()
	b.performance()
	b.topModels()
	if err := b.topKeys(); err != nil {
		return err
	}
	if err := b.resources(); err != nil {
		return err
	}
	last, err := b.keys.RawHours(b.ctx, b.nowSec-3599, b.nowSec+1, b.now, b.pricing.start)
	if err != nil {
		return err
	}
	for _, rh := range last {
		t := rh.Totals()
		b.lastHour.Add(t.UsageTotals)
	}
	return nil
}

// window settles the range and, unless it is all time, the previous window.
func (b *overviewBuilder) window() error {
	from, to := b.q.from, b.q.to
	if b.q.allTime {
		from = overviewFloorHour(b.nowSec)
		first, ok, err := b.keys.FirstUsageHour()
		if err != nil {
			return err
		}
		if ok {
			from = overviewMin(from, first)
		}
		if b.checkedFrom > 0 {
			from = overviewMin(from, b.checkedFrom)
		}
	}
	b.win = cutOverviewWindow(from, to, b.nowSec, b.rawStart)
	if !b.q.allTime {
		ms := b.win.from * 1000
		b.resp.Range.From = &ms
		length := b.win.to - b.win.from
		b.prev = cutOverviewWindow(b.win.from-length, b.win.from, b.nowSec, b.rawStart)
		b.hasPrev = true
	}
	b.resp.Range.To = overviewMin(b.win.to*1000, b.now.UnixMilli())
	return nil
}

// readHours reads the hourly rollup and the raw aggregates both windows need,
// with one usage_hourly query for every hour from the hour before the
// earliest window to the end of the range.
func (b *overviewBuilder) readHours() error {
	start := b.win.firstHour()
	if b.hasPrev {
		start = b.prev.firstHour()
	}
	lo := start - 3600
	rows, err := b.keys.UsageHours(b.ctx, lo, b.win.lastHour(), b.now)
	if err != nil {
		return err
	}
	b.usage = make(map[int64]apikey.UsageTotals, len(rows))
	for _, r := range rows {
		b.usage[r.Hour] = r.UsageTotals
	}
	b.storeStart = math.MaxInt64
	if len(rows) > 0 {
		b.storeStart = rows[0].Hour
	}
	if !b.q.allTime {
		before, err := b.keys.UsageRecordedBefore(lo)
		if err != nil {
			return err
		}
		if before {
			b.storeStart = math.MinInt64
		}
	}

	if b.rawCur, err = b.keys.RawHours(b.ctx, b.win.from, b.win.to, b.now, b.pricing.start); err != nil {
		return err
	}
	b.rawCurBy = overviewRawByHour(b.rawCur)
	if b.hasPrev {
		if b.rawPrev, err = b.keys.RawHours(b.ctx, b.prev.from, b.prev.to, b.now, b.pricing.start); err != nil {
			return err
		}
		b.rawPrevBy = overviewRawByHour(b.rawPrev)
	}
	return nil
}

func overviewRawByHour(hours []*apikey.RawHour) map[int64]*apikey.RawHour {
	out := make(map[int64]*apikey.RawHour, len(hours))
	for _, h := range hours {
		out[h.Hour] = h
	}
	return out
}

// gapAt reports whether the key store missed an hour the metrics saw traffic
// in. Only hours the metrics rollups still cover can be judged.
func (b *overviewBuilder) gapAt(hour int64) bool {
	if b.checkedFrom <= 0 || hour < b.checkedFrom {
		return false
	}
	if b.attempts[hour] < overviewGapMinAttempts {
		return false
	}
	_, recorded := b.usage[hour]
	return !recorded
}

// coveredAt reports whether usage_hourly vouches for an hour: recording had
// started and the hour is not a gap.
func (b *overviewBuilder) coveredAt(hour int64) bool {
	return hour >= b.storeStart && !b.gapAt(hour)
}

// coverage fills coverage.logical and coverage.raw. Logical data is said to
// start after the last gap (or when recording began inside the range), at the
// first raw row of that hour when there is one.
func (b *overviewBuilder) coverage() error {
	first, last := b.win.firstHour(), b.win.lastHour()
	lc := &b.resp.Coverage.Logical
	var gapHours []int64
	for h := first; h <= last; h += 3600 {
		if b.gapAt(h) {
			gapHours = append(gapHours, h)
		}
		if b.coveredAt(h) {
			b.coveredHours++
		}
	}
	for i := 0; i < len(gapHours); {
		j := i
		for j+1 < len(gapHours) && gapHours[j+1] == gapHours[j]+3600 {
			j++
		}
		lc.Gaps = append(lc.Gaps, overviewGap{From: max(gapHours[i], b.win.from) * 1000, To: (gapHours[j] + 3600) * 1000})
		i = j + 1
	}

	resume := int64(math.MinInt64)
	if len(gapHours) > 0 {
		resume = gapHours[len(gapHours)-1] + 3600
	} else if b.gapAt(first - 3600) {
		resume = first
	}
	start := max(resume, b.storeStart)
	switch {
	case start == math.MinInt64:
		b.logicalFrom = b.win.from
	case start <= last:
		from := start
		ts, ok, err := b.keys.FirstEventInRange(b.ctx, start, overviewMin(start+3600, b.win.to))
		if err != nil {
			return err
		}
		if ok {
			from = ts
		}
		b.logicalFrom = max(from, b.win.from)
		if len(gapHours) > 0 && start == resume {
			lc.Gaps[len(lc.Gaps)-1].To = b.logicalFrom * 1000
		}
	}
	if b.logicalFrom > 0 {
		lc.From = optionalMs(b.logicalFrom * 1000)
	}
	lc.Partial = len(lc.Gaps) > 0 || b.logicalFrom == 0 || (!b.q.allTime && b.logicalFrom > b.win.from)

	// Raw rows are written by the same settlement as the hourly rollup, so the
	// logical start bounds them too.
	if b.logicalFrom > 0 && len(b.rawCur) > 0 {
		if from := max(b.win.from, b.rawStart, b.logicalFrom); from < b.win.to {
			b.rawFrom = from
			b.resp.Coverage.Raw.From = optionalMs(from * 1000)
		}
	}
	return nil
}

// windowTotals sums a window: whole hours from usage_hourly, edges from raw.
func (b *overviewBuilder) windowTotals(w overviewWindow, raw map[int64]*apikey.RawHour) apikey.UsageTotals {
	var t apikey.UsageTotals
	for h := w.firstWhole; h <= w.lastWhole; h += 3600 {
		if u, ok := b.usage[h]; ok {
			t.Add(u)
		}
	}
	for _, e := range w.edges {
		if rh := raw[overviewFloorHour(e[0])]; rh != nil {
			rt := rh.Totals()
			t.Add(rt.UsageTotals)
		}
	}
	return t
}

// prevCovered reports whether the previous window is fully covered: the key
// store was recording before it began, the metrics can vouch for every hour
// of it (and the hour before, where a gap's tail could still reach into it),
// and none of those hours is a gap.
func (b *overviewBuilder) prevCovered() bool {
	if !b.hasPrev {
		return false
	}
	first := b.prev.firstHour()
	if b.storeStart != math.MinInt64 || b.checkedFrom <= 0 || b.checkedFrom > first {
		return false
	}
	for h := first - 3600; h <= b.prev.lastHour(); h += 3600 {
		if b.gapAt(h) {
			return false
		}
	}
	return true
}

func overviewSuccessRate(t apikey.UsageTotals) *float64 {
	decided := t.Success + t.Refused + t.Failed
	if decided == 0 {
		return nil
	}
	v := float64(t.Success) * 100 / float64(decided)
	return &v
}

// overviewServedRate is the routing view of the success KPI's requests: the
// share of decided requests the gateway got an answer for after every retry
// and fallback. A model refusal is an answer no retry or fallback can change,
// so it counts as served here although the success KPI does not count it as
// a success for the client.
func overviewServedRate(k overviewSuccessKPI) *float64 {
	if k.Success == nil || k.Failed == nil {
		return nil
	}
	served := *k.Success
	if k.Refused != nil {
		served += *k.Refused
	}
	decided := served + *k.Failed
	if decided == 0 {
		return nil
	}
	v := float64(served) * 100 / float64(decided)
	return &v
}

func overviewCacheReadRate(t apikey.UsageTotals) *float64 {
	if t.CacheInputTokens <= 0 {
		return nil
	}
	v := float64(t.CacheReadTokens) * 100 / float64(t.CacheInputTokens)
	return &v
}

func overviewPtr[T any](v T) *T { return &v }

// kpis fills the KPI cards. Logical figures are null when no hour of the
// range is covered; raw figures are null outside raw retention.
func (b *overviewBuilder) kpis() {
	k := &b.resp.KPIs
	if b.coveredHours > 0 {
		cur := b.windowTotals(b.win, b.rawCurBy)
		k.Requests.Value = overviewPtr(cur.Requests)
		k.Tokens.Value, k.Tokens.Input, k.Tokens.Output = overviewPtr(cur.TotalTokens), overviewPtr(cur.InputTokens), overviewPtr(cur.OutputTokens)
		k.SuccessRate.Value = overviewSuccessRate(cur)
		k.SuccessRate.Success, k.SuccessRate.Failed = overviewPtr(cur.Success), overviewPtr(cur.Failed)
		k.SuccessRate.Refused = overviewPtr(cur.Refused)
		k.SuccessRate.Cancelled, k.SuccessRate.Rejected = overviewPtr(cur.Cancelled), overviewPtr(cur.Rejected)
		k.CacheRead.Value, k.CacheRead.Read, k.CacheRead.Input = overviewCacheReadRate(cur), overviewPtr(cur.CacheReadTokens), overviewPtr(cur.CacheInputTokens)
		if credits, amount, ok := b.windowCredits(b.win, b.rawCurBy); ok {
			k.Credits.Value, k.Credits.Amount = &credits, b.pricing.amount(amount)
		}
		if b.prevCovered() {
			prev := b.windowTotals(b.prev, b.rawPrevBy)
			k.Requests.Prev = overviewPtr(prev.Requests)
			k.Tokens.Prev = overviewPtr(prev.TotalTokens)
			k.SuccessRate.Prev = overviewSuccessRate(prev)
			k.CacheRead.Prev = overviewCacheReadRate(prev)
			// Credits compare only against a window priced from its start.
			if credits, _, ok := b.windowCredits(b.prev, b.rawPrevBy); ok && b.prev.from >= b.pricedFrom {
				k.Credits.Prev = &credits
			}
		}
	}
	if b.pricing.known {
		k.Credits.Currency = overviewPtr(b.pricing.currency)
	}

	if b.rawFrom == 0 {
		return
	}
	p50, p95, p99, n := apikey.LatencyPercentiles(b.rawCur)
	k.LatencyP95.Count = overviewPtr(int64(n))
	if n > 0 {
		k.LatencyP95.Value, k.LatencyP95.P50, k.LatencyP95.P99 = overviewPtr(p95), overviewPtr(p50), overviewPtr(p99)
	}
	if b.prevCovered() && b.prev.from >= b.rawStart {
		if _, prev95, _, pn := apikey.LatencyPercentiles(b.rawPrev); pn > 0 {
			k.LatencyP95.Prev = overviewPtr(prev95)
		}
	}

	// Pricing coverage: successful requests settled since the first book,
	// priced or not, inside the raw window.
	if b.pricing.start > 0 && b.pricing.start < b.win.to {
		var priced, unpriced int64
		byModel := map[string]int64{}
		for _, rh := range b.rawCur {
			for mv, t := range rh.Models {
				if mv.Version > 0 {
					priced += t.SuccessSincePrices
				} else if t.SuccessSincePrices > 0 {
					unpriced += t.SuccessSincePrices
					byModel[mv.Model] += t.SuccessSincePrices
				}
			}
		}
		k.Credits.PricedRequests, k.Credits.UnpricedRequests = overviewPtr(priced), overviewPtr(unpriced)
		b.unpriced = make([]overviewModelCount, 0, len(byModel))
		for m, n := range byModel {
			b.unpriced = append(b.unpriced, overviewModelCount{Model: m, Requests: n})
		}
		sort.Slice(b.unpriced, func(i, j int) bool {
			if b.unpriced[i].Requests != b.unpriced[j].Requests {
				return b.unpriced[i].Requests > b.unpriced[j].Requests
			}
			return b.unpriced[i].Model < b.unpriced[j].Model
		})
		k.Credits.UnpricedModels = b.unpriced[:int(overviewMin(int64(len(b.unpriced)), overviewUnpricedModelsMax))]
	}

}

// creditsCoverage sets coverage.credits.from: the first priced event, or the
// start of what the range covers when that is later.
func (b *overviewBuilder) creditsCoverage() {
	if b.pricedFrom <= 0 || b.logicalFrom <= 0 || b.pricedFrom >= b.win.to {
		return
	}
	b.resp.Coverage.Credits.From = optionalMs(max(b.pricedFrom, b.logicalFrom) * 1000)
}

// hourValues is one clock hour of the range: the raw edge when the range cuts
// the hour, the hourly rollup otherwise. recorded is false when neither holds
// a row.
func (b *overviewBuilder) hourValues(hour int64) (t apikey.UsageTotals, recorded bool) {
	if b.win.edgeAt(hour) {
		rh := b.rawCurBy[hour]
		if rh == nil {
			return t, false
		}
		rt := rh.Totals()
		return rt.UsageTotals, rh.FirstTs > 0
	}
	t, recorded = b.usage[hour]
	return t, recorded
}

// rawPricedCredits sums the credits a raw hour charged under a price book.
// Rows before pricedFrom carry version 0 and metering credits; unpriced rows
// after it carry version 0 and no credits, so this is exactly the hour's
// price-book credits.
func rawPricedCredits(h *apikey.RawHour) float64 {
	var c float64
	for mv, t := range h.Models {
		if mv.Version > 0 {
			c += t.Credits
		}
	}
	return c
}

// hourCredits is the price-book credits of window w's part of one hour and
// their amount; known is false for an hour that ended before pricedFrom.
// Edge hours and the hour pricedFrom falls in come from raw rows (charged
// rows only); other hours take credits from the hourly rollup and value them
// exactly by version where raw rows exist, with the book active at the hour
// otherwise. Once raw retention no longer reaches pricedFrom's hour, that
// hour is read from the rollup as well, metering credits from before the
// first book in that same hour included.
func (b *overviewBuilder) hourCredits(w overviewWindow, raw map[int64]*apikey.RawHour, hour int64) (credits, amount float64, known bool) {
	pricedHour := overviewFloorHour(b.pricedFrom)
	if b.pricedFrom <= 0 || hour < pricedHour {
		return 0, 0, false
	}
	rh := raw[hour]
	switch {
	case w.edgeAt(hour) || (hour == pricedHour && rh != nil):
		if rh == nil {
			return 0, 0, true
		}
		return rawPricedCredits(rh), b.pricing.rawAmount(rh), true
	case rh != nil:
		return b.usage[hour].Credits, b.pricing.rawAmount(rh), true
	default:
		c := b.usage[hour].Credits
		return c, c * b.pricing.rateAt(hour), true
	}
}

// windowCredits sums hourCredits over a window; known is false when the
// window ended before pricedFrom.
func (b *overviewBuilder) windowCredits(w overviewWindow, raw map[int64]*apikey.RawHour) (credits, amount float64, known bool) {
	if b.pricedFrom <= 0 || w.to <= b.pricedFrom {
		return 0, 0, false
	}
	for h := w.firstHour(); h <= w.lastHour(); h += 3600 {
		if c, a, ok := b.hourCredits(w, raw, h); ok {
			credits += c
			amount += a
		}
	}
	return credits, amount, true
}

// series charts the range per hour, or per day (UTC+7) beyond seven days. A
// bucket without a row is null when the key store was not recording through
// it, and zero otherwise.
func (b *overviewBuilder) series() {
	first, last := b.win.firstHour(), b.win.lastHour()
	s := &b.resp.Series
	if (last-first)/3600+1 > overviewHourSeriesMaxPoints {
		s.Unit = "day"
	}
	type bucket struct {
		t        int64
		totals   apikey.UsageTotals
		credits  float64
		amount   float64
		priced   bool // some hour of it is after pricedFrom
		recorded bool
		covered  bool
	}
	var buckets []*bucket
	var cur *bucket
	for h := first; h <= last; h += 3600 {
		key := h
		if s.Unit == "day" {
			key = overviewDayStart(h)
		}
		if cur == nil || cur.t != key {
			cur = &bucket{t: key}
			buckets = append(buckets, cur)
		}
		t, recorded := b.hourValues(h)
		cur.totals.Add(t)
		if c, a, ok := b.hourCredits(b.win, b.rawCurBy, h); ok {
			cur.credits += c
			cur.amount += a
			cur.priced = true
		}
		cur.recorded = cur.recorded || recorded
		cur.covered = cur.covered || b.coveredAt(h)
	}
	s.Points = make([]overviewPoint, 0, len(buckets))
	for _, bk := range buckets {
		p := overviewPoint{T: bk.t * 1000}
		if bk.recorded || bk.covered {
			p.Requests, p.Success, p.Failed = overviewPtr(bk.totals.Requests), overviewPtr(bk.totals.Success), overviewPtr(bk.totals.Failed)
			p.Refused = overviewPtr(bk.totals.Refused)
			p.Tokens = overviewPtr(bk.totals.TotalTokens)
			if bk.priced {
				p.Credits, p.Amount = overviewPtr(bk.credits), b.pricing.amount(bk.amount)
			}
		}
		s.Points = append(s.Points, p)
	}
}

// tokens splits the range's input by cache use. The 5m/1h write split exists
// only on raw rows that reported it.
func (b *overviewBuilder) tokens() {
	tk := &b.resp.Tokens
	if b.coveredHours > 0 {
		cur := b.windowTotals(b.win, b.rawCurBy)
		uncached := max(cur.InputTokens-cur.CacheReadTokens-cur.CacheWriteTokens, 0)
		tk.UncachedInput, tk.CacheRead, tk.CacheWrite = overviewPtr(uncached), overviewPtr(cur.CacheReadTokens), overviewPtr(cur.CacheWriteTokens)
		tk.Output = overviewPtr(cur.OutputTokens)
	}
	if b.rawFrom == 0 {
		return
	}
	var w5, w1, rows, firstSplit int64
	for _, rh := range b.rawCur {
		for _, t := range rh.Models {
			w5 += t.CacheWrite5m
			w1 += t.CacheWrite1h
			rows += t.SplitRows
		}
		if rh.FirstSplitTs > 0 && (firstSplit == 0 || rh.FirstSplitTs < firstSplit) {
			firstSplit = rh.FirstSplitTs
		}
	}
	if rows > 0 {
		tk.CacheWrite5m, tk.CacheWrite1h = overviewPtr(w5), overviewPtr(w1)
		tk.TTLFrom = overviewPtr(max(firstSplit, b.rawFrom) * 1000)
	}
}

// performance sets logical requests against upstream attempts over the hours
// both sources vouch for (attempts are only known per hour). Where the route
// outcome counters cover an hour they are the logical requests: exactly the
// forwarded ones, as the attempts are. Before that the key store's requests
// stand in (rejected excluded), which also count keyed requests the Kiro pool
// served. The key store stands in only from the first whole hour of complete
// logical data: before it an hour can hold a fraction of the traffic (the
// store once dropped usage whenever the raw row failed to write), which the
// gap test cannot see because the hour is not empty.
func (b *overviewBuilder) performance() {
	p := &b.resp.Performance
	p.FinalSuccessRate = overviewServedRate(b.resp.KPIs.SuccessRate)
	if b.checkedFrom <= 0 {
		return
	}
	first, last := b.win.firstHour(), b.win.lastHour()
	outcomes, since := metrics.RouteOutcomeHours(first*1000, (last+3600)*1000)
	outcomesFrom := int64(math.MaxInt64) // first whole hour the counters cover
	if since > 0 {
		outcomesFrom = (since + 3_600_000 - 1) / 3_600_000 * 3600
	}
	keysFrom := int64(math.MaxInt64) // first hour the key store is complete for
	switch {
	case b.logicalFrom <= 0:
	case b.logicalFrom <= b.win.from:
		keysFrom = math.MinInt64
	default:
		keysFrom = (b.logicalFrom + 3600 - 1) / 3600 * 3600
	}
	var logical, attempts int64
	from := int64(-1)
	for h := first; h <= last; h += 3600 {
		counted := h >= outcomesFrom
		if h < b.checkedFrom || !(counted || (h >= keysFrom && b.coveredAt(h))) {
			continue
		}
		if from < 0 {
			from = h
		}
		if counted {
			logical += outcomes[h/3600]
		} else {
			logical += b.usage[h].Requests
		}
		attempts += b.attempts[h]
	}
	if from < 0 {
		return
	}
	p.LogicalRequests, p.UpstreamAttempts, p.HoursFrom = overviewPtr(logical), overviewPtr(attempts), overviewPtr(from*1000)
	if logical > 0 && attempts > 0 {
		p.AttemptsPerRequest = overviewPtr(float64(attempts) / float64(logical))
	}
}

// outcomes reads the route outcome counters, which exist from the first
// recorded outcome on and only for the retained hours.
func (b *overviewBuilder) outcomes() {
	from, to := b.win.from, b.win.to
	if b.win.to == 0 { // the key store was unreadable: use the asked range
		from, to = b.q.from, b.q.to
		if b.q.allTime {
			from = 0
		}
	}
	counts, since := metrics.RouteOutcomesRange(from*1000, to*1000)
	if since <= 0 || since >= to*1000 {
		return
	}
	b.resp.Performance.Outcomes = &counts
	start := max(since, metrics.RouteOutcomeRetentionStartMs(b.now.UnixMilli()), from*1000)
	b.resp.Coverage.Outcomes.From = &start
}

// overviewAgg is one ranked entity (a model or a key).
type overviewAgg struct {
	id, name string
	requests int64
	tokens   int64
	credits  float64
	amount   float64
}

type overviewCriterion int

const (
	byRequests overviewCriterion = iota
	byTokens
	byCredits
	byAmount
)

func (a *overviewAgg) value(c overviewCriterion) float64 {
	switch c {
	case byRequests:
		return float64(a.requests)
	case byTokens:
		return float64(a.tokens)
	case byCredits:
		return a.credits
	default:
		return a.amount
	}
}

func overviewTotal(aggs []*overviewAgg) overviewAgg {
	var t overviewAgg
	for _, a := range aggs {
		t.requests += a.requests
		t.tokens += a.tokens
		t.credits += a.credits
		t.amount += a.amount
	}
	return t
}

// buildOverviewRank keeps the top rows with a positive value per criterion.
// The credits and amount rankings stay empty when those figures are unknown.
func buildOverviewRank[T any](aggs []*overviewAgg, total overviewAgg, credits, amounts bool, row func(a *overviewAgg, share float64) T) overviewRank[T] {
	pick := func(c overviewCriterion) []T {
		out := []T{}
		if (c == byCredits && !credits) || (c == byAmount && !(credits && amounts)) {
			return out
		}
		top := make([]*overviewAgg, 0, len(aggs))
		for _, a := range aggs {
			if a.value(c) > 0 {
				top = append(top, a)
			}
		}
		sort.Slice(top, func(i, j int) bool {
			if vi, vj := top[i].value(c), top[j].value(c); vi != vj {
				return vi > vj
			}
			return top[i].id < top[j].id
		})
		for _, a := range top[:overviewMin(int64(len(top)), overviewTopRows)] {
			out = append(out, row(a, a.value(c)*100/total.value(c)))
		}
		return out
	}
	return overviewRank[T]{Requests: pick(byRequests), Tokens: pick(byTokens), Credits: pick(byCredits), Amount: pick(byAmount)}
}

// topTotal is a top block's total; credits and amount are null unless
// creditsKnown.
func (p overviewPricing) topTotal(t overviewAgg, creditsKnown bool) *overviewTopTotal {
	out := &overviewTopTotal{Requests: t.requests, Tokens: t.tokens}
	out.Credits, out.Amount = p.credits(t.credits, t.amount, creditsKnown)
	return out
}

// credits returns a credit figure and its amount, both null unless known;
// the amount is also null when it cannot be stated (see amount).
func (p overviewPricing) credits(credits, amount float64, known bool) (*float64, *float64) {
	if !known {
		return nil, nil
	}
	return &credits, p.amount(amount)
}

// topModels ranks the models clients asked for, from raw rows.
func (b *overviewBuilder) topModels() {
	if b.rawFrom == 0 {
		return
	}
	byModel := map[string]*overviewAgg{}
	for _, rh := range b.rawCur {
		for mv, t := range rh.Models {
			a := byModel[mv.Model]
			if a == nil {
				a = &overviewAgg{id: mv.Model}
				byModel[mv.Model] = a
			}
			a.requests += t.Requests
			a.tokens += t.TotalTokens
			if mv.Version > 0 { // version 0: metering credits, or none (see rawPricedCredits)
				a.credits += t.Credits
				a.amount += b.pricing.value(mv.Version, t.Credits)
			}
		}
	}
	aggs := make([]*overviewAgg, 0, len(byModel))
	for _, a := range byModel {
		aggs = append(aggs, a)
	}
	total := overviewTotal(aggs)
	known := b.pricedFrom > 0 && b.win.to > b.pricedFrom
	m := &b.resp.Top.Models
	m.From = optionalMs(b.rawFrom * 1000)
	m.Total = b.pricing.topTotal(total, known)
	m.Rank = buildOverviewRank(aggs, total, known, b.pricing.known, func(a *overviewAgg, share float64) overviewModelRow {
		row := overviewModelRow{Model: a.id, Requests: a.requests, Tokens: a.tokens, Share: share}
		row.Credits, row.Amount = b.pricing.credits(a.credits, a.amount, known)
		return row
	})
}

// topKeys ranks keys from usage_hourly with one grouped query. Credits count
// from pricedFrom on and are valued with the book active at each hour, except
// where raw rows can value them exactly: the hours in which a book version
// became active, the hour pricedFrom falls in (whose credits also come from
// charged raw rows only) and the partial edge hours.
func (b *overviewBuilder) topKeys() error {
	if b.coveredHours == 0 {
		return nil
	}
	known := b.pricedFrom > 0 && b.win.to > b.pricedFrom
	byKey := map[string]*overviewAgg{}
	add := func(id, name string, t apikey.UsageTotals, credits, amount float64) {
		a := byKey[id]
		if a == nil {
			a = &overviewAgg{id: id, name: name}
			byKey[id] = a
		}
		a.requests += t.Requests
		a.tokens += t.TotalTokens
		a.credits += credits
		a.amount += amount
	}
	if b.win.firstWhole <= b.win.lastWhole {
		creditsFrom, pricedHour := int64(math.MaxInt64), int64(math.MinInt64)
		var exact []int64
		if known {
			creditsFrom = overviewFloorHour(b.pricedFrom)
			if creditsFrom >= b.rawStart && creditsFrom >= b.win.firstWhole && creditsFrom <= b.win.lastWhole {
				pricedHour = creditsFrom
				creditsFrom += 3600
				exact = append(exact, pricedHour)
			}
			for _, h := range b.pricing.switches {
				if h >= b.win.firstWhole && h <= b.win.lastWhole && h >= b.rawStart && h >= creditsFrom &&
					(len(exact) == 0 || exact[len(exact)-1] != h) {
					exact = append(exact, h)
				}
			}
		}
		rows, err := b.keys.UsageByKey(b.win.firstWhole, b.win.lastWhole, creditsFrom, overviewSpansFrom(b.pricing.spansWithout(exact), creditsFrom))
		if err != nil {
			return err
		}
		for _, r := range rows {
			add(r.KeyID, r.Name, r.UsageTotals, r.Credits, r.Amount)
		}
		for _, h := range exact {
			kv, err := b.keys.RawUsageByKey(b.ctx, h, overviewMin(h+3600, b.nowSec+1))
			if err != nil {
				return err
			}
			for _, r := range kv {
				if r.Version <= 0 {
					continue
				}
				var credits float64
				if h == pricedHour { // the rollup left this hour's credits out
					credits = r.Credits
				}
				add(r.KeyID, r.Name, apikey.UsageTotals{}, credits, b.pricing.value(r.Version, r.Credits))
			}
		}
	}
	for _, e := range b.win.edges {
		kv, err := b.keys.RawUsageByKey(b.ctx, e[0], e[1])
		if err != nil {
			return err
		}
		for _, r := range kv {
			var credits float64
			if r.Version > 0 { // version 0: metering credits, or none (see rawPricedCredits)
				credits = r.Credits
			}
			add(r.KeyID, r.Name, r.UsageTotals, credits, b.pricing.value(r.Version, credits))
		}
	}
	aggs := make([]*overviewAgg, 0, len(byKey))
	for _, a := range byKey {
		aggs = append(aggs, a)
	}
	total := overviewTotal(aggs)
	k := &b.resp.Top.Keys
	if b.logicalFrom > 0 {
		k.From = optionalMs(b.logicalFrom * 1000)
	}
	k.Total = b.pricing.topTotal(total, known)
	k.Rank = buildOverviewRank(aggs, total, known, b.pricing.known, func(a *overviewAgg, share float64) overviewKeyRow {
		row := overviewKeyRow{ID: a.id, Name: a.name, Requests: a.requests, Tokens: a.tokens, Share: share}
		row.Credits, row.Amount = b.pricing.credits(a.credits, a.amount, known)
		return row
	})
	return nil
}

// overviewSpansFrom cuts rate spans to the hours starting at or after hour.
func overviewSpansFrom(spans []apikey.RateSpan, hour int64) []apikey.RateSpan {
	out := make([]apikey.RateSpan, 0, len(spans))
	for _, sp := range spans {
		if sp.ToHour < hour {
			continue
		}
		sp.FromHour = max(sp.FromHour, hour)
		out = append(out, sp)
	}
	return out
}

// resources counts model groups and keys by state. A key is active when it
// is enabled, unexpired and within its limits (the API Keys page's "active");
// low quota and expiring soon look at enabled, unexpired keys, so a key that
// already ran out is low on quota.
func (b *overviewBuilder) resources() error {
	groups, err := b.keys.CountModelGroups()
	if err != nil {
		return err
	}
	b.resp.Resources.ModelGroups = &groups
	records, err := b.keys.OverviewKeyRecords(b.now)
	if err != nil {
		return err
	}
	b.records = records
	c := &overviewKeyCounts{Total: len(records)}
	for _, rec := range records {
		switch rec.Status(b.now) {
		case apikey.StatusActive:
			c.Active++
		case apikey.StatusExpired:
			c.Expired++
		}
		if overviewKeyLowQuota(rec, b.now) {
			c.LowQuota++
		}
		if overviewKeyExpiring(rec, b.now) {
			c.ExpiringSoon++
		}
	}
	b.resp.Resources.APIKeys = c
	return nil
}

func overviewKeyUsable(rec apikey.Record, now time.Time) bool {
	s := rec.Status(now)
	return s == apikey.StatusActive || s == apikey.StatusExhausted
}

func overviewKeyLowQuota(rec apikey.Record, now time.Time) bool {
	return overviewKeyUsable(rec, now) && rec.QuotaLeftBelow(overviewKeyLowQuotaFraction)
}

func overviewKeyExpiring(rec apikey.Record, now time.Time) bool {
	return overviewKeyUsable(rec, now) && rec.Key.ExpiresAt != nil && !rec.Key.ExpiresAt.IsZero() &&
		rec.Key.ExpiresAt.Sub(now) <= overviewKeyExpiringWithin
}

// lastHourLowSuccess applies the low_success rule to the last 60 minutes. The
// rule watches the system's health, so a refused request counts as served: a
// burst of one client's refused prompts must not degrade the gateway status.
func (b *overviewBuilder) lastHourLowSuccess() bool {
	served := b.lastHour.Success + b.lastHour.Refused
	decided := served + b.lastHour.Failed
	return decided >= overviewLowSuccessMinSample &&
		float64(served)*100 < overviewLowSuccessRate*float64(decided)
}

// attention lists what an operator can act on, most severe first.
func (b *overviewBuilder) attention(storeUnhealthy bool, storeErrors int64) {
	out := &b.resp.Attention
	if storeUnhealthy {
		*out = append(*out, overviewAttention{Kind: overviewAttentionStoreUnhealthy, Count: storeErrors, Target: overviewTargetKeys})
	}
	st := b.resp.Providers.States
	if st.Failing > 0 {
		*out = append(*out, overviewAttention{Kind: overviewAttentionProviderFailing, Count: int64(st.Failing), Target: overviewTargetProviders})
	}
	if st.Cooldown > 0 {
		*out = append(*out, overviewAttention{Kind: overviewAttentionProviderCooldown, Count: int64(st.Cooldown), Target: overviewTargetProviders})
	}
	if n := b.resp.KPIs.Credits.UnpricedRequests; n != nil && *n > 0 {
		models := make([]string, 0, len(b.unpriced))
		for _, m := range b.unpriced {
			models = append(models, m.Model)
		}
		*out = append(*out, overviewAttention{Kind: overviewAttentionPricingMissing, Count: *n, Models: models, Target: overviewTargetPricing})
	}
	keyItem := func(kind string, match func(apikey.Record) bool) {
		var keys []overviewKeyRef
		var n int64
		for _, rec := range b.records {
			if !match(rec) {
				continue
			}
			n++
			if len(keys) < overviewAttentionKeysMax {
				keys = append(keys, overviewKeyRef{ID: rec.Key.ID, Name: rec.Key.Name})
			}
		}
		if n > 0 {
			*out = append(*out, overviewAttention{Kind: kind, Count: n, Keys: keys, Target: overviewTargetKeys})
		}
	}
	keyItem(overviewAttentionKeyExpired, func(r apikey.Record) bool { return r.Status(b.now) == apikey.StatusExpired })
	keyItem(overviewAttentionKeyLowQuota, func(r apikey.Record) bool { return overviewKeyLowQuota(r, b.now) })
	keyItem(overviewAttentionKeyExpiring, func(r apikey.Record) bool { return overviewKeyExpiring(r, b.now) })
	if n := len(b.resp.Coverage.Logical.Gaps); n > 0 {
		*out = append(*out, overviewAttention{Kind: overviewAttentionDataPartial, Count: int64(n), Target: overviewTargetKeys})
	}
}
