package metrics

import "time"

// ForwardAttemptHours returns the upstream attempts recorded per epoch hour
// (Unix ms / 3600000) for the hours overlapping [fromMs, toMs], summed over
// every provider except the Kiro pool. fromMs <= 0 reads every retained hour;
// toMs <= 0 means now.
//
// firstHourMs is the start of the oldest hour any non-pool provider still has
// a rollup for, or 0 when there is none: before it these rollups cannot say
// whether traffic happened. An hour with no entry in the map after
// firstHourMs had no attempts. Rollups are pruned per provider when it
// records, so an idle provider can keep hours the others already dropped;
// hours older than the rollup retention are ignored for that reason.
//
// A reset (Reset, or ResetProvider for any provider) drops rollups, so the
// hour it fell in and every hour before it can no longer vouch for traffic:
// those hours are ignored too, and firstHourMs is never before the first
// whole hour after the latest reset. It is 0 while that hour has not begun.
func ForwardAttemptHours(fromMs, toMs int64) (hours map[int64]int64, firstHourMs int64) {
	nowMs := time.Now().UnixMilli()
	if toMs <= 0 {
		toMs = nowMs
	}
	hours = make(map[int64]int64)
	first := int64(-1)
	s.mu.Lock()
	defer s.mu.Unlock()
	keep := nowMs/3_600_000 - hourWindowHours
	if r := s.rollupsResetMs; r > 0 {
		keep = max(keep, (r+3_600_000-1)/3_600_000)
	}
	lo, hi := keep, (toMs-1)/3_600_000
	if fromMs > 0 {
		lo = max(lo, fromMs/3_600_000)
	}
	for id, p := range s.byProvider {
		if id == KiroPoolID {
			continue
		}
		for h, b := range p.hours {
			if h < keep {
				continue
			}
			if first < 0 || h < first {
				first = h
			}
			if h < lo || h > hi || b.Requests == 0 {
				continue
			}
			hours[h] += b.Requests
		}
	}
	if first < 0 {
		return hours, 0
	}
	return hours, first * 3_600_000
}
