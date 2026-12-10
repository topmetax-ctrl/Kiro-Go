package apikey

import (
	"database/sql"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Lookup finds a key by plaintext secret without reserving quota.
func (s *Service) Lookup(secret string) (Record, error) {
	if s == nil {
		return Record{}, ErrUnavailable
	}
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return Record{}, errInvalidKey()
	}
	digest := Digest(secret, s.pepper)
	var id string
	err := s.db.QueryRow(`SELECT id FROM api_keys WHERE secret_digest=?`, digest).Scan(&id)
	if err == sql.ErrNoRows {
		return Record{}, errInvalidKey()
	}
	if err != nil {
		return Record{}, err
	}
	return s.Get(id)
}

// Authenticate verifies the secret, key status and quota without reserving
// anything. Inference paths use Admit instead.
func (s *Service) Authenticate(secret string) (Record, error) {
	rec, _, err := s.authenticate(secret, false)
	return rec, err
}

// Admit authenticates an inference request. Besides the checks Authenticate
// makes, it atomically takes a request slot when the key has a request limit
// and records the period the request is admitted in. The caller must pass the
// returned Reservation to Commit (CommitInput.Reservation), which releases it
// whatever the outcome.
func (s *Service) Admit(secret string) (Record, Reservation, error) {
	return s.authenticate(secret, true)
}

func (s *Service) authenticate(secret string, reserve bool) (Record, Reservation, error) {
	if s == nil {
		IncAuth(false)
		return Record{}, Reservation{}, ErrUnavailable
	}
	has, err := s.HasKeys()
	if err != nil {
		IncAuth(false)
		return Record{}, Reservation{}, err
	}
	if !has {
		// Not a verdict on the presented key: the caller may serve an empty
		// store from the single legacy key, so this is not counted.
		return Record{}, Reservation{}, errNoKeysConfigured()
	}
	rec, err := s.Lookup(secret)
	if err != nil {
		IncAuth(false)
		return Record{}, Reservation{}, err
	}
	now := s.now().UTC()
	if !rec.Key.Enabled {
		IncAuth(false)
		return Record{}, Reservation{}, errDisabled()
	}
	if rec.Key.ExpiresAt != nil && !rec.Key.ExpiresAt.After(now) {
		IncAuth(false)
		return Record{}, Reservation{}, errExpired()
	}
	overToken, overCredit, overRequest := rec.overLimitForAdmission()
	if overToken {
		_ = s.addRejected(rec.Key.ID)
		IncAuth(false)
		IncQuotaReject("tokens")
		return Record{}, Reservation{}, errTokenQuota()
	}
	if overCredit {
		_ = s.addRejected(rec.Key.ID)
		IncAuth(false)
		IncQuotaReject("credits")
		return Record{}, Reservation{}, errCreditQuota()
	}
	if overRequest {
		_ = s.addRejected(rec.Key.ID)
		IncAuth(false)
		IncQuotaReject("requests")
		return Record{}, Reservation{}, errRequestQuota()
	}
	if !reserve {
		IncAuth(true)
		return rec, Reservation{}, nil
	}
	held, err := s.reserve(rec.Key.ID, rec.Quota)
	if err != nil {
		if ae, ok := err.(*AuthError); ok {
			_ = s.addRejected(rec.Key.ID)
			IncAuth(false)
			IncQuotaReject("requests")
			return Record{}, Reservation{}, ae
		}
		ObserveSQL(err, true)
		noteStoreError(storeOpUsage, err)
		IncAuth(false)
		return Record{}, Reservation{}, err
	}
	fresh, err := s.Get(rec.Key.ID)
	if err != nil {
		// The request is refused, so nothing will ever commit this slot.
		s.releaseAfterFailure(rec.Key.ID, held)
		IncAuth(false)
		return Record{}, Reservation{}, err
	}
	IncAuth(true)
	return fresh, held, nil
}

// reserve takes a request slot on the current period row when the key has a
// request limit. The returned Reservation always names the admission period,
// even when no slot was needed, so the request is charged to that period.
func (s *Service) reserve(id string, q Quota) (Reservation, error) {
	now := s.now().UTC()
	period := usagePeriodFor(q.ResetPolicy, now)
	held := Reservation{Period: period}
	tx, err := s.db.Begin()
	if err != nil {
		return Reservation{}, err
	}
	defer tx.Rollback()
	if err := ensureUsageTx(tx, id, period); err != nil {
		return Reservation{}, err
	}
	if err := ensureUsageTx(tx, id, PeriodLifetime); err != nil {
		return Reservation{}, err
	}
	if q.RequestLimit <= 0 {
		// No slot to hold. Commit releases only what a Reservation says it
		// holds, so an unlimited request can never free another one's slot.
		if err := tx.Commit(); err != nil {
			return Reservation{}, err
		}
		return held, nil
	}
	res, err := tx.Exec(`UPDATE api_key_usage SET requests_reserved = requests_reserved + 1
		WHERE key_id=? AND period=? AND requests_total + requests_reserved < ?`,
		id, period, q.RequestLimit)
	if err != nil {
		return Reservation{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return Reservation{}, errRequestQuota()
	}
	// Mirror reserved on lifetime so Get(lifetime-policy) stays consistent.
	if period != PeriodLifetime {
		if _, err := tx.Exec(`UPDATE api_key_usage SET requests_reserved = requests_reserved + 1
			WHERE key_id=? AND period=?`, id, PeriodLifetime); err != nil {
			return Reservation{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return Reservation{}, err
	}
	IncReservationsActive()
	held.Request = true
	return held, nil
}

// Reserve holds credits and tokens for one in-flight request of a strict key,
// on the usage row of held.Period (the period the request was admitted in; the
// current period when held names none). It is atomic: the conditional UPDATE
// admits the request only while used + reserved + this request stays within
// each limit that is set (> 0), so concurrent callers can never reserve past a
// limit. The amounts are mirrored on the lifetime row, like request slots.
//
// It returns held plus what was reserved. The caller must pass that to Commit,
// which releases it whatever the outcome. A limit that is not set reserves
// nothing. A balance that is already used up returns the credit or token quota
// AuthError; one that is merely too small returns *InsufficientQuotaError.
func (s *Service) Reserve(keyID string, held Reservation, credits, tokens int64) (Reservation, error) {
	if s == nil {
		return held, ErrUnavailable
	}
	if credits < 0 || tokens < 0 {
		return held, ErrNegativeReservation
	}
	if credits == 0 && tokens == 0 {
		return held, nil
	}
	rec, err := s.Get(keyID)
	if err != nil {
		return held, err
	}
	q := rec.Quota
	if q.CreditLimit <= 0 {
		credits = 0
	}
	if q.TokenLimit <= 0 {
		tokens = 0
	}
	if credits == 0 && tokens == 0 {
		return held, nil
	}
	period := held.Period
	if period == "" {
		period = usagePeriodFor(q.ResetPolicy, s.now().UTC())
	}
	tx, err := s.db.Begin()
	if err != nil {
		return held, err
	}
	defer tx.Rollback()
	if err := ensureUsageTx(tx, keyID, period); err != nil {
		return held, err
	}
	if err := ensureUsageTx(tx, keyID, PeriodLifetime); err != nil {
		return held, err
	}
	res, err := tx.Exec(`UPDATE api_key_usage
		SET credits_reserved = credits_reserved + ?, tokens_reserved = tokens_reserved + ?
		WHERE key_id=? AND period=?
		  AND (? <= 0 OR credits + credits_reserved + ? <= ?)
		  AND (? <= 0 OR total_tokens + tokens_reserved + ? <= ?)`,
		credits, tokens, keyID, period,
		q.CreditLimit, credits, q.CreditLimit,
		q.TokenLimit, tokens, q.TokenLimit)
	if err != nil {
		return held, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var used, inFlight float64
		var usedTok, inFlightTok int64
		if err := tx.QueryRow(`SELECT credits, credits_reserved, total_tokens, tokens_reserved
			FROM api_key_usage WHERE key_id=? AND period=?`, keyID, period).Scan(&used, &inFlight, &usedTok, &inFlightTok); err != nil {
			return held, err
		}
		if q.CreditLimit > 0 && used+inFlight+float64(credits) > q.CreditLimit {
			if used+inFlight >= q.CreditLimit {
				return held, errCreditQuota()
			}
			return held, &InsufficientQuotaError{Kind: "credits", Needed: credits, Remaining: int64(math.Floor(q.CreditLimit - used - inFlight))}
		}
		if usedTok+inFlightTok >= q.TokenLimit {
			return held, errTokenQuota()
		}
		return held, &InsufficientQuotaError{Kind: "tokens", Needed: tokens, Remaining: q.TokenLimit - usedTok - inFlightTok}
	}
	if period != PeriodLifetime {
		if _, err := tx.Exec(`UPDATE api_key_usage
			SET credits_reserved = credits_reserved + ?, tokens_reserved = tokens_reserved + ?
			WHERE key_id=? AND period=?`, credits, tokens, keyID, PeriodLifetime); err != nil {
			return held, err
		}
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return held, err
	}
	held.Period = period
	held.Credits += credits
	held.Tokens += tokens
	return held, nil
}

// releaseTx returns what held reserves to its rows: the admission period row
// and the lifetime mirror. Counters never go below zero.
func releaseTx(ex sqlExecer, keyID string, held Reservation) error {
	if !held.Holds() {
		return nil
	}
	req := 0
	if held.Request {
		req = 1
	}
	rows := []string{held.Period}
	if held.Period != PeriodLifetime {
		rows = append(rows, PeriodLifetime)
	}
	for _, p := range rows {
		if _, err := ex.Exec(`UPDATE api_key_usage SET
			requests_reserved = MAX(0, requests_reserved - ?),
			credits_reserved = MAX(0, credits_reserved - ?),
			tokens_reserved = MAX(0, tokens_reserved - ?)
			WHERE key_id=? AND period=?`, req, max(0, held.Credits), max(0, held.Tokens), keyID, p); err != nil {
			return err
		}
	}
	return nil
}

// releaseAfterFailure frees a reservation whose request will never commit (a
// refused admission, or a settlement whose ledger write failed twice), in a
// transaction of its own so a key does not lose quota until the next restart.
// A failure here is counted in store health.
func (s *Service) releaseAfterFailure(keyID string, held Reservation) {
	if !held.Holds() || held.Period == "" {
		return
	}
	err := func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := releaseTx(tx, keyID, held); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		ObserveSQL(err, true)
		noteStoreError(storeOpUsage, err)
		return
	}
	if held.Request {
		DecReservationsActive()
	}
}

func (s *Service) addRejected(id string) error {
	now := s.now().UTC()
	rec, err := s.Get(id)
	if err != nil {
		return err
	}
	period := usagePeriodFor(rec.Quota.ResetPolicy, now)
	_, err = s.db.Exec(`UPDATE api_key_usage SET requests_rejected = requests_rejected + 1 WHERE key_id=? AND period=?`, id, period)
	if period != PeriodLifetime {
		_, _ = s.db.Exec(`UPDATE api_key_usage SET requests_rejected = requests_rejected + 1 WHERE key_id=? AND period=?`, id, PeriodLifetime)
	}
	return err
}

// Commit reconciles a reserved inference (or an unreserved lookup-only path)
// and persists a metadata event plus hourly bucket.
//
// The usage ledger (usage counters, reservation release, last-used time) and
// the history rows (request event, hourly bucket) normally commit in one
// transaction. When a history write fails, the ledger is committed on its own
// and Commit returns a *HistoryError: usage is recorded, history is not. Any
// other error means nothing was recorded. Both are counted in
// StoreHealthSnapshot.
func (s *Service) Commit(keyID string, in CommitInput) error {
	err := s.commit(keyID, in)
	if err == nil || errors.Is(err, ErrNotFound) {
		return err
	}
	var he *HistoryError
	if errors.As(err, &he) {
		noteStoreError(storeOpHistory, he.Err)
	} else {
		noteStoreError(storeOpUsage, err)
	}
	return err
}

func (s *Service) commit(keyID string, in CommitInput) error {
	if s == nil || keyID == "" {
		return nil
	}
	held := in.Reservation
	rec, err := s.Get(keyID)
	if err != nil {
		// Nothing can be recorded for a key that cannot be read, but what the
		// request holds must not stay held until the next restart.
		s.releaseAfterFailure(keyID, held)
		return err
	}
	now := s.now().UTC()
	// The request is charged to the period it was admitted in, the same row
	// its reservation sits on, so a request that crosses a reset boundary
	// never counts against the next period's limits.
	period := held.Period
	if period == "" {
		period = usagePeriodFor(rec.Quota.ResetPolicy, now)
		held.Period = period
	}

	outcome := in.Outcome
	if outcome == "" {
		outcome = OutcomeSuccess
	}
	if in.RequestID == "" {
		in.RequestID = uuid.NewString()
	}
	// Resource consumption is independent of business outcome. Rejected
	// admissions never executed, so they never charge tokens/credits. Success,
	// failed, and cancelled all persist and increment any known usage — a
	// mid-stream cancel after 8k output tokens must not bypass quota.
	addTokens := int64(0)
	addIn, addOut := int64(0), int64(0)
	addCredits := 0.0
	if outcome != OutcomeRejected {
		if in.InputTokens > 0 {
			addIn = in.InputTokens
		}
		if in.OutputTokens > 0 {
			addOut = in.OutputTokens
		}
		addTokens = addIn + addOut
		if in.Credits > 0 {
			addCredits = in.Credits
		}
	}

	var priceVersion interface{}
	if in.PriceVersion > 0 && outcome != OutcomeRejected {
		priceVersion = in.PriceVersion
	}

	var succ, fail, cancel, rej, refused, totalInc int64
	switch outcome {
	case OutcomeSuccess:
		succ = 1
		totalInc = 1
	case OutcomeRefused:
		// The provider served the request; it consumes request quota like a
		// success. Credits were already decided by pricing (possibly waived).
		refused = 1
		totalInc = 1
	case OutcomeFailed:
		fail = 1
		totalInc = 1
	case OutcomeCancelled:
		cancel = 1
		totalInc = 1
	case OutcomeRejected:
		// Release the reservation without consuming request quota. Used for
		// never-executed admissions (no-account 503, 4xx validation).
		rej = 1
	default:
		totalInc = 1
	}

	// ledger writes what quota enforcement and the portal totals read: the
	// usage rows, the release of exactly what this request reserved, and the
	// last-used time.
	ledger := func(tx *sql.Tx) error {
		if err := ensureUsageTx(tx, keyID, period); err != nil {
			return err
		}
		bump := func(p string) error {
			_, err := tx.Exec(`UPDATE api_key_usage SET
			requests_total = requests_total + ?,
			requests_success = requests_success + ?,
			requests_failed = requests_failed + ?,
			requests_cancelled = requests_cancelled + ?,
			requests_rejected = requests_rejected + ?,
			requests_refused = requests_refused + ?,
			input_tokens = input_tokens + ?,
			output_tokens = output_tokens + ?,
			total_tokens = total_tokens + ?,
			credits = credits + ?,
			last_used_at = ?
			WHERE key_id=? AND period=?`,
				totalInc, succ, fail, cancel, rej, refused, addIn, addOut, addTokens, addCredits, now.Unix(), keyID, p)
			return err
		}
		if err := bump(period); err != nil {
			return err
		}
		if period != PeriodLifetime {
			if err := ensureUsageTx(tx, keyID, PeriodLifetime); err != nil {
				return err
			}
			if err := bump(PeriodLifetime); err != nil {
				return err
			}
		}
		if err := releaseTx(tx, keyID, held); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE api_keys SET last_used_at=?, updated_at=? WHERE id=?`, now.Unix(), now.Unix(), keyID)
		return err
	}

	source := in.UsageSource
	if source == "" {
		if addTokens == 0 && addCredits == 0 {
			source = UsageSourceNone
		} else {
			source = UsageSourceEstimator
		}
	}
	// Cache figures are kept only for requests that executed, like the tokens
	// they are part of; nil stays NULL (not reported).
	var cacheRead, cacheWrite, cacheWrite1h interface{}
	var hourCacheRead, hourCacheWrite, hourCacheInput int64
	if outcome != OutcomeRejected && (in.CacheReadTokens != nil || in.CacheWriteTokens != nil) {
		if in.CacheReadTokens != nil {
			hourCacheRead = max(0, *in.CacheReadTokens)
			cacheRead = hourCacheRead
		}
		if in.CacheWriteTokens != nil {
			hourCacheWrite = max(0, *in.CacheWriteTokens)
			cacheWrite = hourCacheWrite
		}
		hourCacheInput = addIn
	}
	if outcome != OutcomeRejected && in.CacheWrite1hTokens != nil {
		cacheWrite1h = max(0, *in.CacheWrite1hTokens)
	}
	ttfbKnown := 0
	ttfbVal := in.TTFBMs
	if in.TTFBKnown {
		ttfbKnown = 1
	} else if in.TTFBMs > 0 {
		ttfbKnown = 1
	} else {
		ttfbVal = 0
	}
	// The provider's end-of-turn signal is kept as reported, whatever the
	// outcome, so a cancelled or failed row still says how far the model got.
	stopReason := SanitizeFinishToken(in.Finish.StopReason)
	refusalCategory := ""
	if in.Finish.Refused {
		refusalCategory = SanitizeFinishToken(in.Finish.Category)
	}
	insertEvent := func(ex sqlExecer) (int64, error) {
		res, err := ex.Exec(`INSERT INTO request_events(
		request_id,key_id,ts,endpoint,client_model,effective_model,status_code,status,
		input_tokens,output_tokens,total_tokens,credits,latency_ms,ttfb_ms,ttfb_known,stream,cancelled,error_code,sanitized_error,
		usage_source,usage_estimated,cache_read_tokens,cache_write_tokens,price_version,cache_write_1h_tokens,
		stop_reason,refusal_category)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			in.RequestID, keyID, now.Unix(), in.Endpoint, in.ClientModel, in.EffectiveModel, in.StatusCode, outcome,
			addIn, addOut, addTokens, addCredits, in.LatencyMs, ttfbVal, ttfbKnown, boolInt(in.Stream), boolInt(outcome == OutcomeCancelled),
			in.ErrorCode, sanitizeError(in.SanitizedError), source, boolInt(in.UsageEstimated), cacheRead, cacheWrite,
			priceVersion, cacheWrite1h, stopReason, refusalCategory)
		if err != nil {
			return 0, err
		}
		id, _ := res.LastInsertId()
		return id, nil
	}

	hour := now.Truncate(time.Hour).Unix()
	var hs, hf, hc, hr, href, hourReq int64
	switch outcome {
	case OutcomeSuccess:
		hs = 1
		hourReq = 1
	case OutcomeRefused:
		href = 1
		hourReq = 1
	case OutcomeFailed:
		hf = 1
		hourReq = 1
	case OutcomeCancelled:
		hc = 1
		hourReq = 1
	case OutcomeRejected:
		hr = 1
	default:
		hourReq = 1
	}
	ttfbInc, ttfbN := int64(0), int64(0)
	if ttfbKnown == 1 {
		ttfbInc = ttfbVal
		ttfbN = 1
	}
	upsertHour := func(ex sqlExecer) error {
		_, err := ex.Exec(`INSERT INTO usage_hourly(key_id,hour_utc,requests,requests_success,requests_failed,requests_cancelled,requests_rejected,
		input_tokens,output_tokens,total_tokens,credits,latency_ms_sum,ttfb_ms_sum,ttfb_count,
		cache_read_tokens,cache_write_tokens,cache_input_tokens,requests_refused)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(key_id,hour_utc) DO UPDATE SET
			requests = requests + excluded.requests,
			requests_success = requests_success + excluded.requests_success,
			requests_failed = requests_failed + excluded.requests_failed,
			requests_cancelled = requests_cancelled + excluded.requests_cancelled,
			requests_rejected = requests_rejected + excluded.requests_rejected,
			requests_refused = requests_refused + excluded.requests_refused,
			input_tokens = input_tokens + excluded.input_tokens,
			output_tokens = output_tokens + excluded.output_tokens,
			total_tokens = total_tokens + excluded.total_tokens,
			credits = credits + excluded.credits,
			latency_ms_sum = latency_ms_sum + excluded.latency_ms_sum,
			ttfb_ms_sum = ttfb_ms_sum + excluded.ttfb_ms_sum,
			ttfb_count = ttfb_count + excluded.ttfb_count,
			cache_read_tokens = cache_read_tokens + excluded.cache_read_tokens,
			cache_write_tokens = cache_write_tokens + excluded.cache_write_tokens,
			cache_input_tokens = cache_input_tokens + excluded.cache_input_tokens`,
			keyID, hour, hourReq, hs, hf, hc, hr, addIn, addOut, addTokens, addCredits, in.LatencyMs, ttfbInc, ttfbN,
			hourCacheRead, hourCacheWrite, hourCacheInput, href)
		return err
	}

	// together commits the ledger and both history rows in one transaction.
	// historyFailed means a history write failed and everything was rolled
	// back; err means the ledger itself did not commit.
	var eventID int64
	together := func() (historyFailed bool, err error) {
		tx, err := s.db.Begin()
		if err != nil {
			return false, err
		}
		if err := ledger(tx); err != nil {
			_ = tx.Rollback()
			return false, err
		}
		id, evErr := insertEvent(tx)
		var hourErr error
		if evErr == nil {
			hourErr = upsertHour(tx)
		}
		if evErr != nil || hourErr != nil {
			_ = tx.Rollback()
			return true, nil
		}
		if err := tx.Commit(); err != nil {
			ObserveSQL(err, true)
			return false, err
		}
		eventID = id
		return false, nil
	}
	ledgerOnly := func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if err := ledger(tx); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			ObserveSQL(err, true)
			return err
		}
		return nil
	}

	// Normal path: ledger and history commit together. When a history write
	// fails, SQLite aborts the whole transaction once a write hits a corrupt
	// page (even ROLLBACK TO a savepoint does not recover it), so the ledger is
	// committed on its own and each history row is retried by itself: a broken
	// request_events index then costs only the event row, never the usage. A
	// ledger write that fails (busy past the timeout, a transient I/O error) is
	// retried once in a fresh transaction.
	historyFailed, err := together()
	if err == nil && historyFailed {
		err = ledgerOnly()
	}
	if err != nil {
		historyFailed = true
		if err = ledgerOnly(); err != nil {
			// Nothing was recorded and the charge is lost (the caller counts
			// it in store health). The reservation is freed on its own so the
			// key keeps its quota.
			IncEventPersistError()
			s.releaseAfterFailure(keyID, held)
			return err
		}
	}
	var historyErr error
	if historyFailed {
		var evErr, hourErr error
		if eventID, evErr = insertEvent(s.db); evErr != nil {
			ObserveSQL(evErr, true)
			IncEventPersistError()
			historyErr = evErr
		}
		if hourErr = upsertHour(s.db); hourErr != nil {
			ObserveSQL(hourErr, true)
			if historyErr == nil {
				historyErr = hourErr
			}
		}
	}
	if held.Request {
		DecReservationsActive()
	}
	IncSettlement(outcome)
	if eventID > 0 {
		if ev, loadErr := s.eventByID(eventID); loadErr == nil {
			s.publishPortal(ev)
		}
	}
	if historyErr != nil {
		return &HistoryError{Err: historyErr}
	}
	return nil
}

// sqlExecer is the Exec method shared by *sql.DB and *sql.Tx.
type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}
