package metrics

import (
	"sync"
	"time"
)

// Route outcomes count LOGICAL forwarded requests, one per client request,
// by how the route loop ended. They complement the per-attempt Events: an
// Event is filed for every upstream call (a failover shows the failure and the
// success against their own providers), so attempts alone cannot say how many
// client requests were served first time, how many needed a second call, and
// how many failed for good.
//
// The forward path records exactly one outcome when its route loop ends. A
// request the forward path declines (no route, or the route reaches the Kiro
// pool sentinel) records none, and the Kiro pool never records one.
//
// Recording is one increment in an hourly bucket under a lock of its own, so
// it never waits on the main metrics lock. The buckets are persisted with the
// rest of the state file and kept for hourWindowHours, like the provider
// rollups.

// RouteOutcome is how one logical forwarded request ended.
type RouteOutcome uint8

const (
	// RouteFirstAttempt: served by the first upstream call the request made,
	// with nothing failed before it.
	RouteFirstAttempt RouteOutcome = iota
	// RouteRecoveredRetry: served by the first target it tried, after more than
	// one call to it (another connection of the provider, or the resend without
	// the stream usage option).
	RouteRecoveredRetry
	// RouteRecoveredFallback: served by a later target after an earlier one
	// failed.
	RouteRecoveredFallback
	// RouteFinalFailed: the client got an error, whatever was tried.
	RouteFinalFailed
	// RouteCancelled: the client went away before the request finished.
	RouteCancelled

	routeOutcomeKinds
)

// RouteOutcomeCounts is the number of logical forwarded requests per outcome.
type RouteOutcomeCounts struct {
	FirstAttempt      int64 `json:"firstAttempt"`
	RecoveredRetry    int64 `json:"recoveredRetry"`
	RecoveredFallback int64 `json:"recoveredFallback"`
	FinalFailed       int64 `json:"finalFailed"`
	Cancelled         int64 `json:"cancelled"`
}

func (c *RouteOutcomeCounts) add(h *routeOutcomeHour) {
	c.FirstAttempt += h[RouteFirstAttempt]
	c.RecoveredRetry += h[RouteRecoveredRetry]
	c.RecoveredFallback += h[RouteRecoveredFallback]
	c.FinalFailed += h[RouteFinalFailed]
	c.Cancelled += h[RouteCancelled]
}

type routeOutcomeHour [routeOutcomeKinds]int64

// routeOutcomeStore holds the hourly outcome buckets. sinceMs is when the
// first outcome was ever recorded (0: never), which is where the counters'
// coverage starts; it is persisted, so a restart does not move it.
type routeOutcomeStore struct {
	mu      sync.Mutex
	sinceMs int64
	hours   map[int64]*routeOutcomeHour
}

var routeOutcomes = &routeOutcomeStore{hours: make(map[int64]*routeOutcomeHour)}

// RecordRouteOutcome counts one logical forwarded request. Unknown values are
// ignored.
func RecordRouteOutcome(o RouteOutcome) {
	routeOutcomes.record(o, time.Now().UnixMilli())
}

func (st *routeOutcomeStore) record(o RouteOutcome, nowMs int64) {
	if o >= routeOutcomeKinds {
		return
	}
	hour := nowMs / 3_600_000
	st.mu.Lock()
	b := st.hours[hour]
	if b == nil {
		// Once an hour: the only allocation, and the only pruning pass.
		b = new(routeOutcomeHour)
		st.hours[hour] = b
		for h := range st.hours {
			if h < hour-hourWindowHours {
				delete(st.hours, h)
			}
		}
	}
	b[o]++
	if st.sinceMs == 0 {
		st.sinceMs = nowMs
	}
	st.mu.Unlock()
}

// RouteOutcomesRange sums the outcomes recorded in the hours overlapping
// [fromMs, toMs] (toMs <= 0 means now; fromMs <= 0 means everything kept).
// sinceMs is when counting began (0: nothing was ever recorded), so a caller
// can tell "no data" from "no requests". Hours older than the rollup
// retention are gone; the caller reads coverage from max(sinceMs, cutoff).
func RouteOutcomesRange(fromMs, toMs int64) (counts RouteOutcomeCounts, sinceMs int64) {
	if toMs <= 0 {
		toMs = time.Now().UnixMilli()
	}
	lo, hi := int64(0), (toMs-1)/3_600_000
	if fromMs > 0 {
		lo = fromMs / 3_600_000
	}
	routeOutcomes.mu.Lock()
	defer routeOutcomes.mu.Unlock()
	for h, b := range routeOutcomes.hours {
		if h < lo || h > hi {
			continue
		}
		counts.add(b)
	}
	return counts, routeOutcomes.sinceMs
}

// RouteOutcomeHours returns the logical forwarded requests recorded per epoch
// hour (Unix ms / 3600000, every outcome kind summed) for the hours
// overlapping [fromMs, toMs], with sinceMs as RouteOutcomesRange returns it.
// An hour without an entry recorded no outcome.
func RouteOutcomeHours(fromMs, toMs int64) (hours map[int64]int64, sinceMs int64) {
	if toMs <= 0 {
		toMs = time.Now().UnixMilli()
	}
	lo, hi := int64(0), (toMs-1)/3_600_000
	if fromMs > 0 {
		lo = fromMs / 3_600_000
	}
	hours = make(map[int64]int64)
	routeOutcomes.mu.Lock()
	defer routeOutcomes.mu.Unlock()
	for h, b := range routeOutcomes.hours {
		if h < lo || h > hi {
			continue
		}
		var n int64
		for _, c := range b {
			n += c
		}
		if n > 0 {
			hours[h] = n
		}
	}
	return hours, routeOutcomes.sinceMs
}

// RouteOutcomeRetentionStartMs is the start of the oldest hour the outcome
// buckets can still hold.
func RouteOutcomeRetentionStartMs(nowMs int64) int64 {
	return (nowMs/3_600_000 - hourWindowHours) * 3_600_000
}

func (st *routeOutcomeStore) reset() {
	st.mu.Lock()
	st.sinceMs = 0
	st.hours = make(map[int64]*routeOutcomeHour)
	st.mu.Unlock()
}

// persistedRouteOutcomes is the outcome counters' part of the state file.
// The field is additive: a file without it loads with no outcomes, and an
// older binary ignores it.
type persistedRouteOutcomes struct {
	SinceMs int64                       `json:"since"`
	Hours   []persistedRouteOutcomeHour `json:"hours,omitempty"`
}

type persistedRouteOutcomeHour struct {
	Hour              int64 `json:"h"`
	FirstAttempt      int64 `json:"fa,omitempty"`
	RecoveredRetry    int64 `json:"rr,omitempty"`
	RecoveredFallback int64 `json:"rf,omitempty"`
	FinalFailed       int64 `json:"ff,omitempty"`
	Cancelled         int64 `json:"c,omitempty"`
}

// save returns the persisted form, or nil when nothing was ever recorded so
// the state file does not grow an empty object.
func (st *routeOutcomeStore) save(cutoffHour int64) *persistedRouteOutcomes {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sinceMs == 0 && len(st.hours) == 0 {
		return nil
	}
	out := &persistedRouteOutcomes{SinceMs: st.sinceMs}
	for h, b := range st.hours {
		if h < cutoffHour {
			continue
		}
		out.Hours = append(out.Hours, persistedRouteOutcomeHour{
			Hour:              h,
			FirstAttempt:      b[RouteFirstAttempt],
			RecoveredRetry:    b[RouteRecoveredRetry],
			RecoveredFallback: b[RouteRecoveredFallback],
			FinalFailed:       b[RouteFinalFailed],
			Cancelled:         b[RouteCancelled],
		})
	}
	return out
}

// load replaces the counters with p (nil: nothing recorded yet). Negative
// figures from a damaged file are dropped rather than subtracted. A file that
// lost its start time but kept hours starts at its oldest hour, so the counts
// it holds are not treated as absent.
func (st *routeOutcomeStore) load(p *persistedRouteOutcomes, cutoffHour int64) {
	hours := make(map[int64]*routeOutcomeHour)
	var since int64
	if p != nil {
		since = max(p.SinceMs, 0)
		derive := since == 0
		for _, ph := range p.Hours {
			if start := ph.Hour * 3_600_000; derive && ph.Hour > 0 && (since == 0 || start < since) {
				since = start
			}
			if ph.Hour < cutoffHour {
				continue
			}
			b := hours[ph.Hour]
			if b == nil {
				b = new(routeOutcomeHour)
				hours[ph.Hour] = b
			}
			b[RouteFirstAttempt] += max(ph.FirstAttempt, 0)
			b[RouteRecoveredRetry] += max(ph.RecoveredRetry, 0)
			b[RouteRecoveredFallback] += max(ph.RecoveredFallback, 0)
			b[RouteFinalFailed] += max(ph.FinalFailed, 0)
			b[RouteCancelled] += max(ph.Cancelled, 0)
		}
	}
	st.mu.Lock()
	st.sinceMs = since
	st.hours = hours
	st.mu.Unlock()
}
