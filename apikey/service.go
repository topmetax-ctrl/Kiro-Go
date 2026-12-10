package apikey

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Create stores a new key and its create event. Limits outside 0..MaxLimit
// are refused with *LimitError.
func (s *Service) Create(in CreateInput) (Record, string, error) {
	if err := CheckLimits(in.TokenLimit, in.CreditLimit, in.RequestLimit); err != nil {
		return Record{}, "", err
	}
	now := s.now().UTC()
	tx, err := s.db.Begin()
	if err != nil {
		return Record{}, "", err
	}
	defer tx.Rollback()
	id, secret, err := s.insertKeyTx(tx, in, now)
	if err != nil {
		return Record{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return Record{}, "", err
	}
	rec, err := s.Get(id)
	return rec, secret, err
}

func (s *Service) insertKeyTx(tx *sql.Tx, in CreateInput, now time.Time) (string, string, error) {
	secret := strings.TrimSpace(in.Key)
	if secret == "" {
		secret = GenerateSecret()
	}
	if secret == "" {
		return "", "", ErrEmptySecret
	}
	id := uuid.NewString()
	prefix, last4 := SplitDisplay(secret)
	digest := Digest(secret, s.pepper)
	policy := normalizePolicy(in.ResetPolicy)
	enforce := normalizeEnforcement(in.EnforcementMode)
	pStart, pEnd := periodBounds(policy, now)
	if policy == ResetLifetime {
		pStart = now
		pEnd = nil
	}
	if err := requireNonBlankSelection(in.ModelGroups, in.ExtraModels); err != nil {
		return "", "", err
	}
	groups, extras := in.ModelGroups, in.ExtraModels
	if groups == nil && extras == nil {
		extras = in.AllowedModels
	}
	access, err := resolveKeyAccess(tx, groups, extras)
	if err != nil {
		return "", "", err
	}
	meta, err := withModelAccess("", access)
	if err != nil {
		return "", "", err
	}

	_, err = tx.Exec(`INSERT INTO api_keys(id,name,secret_digest,key_prefix,key_last4,enabled,migrated,created_at,updated_at,expires_at,metadata)
		VALUES(?,?,?,?,?,?,0,?,?,?,?)`,
		id, strings.TrimSpace(in.Name), digest, prefix, last4, boolInt(in.Enabled), now.Unix(), now.Unix(), unixOrZero(in.ExpiresAt), meta)
	if err != nil {
		if isUniqueErr(err) {
			return "", "", ErrDuplicate
		}
		return "", "", err
	}
	_, err = tx.Exec(`INSERT INTO api_key_quotas(key_id,token_limit,credit_limit,request_limit,reset_policy,period_start,period_end,enforcement_mode)
		VALUES(?,?,?,?,?,?,?,?)`,
		id, in.TokenLimit, in.CreditLimit, in.RequestLimit, policy, pStart.Unix(), unixOrZero(pEnd), enforce)
	if err != nil {
		return "", "", err
	}
	if err := ensureUsageTx(tx, id, PeriodLifetime); err != nil {
		return "", "", err
	}
	if policy != ResetLifetime {
		if err := ensureUsageTx(tx, id, periodKey(policy, now)); err != nil {
			return "", "", err
		}
	}
	c := newChangeSet()
	c.put("name", nil, strings.TrimSpace(in.Name))
	c.put("enabled", nil, in.Enabled)
	c.put("expiresAt", nil, unixSeconds(in.ExpiresAt))
	c.put("tokenLimit", nil, in.TokenLimit)
	c.put("creditLimit", nil, in.CreditLimit)
	c.put("requestLimit", nil, in.RequestLimit)
	c.put("resetPolicy", nil, policy)
	c.put("enforcementMode", nil, enforce)
	c.put("modelGroups", nil, listOrEmpty(access.Groups))
	c.put("extraModels", nil, listOrEmpty(access.Extras))
	c.put("allowedModels", nil, listOrEmpty(access.Allowed))
	if _, err := insertAdminEvent(tx, AdminEvent{KeyID: id, TS: now.Unix(), Action: AdminActionCreate, IP: in.By.ip()}, c); err != nil {
		return "", "", err
	}
	return id, secret, nil
}

// unixSeconds is t as unix seconds, 0 for none.
func unixSeconds(t *time.Time) int64 {
	if t == nil || t.IsZero() {
		return 0
	}
	return t.Unix()
}

// FormatBatchName builds "prefix-01" (zero-padded). Empty prefix becomes "key".
func FormatBatchName(prefix string, index, count int) string {
	if index < 1 {
		index = 1
	}
	width := 2
	if n := len(strconv.Itoa(count)); n > width {
		width = n
	}
	suffix := fmt.Sprintf("%0*d", width, index)
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		prefix = "key"
	}
	if len(prefix) > 80 {
		prefix = prefix[:80]
	}
	return prefix + "-" + suffix
}

func (s *Service) CreateBatch(count int, in CreateInput) ([]IssuedKey, error) {
	if count < 1 || count > MaxBatchCreate {
		return nil, ErrBatchCount
	}
	if err := CheckLimits(in.TokenLimit, in.CreditLimit, in.RequestLimit); err != nil {
		return nil, err
	}
	in.Key = ""
	prefix := strings.TrimSpace(in.Name)
	now := s.now().UTC()
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	type pair struct{ id, secret string }
	pairs := make([]pair, 0, count)
	for i := 1; i <= count; i++ {
		item := in
		item.Name = FormatBatchName(prefix, i, count)
		var id, secret string
		var ierr error
		for attempt := 0; attempt < 4; attempt++ {
			id, secret, ierr = s.insertKeyTx(tx, item, now)
			if ierr == nil || ierr != ErrDuplicate {
				break
			}
		}
		if ierr != nil {
			return nil, ierr
		}
		pairs = append(pairs, pair{id, secret})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out := make([]IssuedKey, 0, count)
	for _, p := range pairs {
		rec, err := s.Get(p.id)
		if err != nil {
			return nil, err
		}
		out = append(out, IssuedKey{Record: rec, Secret: p.secret})
	}
	return out, nil
}

func (s *Service) Get(id string) (Record, error) {
	if id == "" {
		return Record{}, ErrNotFound
	}
	return s.loadRecord(id)
}

// Update applies a sparse patch inside one transaction that first re-reads
// the key, so it never overwrites a column it was not sent. When in.Expect is
// set and a value in it no longer matches the stored key, nothing is written
// and *ConflictError lists the differing fields. The period bounds are
// recomputed only when the reset policy actually changes. One update event
// records the fields whose value changed; nothing changed records none.
// Limits outside 0..MaxLimit are refused with *LimitError.
func (s *Service) Update(id string, in UpdateInput) (Record, error) {
	if err := in.checkLimits(); err != nil {
		return Record{}, err
	}
	reason, err := checkReason(in.Reason)
	if err != nil {
		return Record{}, err
	}
	now := s.now().UTC()
	// The main pool holds one connection, so this transaction runs alone
	// among writers: the values read here are the ones the write replaces.
	tx, err := s.db.Begin()
	if err != nil {
		return Record{}, err
	}
	defer tx.Rollback()
	cur, err := readKeyStateTx(tx, id)
	if err != nil {
		return Record{}, err
	}
	if in.Expect != nil {
		if fields := in.Expect.conflicts(cur); len(fields) > 0 {
			return Record{}, &ConflictError{Fields: fields}
		}
	}

	changes := newChangeSet()
	var keySets, quotaSets []string
	var keyArgs, quotaArgs []any
	setKey := func(col string, v any) { keySets = append(keySets, col+"=?"); keyArgs = append(keyArgs, v) }
	setQuota := func(col string, v any) { quotaSets = append(quotaSets, col+"=?"); quotaArgs = append(quotaArgs, v) }

	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		setKey("name", name)
		diffValue(changes, "name", cur.name, name)
	}
	enabled := cur.enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
		setKey("enabled", boolInt(enabled))
		diffValue(changes, "enabled", cur.enabled, enabled)
	}
	if in.ClearExpires || in.ExpiresAt != nil {
		var expires *time.Time
		if !in.ClearExpires {
			expires = in.ExpiresAt
		}
		setKey("expires_at", unixOrZero(expires))
		diffValue(changes, "expiresAt", unixSeconds(cur.expires), unixSeconds(expires))
	}
	if in.ModelGroups != nil || in.ExtraModels != nil || in.AllowedModels != nil {
		groups, extras, err := in.modelSelection(tx, id, cur.meta)
		if err != nil {
			return Record{}, err
		}
		access, err := resolveKeyAccess(tx, groups, extras)
		if err != nil {
			return Record{}, err
		}
		meta, err := withModelAccess(cur.meta, access)
		if err != nil {
			return Record{}, fmt.Errorf("metadata: %w", err)
		}
		setKey("metadata", meta)
		// The history compares against the selection the admin page shows.
		// Metadata that cannot be read that way (the write above replaces it
		// anyway) is recorded as an empty selection.
		before, err := reconciledAccess(tx, cur.meta)
		if err != nil {
			before = keyModelAccess{}
		}
		diffList(changes, "modelGroups", before.Groups, access.Groups)
		diffList(changes, "extraModels", before.Extras, access.Extras)
		diffList(changes, "allowedModels", before.Allowed, access.Allowed)
	}
	if in.TokenLimit != nil {
		setQuota("token_limit", *in.TokenLimit)
		diffValue(changes, "tokenLimit", cur.quota.TokenLimit, *in.TokenLimit)
	}
	if in.CreditLimit != nil {
		setQuota("credit_limit", *in.CreditLimit)
		diffValue(changes, "creditLimit", cur.quota.CreditLimit, *in.CreditLimit)
	}
	if in.RequestLimit != nil {
		setQuota("request_limit", *in.RequestLimit)
		diffValue(changes, "requestLimit", cur.quota.RequestLimit, *in.RequestLimit)
	}
	newPeriod := ""
	if in.ResetPolicy != nil {
		policy := normalizePolicy(*in.ResetPolicy)
		if old := normalizePolicy(cur.quota.ResetPolicy); policy != old {
			start, end := periodBounds(policy, now)
			if policy == ResetLifetime {
				start, end = now, nil
			} else {
				newPeriod = periodKey(policy, now)
			}
			setQuota("reset_policy", policy)
			setQuota("period_start", start.Unix())
			setQuota("period_end", unixOrZero(end))
			diffValue(changes, "resetPolicy", old, policy)
		}
	}
	if in.EnforcementMode != nil {
		mode := normalizeEnforcement(*in.EnforcementMode)
		setQuota("enforcement_mode", mode)
		diffValue(changes, "enforcementMode", normalizeEnforcement(cur.quota.EnforcementMode), mode)
	}

	if len(keySets) > 0 || len(quotaSets) > 0 {
		setKey("updated_at", now.Unix())
		// The column names come from the fixed list above, never from input.
		if _, err := tx.Exec(`UPDATE api_keys SET `+strings.Join(keySets, ", ")+` WHERE id=?`, append(keyArgs, id)...); err != nil {
			return Record{}, err
		}
	}
	if len(quotaSets) > 0 {
		if _, err := tx.Exec(`UPDATE api_key_quotas SET `+strings.Join(quotaSets, ", ")+` WHERE key_id=?`, append(quotaArgs, id)...); err != nil {
			return Record{}, err
		}
	}
	if newPeriod != "" {
		if err := ensureUsageTx(tx, id, newPeriod); err != nil {
			return Record{}, err
		}
	}
	if !changes.empty() {
		if _, err := insertAdminEvent(tx, AdminEvent{
			KeyID: id, TS: now.Unix(), Action: AdminActionUpdate, Reason: reason, IP: in.By.ip(),
		}, changes); err != nil {
			return Record{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return Record{}, err
	}
	if !enabled {
		_ = s.CloseSessionsForKey(id)
	}
	return s.Get(id)
}

// keyState is the stored row an update starts from.
type keyState struct {
	name    string
	enabled bool
	expires *time.Time
	meta    string
	quota   Quota
}

// readKeyStateTx reads a key's editable fields inside tx. A key without its
// quota row is ErrNotFound, as Get would fail on it too.
func readKeyStateTx(tx *sql.Tx, id string) (keyState, error) {
	var st keyState
	var enabled int
	var expires, pEnd sql.NullInt64
	var pStart int64
	err := tx.QueryRow(`SELECT k.name, k.enabled, k.expires_at, k.metadata,
		q.token_limit, q.credit_limit, q.request_limit, q.reset_policy, q.period_start, q.period_end, q.enforcement_mode
		FROM api_keys k JOIN api_key_quotas q ON q.key_id = k.id WHERE k.id=?`, id).Scan(
		&st.name, &enabled, &expires, &st.meta,
		&st.quota.TokenLimit, &st.quota.CreditLimit, &st.quota.RequestLimit, &st.quota.ResetPolicy,
		&pStart, &pEnd, &st.quota.EnforcementMode)
	if errors.Is(err, sql.ErrNoRows) {
		return keyState{}, ErrNotFound
	}
	if err != nil {
		return keyState{}, err
	}
	st.enabled = enabled == 1
	st.expires = scanNullInt64(expires)
	st.quota.PeriodStart = time.Unix(pStart, 0).UTC()
	st.quota.PeriodEnd = scanNullInt64(pEnd)
	return st, nil
}

// conflicts lists, in a fixed order, the expected fields that differ from the
// stored key. Policies and modes compare normalized, as they are stored. Names
// compare trimmed on both sides: older imports stored names untrimmed, and a
// client may trim what it shows.
func (e *UpdateExpect) conflicts(cur keyState) []string {
	var fields []string
	if e.Name != nil && strings.TrimSpace(*e.Name) != strings.TrimSpace(cur.name) {
		fields = append(fields, "name")
	}
	if e.Enabled != nil && *e.Enabled != cur.enabled {
		fields = append(fields, "enabled")
	}
	if e.ExpiresAt != nil && max(*e.ExpiresAt, 0) != unixSeconds(cur.expires) {
		fields = append(fields, "expiresAt")
	}
	if e.TokenLimit != nil && *e.TokenLimit != cur.quota.TokenLimit {
		fields = append(fields, "tokenLimit")
	}
	if e.CreditLimit != nil && *e.CreditLimit != cur.quota.CreditLimit {
		fields = append(fields, "creditLimit")
	}
	if e.RequestLimit != nil && *e.RequestLimit != cur.quota.RequestLimit {
		fields = append(fields, "requestLimit")
	}
	if e.ResetPolicy != nil && normalizePolicy(*e.ResetPolicy) != normalizePolicy(cur.quota.ResetPolicy) {
		fields = append(fields, "resetPolicy")
	}
	if e.EnforcementMode != nil && normalizeEnforcement(*e.EnforcementMode) != normalizeEnforcement(cur.quota.EnforcementMode) {
		fields = append(fields, "enforcementMode")
	}
	return fields
}

// modelSelection returns the groups and extras the patch leaves key id with.
// The older single list (AllowedModels alone) clears the groups and becomes
// the extras, unless it equals what the key already allows: a client that only
// knows that list (an admin page loaded before groups existed) re-sends it on
// every save, and an unchanged list then keeps the stored groups. When the
// patch sends only one of ModelGroups and ExtraModels,
// the other keeps its stored value, and a restricted key that would be left
// with nothing is refused with *WouldUnrestrictError: lifting a restriction
// takes both fields sent empty, or AllowedModels sent empty.
func (in UpdateInput) modelSelection(q sqlQueryer, id, raw string) (groups, extras []string, err error) {
	var sentGroups, sentExtras []string
	if in.ModelGroups != nil {
		sentGroups = *in.ModelGroups
	}
	if in.ExtraModels != nil {
		sentExtras = *in.ExtraModels
	}
	if err := requireNonBlankSelection(sentGroups, sentExtras); err != nil {
		return nil, nil, err
	}
	if in.ModelGroups == nil && in.ExtraModels == nil {
		if in.AllowedModels == nil {
			return nil, nil, nil
		}
		sent, err := NormalizeAllowedModels(*in.AllowedModels)
		if err != nil {
			return nil, nil, err
		}
		if len(sent) > 0 {
			cur, err := reconciledAccess(q, raw)
			if err != nil {
				return nil, nil, err
			}
			if slices.Equal(sent, cur.Allowed) {
				return cur.Groups, cur.Extras, nil
			}
		}
		return nil, *in.AllowedModels, nil
	}
	if in.ModelGroups != nil && in.ExtraModels != nil {
		return sentGroups, sentExtras, nil
	}
	cur, err := reconciledAccess(q, raw)
	if err != nil {
		return nil, nil, err
	}
	groups, extras = cur.Groups, cur.Extras
	if in.ModelGroups != nil {
		groups = sentGroups
	}
	if in.ExtraModels != nil {
		extras = sentExtras
	}
	// Sent lists are known not to be blank-only, and stored ones are
	// normalized, so length alone tells whether anything is left.
	if len(cur.Allowed) > 0 && len(groups) == 0 && len(extras) == 0 {
		return nil, nil, &WouldUnrestrictError{KeyIDs: []string{id}}
	}
	return groups, extras, nil
}

// Delete removes a key and everything that cascades from it, and records a
// delete event (holding the key's name) that outlives it. Deleting an unknown
// id does nothing and is not an error.
func (s *Service) Delete(id string, by AdminMeta) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var name string
	if err := tx.QueryRow(`SELECT name FROM api_keys WHERE id=?`, id).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	c := newChangeSet()
	c.put("name", name, nil)
	if _, err := insertAdminEvent(tx, AdminEvent{KeyID: id, TS: s.now().UTC().Unix(), Action: AdminActionDelete, IP: by.ip()}, c); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM api_keys WHERE id=?`, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return err
	}
	return nil
}

// Rotate replaces a key's secret and records a rotate event. The event holds
// no secret material, not even the new prefix.
func (s *Service) Rotate(id string, by AdminMeta) (Record, string, error) {
	secret := GenerateSecret()
	if secret == "" {
		return Record{}, "", ErrEmptySecret
	}
	prefix, last4 := SplitDisplay(secret)
	digest := Digest(secret, s.pepper)
	now := s.now().UTC().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return Record{}, "", err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE api_keys SET secret_digest=?, key_prefix=?, key_last4=?, updated_at=? WHERE id=?`,
		digest, prefix, last4, now, id)
	if err != nil {
		if isUniqueErr(err) {
			return Record{}, "", ErrDuplicate
		}
		return Record{}, "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Record{}, "", err
	} else if n == 0 {
		return Record{}, "", ErrNotFound
	}
	if _, err := insertAdminEvent(tx, AdminEvent{KeyID: id, TS: now, Action: AdminActionRotate, IP: by.ip()}, nil); err != nil {
		return Record{}, "", err
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return Record{}, "", err
	}
	rec, err := s.Get(id)
	return rec, secret, err
}

// ResetUsage zeroes the current period's counters of a key that resets each
// period and records a reset event holding the counters before. The lifetime
// row, past periods and the request history are untouched. A lifetime key has
// no period to reset: its counter is the lifetime total, so it is refused with
// *AdminError (reset_lifetime) and nothing changes; add quota to it instead.
func (s *Service) ResetUsage(id string, by AdminMeta) (Record, error) {
	now := s.now().UTC()
	tx, err := s.db.Begin()
	if err != nil {
		return Record{}, err
	}
	defer tx.Rollback()
	var policy string
	if err := tx.QueryRow(`SELECT reset_policy FROM api_key_quotas WHERE key_id=?`, id).Scan(&policy); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Record{}, ErrNotFound
		}
		return Record{}, err
	}
	period := usagePeriodFor(policy, now)
	if period == PeriodLifetime {
		return Record{}, &AdminError{Status: http.StatusConflict, Code: CodeResetLifetime,
			Message: "a key without a reset period cannot be reset; add quota to it instead"}
	}
	if err := ensureUsageTx(tx, id, period); err != nil {
		return Record{}, err
	}
	var u Usage
	if err := tx.QueryRow(`SELECT requests_total, requests_success, requests_failed, requests_cancelled, requests_rejected,
		requests_refused, input_tokens, output_tokens, total_tokens, credits FROM api_key_usage WHERE key_id=? AND period=?`, id, period).Scan(
		&u.RequestsTotal, &u.RequestsSuccess, &u.RequestsFailed, &u.RequestsCancelled, &u.RequestsRejected,
		&u.RequestsRefused, &u.InputTokens, &u.OutputTokens, &u.TotalTokens, &u.Credits); err != nil {
		return Record{}, err
	}
	// Reserved counters belong to requests still in flight; each one releases
	// its own share when it settles, so a reset must leave them alone.
	if _, err := tx.Exec(`UPDATE api_key_usage SET
		requests_total=0, requests_success=0, requests_failed=0, requests_cancelled=0,
		requests_rejected=0, requests_refused=0, input_tokens=0, output_tokens=0,
		total_tokens=0, credits=0 WHERE key_id=? AND period=?`, id, period); err != nil {
		return Record{}, err
	}
	if _, err := insertAdminEvent(tx, AdminEvent{KeyID: id, TS: now.Unix(), Action: AdminActionReset, IP: by.ip()}, usageResetChanges(u)); err != nil {
		return Record{}, err
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return Record{}, err
	}
	return s.Get(id)
}

func (s *Service) List(q ListQuery) ([]Record, int, error) {
	if q.Limit <= 0 {
		q.Limit = 50
	}
	if q.Limit > 200 {
		q.Limit = 200
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	now := s.now().UTC()
	where, args := listWhere(q, now)
	order := listOrder(q.Sort)

	var total int
	countSQL := `SELECT COUNT(*) FROM api_keys k
		JOIN api_key_quotas q ON q.key_id = k.id
		JOIN api_key_usage u ON u.key_id = k.id AND u.period = CASE
			WHEN q.reset_policy IN ('daily','weekly','monthly') THEN
				CASE q.reset_policy
					WHEN 'daily' THEN strftime('%Y-%m-%d', 'now')
					WHEN 'monthly' THEN strftime('%Y-%m', 'now')
					WHEN 'weekly' THEN printf('%04d-W%02d',
						CAST(strftime('%Y', 'now', 'weekday 0', '-6 days') AS INTEGER),
						CAST(strftime('%W', 'now', 'weekday 0', '-6 days') AS INTEGER) + 1)
				END
			ELSE 'lifetime'
		END
		WHERE ` + where
	// Weekly ISO in SQLite is awkward; filter status/usage in Go when needed
	// after a broader SQL filter. For total correctness we load matching ids
	// with a simpler SQL predicate and apply computed filters in memory when
	// status/usage/weekly period is involved.
	if q.Status != "" || q.Usage != "" || q.Quota != "" || q.ModelGroup != "" || q.Mode != "" {
		return s.listInMemory(q, now)
	}

	if err := s.db.QueryRow(`SELECT COUNT(*) FROM api_keys k
		JOIN api_key_quotas q ON q.key_id=k.id
		WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := s.db.Query(`SELECT k.id FROM api_keys k
		JOIN api_key_quotas q ON q.key_id=k.id
		LEFT JOIN api_key_usage u ON u.key_id=k.id AND u.period='lifetime'
		WHERE `+where+` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, 0, err
		}
		ids = append(ids, id)
	}
	out := make([]Record, 0, len(ids))
	for _, id := range ids {
		rec, err := s.Get(id)
		if err != nil {
			continue
		}
		out = append(out, rec)
	}
	_ = countSQL
	return out, total, nil
}

func (s *Service) listInMemory(q ListQuery, now time.Time) ([]Record, int, error) {
	rows, err := s.db.Query(`SELECT id FROM api_keys`)
	if err != nil {
		return nil, 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	var all []Record
	for _, id := range ids {
		rec, err := s.Get(id)
		if err != nil {
			continue
		}
		if !matchList(rec, q, now) {
			continue
		}
		all = append(all, rec)
	}
	sortRecords(all, q.Sort)
	total := len(all)
	end := q.Offset + q.Limit
	if q.Offset > total {
		return nil, total, nil
	}
	if end > total {
		end = total
	}
	return all[q.Offset:end], total, nil
}

func matchList(rec Record, q ListQuery, now time.Time) bool {
	if q.Q != "" {
		needle := strings.ToLower(q.Q)
		if !strings.Contains(strings.ToLower(rec.Key.Name), needle) &&
			!strings.Contains(strings.ToLower(rec.Key.ID), needle) &&
			!strings.Contains(strings.ToLower(rec.Key.KeyPrefix), needle) &&
			!strings.Contains(strings.ToLower(rec.Key.KeyLast4), needle) &&
			!strings.Contains(strings.ToLower(rec.Masked()), needle) {
			return false
		}
	}
	if q.Status != "" && rec.Status(now) != q.Status {
		return false
	}
	if q.ModelGroup != "" && !slices.Contains(rec.Key.ModelGroups, q.ModelGroup) {
		return false
	}
	switch q.Quota {
	case "unlimited":
		if rec.Quota.TokenLimit > 0 || rec.Quota.CreditLimit > 0 || rec.Quota.RequestLimit > 0 {
			return false
		}
	case "tokens":
		if rec.Quota.TokenLimit <= 0 {
			return false
		}
	case "credits":
		if rec.Quota.CreditLimit <= 0 {
			return false
		}
	case "requests":
		if rec.Quota.RequestLimit <= 0 {
			return false
		}
	}
	if q.Mode != "" && !matchMode(rec, q.Mode) {
		return false
	}
	switch q.Usage {
	case "never":
		if rec.Key.LastUsedAt != nil {
			return false
		}
	case "recent":
		if rec.Key.LastUsedAt == nil || now.Sub(*rec.Key.LastUsedAt) > 24*time.Hour {
			return false
		}
	case "high":
		if !highUsage(rec) {
			return false
		}
	}
	return true
}

// matchMode reports whether rec is in the given quota mode: fixed (some limit,
// never resets), recurring (some limit, resets each period) or unlimited (no
// limit). An unknown mode matches every key, like an unknown quota filter.
func matchMode(rec Record, mode string) bool {
	limited := rec.Quota.TokenLimit > 0 || rec.Quota.CreditLimit > 0 || rec.Quota.RequestLimit > 0
	periodic := normalizePolicy(rec.Quota.ResetPolicy) != ResetLifetime
	switch mode {
	case "fixed":
		return limited && !periodic
	case "recurring":
		return limited && periodic
	case "unlimited":
		return !limited
	}
	return true
}

func highUsage(rec Record) bool {
	if rec.Quota.TokenLimit > 0 && float64(rec.Usage.TotalTokens) >= 0.8*float64(rec.Quota.TokenLimit) {
		return true
	}
	if rec.Quota.CreditLimit > 0 && rec.Usage.Credits >= 0.8*rec.Quota.CreditLimit {
		return true
	}
	if rec.Quota.RequestLimit > 0 && float64(rec.Usage.RequestsTotal) >= 0.8*float64(rec.Quota.RequestLimit) {
		return true
	}
	return false
}

func listWhere(q ListQuery, now time.Time) (string, []interface{}) {
	var parts []string
	var args []interface{}
	parts = append(parts, "1=1")
	if q.Q != "" {
		like := "%" + q.Q + "%"
		parts = append(parts, `(k.name LIKE ? OR k.id LIKE ? OR k.key_prefix LIKE ? OR k.key_last4 LIKE ?)`)
		args = append(args, like, like, like, like)
	}
	_ = now
	return strings.Join(parts, " AND "), args
}

func listOrder(sort string) string {
	switch sort {
	case "name":
		return "k.name COLLATE NOCASE ASC, k.created_at DESC"
	case "last_used":
		return "k.last_used_at IS NULL, k.last_used_at DESC"
	case "usage":
		return "u.total_tokens DESC, u.credits DESC"
	default:
		return "k.created_at DESC"
	}
}

func sortRecords(all []Record, sort string) {
	// small-N insertion; List is already paginated from full scan only when filtered
	less := func(i, j int) bool {
		a, b := all[i], all[j]
		switch sort {
		case "name":
			if strings.EqualFold(a.Key.Name, b.Key.Name) {
				return a.Key.CreatedAt.After(b.Key.CreatedAt)
			}
			return strings.ToLower(a.Key.Name) < strings.ToLower(b.Key.Name)
		case "last_used":
			if a.Key.LastUsedAt == nil {
				return false
			}
			if b.Key.LastUsedAt == nil {
				return true
			}
			return a.Key.LastUsedAt.After(*b.Key.LastUsedAt)
		case "usage":
			if a.Usage.TotalTokens != b.Usage.TotalTokens {
				return a.Usage.TotalTokens > b.Usage.TotalTokens
			}
			return a.Usage.Credits > b.Usage.Credits
		default:
			return a.Key.CreatedAt.After(b.Key.CreatedAt)
		}
	}
	for i := 1; i < len(all); i++ {
		for j := i; j > 0 && less(j, j-1); j-- {
			all[j], all[j-1] = all[j-1], all[j]
		}
	}
}

func (s *Service) loadRecord(id string) (Record, error) {
	var rec Record
	var lastUsed, expires sql.NullInt64
	var enabled, migrated int
	var created, updated int64
	var meta string
	err := s.db.QueryRow(`SELECT id,name,key_prefix,key_last4,enabled,migrated,created_at,updated_at,last_used_at,expires_at,metadata
		FROM api_keys WHERE id=?`, id).Scan(
		&rec.Key.ID, &rec.Key.Name, &rec.Key.KeyPrefix, &rec.Key.KeyLast4,
		&enabled, &migrated, &created, &updated, &lastUsed, &expires, &meta)
	if err == sql.ErrNoRows {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	// Reconciled, so a list an older binary narrowed reads as the single list
	// it is, not under groups it no longer matches; editing it from that view
	// would otherwise bring the groups' models back.
	access, err := reconciledAccess(s.db, meta)
	if err != nil {
		return Record{}, err
	}
	rec.Key.AllowedModels, rec.Key.ModelGroups, rec.Key.ExtraModels = access.Allowed, access.Groups, access.Extras
	rec.Key.Enabled = enabled == 1
	rec.Key.Migrated = migrated == 1
	rec.Key.CreatedAt = time.Unix(created, 0).UTC()
	rec.Key.UpdatedAt = time.Unix(updated, 0).UTC()
	rec.Key.LastUsedAt = scanNullInt64(lastUsed)
	rec.Key.ExpiresAt = scanNullInt64(expires)

	var pStart int64
	var pEnd sql.NullInt64
	err = s.db.QueryRow(`SELECT token_limit,credit_limit,request_limit,reset_policy,period_start,period_end,enforcement_mode
		FROM api_key_quotas WHERE key_id=?`, id).Scan(
		&rec.Quota.TokenLimit, &rec.Quota.CreditLimit, &rec.Quota.RequestLimit,
		&rec.Quota.ResetPolicy, &pStart, &pEnd, &rec.Quota.EnforcementMode)
	if err != nil {
		return Record{}, fmt.Errorf("quota: %w", err)
	}
	rec.Quota.PeriodStart = time.Unix(pStart, 0).UTC()
	rec.Quota.PeriodEnd = scanNullInt64(pEnd)

	period := usagePeriodFor(rec.Quota.ResetPolicy, s.now())
	if err := s.maybeRollPeriod(id, &rec); err != nil {
		return Record{}, err
	}
	period = usagePeriodFor(rec.Quota.ResetPolicy, s.now())
	u, err := s.loadUsage(id, period)
	if err != nil {
		if period != PeriodLifetime {
			u, err = s.loadUsage(id, PeriodLifetime)
		}
		if err != nil {
			return Record{}, err
		}
	}
	rec.Usage = u
	return rec, nil
}

func (s *Service) loadUsage(id, period string) (Usage, error) {
	var u Usage
	var last sql.NullInt64
	err := s.db.QueryRow(`SELECT period,requests_total,requests_success,requests_failed,requests_cancelled,requests_rejected,requests_reserved,
		input_tokens,output_tokens,total_tokens,credits,last_used_at,credits_reserved,tokens_reserved,requests_refused
		FROM api_key_usage WHERE key_id=? AND period=?`, id, period).Scan(
		&u.Period, &u.RequestsTotal, &u.RequestsSuccess, &u.RequestsFailed, &u.RequestsCancelled,
		&u.RequestsRejected, &u.RequestsReserved, &u.InputTokens, &u.OutputTokens, &u.TotalTokens,
		&u.Credits, &last, &u.CreditsReserved, &u.TokensReserved, &u.RequestsRefused)
	if err == sql.ErrNoRows {
		return Usage{Period: period}, fmt.Errorf("usage %s: %w", period, err)
	}
	if err != nil {
		return Usage{}, err
	}
	u.LastUsedAt = scanNullInt64(last)
	return u, nil
}

func (s *Service) maybeRollPeriod(id string, rec *Record) error {
	if rec.Quota.ResetPolicy == ResetLifetime || rec.Quota.ResetPolicy == "" {
		return nil
	}
	now := s.now().UTC()
	if rec.Quota.PeriodEnd != nil && !now.Before(*rec.Quota.PeriodEnd) {
		start, end := periodBounds(rec.Quota.ResetPolicy, now)
		_, err := s.db.Exec(`UPDATE api_key_quotas SET period_start=?, period_end=? WHERE key_id=?`,
			start.Unix(), unixOrZero(end), id)
		if err != nil {
			return err
		}
		if err := ensureUsage(s.db, id, periodKey(rec.Quota.ResetPolicy, now)); err != nil {
			return err
		}
		rec.Quota.PeriodStart = start
		rec.Quota.PeriodEnd = end
	}
	return nil
}

func ensureUsage(db *sql.DB, id, period string) error {
	_, err := db.Exec(`INSERT OR IGNORE INTO api_key_usage(key_id, period) VALUES(?, ?)`, id, period)
	return err
}

func ensureUsageTx(tx *sql.Tx, id, period string) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO api_key_usage(key_id, period) VALUES(?, ?)`, id, period)
	return err
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") || strings.Contains(msg, "constraint")
}
