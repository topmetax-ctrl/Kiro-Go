package apikey

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"sync"
	"time"
)

// Read side of the admin Overview. Everything here reads the read-only pool,
// answers with one query per question (never one per key), and writes nothing.
//
// Two sources back it:
//
//   - usage_hourly, the per-key hourly rollup kept for a year, carries the
//     totals and series. Summed across keys in SQL.
//   - request_events, the raw rows kept for the raw retention (30 days by
//     default), carries what needs a row per request: latency percentiles, the
//     requested model, the price version and the 5m/1h cache-write split.
//
// request_events has no index on ts alone (its indexes start with key_id), so
// a time window is read as a rowid range instead: rows are appended as
// requests settle and each row's ts is taken when its settlement starts, so ts
// follows rowid up to the few seconds a settlement can wait for the writer.
// eventOrderSlack widens the rowid search on both sides and the exact ts
// filter then keeps the window precise. A month of rows is still too much to
// scan per page load, so whole closed hours are aggregated once and cached in
// memory (rawHourCache); only the open hour and partial edge hours are read
// live.

// eventOrderSlack bounds how far a row's ts can trail the ts of a row
// appended after it: a settlement takes its timestamp, then waits for the one
// writer connection (busy timeout 5 s). Ten minutes is far beyond that.
const eventOrderSlack = 10 * 60

// rawHourCloseDelay is how long after its end an hour is treated as closed and
// cacheable: no settlement still in flight can add a row to it after that.
const rawHourCloseDelay = eventOrderSlack

// OverviewReadable reports whether the admin overview can read the store.
// Its reads use the read-only pool and nothing else: they scan long ranges,
// and on the store's single writer connection they would hold every key
// lookup, admission and settlement behind them. So, unlike portal reads, they
// do not fall back to the main connection; without the pool every overview
// read returns ErrUnavailable.
func (s *Service) OverviewReadable() bool {
	return s != nil && s.ro != nil
}

// UsageTotals is the usage_hourly figure set summed over hours or keys, or
// the same figures counted from raw events. Requests counts success, refused,
// failed and cancelled requests (the quota-consuming ones), like
// usage_hourly's requests column; Rejected is separate. Refused requests were
// served by the provider but declined by the model: they are in Requests and
// not in Success. InputTokens is the normalized total
// input, cache reads and writes included. CacheInputTokens is the input of
// the requests that reported cache figures, the denominator of a cache-read
// ratio.
type UsageTotals struct {
	Requests         int64
	Success          int64
	Failed           int64
	Cancelled        int64
	Rejected         int64
	InputTokens      int64
	OutputTokens     int64
	TotalTokens      int64
	Credits          float64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CacheInputTokens int64
	Refused          int64
}

// Add folds o into t.
func (t *UsageTotals) Add(o UsageTotals) {
	t.Requests += o.Requests
	t.Success += o.Success
	t.Failed += o.Failed
	t.Cancelled += o.Cancelled
	t.Rejected += o.Rejected
	t.InputTokens += o.InputTokens
	t.OutputTokens += o.OutputTokens
	t.TotalTokens += o.TotalTokens
	t.Credits += o.Credits
	t.CacheReadTokens += o.CacheReadTokens
	t.CacheWriteTokens += o.CacheWriteTokens
	t.CacheInputTokens += o.CacheInputTokens
	t.Refused += o.Refused
}

// Recorded reports whether anything at all was recorded, rejections included.
func (t UsageTotals) Recorded() bool {
	return t.Requests > 0 || t.Rejected > 0
}

// HourUsage is one hour of usage_hourly summed over every key. Hour is the
// hour's start in Unix seconds.
type HourUsage struct {
	Hour int64
	UsageTotals
}

const usageSumCols = `SUM(requests), SUM(requests_success), SUM(requests_failed), SUM(requests_cancelled), SUM(requests_rejected),
		SUM(input_tokens), SUM(output_tokens), SUM(total_tokens), SUM(credits),
		SUM(cache_read_tokens), SUM(cache_write_tokens), SUM(cache_input_tokens), SUM(requests_refused)`

func usageSumDest(t *UsageTotals) []interface{} {
	return []interface{}{&t.Requests, &t.Success, &t.Failed, &t.Cancelled, &t.Rejected,
		&t.InputTokens, &t.OutputTokens, &t.TotalTokens, &t.Credits,
		&t.CacheReadTokens, &t.CacheWriteTokens, &t.CacheInputTokens, &t.Refused}
}

// UsageHours sums usage_hourly across keys per hour, for the hours whose start
// lies in [fromHour, toHour] (Unix seconds), oldest first. Hours without any
// row are absent; fromHour <= 0 reads from the first hour kept.
//
// usage_hourly has no index on the hour alone, so every hour-range read scans
// the table. Closed hours (see rawHourCloseDelay) never change again, so they
// are read once and kept in memory: a page load reads only the hours closed
// since the previous one. The hours not closed yet are summed from the raw
// rows instead (a rowid range, no scan); the same settlement writes the raw
// row and the hourly bucket with the same hour, so the sums are the same.
func (s *Service) UsageHours(ctx context.Context, fromHour, toHour int64, now time.Time) ([]HourUsage, error) {
	if !s.OverviewReadable() {
		return nil, ErrUnavailable
	}
	nowSec := now.Unix()
	fromHour = max(fromHour, floorHour(s.hourlyAvailableFrom(now).Unix()))
	toHour = min(toHour, floorHour(nowSec))
	if fromHour > toHour {
		return nil, nil
	}
	lastClosed := floorHour(nowSec-rawHourCloseDelay) - 3600
	var out []HourUsage
	if closedTo := min(toHour, lastClosed); fromHour <= closedTo {
		hours, err := s.closedUsageHours(ctx, fromHour, closedTo, now)
		if err != nil {
			return nil, err
		}
		out = hours
	}
	if openFrom := max(fromHour, lastClosed+3600); openFrom <= toHour {
		live, err := s.queryRawSpan(ctx, openFrom, min(toHour+3600, nowSec+1), 0)
		if err != nil {
			return nil, err
		}
		for h := openFrom; h <= toHour; h += 3600 {
			if agg := live[h]; agg != nil && agg.FirstTs > 0 {
				t := agg.Totals()
				out = append(out, HourUsage{Hour: h, UsageTotals: t.UsageTotals})
			}
		}
	}
	return out, nil
}

// closedUsageHours answers closed hours from the cache, reading the hours it
// does not hold yet with one grouped query. The cached span stays contiguous,
// so an hour inside it without an entry is an hour without a row.
func (s *Service) closedUsageHours(ctx context.Context, fromHour, toHour int64, now time.Time) ([]HourUsage, error) {
	c := &s.rawCache
	c.fill.Lock()
	defer c.fill.Unlock()

	c.mu.Lock()
	keep := floorHour(s.hourlyAvailableFrom(now).Unix())
	for h := range c.usage {
		if h < keep {
			delete(c.usage, h)
		}
	}
	if c.usage == nil || c.usageFrom > c.usageTo {
		c.usage = make(map[int64]UsageTotals)
		c.usageFrom, c.usageTo = fromHour, fromHour-3600 // empty
	}
	c.usageFrom = max(c.usageFrom, keep)
	var spans [][2]int64
	switch {
	case c.usageFrom > c.usageTo:
		spans = append(spans, [2]int64{fromHour, toHour})
	default:
		if fromHour < c.usageFrom {
			spans = append(spans, [2]int64{fromHour, c.usageFrom - 3600})
		}
		if toHour > c.usageTo {
			spans = append(spans, [2]int64{c.usageTo + 3600, toHour})
		}
	}
	c.mu.Unlock()

	for _, sp := range spans {
		rows, err := s.ro.QueryContext(ctx, `SELECT hour_utc, `+usageSumCols+`
			FROM usage_hourly WHERE hour_utc >= ? AND hour_utc <= ? GROUP BY hour_utc`, sp[0], sp[1])
		if err != nil {
			return nil, err
		}
		got := map[int64]UsageTotals{}
		for rows.Next() {
			var h HourUsage
			if err := rows.Scan(append([]interface{}{&h.Hour}, usageSumDest(&h.UsageTotals)...)...); err != nil {
				rows.Close()
				return nil, err
			}
			got[h.Hour] = h.UsageTotals
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		c.mu.Lock()
		for h, t := range got {
			c.usage[h] = t
		}
		if c.usageFrom > c.usageTo {
			c.usageFrom, c.usageTo = sp[0], sp[1]
		} else {
			c.usageFrom, c.usageTo = min(c.usageFrom, sp[0]), max(c.usageTo, sp[1])
		}
		c.mu.Unlock()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]HourUsage, 0)
	for h, t := range c.usage {
		if h >= fromHour && h <= toHour {
			out = append(out, HourUsage{Hour: h, UsageTotals: t})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hour < out[j].Hour })
	return out, nil
}

// UsageRecordedBefore reports whether usage_hourly holds any hour that starts
// before hour, which is how the overview tells "the store was recording then"
// from "the store did not exist yet".
func (s *Service) UsageRecordedBefore(hour int64) (bool, error) {
	if !s.OverviewReadable() {
		return false, ErrUnavailable
	}
	var n int
	err := s.ro.QueryRow(`SELECT EXISTS(SELECT 1 FROM usage_hourly WHERE hour_utc < ?)`, hour).Scan(&n)
	return n == 1, err
}

// FirstUsageHour returns the start of the oldest hour usage_hourly holds; ok
// is false when it holds none.
func (s *Service) FirstUsageHour() (hour int64, ok bool, err error) {
	if !s.OverviewReadable() {
		return 0, false, ErrUnavailable
	}
	var h sql.NullInt64
	if err := s.ro.QueryRow(`SELECT MIN(hour_utc) FROM usage_hourly`).Scan(&h); err != nil {
		return 0, false, err
	}
	return h.Int64, h.Valid, nil
}

// RateSpan prices the credits of the hours whose start lies in
// [FromHour, ToHour] at Rate money units per credit.
type RateSpan struct {
	FromHour int64
	ToHour   int64
	Rate     float64
}

// KeyUsage is one key's usage summed over a window. Name is empty for a key
// that no longer exists. Amount is the money value of its credits.
type KeyUsage struct {
	KeyID string
	Name  string
	UsageTotals
	Amount float64
}

// maxRateSpans bounds the CASE expression UsageByKey prices hours with. Past
// it the hourly credits are fetched and priced here instead.
const maxRateSpans = 64

// UsageByKey sums usage_hourly per key over the hours whose start lies in
// [fromHour, toHour], with one query. Credits are summed only over the hours
// starting at or after creditsFromHour (earlier credits are another unit, see
// PricedCreditsFrom). Each key's Amount is its credits priced hour by hour
// with rates; an hour no span covers is priced at 0.
func (s *Service) UsageByKey(fromHour, toHour, creditsFromHour int64, rates []RateSpan) ([]KeyUsage, error) {
	if !s.OverviewReadable() {
		return nil, ErrUnavailable
	}
	inline := len(rates) <= maxRateSpans
	amountExpr := "0.0"
	var args []interface{}
	if inline && len(rates) > 0 {
		amountExpr = "SUM(credits * CASE"
		for _, r := range rates {
			amountExpr += " WHEN hour_utc BETWEEN ? AND ? THEN ?"
			args = append(args, r.FromHour, r.ToHour, r.Rate)
		}
		amountExpr += " ELSE 0 END)"
	}
	args = append(args, creditsFromHour, max(fromHour, 0), toHour)
	// Summed first, joined after: joining before the grouping would look the
	// key up once per hourly row.
	rows, err := s.ro.Query(`SELECT g.key_id, COALESCE(k.name, ''), g.amount,
		g.requests, g.success, g.failed, g.cancelled, g.rejected, g.input, g.output, g.total, g.credits,
		g.cache_read, g.cache_write, g.cache_input, g.refused
		FROM (SELECT key_id, `+amountExpr+` AS amount,
			SUM(requests) AS requests, SUM(requests_success) AS success, SUM(requests_failed) AS failed,
			SUM(requests_cancelled) AS cancelled, SUM(requests_rejected) AS rejected,
			SUM(input_tokens) AS input, SUM(output_tokens) AS output, SUM(total_tokens) AS total,
			SUM(CASE WHEN hour_utc >= ? THEN credits ELSE 0 END) AS credits,
			SUM(cache_read_tokens) AS cache_read, SUM(cache_write_tokens) AS cache_write, SUM(cache_input_tokens) AS cache_input,
			SUM(requests_refused) AS refused
			FROM usage_hourly WHERE hour_utc >= ? AND hour_utc <= ? GROUP BY key_id) g
		LEFT JOIN api_keys k ON k.id = g.key_id`, args...)
	if err != nil {
		return nil, err
	}
	var out []KeyUsage
	for rows.Next() {
		var k KeyUsage
		if err := rows.Scan(append([]interface{}{&k.KeyID, &k.Name, &k.Amount}, usageSumDest(&k.UsageTotals)...)...); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if inline {
		return out, nil
	}
	// More rate changes than a CASE should carry: price each credited hour here.
	amounts := make(map[string]float64, len(out))
	hr, err := s.ro.Query(`SELECT key_id, hour_utc, credits FROM usage_hourly
		WHERE hour_utc >= ? AND hour_utc <= ? AND credits > 0`, max(fromHour, creditsFromHour, 0), toHour)
	if err != nil {
		return nil, err
	}
	defer hr.Close()
	for hr.Next() {
		var id string
		var hour int64
		var credits float64
		if err := hr.Scan(&id, &hour, &credits); err != nil {
			return nil, err
		}
		amounts[id] += credits * rateAt(rates, hour)
	}
	if err := hr.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Amount = amounts[out[i].KeyID]
	}
	return out, nil
}

// rateAt is the rate of the span holding hour, 0 when none does. spans are
// sorted and disjoint.
func rateAt(spans []RateSpan, hour int64) float64 {
	i := sort.Search(len(spans), func(i int) bool { return spans[i].ToHour >= hour })
	if i < len(spans) && spans[i].FromHour <= hour {
		return spans[i].Rate
	}
	return 0
}

// PriceUnit is what a saved price book version says one credit is worth:
// UnitPrice per million credits, in Currency. CreatedAt is when the version
// became the active book (Unix seconds).
type PriceUnit struct {
	Version   int64
	CreatedAt int64
	Currency  string
	UnitPrice float64
}

// PriceUnits lists every saved price book version's unit price, oldest first.
// Versions are immutable, so a decoded version is kept and never decoded again.
func (s *Service) PriceUnits() ([]PriceUnit, error) {
	if !s.OverviewReadable() {
		return nil, ErrUnavailable
	}
	known := s.rawCache.knownUnits()
	rows, err := s.ro.Query(`SELECT version, created_at FROM price_books ORDER BY version`)
	if err != nil {
		return nil, err
	}
	var out []PriceUnit
	var missing []int64
	for rows.Next() {
		var v, created int64
		if err := rows.Scan(&v, &created); err != nil {
			rows.Close()
			return nil, err
		}
		if u, ok := known[v]; ok {
			out = append(out, u)
			continue
		}
		out = append(out, PriceUnit{Version: v, CreatedAt: created})
		missing = append(missing, v)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, v := range missing {
		var body string
		if err := s.ro.QueryRow(`SELECT body FROM price_books WHERE version=?`, v).Scan(&body); err != nil {
			return nil, err
		}
		var head struct {
			Currency  string  `json:"currency"`
			UnitPrice float64 `json:"unitPrice"`
		}
		if err := json.Unmarshal([]byte(body), &head); err != nil {
			return nil, fmt.Errorf("price book %d: %w", v, err)
		}
		for i := range out {
			if out[i].Version == v {
				out[i].Currency = normalizeCurrency(head.Currency)
				out[i].UnitPrice = head.UnitPrice
				s.rawCache.rememberUnit(out[i])
			}
		}
	}
	return out, nil
}

func normalizeCurrency(c string) string {
	b := []byte(c)
	start, end := 0, len(b)
	for start < end && (b[start] == ' ' || b[start] == '\t') {
		start++
	}
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t') {
		end--
	}
	b = b[start:end]
	for i, ch := range b {
		if ch >= 'a' && ch <= 'z' {
			b[i] = ch - 'a' + 'A'
		}
	}
	return string(b)
}

// ModelVersion keys raw aggregates by the model the client asked for and the
// price book version that charged it; Version 0 means not priced.
type ModelVersion struct {
	Model   string
	Version int64
}

// RawTotals is what raw events add to UsageTotals for one model and version:
// the 5m/1h cache-write split over the rows that reported it (CacheWrite5m is
// their write total minus the 1h part), and the successful requests settled
// once pricing existed (the population pricing coverage is measured on).
type RawTotals struct {
	UsageTotals
	CacheWrite1h       int64
	CacheWrite5m       int64
	SplitRows          int64
	SuccessSincePrices int64
}

func (r *RawTotals) add(o *RawTotals) {
	r.UsageTotals.Add(o.UsageTotals)
	r.CacheWrite1h += o.CacheWrite1h
	r.CacheWrite5m += o.CacheWrite5m
	r.SplitRows += o.SplitRows
	r.SuccessSincePrices += o.SuccessSincePrices
}

// RawHour is the raw-event aggregate of one hour, or of the part [From, To)
// of it a window covers. Hours handed out by RawHours may be shared with the
// cache: callers must not modify them.
type RawHour struct {
	Hour     int64 // hour start, Unix seconds
	From, To int64 // covered part of the hour, Unix seconds, To exclusive
	Models   map[ModelVersion]*RawTotals
	// Latencies are the latencies (ms) of the successful requests, sorted.
	Latencies []int32
	// FirstTs, FirstPricedTs and FirstSplitTs are the earliest row, priced
	// row and row reporting the cache-write split (Unix seconds; 0: none).
	FirstTs       int64
	FirstPricedTs int64
	FirstSplitTs  int64
}

// Totals sums the hour over every model and version.
func (h *RawHour) Totals() RawTotals {
	var t RawTotals
	for _, m := range h.Models {
		t.add(m)
	}
	return t
}

// rawHourCache keeps the aggregates of whole, closed hours: raw-event hours
// inside raw retention and usage_hourly sums over keys. Fills are serialized,
// so two overview requests after a restart do not both scan a month of rows.
type rawHourCache struct {
	mu    sync.Mutex
	hours map[int64]*RawHour
	units map[int64]PriceUnit
	// pricingStart is the first price book's creation time the cached hours
	// were split on (see SuccessSincePrices); a different value empties the
	// cache.
	pricingStart int64
	// usage holds usage_hourly summed over keys for the closed hours in
	// [usageFrom, usageTo]; an hour of that span without an entry had no row.
	usage              map[int64]UsageTotals
	usageFrom, usageTo int64
	// priced is where PricedCreditsFrom got to.
	priced pricedScan
	// fill serializes the queries that populate the cache.
	fill sync.Mutex
}

func (c *rawHourCache) knownUnits() map[int64]PriceUnit {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[int64]PriceUnit, len(c.units))
	for k, v := range c.units {
		out[k] = v
	}
	return out
}

func (c *rawHourCache) rememberUnit(u PriceUnit) {
	c.mu.Lock()
	if c.units == nil {
		c.units = make(map[int64]PriceUnit)
	}
	c.units[u.Version] = u
	c.mu.Unlock()
}

// lookup returns the cached hours in [fromHour, toHour] and drops those
// before keepFrom. A cache built for another pricing start is discarded.
func (c *rawHourCache) lookup(fromHour, toHour, keepFrom, pricingStart int64) map[int64]*RawHour {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hours == nil || c.pricingStart != pricingStart {
		c.hours = make(map[int64]*RawHour)
		c.pricingStart = pricingStart
	}
	out := make(map[int64]*RawHour)
	for h, agg := range c.hours {
		if h < keepFrom {
			delete(c.hours, h)
			continue
		}
		if h >= fromHour && h <= toHour {
			out[h] = agg
		}
	}
	return out
}

func (c *rawHourCache) store(hours map[int64]*RawHour, pricingStart int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pricingStart != pricingStart || c.hours == nil {
		return
	}
	for h, agg := range hours {
		c.hours[h] = agg
	}
}

// RawCoverageStart is where raw events can answer for whole hours: the first
// hour that starts at or after now minus the raw retention.
func (s *Service) RawCoverageStart(now time.Time) int64 {
	cut := s.rawAvailableFrom(now).Unix()
	return ceilHour(cut)
}

// RawRetentionDays is the raw event retention in days.
func (s *Service) RawRetentionDays() int {
	return int(s.retain / (24 * time.Hour))
}

func floorHour(sec int64) int64 { return sec - mod(sec, 3600) }

func ceilHour(sec int64) int64 {
	if m := mod(sec, 3600); m != 0 {
		return sec - m + 3600
	}
	return sec
}

func mod(a, b int64) int64 {
	m := a % b
	if m < 0 {
		m += b
	}
	return m
}

// RawHours returns the raw-event aggregates of every hour overlapping
// [from, to) (Unix seconds) that raw retention still covers, oldest first.
// Each covers exactly the part of its hour inside the window. Whole closed
// hours come from the cache, filled on first use; the open hour and partial
// edge hours are read live. pricingStart is when the first price book was
// saved (0: none yet): successful requests from then on are the pricing
// coverage population.
func (s *Service) RawHours(ctx context.Context, from, to int64, now time.Time, pricingStart int64) ([]*RawHour, error) {
	if !s.OverviewReadable() {
		return nil, ErrUnavailable
	}
	nowSec := now.Unix()
	from = max(from, s.RawCoverageStart(now))
	to = min(to, nowSec+1)
	if from >= to {
		return nil, nil
	}
	firstHour, lastHour := floorHour(from), floorHour(to-1)
	closedBefore := floorHour(nowSec - rawHourCloseDelay) // hours starting before this are closed
	cached := s.rawCache.lookup(firstHour, lastHour, s.RawCoverageStart(now), pricingStart)

	var whole []int64   // whole closed hours, served from the cache
	var missing []int64 // the ones not cached yet
	var live [][2]int64 // partial or open spans to read now
	for h := firstHour; h <= lastHour; h += 3600 {
		a, b := max(from, h), min(to, h+3600)
		if a == h && b == h+3600 && h+3600 <= closedBefore {
			whole = append(whole, h)
			if _, ok := cached[h]; !ok {
				missing = append(missing, h)
			}
			continue
		}
		live = append(live, [2]int64{a, b})
	}

	if len(missing) > 0 {
		filled, err := s.fillRawHours(ctx, missing, pricingStart)
		if err != nil {
			return nil, err
		}
		for h, agg := range filled {
			cached[h] = agg
		}
	}
	out := make([]*RawHour, 0, len(whole)+len(live))
	for _, h := range whole {
		out = append(out, cached[h])
	}
	for _, span := range live {
		got, err := s.queryRawSpan(ctx, span[0], span[1], pricingStart)
		if err != nil {
			return nil, err
		}
		agg := got[floorHour(span[0])]
		if agg == nil {
			agg = emptyRawHour(floorHour(span[0]))
		}
		agg.From, agg.To = span[0], span[1]
		out = append(out, agg)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hour < out[j].Hour })
	return out, nil
}

func emptyRawHour(hour int64) *RawHour {
	return &RawHour{Hour: hour, From: hour, To: hour + 3600, Models: map[ModelVersion]*RawTotals{}}
}

// fillRawHours aggregates whole closed hours into the cache, one query per
// run of consecutive hours, and returns them. Hours another request filled in
// the meantime are taken from the cache instead.
func (s *Service) fillRawHours(ctx context.Context, hours []int64, pricingStart int64) (map[int64]*RawHour, error) {
	s.rawCache.fill.Lock()
	defer s.rawCache.fill.Unlock()
	out := make(map[int64]*RawHour, len(hours))
	already := s.rawCache.lookup(hours[0], hours[len(hours)-1], math.MinInt64, pricingStart)
	var todo []int64
	for _, h := range hours {
		if agg, ok := already[h]; ok {
			out[h] = agg
			continue
		}
		todo = append(todo, h)
	}
	for i := 0; i < len(todo); {
		j := i
		for j+1 < len(todo) && todo[j+1] == todo[j]+3600 {
			j++
		}
		got, err := s.queryRawSpan(ctx, todo[i], todo[j]+3600, pricingStart)
		if err != nil {
			return nil, err
		}
		for h := todo[i]; h <= todo[j]; h += 3600 {
			agg := got[h]
			if agg == nil {
				agg = emptyRawHour(h)
			}
			out[h] = agg
		}
		i = j + 1
	}
	s.rawCache.store(out, pricingStart)
	return out, nil
}

// queryRawSpan aggregates the raw rows with ts in [from, to) per hour, in one
// read transaction so the per-model sums and the latencies see the same rows.
func (s *Service) queryRawSpan(ctx context.Context, from, to, pricingStart int64) (map[int64]*RawHour, error) {
	tx, err := s.ro.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	lo, hi, err := eventIDRange(ctx, tx, from-eventOrderSlack, to+eventOrderSlack)
	if err != nil || lo >= hi {
		return map[int64]*RawHour{}, err
	}
	since := pricingStart
	if since <= 0 {
		since = math.MaxInt64
	}
	rows, err := tx.QueryContext(ctx, `SELECT ts/3600*3600 AS hour,
		CASE WHEN client_model<>'' THEN client_model ELSE effective_model END AS model_name,
		COALESCE(price_version, 0) AS version,
		SUM(status IN ('success','refused','failed','cancelled')), SUM(status='success'), SUM(status='failed'),
		SUM(status='cancelled'), SUM(status='rejected'),
		SUM(input_tokens), SUM(output_tokens), SUM(total_tokens), SUM(credits),
		COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0),
		SUM(CASE WHEN cache_read_tokens IS NOT NULL OR cache_write_tokens IS NOT NULL THEN input_tokens ELSE 0 END),
		SUM(status='refused'),
		COALESCE(SUM(cache_write_1h_tokens),0),
		SUM(CASE WHEN cache_write_1h_tokens IS NOT NULL THEN MAX(COALESCE(cache_write_tokens,0) - cache_write_1h_tokens, 0) ELSE 0 END),
		SUM(cache_write_1h_tokens IS NOT NULL),
		SUM(status='success' AND ts >= ?),
		MIN(ts), MIN(CASE WHEN price_version IS NOT NULL THEN ts END), MIN(CASE WHEN cache_write_1h_tokens IS NOT NULL THEN ts END)
		FROM request_events WHERE id >= ? AND id < ? AND ts >= ? AND ts < ?
		GROUP BY hour, model_name, version`, since, lo, hi, from, to)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]*RawHour)
	for rows.Next() {
		var hour int64
		var mv ModelVersion
		t := &RawTotals{}
		var firstTs int64
		var firstPriced, firstSplit sql.NullInt64
		dest := append([]interface{}{&hour, &mv.Model, &mv.Version}, usageSumDest(&t.UsageTotals)...)
		dest = append(dest, &t.CacheWrite1h, &t.CacheWrite5m, &t.SplitRows, &t.SuccessSincePrices, &firstTs, &firstPriced, &firstSplit)
		if err := rows.Scan(dest...); err != nil {
			rows.Close()
			return nil, err
		}
		agg := out[hour]
		if agg == nil {
			agg = emptyRawHour(hour)
			out[hour] = agg
		}
		agg.Models[mv] = t
		agg.FirstTs = minPositive(agg.FirstTs, firstTs)
		if firstPriced.Valid {
			agg.FirstPricedTs = minPositive(agg.FirstPricedTs, firstPriced.Int64)
		}
		if firstSplit.Valid {
			agg.FirstSplitTs = minPositive(agg.FirstSplitTs, firstSplit.Int64)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	lat, err := tx.QueryContext(ctx, `SELECT ts/3600*3600, latency_ms FROM request_events
		WHERE id >= ? AND id < ? AND ts >= ? AND ts < ? AND status='success'`, lo, hi, from, to)
	if err != nil {
		return nil, err
	}
	defer lat.Close()
	for lat.Next() {
		var hour, ms int64
		if err := lat.Scan(&hour, &ms); err != nil {
			return nil, err
		}
		agg := out[hour]
		if agg == nil {
			agg = emptyRawHour(hour)
			out[hour] = agg
		}
		agg.Latencies = append(agg.Latencies, int32(min(max(ms, 0), math.MaxInt32)))
	}
	if err := lat.Err(); err != nil {
		return nil, err
	}
	for _, agg := range out {
		slices.Sort(agg.Latencies)
	}
	return out, nil
}

func minPositive(a, b int64) int64 {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	return min(a, b)
}

type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// eventIDRange returns the rowid range [lo, hi) holding the rows with ts in
// [from, to), found by binary search on rowid (see eventOrderSlack for why ts
// follows rowid). Callers pass a window already widened by the slack and keep
// an exact ts filter.
func eventIDRange(ctx context.Context, q rowQueryer, from, to int64) (lo, hi int64, err error) {
	var minID, maxID sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT MIN(id) FROM request_events`).Scan(&minID); err != nil {
		return 0, 0, err
	}
	if !minID.Valid {
		return 0, 0, nil
	}
	if err := q.QueryRowContext(ctx, `SELECT MAX(id) FROM request_events`).Scan(&maxID); err != nil {
		return 0, 0, err
	}
	if lo, err = firstEventIDAtOrAfter(ctx, q, minID.Int64, maxID.Int64, from); err != nil {
		return 0, 0, err
	}
	if hi, err = firstEventIDAtOrAfter(ctx, q, lo, maxID.Int64, to); err != nil {
		return 0, 0, err
	}
	return lo, hi, nil
}

// firstEventIDAtOrAfter is the smallest id in [lo, maxID+1] from which on
// every row has ts >= at; maxID+1 when none has.
func firstEventIDAtOrAfter(ctx context.Context, q rowQueryer, lo, maxID, at int64) (int64, error) {
	hi := maxID + 1
	for lo < hi {
		mid := lo + (hi-lo)/2
		var id, ts int64
		err := q.QueryRowContext(ctx, `SELECT id, ts FROM request_events WHERE id >= ? ORDER BY id LIMIT 1`, mid).Scan(&id, &ts)
		if err == sql.ErrNoRows {
			hi = mid
			continue
		}
		if err != nil {
			return 0, err
		}
		if ts >= at {
			hi = mid
		} else {
			lo = id + 1
		}
	}
	return lo, nil
}

// FirstEventInRange returns the ts of the earliest raw row with ts in
// [from, to); ok is false when there is none.
func (s *Service) FirstEventInRange(ctx context.Context, from, to int64) (ts int64, ok bool, err error) {
	if !s.OverviewReadable() {
		return 0, false, ErrUnavailable
	}
	db := s.ro
	lo, hi, err := eventIDRange(ctx, db, from-eventOrderSlack, to+eventOrderSlack)
	if err != nil || lo >= hi {
		return 0, false, err
	}
	var first sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT MIN(ts) FROM request_events WHERE id >= ? AND id < ? AND ts >= ? AND ts < ?`,
		lo, hi, from, to).Scan(&first); err != nil {
		return 0, false, err
	}
	return first.Int64, first.Valid, nil
}

// PricedCreditsFrom returns when credits became price-book credits: the ts
// of the first raw row charged under a book (price_version > 0) at or after
// pricingStart, the first book's creation (Unix seconds). Credits before it
// are the upstream's own metering, a different unit. ok is false when no row
// was charged under a book yet. Once the raw retention has pruned the rows
// from pricingStart on, the first one can no longer be told and pricingStart
// itself is returned.
//
// Rows are found by rowid (see eventOrderSlack). A found answer is kept;
// while there is none, each call reads only the rows added since the last.
func (s *Service) PricedCreditsFrom(ctx context.Context, pricingStart int64, now time.Time) (ts int64, ok bool, err error) {
	if !s.OverviewReadable() {
		return 0, false, ErrUnavailable
	}
	if pricingStart <= 0 {
		return 0, false, nil
	}
	if s.rawAvailableFrom(now).Unix() > pricingStart {
		return pricingStart, true, nil
	}
	c := &s.rawCache
	c.mu.Lock()
	fp := c.priced
	c.mu.Unlock()
	if fp.start != pricingStart {
		fp = pricedScan{start: pricingStart}
	}
	if fp.ts > 0 {
		return fp.ts, true, nil
	}
	db := s.ro
	var maxID sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT MAX(id) FROM request_events`).Scan(&maxID); err != nil {
		return 0, false, err
	}
	if !maxID.Valid {
		return 0, false, nil
	}
	from := fp.scanned + 1
	if fp.scanned == 0 {
		if from, _, err = eventIDRange(ctx, db, pricingStart-eventOrderSlack, pricingStart-eventOrderSlack); err != nil {
			return 0, false, err
		}
	}
	var id0, ts0 int64
	err = db.QueryRowContext(ctx, `SELECT id, ts FROM request_events
		WHERE id >= ? AND id <= ? AND price_version > 0 AND ts >= ? ORDER BY id LIMIT 1`,
		from, maxID.Int64, pricingStart).Scan(&id0, &ts0)
	switch {
	case err == sql.ErrNoRows:
		fp.scanned = maxID.Int64
	case err != nil:
		return 0, false, err
	default:
		// A row appended later can carry a ts up to the slack earlier.
		hi, err := firstEventIDAtOrAfter(ctx, db, id0, maxID.Int64, ts0+eventOrderSlack)
		if err != nil {
			return 0, false, err
		}
		if err := db.QueryRowContext(ctx, `SELECT MIN(ts) FROM request_events
			WHERE id >= ? AND id < ? AND price_version > 0 AND ts >= ?`, id0, max(hi, id0+1), pricingStart).Scan(&fp.ts); err != nil {
			return 0, false, err
		}
		fp.scanned = maxID.Int64
	}
	c.mu.Lock()
	c.priced = fp
	c.mu.Unlock()
	return fp.ts, fp.ts > 0, nil
}

// pricedScan is PricedCreditsFrom's memory: for the book created at start,
// the first priced row's ts (0: none seen) and the last rowid read.
type pricedScan struct {
	start, ts, scanned int64
}

// KeyVersionUsage is one key's raw usage under one price version over a span.
type KeyVersionUsage struct {
	KeyID   string
	Name    string
	Version int64
	UsageTotals
}

// RawUsageByKey sums raw rows with ts in [from, to) per key and price
// version, for the short partial-hour spans the hourly rollup cannot cut.
func (s *Service) RawUsageByKey(ctx context.Context, from, to int64) ([]KeyVersionUsage, error) {
	if !s.OverviewReadable() {
		return nil, ErrUnavailable
	}
	db := s.ro
	lo, hi, err := eventIDRange(ctx, db, from-eventOrderSlack, to+eventOrderSlack)
	if err != nil || lo >= hi {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT e.key_id, COALESCE(k.name, ''), COALESCE(e.price_version, 0) AS version,
		SUM(e.status IN ('success','refused','failed','cancelled')), SUM(e.status='success'), SUM(e.status='failed'),
		SUM(e.status='cancelled'), SUM(e.status='rejected'),
		SUM(e.input_tokens), SUM(e.output_tokens), SUM(e.total_tokens), SUM(e.credits),
		COALESCE(SUM(e.cache_read_tokens),0), COALESCE(SUM(e.cache_write_tokens),0),
		SUM(CASE WHEN e.cache_read_tokens IS NOT NULL OR e.cache_write_tokens IS NOT NULL THEN e.input_tokens ELSE 0 END),
		SUM(e.status='refused')
		FROM request_events e LEFT JOIN api_keys k ON k.id = e.key_id
		WHERE e.id >= ? AND e.id < ? AND e.ts >= ? AND e.ts < ?
		GROUP BY e.key_id, version`, lo, hi, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeyVersionUsage
	for rows.Next() {
		var k KeyVersionUsage
		if err := rows.Scan(append([]interface{}{&k.KeyID, &k.Name, &k.Version}, usageSumDest(&k.UsageTotals)...)...); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// LatencyPercentiles returns the p50, p95 and p99 of the successful-request
// latencies of hours, with the same index rule as the metrics percentiles
// (sorted, index floor((n-1)×p)), and the sample count. It never merges the
// hours: it searches the latency value whose rank is the wanted one, counting
// across the sorted per-hour lists.
func LatencyPercentiles(hours []*RawHour) (p50, p95, p99 int64, n int) {
	lo, hi := int32(math.MaxInt32), int32(0)
	for _, h := range hours {
		if len(h.Latencies) == 0 {
			continue
		}
		n += len(h.Latencies)
		lo = min(lo, h.Latencies[0])
		hi = max(hi, h.Latencies[len(h.Latencies)-1])
	}
	if n == 0 {
		return 0, 0, 0, 0
	}
	pick := func(p float64) int64 {
		rank := int(float64(n-1)*p) + 1 // 1-based rank of the wanted value
		a, b := lo, hi
		for a < b {
			mid := a + (b-a)/2
			cnt := 0
			for _, h := range hours {
				cnt += sort.Search(len(h.Latencies), func(i int) bool { return h.Latencies[i] > mid })
			}
			if cnt >= rank {
				b = mid
			} else {
				a = mid + 1
			}
		}
		return int64(a)
	}
	return pick(0.50), pick(0.95), pick(0.99), n
}
