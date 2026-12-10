package apikey

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

// Admin history: every admin write to a key records one row in
// api_key_admin_events, committed in the same transaction as the write. The
// table has no foreign key, so a key's history outlives the key. It never
// holds a secret, a digest or a key prefix, and the request path (lookup,
// admission, settlement) never reads or writes it.

// Admin event actions.
const (
	AdminActionCreate = "create"
	AdminActionUpdate = "update"
	AdminActionGrant  = "grant"
	AdminActionReset  = "reset"
	AdminActionRotate = "rotate"
	AdminActionDelete = "delete"
)

// AdminActor is the actor of every admin event. The admin API has one shared
// password, so there is no per-person identity to record.
const AdminActor = "admin"

// Grant kinds name the limit a grant raises.
const (
	GrantCredits  = "credits"
	GrantTokens   = "tokens"
	GrantRequests = "requests"
)

// MaxLimit is the largest token, credit or request limit a key may hold, and
// the largest amount one grant may add.
const MaxLimit = 1e15

// Bounds for admin event fields and pages.
const (
	maxAdminReasonRunes   = 500
	minOpIDLen            = 8
	maxOpIDLen            = 64
	maxAdminIPLen         = 64
	DefaultAdminEventPage = 50
	MaxAdminEventPage     = 200
)

// Machine codes of refused admin writes (AdminError.Code).
const (
	CodeInvalidKind   = "invalid_kind"
	CodeInvalidAmount = "invalid_amount"
	CodeInvalidOpID   = "invalid_op_id"
	CodeInvalidReason = "invalid_reason"
	CodeLimitNotSet   = "limit_not_set"
	CodePeriodicKey   = "periodic_key"
	CodeOpConflict    = "op_conflict"
	CodeResetLifetime = "reset_lifetime"
)

// AdminMeta says where an admin write came from. IP is the caller's address;
// the actor is always AdminActor.
type AdminMeta struct {
	IP string
}

func (m AdminMeta) ip() string {
	ip := strings.TrimSpace(m.IP)
	if len(ip) > maxAdminIPLen {
		ip = ip[:maxAdminIPLen]
	}
	return ip
}

// FieldChange is one field of an admin event: its value before and after.
// Either side is JSON null when there is none (a create has no "from", a
// delete no "to").
type FieldChange struct {
	From json.RawMessage `json:"from"`
	To   json.RawMessage `json:"to"`
}

// AdminEvent is one row of a key's admin history.
type AdminEvent struct {
	ID      int64                  `json:"id"`
	KeyID   string                 `json:"-"`
	TS      int64                  `json:"ts"`
	Action  string                 `json:"action"`
	Changes map[string]FieldChange `json:"changes"`
	// Kind and Amount are set on grants only: the limit raised and by how much.
	Kind   string  `json:"kind"`
	Amount float64 `json:"amount"`
	Reason string  `json:"reason"`
	Actor  string  `json:"actor"`
	IP     string  `json:"ip"`
	// OpID is the client's idempotency key of a grant.
	OpID string `json:"-"`
}

// changeSet collects the fields of one admin event. The first encoding error
// is kept and reported by encode.
type changeSet struct {
	fields map[string]FieldChange
	err    error
}

func newChangeSet() *changeSet {
	return &changeSet{fields: map[string]FieldChange{}}
}

// put records field going from -> to; a nil side is stored as null. The
// values are JSON scalars or string lists of different types, so they come in
// as any and are encoded here.
func (c *changeSet) put(field string, from, to any) {
	var fc FieldChange
	var err error
	if from != nil {
		if fc.From, err = json.Marshal(from); err != nil && c.err == nil {
			c.err = fmt.Errorf("%s: %w", field, err)
		}
	}
	if to != nil {
		if fc.To, err = json.Marshal(to); err != nil && c.err == nil {
			c.err = fmt.Errorf("%s: %w", field, err)
		}
	}
	c.fields[field] = fc
}

func (c *changeSet) empty() bool { return len(c.fields) == 0 }

func (c *changeSet) encode() (string, error) {
	if c.err != nil {
		return "", c.err
	}
	b, err := json.Marshal(c.fields)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// diffValue records field when its value changed.
func diffValue[T comparable](c *changeSet, field string, from, to T) {
	if from != to {
		c.put(field, from, to)
	}
}

// diffList records a string list when it changed; nil is written as [].
func diffList(c *changeSet, field string, from, to []string) {
	if !slices.Equal(from, to) {
		c.put(field, listOrEmpty(from), listOrEmpty(to))
	}
}

func listOrEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// insertAdminEvent writes ev inside tx with the given changes and returns it
// as stored. The actor is always AdminActor.
func insertAdminEvent(tx *sql.Tx, ev AdminEvent, changes *changeSet) (AdminEvent, error) {
	if changes == nil {
		changes = newChangeSet()
	}
	raw, err := changes.encode()
	if err != nil {
		return AdminEvent{}, fmt.Errorf("admin event changes: %w", err)
	}
	ev.Actor = AdminActor
	ev.Changes = changes.fields
	var op sql.NullString
	if ev.OpID != "" {
		op = sql.NullString{String: ev.OpID, Valid: true}
	}
	res, err := tx.Exec(`INSERT INTO api_key_admin_events(key_id,ts,action,changes,limit_kind,amount,reason,actor,ip,op_id)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		ev.KeyID, ev.TS, ev.Action, raw, ev.Kind, ev.Amount, ev.Reason, ev.Actor, ev.IP, op)
	if err != nil {
		return AdminEvent{}, err
	}
	if ev.ID, err = res.LastInsertId(); err != nil {
		return AdminEvent{}, err
	}
	return ev, nil
}

const adminEventColumns = `id,key_id,ts,action,changes,limit_kind,amount,reason,actor,ip,op_id`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAdminEvent(row rowScanner) (AdminEvent, error) {
	var ev AdminEvent
	var raw string
	var op sql.NullString
	if err := row.Scan(&ev.ID, &ev.KeyID, &ev.TS, &ev.Action, &raw, &ev.Kind, &ev.Amount, &ev.Reason, &ev.Actor, &ev.IP, &op); err != nil {
		return AdminEvent{}, err
	}
	ev.OpID = op.String
	ev.Changes = map[string]FieldChange{}
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &ev.Changes); err != nil {
			return AdminEvent{}, fmt.Errorf("admin event %d: changes: %w", ev.ID, err)
		}
	}
	return ev, nil
}

// ListAdminEvents returns a key's admin history newest first: at most limit
// events (DefaultAdminEventPage when limit <= 0, at most MaxAdminEventPage)
// older than beforeID when beforeID > 0. hasMore reports whether older events
// remain. It works for a deleted key id; an unknown id has no events.
func (s *Service) ListAdminEvents(keyID string, limit int, beforeID int64) ([]AdminEvent, bool, error) {
	if s == nil {
		return nil, false, ErrUnavailable
	}
	if limit <= 0 {
		limit = DefaultAdminEventPage
	}
	if limit > MaxAdminEventPage {
		limit = MaxAdminEventPage
	}
	query := `SELECT ` + adminEventColumns + ` FROM api_key_admin_events WHERE key_id=?`
	args := []any{keyID}
	if beforeID > 0 {
		query += ` AND id<?`
		args = append(args, beforeID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []AdminEvent{}
	for rows.Next() {
		ev, err := scanAdminEvent(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, hasMore, nil
}

// adminEventByOp finds the event recorded under a grant idempotency key.
func adminEventByOp(q sqlQueryer, opID string) (AdminEvent, bool, error) {
	ev, err := scanAdminEvent(q.QueryRow(`SELECT `+adminEventColumns+` FROM api_key_admin_events WHERE op_id=?`, opID))
	if errors.Is(err, sql.ErrNoRows) {
		return AdminEvent{}, false, nil
	}
	if err != nil {
		return AdminEvent{}, false, err
	}
	return ev, true, nil
}

// CheckLimits refuses a token, credit or request limit outside 0..MaxLimit,
// or a credit limit that is not a finite number, with *LimitError naming the
// first bad field. Zero means no limit of that kind.
func CheckLimits(tokens int64, credits float64, requests int64) error {
	if err := checkCountLimit("tokenLimit", tokens); err != nil {
		return err
	}
	if err := checkCreditLimit("creditLimit", credits); err != nil {
		return err
	}
	return checkCountLimit("requestLimit", requests)
}

func checkCountLimit(field string, v int64) error {
	if v < 0 || v > MaxLimit {
		return &LimitError{Field: field}
	}
	return nil
}

func checkCreditLimit(field string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > MaxLimit {
		return &LimitError{Field: field}
	}
	return nil
}

// checkLimits applies CheckLimits to the limits a patch sends.
func (in UpdateInput) checkLimits() error {
	if in.TokenLimit != nil {
		if err := checkCountLimit("tokenLimit", *in.TokenLimit); err != nil {
			return err
		}
	}
	if in.CreditLimit != nil {
		if err := checkCreditLimit("creditLimit", *in.CreditLimit); err != nil {
			return err
		}
	}
	if in.RequestLimit != nil {
		if err := checkCountLimit("requestLimit", *in.RequestLimit); err != nil {
			return err
		}
	}
	return nil
}

// checkReason trims an admin reason and refuses one over 500 characters.
func checkReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > maxAdminReasonRunes {
		return "", &AdminError{Status: http.StatusBadRequest, Code: CodeInvalidReason,
			Message: fmt.Sprintf("reason must be at most %d characters", maxAdminReasonRunes)}
	}
	return reason, nil
}

// checkOpID accepts an idempotency key of 8 to 64 visible ASCII characters.
func checkOpID(opID string) (string, error) {
	opID = strings.TrimSpace(opID)
	bad := len(opID) < minOpIDLen || len(opID) > maxOpIDLen
	for i := 0; !bad && i < len(opID); i++ {
		bad = opID[i] < 0x21 || opID[i] > 0x7e
	}
	if bad {
		return "", &AdminError{Status: http.StatusBadRequest, Code: CodeInvalidOpID,
			Message: fmt.Sprintf("opId must be %d to %d visible ASCII characters", minOpIDLen, maxOpIDLen)}
	}
	return opID, nil
}

// GrantInput adds Amount to one limit of a key. Kind is GrantCredits,
// GrantTokens or GrantRequests; OpID is the client's idempotency key.
type GrantInput struct {
	Kind   string
	Amount float64
	Reason string
	OpID   string
	By     AdminMeta
}

// GrantResult is the key after a grant and the grant's event. Replayed is
// true when the OpID had already been applied and nothing was granted again.
type GrantResult struct {
	Record   Record
	Event    AdminEvent
	Replayed bool
}

// grantTarget maps a grant kind onto its limit column and event field. The SQL
// strings are constants; no request value is ever placed in them.
type grantTarget struct {
	field  string
	read   string
	update string
}

var grantTargets = map[string]grantTarget{
	GrantCredits: {"creditLimit",
		`SELECT reset_policy, credit_limit FROM api_key_quotas WHERE key_id=?`,
		`UPDATE api_key_quotas SET credit_limit = credit_limit + ? WHERE key_id=?`},
	GrantTokens: {"tokenLimit",
		`SELECT reset_policy, token_limit FROM api_key_quotas WHERE key_id=?`,
		`UPDATE api_key_quotas SET token_limit = token_limit + ? WHERE key_id=?`},
	GrantRequests: {"requestLimit",
		`SELECT reset_policy, request_limit FROM api_key_quotas WHERE key_id=?`,
		`UPDATE api_key_quotas SET request_limit = request_limit + ? WHERE key_id=?`},
}

// Grant raises one limit of a lifetime key by in.Amount and records a grant
// event, in one transaction. Usage, the secret, expiry, enabled and the other
// limits are untouched. A limit that is not set (0 means unlimited) cannot be
// raised, nor can a limit of a key that resets each period.
//
// in.OpID makes it idempotent: the same OpID again for the same key, kind and
// amount returns the stored event with Replayed set and grants nothing; the
// same OpID with anything else is refused with op_conflict. Refusals are
// *AdminError; an unknown key is ErrNotFound.
func (s *Service) Grant(id string, in GrantInput) (GrantResult, error) {
	if s == nil {
		return GrantResult{}, ErrUnavailable
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	target, ok := grantTargets[kind]
	if !ok {
		return GrantResult{}, &AdminError{Status: http.StatusBadRequest, Code: CodeInvalidKind,
			Message: "kind must be credits, tokens or requests"}
	}
	amount := in.Amount
	if math.IsNaN(amount) || math.IsInf(amount, 0) || amount <= 0 || amount > MaxLimit ||
		(kind != GrantCredits && amount != math.Trunc(amount)) {
		return GrantResult{}, &AdminError{Status: http.StatusBadRequest, Code: CodeInvalidAmount,
			Message: "amount must be a positive number up to 1e15 (a whole number for tokens and requests)"}
	}
	reason, err := checkReason(in.Reason)
	if err != nil {
		return GrantResult{}, err
	}
	opID, err := checkOpID(in.OpID)
	if err != nil {
		return GrantResult{}, err
	}
	now := s.now().UTC()

	tx, err := s.db.Begin()
	if err != nil {
		return GrantResult{}, err
	}
	defer tx.Rollback()
	prior, found, err := adminEventByOp(tx, opID)
	if err != nil {
		return GrantResult{}, err
	}
	if found {
		_ = tx.Rollback()
		return s.replayGrant(prior, id, kind, amount)
	}
	var policy string
	var before float64
	if err := tx.QueryRow(target.read, id).Scan(&policy, &before); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return GrantResult{}, ErrNotFound
		}
		return GrantResult{}, err
	}
	if usagePeriodFor(policy, now) != PeriodLifetime {
		return GrantResult{}, &AdminError{Status: http.StatusConflict, Code: CodePeriodicKey,
			Message: "this key resets each period; change its limit instead of adding quota"}
	}
	if before <= 0 {
		return GrantResult{}, &AdminError{Status: http.StatusConflict, Code: CodeLimitNotSet,
			Message: "this key has no " + kind + " limit to add to"}
	}
	if before+amount > MaxLimit {
		return GrantResult{}, &AdminError{Status: http.StatusBadRequest, Code: CodeInvalidAmount,
			Message: "the new limit would exceed 1e15"}
	}
	// Token and request limits are integer columns: add an integer so the
	// column keeps integer affinity.
	if kind == GrantCredits {
		_, err = tx.Exec(target.update, amount, id)
	} else {
		_, err = tx.Exec(target.update, int64(amount), id)
	}
	if err != nil {
		return GrantResult{}, err
	}
	if _, err := tx.Exec(`UPDATE api_keys SET updated_at=? WHERE id=?`, now.Unix(), id); err != nil {
		return GrantResult{}, err
	}
	changes := newChangeSet()
	if kind == GrantCredits {
		var after float64
		if err := tx.QueryRow(`SELECT credit_limit FROM api_key_quotas WHERE key_id=?`, id).Scan(&after); err != nil {
			return GrantResult{}, err
		}
		changes.put(target.field, before, after)
	} else {
		from := int64(before)
		changes.put(target.field, from, from+int64(amount))
	}
	ev, err := insertAdminEvent(tx, AdminEvent{
		KeyID: id, TS: now.Unix(), Action: AdminActionGrant,
		Kind: kind, Amount: amount, Reason: reason, IP: in.By.ip(), OpID: opID,
	}, changes)
	if err != nil {
		_ = tx.Rollback()
		return s.grantInsertFailed(err, id, kind, amount, opID)
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return GrantResult{}, err
	}
	rec, err := s.Get(id)
	if err != nil {
		return GrantResult{}, err
	}
	return GrantResult{Record: rec, Event: ev, Replayed: false}, nil
}

// grantInsertFailed answers a grant whose event could not be stored (its
// transaction already rolled back). The main pool's single connection
// serializes grants, so a second grant with the same OpID normally finds the
// first one's event before writing; a unique violation on op_id means another
// writer on the same file stored it in between. That is answered like any
// repeated OpID: a replay of that grant, or op_conflict.
func (s *Service) grantInsertFailed(err error, id, kind string, amount float64, opID string) (GrantResult, error) {
	if !isUniqueErr(err) {
		return GrantResult{}, err
	}
	prior, found, lerr := adminEventByOp(s.db, opID)
	if lerr != nil {
		return GrantResult{}, lerr
	}
	if !found {
		return GrantResult{}, err
	}
	return s.replayGrant(prior, id, kind, amount)
}

// replayGrant answers a grant whose OpID is already stored: the stored event
// when it was the same grant, op_conflict otherwise. Call it outside any
// transaction (it reads the key through the main connection).
func (s *Service) replayGrant(prior AdminEvent, id, kind string, amount float64) (GrantResult, error) {
	if prior.Action != AdminActionGrant || prior.KeyID != id || prior.Kind != kind || prior.Amount != amount {
		return GrantResult{}, &AdminError{Status: http.StatusConflict, Code: CodeOpConflict,
			Message: "this opId was already used for a different change"}
	}
	rec, err := s.Get(id)
	if err != nil {
		return GrantResult{}, err
	}
	return GrantResult{Record: rec, Event: prior, Replayed: true}, nil
}

// LifetimeUsage returns a key's lifetime counters. For a key that resets each
// period they differ from Record.Usage. It is for admin views only; the
// request path never calls it. A key with no lifetime row has zero usage.
func (s *Service) LifetimeUsage(id string) (Usage, error) {
	if s == nil {
		return Usage{}, ErrUnavailable
	}
	u, err := s.loadUsage(id, PeriodLifetime)
	if errors.Is(err, sql.ErrNoRows) {
		return Usage{Period: PeriodLifetime}, nil
	}
	return u, err
}

// usageResetChanges is what a reset event records: each counter of the reset
// row going from its value to zero.
func usageResetChanges(u Usage) *changeSet {
	c := newChangeSet()
	c.put("requestsCount", u.RequestsTotal, int64(0))
	c.put("requestsSuccess", u.RequestsSuccess, int64(0))
	c.put("requestsFailed", u.RequestsFailed, int64(0))
	c.put("requestsCancelled", u.RequestsCancelled, int64(0))
	c.put("requestsRejected", u.RequestsRejected, int64(0))
	c.put("requestsRefused", u.RequestsRefused, int64(0))
	c.put("inputTokens", u.InputTokens, int64(0))
	c.put("outputTokens", u.OutputTokens, int64(0))
	c.put("tokensUsed", u.TotalTokens, int64(0))
	c.put("creditsUsed", u.Credits, float64(0))
	return c
}
