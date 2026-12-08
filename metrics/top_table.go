package metrics

import (
	"sort"
	"time"
)

// topTable is one leaderboard dimension of the Top page beyond source IPs (API
// keys, client models): per-entry lifetime counters plus the minute/hour series
// an ipAgg keeps, so every leaderboard windows the same way, and a bounded
// "seen" table of one related value per entry (a key's source IPs, the
// provider/model pairs a client model was served by).
type topTable struct {
	rows map[string]*topRow
	// maxRows bounds the table; once full only rows already tracked update.
	maxRows int
	// maxSeen bounds each row's seen table; the least recently seen entry is
	// evicted when it is full (noteSeen).
	maxSeen int
}

type topRow struct {
	counter
	// label is the row's display name as of its latest event (a key's name);
	// empty when the id is the label (a model).
	label   string
	minutes map[int64]*Bucket
	hours   map[int64]*Bucket
	seen    map[string]*agentSeen
}

func newTopTable(maxRows, maxSeen int) *topTable {
	return &topTable{rows: make(map[string]*topRow), maxRows: maxRows, maxSeen: maxSeen}
}

func newTopRow() *topRow {
	return &topRow{
		minutes: make(map[int64]*Bucket),
		hours:   make(map[int64]*Bucket),
	}
}

// record folds one event into row id. Caller holds s.mu; minute and hour are
// the event's bucket keys. An empty label keeps the previous one; an empty seen
// value records nothing in the seen table.
func (t *topTable) record(id, label, seen string, ev Event, minute, hour int64) {
	r := t.rows[id]
	if r == nil {
		if len(t.rows) >= t.maxRows {
			return
		}
		r = newTopRow()
		t.rows[id] = r
	}
	r.add(ev)
	if label != "" {
		r.label = label
	}
	if seen != "" {
		r.seen = noteSeen(r.seen, seen, ev.TimeMs, t.maxSeen)
	}

	b := r.minutes[minute]
	if b == nil {
		b = &Bucket{Minute: minute}
		r.minutes[minute] = b
	}
	b.add(ev)
	pruneBuckets(r.minutes, minute-bucketWindowMins)

	h := r.hours[hour]
	if h == nil {
		h = &Bucket{Minute: hour}
		r.hours[hour] = h
	}
	h.add(ev)
	pruneBuckets(r.hours, hour-hourWindowHours)
}

// topStat is one row of a leaderboard query before it is shaped into the
// dimension's own JSON type.
type topStat struct {
	id, label    string
	requests     int64
	success      int64
	failed       int64
	canceled     int64
	inputTokens  int64
	outputTokens int64
	avgLatencyMs int64
	lastUsed     int64
	seen         []seenEntry
}

// topWindow is the bucket range a leaderboard query reads: all-time (the
// lifetime counters), or minute/hour bucket keys lo..hi inclusive.
type topWindow struct {
	allTime    bool
	useMinutes bool
	lo, hi     int64
}

// topWindowHours is the "last N hours" window, read the way TopIPsWindow reads
// it: minute buckets up to bucketWindowMins, hourly rollups beyond. hours <= 0
// is all-time.
func topWindowHours(hours int) topWindow {
	if hours <= 0 {
		return topWindow{allTime: true}
	}
	now := time.Now().UnixMilli()
	if hours*60 <= bucketWindowMins {
		hi := now / 60000
		return topWindow{useMinutes: true, lo: hi - int64(hours*60) + 1, hi: hi}
	}
	if hours > hourWindowHours {
		hours = hourWindowHours
	}
	hi := now / 3600000
	return topWindow{lo: hi - int64(hours) + 1, hi: hi}
}

// topWindowRange is the custom [fromMs, toMs] window, with the granularity and
// edge rounding of rangeBucketBounds.
func topWindowRange(fromMs, toMs int64) topWindow {
	useMinutes, lo, hi, _ := rangeBucketBounds(fromMs, toMs)
	return topWindow{useMinutes: useMinutes, lo: lo, hi: hi}
}

// query returns the table's rows for window w, busiest first. In a window, a
// row without traffic in it is left out (the leaderboard lists callers, not
// every key or model ever seen), LastUsed is exact only to the bucket unit, and
// the seen table lists only entries last seen inside the window, with lifetime
// counts. Caller holds s.mu.
func (t *topTable) query(w topWindow, limit int) []topStat {
	unit := int64(3600000)
	if w.useMinutes {
		unit = 60000
	}
	out := make([]topStat, 0, len(t.rows))
	for id, r := range t.rows {
		st := topStat{id: id, label: r.label}
		if w.allTime {
			st.requests, st.success, st.failed, st.canceled = r.requests, r.success, r.failed, r.canceled
			st.inputTokens, st.outputTokens = r.inputTokens, r.outputTokens
			st.avgLatencyMs, st.lastUsed = r.avg(), r.lastUsed
			st.seen = sortedSeen(r.seen, 0)
		} else {
			src := r.hours
			if w.useMinutes {
				src = r.minutes
			}
			agg := sumBucketsBetween(src, w.lo, w.hi)
			if agg.Requests == 0 {
				continue
			}
			var last int64
			for b := range src {
				if b >= w.lo && b <= w.hi && b > last {
					last = b
				}
			}
			st.requests, st.success, st.failed = agg.Requests, agg.Success, agg.Failed
			st.inputTokens, st.outputTokens = agg.InputTokens, agg.OutputTokens
			st.avgLatencyMs = agg.SumLatencyMs / agg.Requests
			st.lastUsed = last * unit
			st.seen = sortedSeen(r.seen, w.lo*unit)
		}
		if st.requests == 0 && w.allTime {
			continue
		}
		out = append(out, st)
	}
	// Requests, then recency, then id, so equal rows keep a stable order
	// between refreshes.
	sort.Slice(out, func(i, j int) bool {
		if out[i].requests != out[j].requests {
			return out[i].requests > out[j].requests
		}
		if out[i].lastUsed != out[j].lastUsed {
			return out[i].lastUsed > out[j].lastUsed
		}
		return out[i].id < out[j].id
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// persistedTopRow is one row's saved state: lifetime counters, the hourly
// rollups behind the windowed views, its label and its seen table.
type persistedTopRow struct {
	persistedCounter
	Label string            `json:"name,omitempty"`
	Hours []persistedBucket `json:"hours,omitempty"`
	Seen  []persistedSeen   `json:"-"`
}

type persistedSeen struct {
	Key      string
	Requests int64
	LastUsed int64
}

// save snapshots the table for the state file, dropping hours older than
// cutoffHour. Caller holds s.mu.
func (t *topTable) save(cutoffHour int64) map[string]persistedTopRow {
	if len(t.rows) == 0 {
		return nil
	}
	out := make(map[string]persistedTopRow, len(t.rows))
	for id, r := range t.rows {
		pr := persistedTopRow{
			persistedCounter: toPersistedCounter(r.counter),
			Label:            r.label,
			Hours:            toPersistedCallerHours(r.hours, cutoffHour),
		}
		for k, v := range r.seen {
			pr.Seen = append(pr.Seen, persistedSeen{Key: k, Requests: v.requests, LastUsed: v.lastUsed})
		}
		out[id] = pr
	}
	return out
}

// load replaces the table's rows with saved ones, re-applying both caps: the
// file is not trusted to come from a build with the same bounds.
func (t *topTable) load(saved map[string]persistedTopRow, cutoffHour int64) {
	t.rows = make(map[string]*topRow, len(saved))
	for id, pr := range saved {
		if len(t.rows) >= t.maxRows {
			break
		}
		r := newTopRow()
		r.counter = fromPersistedCounter(pr.persistedCounter)
		r.label = pr.Label
		fromPersistedCallerHours(r.hours, pr.Hours, cutoffHour)
		for _, ps := range pr.Seen {
			if ps.Key == "" || r.seen[ps.Key] != nil {
				continue
			}
			if r.seen == nil {
				r.seen = make(map[string]*agentSeen)
			}
			if len(r.seen) >= t.maxSeen {
				break
			}
			r.seen[ps.Key] = &agentSeen{requests: ps.Requests, lastUsed: ps.LastUsed}
		}
		t.rows[id] = r
	}
}
