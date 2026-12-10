package apikey

import (
	"database/sql"
	"kiro-go/providererr"
	"sort"
	"strings"
	"time"
)

func sanitizeError(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	switch s {
	case providererr.MsgRateLimited, providererr.MsgTimeout, providererr.MsgUnavailable,
		providererr.MsgRejected, providererr.MsgError, providererr.MsgInternal, providererr.MsgCancelled:
		return s
	}
	s = providererr.Redact(s)
	if providererr.LooksLikeCredential(s) {
		return "upstream error"
	}
	if len(s) > 240 {
		s = s[:240]
	}
	return s
}

const eventSelectCols = `id,request_id,key_id,ts,endpoint,client_model,effective_model,status_code,status,
		input_tokens,output_tokens,total_tokens,credits,latency_ms,ttfb_ms,ttfb_known,stream,error_code,usage_source,usage_estimated,
		cache_read_tokens,cache_write_tokens,cache_write_1h_tokens,price_version,stop_reason,refusal_category`

// limitStopReasonList is limitStopReasons as an SQL list, for the incomplete
// filter. Built once from the same map so the two never drift.
var limitStopReasonList = func() string {
	parts := make([]string, 0, len(limitStopReasons))
	for r := range limitStopReasons {
		parts = append(parts, "'"+r+"'")
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}()

func (q EventQuery) where(keyID string) (string, []interface{}) {
	var parts []string
	var args []interface{}
	parts = append(parts, "key_id=?")
	args = append(args, keyID)
	if q.From != nil {
		parts = append(parts, "ts>=?")
		args = append(args, q.From.Unix())
	}
	if q.To != nil {
		parts = append(parts, "ts<=?")
		args = append(args, q.To.Unix())
	}
	if q.Model != "" {
		parts = append(parts, "(client_model=? OR effective_model=?)")
		args = append(args, q.Model, q.Model)
	}
	if q.Endpoint != "" {
		parts = append(parts, "endpoint=?")
		args = append(args, q.Endpoint)
	}
	switch q.Status {
	case "":
	case ResultIncomplete:
		// Incomplete is a display result (ResultFor), not a stored status.
		parts = append(parts, "status='success' AND stop_reason IN ("+limitStopReasonList+")")
	default:
		parts = append(parts, "status=?")
		args = append(args, q.Status)
	}
	if q.Stream != nil {
		parts = append(parts, "stream=?")
		args = append(args, boolInt(*q.Stream))
	}
	if q.ErrorCode != "" {
		parts = append(parts, "error_code=?")
		args = append(args, q.ErrorCode)
	}
	return strings.Join(parts, " AND "), args
}

func (s *Service) ListEvents(keyID string, q EventQuery) (EventPage, error) {
	if keyID == "" {
		return EventPage{}, ErrNotFound
	}
	if q.Limit <= 0 {
		q.Limit = DefaultEventPage
	}
	if q.Limit > MaxEventPage {
		q.Limit = MaxEventPage
	}

	now := s.now().UTC()
	from, to := now.Add(-24*time.Hour), now
	if q.From != nil {
		from = q.From.UTC()
	}
	if q.To != nil {
		to = q.To.UTC()
	}
	var truncated bool
	from, to, truncated = s.clipHistoryRange(from, to)
	q.From, q.To = &from, &to

	where, args := q.where(keyID)
	if q.Cursor != "" {
		ts, id, err := DecodeCursor(q.Cursor)
		if err != nil {
			return EventPage{}, err
		}
		where += " AND (ts < ? OR (ts = ? AND id < ?))"
		args = append(args, ts, ts, id)
	}

	rows, err := s.reader().Query(`SELECT `+eventSelectCols+` FROM request_events WHERE `+where+
		` ORDER BY ts DESC, id DESC LIMIT ?`, append(args, q.Limit+1)...)
	if err != nil {
		return EventPage{}, err
	}
	defer rows.Close()
	items, err := scanEvents(rows, keyID)
	if err != nil {
		return EventPage{}, err
	}
	page := EventPage{
		QueryMeta: s.queryMeta(from, to, ResolutionRaw, 0, SourceEvents, truncated),
	}
	if len(items) > q.Limit {
		page.HasMore = true
		items = items[:q.Limit]
		last := items[len(items)-1]
		page.NextCursor = EncodeCursor(last.Timestamp.Unix(), last.EventID)
	}
	page.Items = items
	return page, nil
}

func (s *Service) eventByID(id int64) (PublicEvent, error) {
	row := s.db.QueryRow(`SELECT `+eventSelectCols+` FROM request_events WHERE id=?`, id)
	return scanEvent(row)
}

func scanEvents(rows *sql.Rows, keyID string) ([]PublicEvent, error) {
	var out []PublicEvent
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		if keyID != "" {
			ev.ApiKeyID = keyID
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

type eventScanner interface {
	Scan(dest ...interface{}) error
}

func scanEvent(sc eventScanner) (PublicEvent, error) {
	var ev PublicEvent
	var ts, ttfb int64
	var ttfbKnown, stream, estimated int
	var keyID string
	var cacheRead, cacheWrite, cacheWrite1h, priceVersion sql.NullInt64
	if err := sc.Scan(&ev.EventID, &ev.RequestID, &keyID, &ts, &ev.Endpoint, &ev.ClientModel, &ev.EffectiveModel, &ev.StatusCode, &ev.Status,
		&ev.InputTokens, &ev.OutputTokens, &ev.TotalTokens, &ev.Credits, &ev.LatencyMs, &ttfb, &ttfbKnown, &stream, &ev.ErrorCode,
		&ev.UsageSource, &estimated, &cacheRead, &cacheWrite, &cacheWrite1h, &priceVersion,
		&ev.StopReason, &ev.RefusalCategory); err != nil {
		return PublicEvent{}, err
	}
	ev.Result = ResultFor(ev.Status, ev.StopReason)
	ev.CreditsWaived = ev.Status == OutcomeRefused && ev.Credits == 0 && priceVersion.Valid
	if cacheRead.Valid {
		v := cacheRead.Int64
		ev.CacheReadTokens = &v
	}
	if cacheWrite.Valid {
		v := cacheWrite.Int64
		ev.CacheWriteTokens = &v
	}
	if cacheWrite1h.Valid {
		v := cacheWrite1h.Int64
		ev.CacheWrite1hTokens = &v
	}
	if priceVersion.Valid {
		ev.PriceVersion = priceVersion.Int64
	}
	ev.ApiKeyID = keyID
	ev.Timestamp = time.Unix(ts, 0).UTC()
	ev.Streaming = stream == 1
	ev.UsageEstimated = estimated == 1
	ev.TTFBMs = ttfbPointer(ttfb, ttfbKnown == 1)
	ev.Model = ev.EffectiveModel
	if ev.Model == "" {
		ev.Model = ev.ClientModel
	}
	return ev, nil
}

func (s *Service) UsageSeries(keyID string, q EventQuery) (SeriesResult, error) {
	if keyID == "" {
		return SeriesResult{}, ErrNotFound
	}
	now := s.now().UTC()
	from, to := now.Add(-24*time.Hour), now
	if q.From != nil {
		from = q.From.UTC()
	}
	if q.To != nil {
		to = q.To.UTC()
	}
	if !from.Before(to) {
		return SeriesResult{}, errInvalidRange("from must be before to")
	}

	truncated := false
	filtered := q.hasDimensionFilter()
	rawFrom := s.rawAvailableFrom(now)
	hourFrom := s.hourlyAvailableFrom(now)
	fromInRaw := !from.Before(rawFrom)
	span := to.Sub(from)
	resolution, bucket, source := planSeries(span, filtered, fromInRaw)

	if source == SourceEvents {
		if from.Before(rawFrom) {
			from = rawFrom
			truncated = true
		}
	} else if from.Before(hourFrom) {
		from = hourFrom
		truncated = true
	}
	if !from.Before(to) {
		return SeriesResult{
			Points:    nil,
			Metrics:   AllowedSeriesMetrics,
			QueryMeta: s.queryMeta(from, to, resolution, bucket, source, true),
		}, nil
	}

	var points []SeriesPoint
	var err error
	if source == SourceHourly {
		points, err = s.seriesFromHourly(keyID, from, to)
	} else {
		points, err = s.seriesFromEvents(keyID, q, from, to, bucket)
	}
	if err != nil {
		return SeriesResult{}, err
	}
	points = fillSeriesGaps(points, from, to, bucket)
	return SeriesResult{
		Points:    points,
		Metrics:   AllowedSeriesMetrics,
		QueryMeta: s.queryMeta(from, to, resolution, bucket, source, truncated),
	}, nil
}

// MaxModelUsageRows bounds the per-model breakdown a key's usage page shows.
const MaxModelUsageRows = 20

// ModelUsage is one requested model's share of a key's usage over a range.
// Requests counts the requests that consumed quota (success, refused, failed
// and cancelled), like the series' requestsQuotaConsumed; rejected requests
// are never charged and are left out.
type ModelUsage struct {
	Model        string  `json:"model"`
	Requests     int64   `json:"requests"`
	Credits      float64 `json:"credits"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	TotalTokens  int64   `json:"totalTokens"`
}

// ModelUsageResult is a key's usage per requested model. From is the unix
// second the breakdown starts at: the range start, or the oldest raw event
// still kept when the range reaches back further than that.
type ModelUsageResult struct {
	From   int64        `json:"from"`
	Models []ModelUsage `json:"models"`
}

// UsageByModel totals a key's raw request events per requested model, over
// the same range and with the same filters as UsageSeries. Rows are sorted by
// credits, then requests, both descending, and capped at MaxModelUsageRows.
// It never reads the hourly rollup, which has no model dimension, so a range
// older than raw retention starts at the retention boundary instead.
//
// now is the request's clock, the one its range was parsed with. Taking it
// from the caller keeps a range that starts exactly at the retention boundary
// (30D on the default retention) from being clipped by the time between two
// clock reads.
func (s *Service) UsageByModel(keyID string, q EventQuery, now time.Time) (ModelUsageResult, error) {
	if keyID == "" {
		return ModelUsageResult{}, ErrNotFound
	}
	now = now.UTC()
	from, to := now.Add(-24*time.Hour), now
	if q.From != nil {
		from = q.From.UTC()
	}
	if q.To != nil {
		to = q.To.UTC()
	}
	if !from.Before(to) {
		return ModelUsageResult{}, errInvalidRange("from must be before to")
	}
	if rawFrom := s.rawAvailableFrom(now); from.Before(rawFrom) {
		from = rawFrom
	}
	out := ModelUsageResult{From: from.Unix(), Models: []ModelUsage{}}
	if !from.Before(to) {
		return out, nil
	}
	q.From, q.To = &from, &to
	where, args := q.where(keyID)
	// The requested model is client_model; a row that never recorded one
	// falls back to the model that served it.
	rows, err := s.reader().Query(`SELECT CASE WHEN client_model<>'' THEN client_model ELSE effective_model END AS model_name,
		SUM(CASE WHEN status IN ('success','refused','failed','cancelled') THEN 1 ELSE 0 END) AS request_count,
		SUM(credits) AS credit_sum,
		SUM(input_tokens), SUM(output_tokens), SUM(total_tokens)
		FROM request_events WHERE `+where+`
		GROUP BY model_name HAVING request_count > 0
		ORDER BY credit_sum DESC, request_count DESC, model_name ASC LIMIT ?`,
		append(args, MaxModelUsageRows)...)
	if err != nil {
		return ModelUsageResult{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var m ModelUsage
		if err := rows.Scan(&m.Model, &m.Requests, &m.Credits, &m.InputTokens, &m.OutputTokens, &m.TotalTokens); err != nil {
			return ModelUsageResult{}, err
		}
		out.Models = append(out.Models, m)
	}
	if err := rows.Err(); err != nil {
		return ModelUsageResult{}, err
	}
	return out, nil
}

func (s *Service) seriesFromHourly(keyID string, from, to time.Time) ([]SeriesPoint, error) {
	rows, err := s.db.Query(`SELECT hour_utc,requests,requests_success,requests_failed,requests_cancelled,requests_rejected,
		input_tokens,output_tokens,total_tokens,credits,latency_ms_sum,ttfb_ms_sum,ttfb_count,
		cache_read_tokens,cache_write_tokens,cache_input_tokens,requests_refused
		FROM usage_hourly WHERE key_id=? AND hour_utc>=? AND hour_utc<=? ORDER BY hour_utc ASC`,
		keyID, from.Truncate(time.Hour).Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeriesPoint
	for rows.Next() {
		var hour, req, succ, fail, cancel, rej, refused, in, outTok, tot, latSum, ttfbSum, ttfbN int64
		var credits float64
		var c cacheSums
		if err := rows.Scan(&hour, &req, &succ, &fail, &cancel, &rej, &in, &outTok, &tot, &credits, &latSum, &ttfbSum, &ttfbN,
			&c.read, &c.write, &c.input, &refused); err != nil {
			return nil, err
		}
		out = append(out, c.apply(packPoint(hour, req, succ, refused, fail, cancel, rej, in, outTok, tot, credits, latSum, ttfbSum, ttfbN)))
	}
	return out, rows.Err()
}

func (s *Service) seriesFromEvents(keyID string, q EventQuery, from, to time.Time, bucket time.Duration) ([]SeriesPoint, error) {
	sec := int64(bucket / time.Second)
	if sec <= 0 {
		sec = 60
	}
	q.From, q.To = &from, &to
	where, args := q.where(keyID)
	rows, err := s.reader().Query(`SELECT (ts / ?) * ? AS bucket,
		COUNT(*),
		SUM(CASE WHEN status IN ('success','refused','failed','cancelled') THEN 1 ELSE 0 END),
		SUM(CASE WHEN status='success' THEN 1 ELSE 0 END),
		SUM(CASE WHEN status='refused' THEN 1 ELSE 0 END),
		SUM(CASE WHEN status='failed' THEN 1 ELSE 0 END),
		SUM(CASE WHEN status='cancelled' THEN 1 ELSE 0 END),
		SUM(CASE WHEN status='rejected' THEN 1 ELSE 0 END),
		SUM(input_tokens), SUM(output_tokens), SUM(total_tokens), SUM(credits),
		SUM(latency_ms),
		SUM(CASE WHEN ttfb_known=1 OR ttfb_ms>0 THEN ttfb_ms ELSE 0 END),
		SUM(CASE WHEN ttfb_known=1 OR ttfb_ms>0 THEN 1 ELSE 0 END),
		COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0),
		SUM(CASE WHEN cache_read_tokens IS NOT NULL OR cache_write_tokens IS NOT NULL THEN input_tokens ELSE 0 END)
		FROM request_events WHERE `+where+` GROUP BY bucket ORDER BY bucket ASC`,
		append([]interface{}{sec, sec}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeriesPoint
	for rows.Next() {
		var bucketT, attempted, quota, succ, refused, fail, cancel, rej, in, outTok, tot, latSum, ttfbSum, ttfbN int64
		var credits float64
		var c cacheSums
		if err := rows.Scan(&bucketT, &attempted, &quota, &succ, &refused, &fail, &cancel, &rej, &in, &outTok, &tot, &credits, &latSum, &ttfbSum, &ttfbN,
			&c.read, &c.write, &c.input); err != nil {
			return nil, err
		}
		_ = attempted
		out = append(out, c.apply(packPoint(bucketT, quota, succ, refused, fail, cancel, rej, in, outTok, tot, credits, latSum, ttfbSum, ttfbN)))
	}
	return out, rows.Err()
}

// packPoint builds one series point. quota counts every request that
// consumed quota, refused included, so the success rate keeps refusals in
// its denominator but not its numerator: a refused request was served but did
// not succeed for the client.
func packPoint(t, quota, succ, refused, fail, cancel, rej, in, out, tot int64, credits float64, latSum, ttfbSum, ttfbN int64) SeriesPoint {
	p := SeriesPoint{
		T:                     t,
		RequestsQuotaConsumed: quota,
		RequestsSuccess:       succ,
		RequestsRefused:       refused,
		RequestsFailed:        fail,
		RequestsCancelled:     cancel,
		RequestsRejected:      rej,
		RequestsAttempted:     quota + rej,
		InputTokens:           in,
		OutputTokens:          out,
		TotalTokens:           tot,
		Credits:               credits,
	}
	if p.RequestsAttempted > 0 {
		r := float64(succ) / float64(p.RequestsAttempted)
		p.SuccessRate = &r
	}
	if quota > 0 {
		avg := float64(latSum) / float64(quota)
		p.AvgLatencyMs = &avg
	}
	if ttfbN > 0 {
		avg := float64(ttfbSum) / float64(ttfbN)
		p.AvgTtfbMs = &avg
		p.TTFBSamples = ttfbN
	}
	return p
}

// cacheSums carries one bucket's prompt-cache totals from a series query.
type cacheSums struct{ read, write, input int64 }

func (c cacheSums) apply(p SeriesPoint) SeriesPoint {
	p.CacheReadTokens, p.CacheWriteTokens, p.CacheInputTokens = c.read, c.write, c.input
	return p
}

func fillSeriesGaps(points []SeriesPoint, from, to time.Time, bucket time.Duration) []SeriesPoint {
	if bucket <= 0 {
		return points
	}
	start := from.UTC().Truncate(bucket).Unix()
	end := to.UTC().Unix()
	step := int64(bucket / time.Second)
	if step <= 0 {
		return points
	}
	byT := make(map[int64]SeriesPoint, len(points))
	for _, p := range points {
		byT[p.T] = p
	}
	var out []SeriesPoint
	for t := start; t <= end; t += step {
		if p, ok := byT[t]; ok {
			out = append(out, p)
		} else {
			out = append(out, SeriesPoint{T: t})
		}
	}
	return out
}

func (s *Service) Summary(keyID string) (Summary, error) {
	rec, err := s.Get(keyID)
	if err != nil {
		return Summary{}, err
	}
	sum := Summary{Record: rec, Status: rec.Status(s.now()), NextReset: rec.Quota.PeriodEnd}
	if rec.Usage.RequestsTotal > 0 {
		sum.SuccessRate = float64(rec.Usage.RequestsSuccess) / float64(rec.Usage.RequestsTotal)
	}
	var latSum, n int64
	_ = s.reader().QueryRow(`SELECT COALESCE(SUM(latency_ms),0), COUNT(*) FROM request_events WHERE key_id=? AND latency_ms>0`, keyID).Scan(&latSum, &n)
	if n > 0 {
		sum.AvgLatencyMs = float64(latSum) / float64(n)
	}
	var ttfbSum, ttfbN int64
	_ = s.reader().QueryRow(`SELECT COALESCE(SUM(ttfb_ms),0), COUNT(*) FROM request_events WHERE key_id=? AND ttfb_known=1`, keyID).Scan(&ttfbSum, &ttfbN)
	if ttfbN > 0 {
		avg := float64(ttfbSum) / float64(ttfbN)
		sum.AvgTTFBMs = &avg
	}
	var tok int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM portal_tokens WHERE key_id=? AND revoked_at IS NULL`, keyID).Scan(&tok)
	sum.HasPortalToken = tok > 0
	return sum, nil
}

// Cleanup deletes expired raw events and old hourly buckets in small batches.
func (s *Service) Cleanup() (events int, hours int, err error) {
	start := time.Now()
	defer func() {
		NoteCleanup(time.Since(start), events+hours)
		ObserveSQL(err, err != nil)
		noteStoreError(storeOpCleanup, err)
	}()
	now := s.now().UTC()
	eventCut := now.Add(-s.retain).Unix()
	hourCut := now.Add(-s.hourlyRetain).Unix()
	for {
		res, e := s.db.Exec(`DELETE FROM request_events WHERE id IN (SELECT id FROM request_events WHERE ts < ? LIMIT 500)`, eventCut)
		if e != nil {
			return events, hours, e
		}
		n, _ := res.RowsAffected()
		events += int(n)
		if n < 500 {
			break
		}
	}
	for {
		res, e := s.db.Exec(`DELETE FROM usage_hourly WHERE rowid IN (SELECT rowid FROM usage_hourly WHERE hour_utc < ? LIMIT 500)`, hourCut)
		if e != nil {
			return events, hours, e
		}
		n, _ := res.RowsAffected()
		hours += int(n)
		if n < 500 {
			break
		}
	}
	if res, e := s.db.Exec(`DELETE FROM portal_sessions WHERE expires_at < ?`, now.Unix()); e == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			DecPortalSession(n)
		}
	}
	if _, e := s.cleanupProviderErrors(eventCut); e != nil {
		return events, hours, e
	}
	return events, hours, nil
}

// ToPublic maps a live metrics-like event into the portal DTO. Internal fields
// must already have been stripped by the caller; this only shapes the payload.
func ToPublic(requestID string, ts time.Time, endpoint, model string, statusCode int, status string, inTok, outTok int64, credits float64, latency, ttfb int64, ttfbKnown, stream bool, errorCode string) PublicEvent {
	return PublicEvent{
		RequestID:      requestID,
		Timestamp:      ts.UTC(),
		Endpoint:       endpoint,
		ClientModel:    model,
		EffectiveModel: model,
		Model:          model,
		StatusCode:     statusCode,
		Status:         status,
		InputTokens:    inTok,
		OutputTokens:   outTok,
		TotalTokens:    inTok + outTok,
		Credits:        credits,
		LatencyMs:      latency,
		TTFBMs:         ttfbPointer(ttfb, ttfbKnown),
		Streaming:      stream,
		ErrorCode:      errorCode,
	}
}

// ExplainQueryPlan is for tests and ops evidence. It does not change data.
func (s *Service) ExplainQueryPlan(query string, args ...interface{}) ([]string, error) {
	rows, err := s.db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sel, ord, from int
		var detail string
		if err := rows.Scan(&sel, &ord, &from, &detail); err != nil {
			return nil, err
		}
		out = append(out, detail)
	}
	return out, rows.Err()
}
