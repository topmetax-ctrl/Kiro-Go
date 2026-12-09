package apikey

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func ptr[T any](v T) *T { return &v }

// clockService is a store whose clock the test moves.
func clockService(t *testing.T, start time.Time) (*Service, *time.Time) {
	t.Helper()
	clock := start
	s, err := Open(filepath.Join(t.TempDir(), "apikeys.db"), []byte("test-pepper-32-bytes-long!!!!!!"), Options{Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, &clock
}

func mustCreate(t *testing.T, s *Service, in CreateInput) Record {
	t.Helper()
	rec, _, err := s.Create(in)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return rec
}

func mustEvents(t *testing.T, s *Service, id string) []AdminEvent {
	t.Helper()
	events, _, err := s.ListAdminEvents(id, MaxAdminEventPage, 0)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	return events
}

// changeOf decodes one side of a recorded change into T.
func changeOf[T any](t *testing.T, ev AdminEvent, field string, to bool) T {
	t.Helper()
	fc, ok := ev.Changes[field]
	if !ok {
		t.Fatalf("event %s has no %q change: %v", ev.Action, field, changeFields(ev))
	}
	raw := fc.From
	if to {
		raw = fc.To
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s %s: %v (%s)", ev.Action, field, err, raw)
	}
	return v
}

// changeFields lists an event's changed fields, sorted.
func changeFields(ev AdminEvent) string {
	var names []string
	for k := range ev.Changes {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func refusedCode(err error) string {
	var ae *AdminError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

// Saving a key from a form that shows one limit must not drop the others:
// fields that are not sent keep their stored value.
func TestUpdateRenameKeepsEveryLimit(t *testing.T) {
	cases := []struct {
		name string
		in   CreateInput
	}{
		{"two limits", CreateInput{TokenLimit: 1000, RequestLimit: 20}},
		{"three limits", CreateInput{TokenLimit: 1000, CreditLimit: 2.5, RequestLimit: 20}},
		{"three limits periodic strict", CreateInput{TokenLimit: 1000, CreditLimit: 2.5, RequestLimit: 20, ResetPolicy: ResetMonthly, EnforcementMode: EnforceStrict}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := testService(t)
			tc.in.Name, tc.in.Enabled = "before", true
			rec := mustCreate(t, s, tc.in)
			got, err := s.Update(rec.Key.ID, UpdateInput{Name: ptr("after")})
			if err != nil {
				t.Fatal(err)
			}
			if got.Key.Name != "after" || got.Quota.TokenLimit != rec.Quota.TokenLimit ||
				got.Quota.CreditLimit != rec.Quota.CreditLimit || got.Quota.RequestLimit != rec.Quota.RequestLimit ||
				got.Quota.ResetPolicy != rec.Quota.ResetPolicy || got.Quota.EnforcementMode != rec.Quota.EnforcementMode ||
				!got.Quota.PeriodStart.Equal(rec.Quota.PeriodStart) {
				t.Fatalf("rename changed the quota: before %+v after %+v", rec.Quota, got.Quota)
			}
			events := mustEvents(t, s, rec.Key.ID)
			if len(events) != 2 || events[0].Action != AdminActionUpdate || changeFields(events[0]) != "name" {
				t.Fatalf("events %+v", events)
			}
			if changeOf[string](t, events[0], "name", false) != "before" || changeOf[string](t, events[0], "name", true) != "after" {
				t.Fatalf("name change %+v", events[0].Changes)
			}
		})
	}
}

// An update writes only the columns it was sent: a limit changed by someone
// else after the caller loaded the key survives, and re-sending the same
// reset policy does not move the period.
func TestUpdateWritesOnlySentColumns(t *testing.T) {
	s, clock := clockService(t, time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC))
	rec := mustCreate(t, s, CreateInput{Name: "k", Enabled: true, TokenLimit: 100, CreditLimit: 5})
	if _, err := s.db.Exec(`UPDATE api_key_quotas SET credit_limit=9 WHERE key_id=?`, rec.Key.ID); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(48 * time.Hour)
	got, err := s.Update(rec.Key.ID, UpdateInput{TokenLimit: ptr(int64(200)), ResetPolicy: ptr(ResetLifetime)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Quota.TokenLimit != 200 || got.Quota.CreditLimit != 9 {
		t.Fatalf("quota %+v", got.Quota)
	}
	if !got.Quota.PeriodStart.Equal(rec.Quota.PeriodStart) {
		t.Fatalf("unchanged policy moved the period start: %v -> %v", rec.Quota.PeriodStart, got.Quota.PeriodStart)
	}
	events := mustEvents(t, s, rec.Key.ID)
	if changeFields(events[0]) != "tokenLimit" {
		t.Fatalf("update recorded %q", changeFields(events[0]))
	}

	// A real policy change does recompute the period.
	got, err = s.Update(rec.Key.ID, UpdateInput{ResetPolicy: ptr(ResetDaily)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Quota.ResetPolicy != ResetDaily || got.Quota.PeriodEnd == nil || got.Usage.Period != "2026-12-11" {
		t.Fatalf("policy change: quota %+v usage period %q", got.Quota, got.Usage.Period)
	}
	ev := mustEvents(t, s, rec.Key.ID)[0]
	if changeOf[string](t, ev, "resetPolicy", false) != ResetLifetime || changeOf[string](t, ev, "resetPolicy", true) != ResetDaily {
		t.Fatalf("policy event %+v", ev.Changes)
	}
}

// Sending the stored values again changes nothing and records nothing.
func TestUpdateWithoutChangeRecordsNoEvent(t *testing.T) {
	s := testService(t)
	rec := mustCreate(t, s, CreateInput{Name: "same", Enabled: true, TokenLimit: 10, AllowedModels: []string{"m1"}})
	if _, err := s.Update(rec.Key.ID, UpdateInput{
		Name: ptr("same"), Enabled: ptr(true), TokenLimit: ptr(int64(10)), CreditLimit: ptr(0.0),
		ResetPolicy: ptr(ResetLifetime), EnforcementMode: ptr(EnforceSoft), AllowedModels: &[]string{"m1"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(rec.Key.ID, UpdateInput{}); err != nil {
		t.Fatal(err)
	}
	if events := mustEvents(t, s, rec.Key.ID); len(events) != 1 || events[0].Action != AdminActionCreate {
		t.Fatalf("events %+v", events)
	}
}

// A stale expect refuses the whole update and writes nothing; usage is
// never compared.
func TestUpdateStaleExpectConflicts(t *testing.T) {
	s := testService(t)
	rec := mustCreate(t, s, CreateInput{Name: "k", Enabled: true, TokenLimit: 100, RequestLimit: 7})
	if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 30}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Grant(rec.Key.ID, GrantInput{Kind: GrantTokens, Amount: 50, OpID: "grant-0001"}); err != nil {
		t.Fatal(err)
	}
	before := len(mustEvents(t, s, rec.Key.ID))

	_, err := s.Update(rec.Key.ID, UpdateInput{
		Name: ptr("renamed"), TokenLimit: ptr(int64(120)), Enabled: ptr(false),
		Expect: &UpdateExpect{Name: ptr("k"), TokenLimit: ptr(int64(100)), Enabled: ptr(true), RequestLimit: ptr(int64(7)), ResetPolicy: ptr("LIFETIME ")},
	})
	var conflict *ConflictError
	if !errors.As(err, &conflict) || strings.Join(conflict.Fields, ",") != "tokenLimit" {
		t.Fatalf("want conflict on tokenLimit, got %v", err)
	}
	got, _ := s.Get(rec.Key.ID)
	if got.Key.Name != "k" || !got.Key.Enabled || got.Quota.TokenLimit != 150 {
		t.Fatalf("a refused update wrote: %+v %+v", got.Key, got.Quota)
	}
	if n := len(mustEvents(t, s, rec.Key.ID)); n != before {
		t.Fatalf("a refused update recorded an event: %d -> %d", before, n)
	}

	// The same edit with fresh values goes through.
	got, err = s.Update(rec.Key.ID, UpdateInput{
		Name: ptr("renamed"), TokenLimit: ptr(int64(120)),
		Expect: &UpdateExpect{Name: ptr("k"), TokenLimit: ptr(int64(150))},
	})
	if err != nil || got.Key.Name != "renamed" || got.Quota.TokenLimit != 120 || got.Usage.TotalTokens != 30 {
		t.Fatalf("fresh expect: %v %+v", err, got)
	}
}

// Every expected field is compared, and reported in a fixed order.
func TestUpdateExpectComparesEachField(t *testing.T) {
	s := testService(t)
	exp := time.Unix(2_000_000_000, 0).UTC()
	rec := mustCreate(t, s, CreateInput{Name: "k", Enabled: true, TokenLimit: 1, CreditLimit: 2, RequestLimit: 3, ExpiresAt: &exp})
	stale := UpdateExpect{
		Name: ptr("x"), Enabled: ptr(false), ExpiresAt: ptr(int64(0)), TokenLimit: ptr(int64(9)),
		CreditLimit: ptr(9.0), RequestLimit: ptr(int64(9)), ResetPolicy: ptr(ResetDaily), EnforcementMode: ptr(EnforceStrict),
	}
	_, err := s.Update(rec.Key.ID, UpdateInput{Name: ptr("y"), Expect: &stale})
	var conflict *ConflictError
	want := "name,enabled,expiresAt,tokenLimit,creditLimit,requestLimit,resetPolicy,enforcementMode"
	if !errors.As(err, &conflict) || strings.Join(conflict.Fields, ",") != want {
		t.Fatalf("fields %v", err)
	}
	fresh := UpdateExpect{
		Name: ptr("k"), Enabled: ptr(true), ExpiresAt: ptr(exp.Unix()), TokenLimit: ptr(int64(1)),
		CreditLimit: ptr(2.0), RequestLimit: ptr(int64(3)), ResetPolicy: ptr(ResetLifetime), EnforcementMode: ptr(EnforceSoft),
	}
	if _, err := s.Update(rec.Key.ID, UpdateInput{Name: ptr("y"), Expect: &fresh}); err != nil {
		t.Fatalf("matching expect refused: %v", err)
	}
}

// A rename from a form loaded before a grant keeps the granted limit.
func TestStaleRenameAfterGrantKeepsGrant(t *testing.T) {
	s := testService(t)
	rec := mustCreate(t, s, CreateInput{Name: "old", Enabled: true, CreditLimit: 10})
	if _, err := s.Grant(rec.Key.ID, GrantInput{Kind: GrantCredits, Amount: 5.5, OpID: "op-rename-1"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Update(rec.Key.ID, UpdateInput{Name: ptr("new"), Expect: &UpdateExpect{Name: ptr("old")}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Key.Name != "new" || got.Quota.CreditLimit != 15.5 {
		t.Fatalf("after stale rename %q %v", got.Key.Name, got.Quota.CreditLimit)
	}
}

func TestGrantAddsExactlyAndRecords(t *testing.T) {
	cases := []struct {
		kind   string
		in     CreateInput
		amount float64
		limit  func(Record) float64
	}{
		{GrantTokens, CreateInput{TokenLimit: 1000, RequestLimit: 5}, 250, func(r Record) float64 { return float64(r.Quota.TokenLimit) }},
		{GrantCredits, CreateInput{CreditLimit: 0.1, TokenLimit: 9}, 0.2, func(r Record) float64 { return r.Quota.CreditLimit }},
		{GrantRequests, CreateInput{RequestLimit: 3}, 2, func(r Record) float64 { return float64(r.Quota.RequestLimit) }},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			s := testService(t)
			tc.in.Name, tc.in.Enabled = "g", true
			exp := time.Unix(2_000_000_000, 0).UTC()
			tc.in.ExpiresAt = &exp
			rec := mustCreate(t, s, tc.in)
			if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 4, Credits: 0.05}); err != nil {
				t.Fatal(err)
			}
			rec, _ = s.Get(rec.Key.ID)
			res, err := s.Grant(rec.Key.ID, GrantInput{Kind: tc.kind, Amount: tc.amount, Reason: " top-up ", OpID: "op-" + tc.kind + "-1", By: AdminMeta{IP: "10.0.0.7"}})
			if err != nil {
				t.Fatal(err)
			}
			got := res.Record
			if res.Replayed || tc.limit(got) != tc.limit(rec)+tc.amount {
				t.Fatalf("limit %v -> %v (replayed=%v)", tc.limit(rec), tc.limit(got), res.Replayed)
			}
			if got.Usage.TotalTokens != rec.Usage.TotalTokens || got.Usage.Credits != rec.Usage.Credits ||
				got.Usage.RequestsTotal != rec.Usage.RequestsTotal || got.Key.Enabled != rec.Key.Enabled || !got.Key.ExpiresAt.Equal(*rec.Key.ExpiresAt) ||
				got.Key.KeyPrefix != rec.Key.KeyPrefix || got.Quota.ResetPolicy != rec.Quota.ResetPolicy {
				t.Fatalf("grant touched more than its limit: %+v -> %+v", rec, got)
			}
			// The other limits are untouched.
			for _, k := range []string{GrantTokens, GrantCredits, GrantRequests} {
				if k == tc.kind {
					continue
				}
				if a, b := limitOf(rec, k), limitOf(got, k); a != b {
					t.Fatalf("%s limit changed %v -> %v", k, a, b)
				}
			}
			ev := res.Event
			if ev.Action != AdminActionGrant || ev.Kind != tc.kind || ev.Amount != tc.amount || ev.Reason != "top-up" ||
				ev.Actor != AdminActor || ev.IP != "10.0.0.7" || ev.ID == 0 || len(ev.Changes) != 1 {
				t.Fatalf("event %+v", ev)
			}
			field := grantTargets[tc.kind].field
			if changeOf[float64](t, ev, field, false) != tc.limit(rec) || changeOf[float64](t, ev, field, true) != tc.limit(got) {
				t.Fatalf("grant change %+v", ev.Changes)
			}
			if stored := mustEvents(t, s, rec.Key.ID)[0]; stored.ID != ev.ID || stored.OpID != "op-"+tc.kind+"-1" {
				t.Fatalf("stored %+v", stored)
			}
		})
	}
}

func limitOf(r Record, kind string) float64 {
	switch kind {
	case GrantTokens:
		return float64(r.Quota.TokenLimit)
	case GrantCredits:
		return r.Quota.CreditLimit
	default:
		return float64(r.Quota.RequestLimit)
	}
}

// Two grants arriving together both land.
func TestConcurrentGrantsBothLand(t *testing.T) {
	s := testService(t)
	rec := mustCreate(t, s, CreateInput{Name: "c", Enabled: true, TokenLimit: 100})
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.Grant(rec.Key.ID, GrantInput{Kind: GrantTokens, Amount: 10, OpID: "concurrent-" + string(rune('a'+i))})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.Get(rec.Key.ID)
	if got.Quota.TokenLimit != 100+10*n {
		t.Fatalf("limit %d after %d concurrent grants", got.Quota.TokenLimit, n)
	}
	if events := mustEvents(t, s, rec.Key.ID); len(events) != n+1 {
		t.Fatalf("%d events", len(events))
	}
}

func TestGrantOpIDReplayAndConflict(t *testing.T) {
	s := testService(t)
	rec := mustCreate(t, s, CreateInput{Name: "r", Enabled: true, TokenLimit: 100, RequestLimit: 10})
	other := mustCreate(t, s, CreateInput{Name: "o", Enabled: true, TokenLimit: 100})
	first, err := s.Grant(rec.Key.ID, GrantInput{Kind: GrantTokens, Amount: 40, OpID: "double-submit"})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Grant(rec.Key.ID, GrantInput{Kind: GrantTokens, Amount: 40, OpID: " double-submit ", Reason: "retry"})
	if err != nil {
		t.Fatal(err)
	}
	if !again.Replayed || again.Event.ID != first.Event.ID || again.Record.Quota.TokenLimit != 140 {
		t.Fatalf("replay %+v", again)
	}
	for name, in := range map[string]struct {
		id string
		g  GrantInput
	}{
		"other amount": {rec.Key.ID, GrantInput{Kind: GrantTokens, Amount: 41, OpID: "double-submit"}},
		"other kind":   {rec.Key.ID, GrantInput{Kind: GrantRequests, Amount: 40, OpID: "double-submit"}},
		"other key":    {other.Key.ID, GrantInput{Kind: GrantTokens, Amount: 40, OpID: "double-submit"}},
	} {
		if _, err := s.Grant(in.id, in.g); refusedCode(err) != CodeOpConflict {
			t.Fatalf("%s: want op_conflict, got %v", name, err)
		}
	}
	got, _ := s.Get(rec.Key.ID)
	o, _ := s.Get(other.Key.ID)
	if got.Quota.TokenLimit != 140 || got.Quota.RequestLimit != 10 || o.Quota.TokenLimit != 100 {
		t.Fatalf("limits after refused replays: %d %d %d", got.Quota.TokenLimit, got.Quota.RequestLimit, o.Quota.TokenLimit)
	}
	if n := len(mustEvents(t, s, rec.Key.ID)); n != 2 {
		t.Fatalf("%d events, want create + one grant", n)
	}
}

// The same opId sent several times at once (a double click, a retried
// request) grants once; every other call replays that grant.
func TestConcurrentSameOpIDGrantsOnce(t *testing.T) {
	s := testService(t)
	rec := mustCreate(t, s, CreateInput{Name: "dup", Enabled: true, RequestLimit: 10})
	const n = 6
	results := make(chan GrantResult, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := s.Grant(rec.Key.ID, GrantInput{Kind: GrantRequests, Amount: 5, OpID: "same-op-at-once"})
			if err != nil {
				errs <- err
				return
			}
			results <- res
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	fresh, ids := 0, map[int64]bool{}
	for res := range results {
		if !res.Replayed {
			fresh++
		}
		ids[res.Event.ID] = true
	}
	got, _ := s.Get(rec.Key.ID)
	if fresh != 1 || len(ids) != 1 || got.Quota.RequestLimit != 15 {
		t.Fatalf("fresh=%d event ids=%v limit=%d", fresh, ids, got.Quota.RequestLimit)
	}
}

// A unique violation on op_id (another writer stored the opId in between)
// is answered from the stored event; other insert errors are returned.
func TestGrantInsertFailedReplaysStoredOp(t *testing.T) {
	s := testService(t)
	rec := mustCreate(t, s, CreateInput{Name: "race", Enabled: true, TokenLimit: 150})
	if _, err := s.db.Exec(`INSERT INTO api_key_admin_events(key_id,ts,action,limit_kind,amount,op_id) VALUES(?,1,'grant','tokens',50,'race-op-1')`, rec.Key.ID); err != nil {
		t.Fatal(err)
	}
	unique := errors.New("constraint failed: UNIQUE constraint failed: api_key_admin_events.op_id")
	res, err := s.grantInsertFailed(unique, rec.Key.ID, GrantTokens, 50, "race-op-1")
	if err != nil || !res.Replayed || res.Record.Quota.TokenLimit != 150 || res.Event.OpID != "race-op-1" {
		t.Fatalf("replay %+v %v", res, err)
	}
	if _, err := s.grantInsertFailed(unique, rec.Key.ID, GrantTokens, 60, "race-op-1"); refusedCode(err) != CodeOpConflict {
		t.Fatalf("different amount: %v", err)
	}
	if _, err := s.grantInsertFailed(unique, rec.Key.ID, GrantTokens, 50, "never-stored"); err != unique {
		t.Fatalf("unknown op: %v", err)
	}
	other := errors.New("disk I/O error")
	if _, err := s.grantInsertFailed(other, rec.Key.ID, GrantTokens, 50, "race-op-1"); err != other {
		t.Fatalf("other error: %v", err)
	}
}

func TestGrantRefusals(t *testing.T) {
	s := testService(t)
	fixed := mustCreate(t, s, CreateInput{Name: "f", Enabled: true, TokenLimit: 100})
	periodic := mustCreate(t, s, CreateInput{Name: "p", Enabled: true, TokenLimit: 100, ResetPolicy: ResetDaily})
	ok := GrantInput{Kind: GrantTokens, Amount: 1, OpID: "op-refusal"}
	with := func(f func(*GrantInput)) GrantInput { in := ok; f(&in); return in }
	cases := []struct {
		name string
		id   string
		in   GrantInput
		code string
	}{
		{"kind", fixed.Key.ID, with(func(g *GrantInput) { g.Kind = "dollars" }), CodeInvalidKind},
		{"zero", fixed.Key.ID, with(func(g *GrantInput) { g.Amount = 0 }), CodeInvalidAmount},
		{"negative", fixed.Key.ID, with(func(g *GrantInput) { g.Amount = -5 }), CodeInvalidAmount},
		{"NaN", fixed.Key.ID, with(func(g *GrantInput) { g.Amount = math.NaN() }), CodeInvalidAmount},
		{"Inf", fixed.Key.ID, with(func(g *GrantInput) { g.Amount = math.Inf(1) }), CodeInvalidAmount},
		{"fraction of tokens", fixed.Key.ID, with(func(g *GrantInput) { g.Amount = 1.5 }), CodeInvalidAmount},
		{"over max", fixed.Key.ID, with(func(g *GrantInput) { g.Amount = 1e16 }), CodeInvalidAmount},
		{"result over max", fixed.Key.ID, with(func(g *GrantInput) { g.Amount = 1e15 }), CodeInvalidAmount},
		{"short op", fixed.Key.ID, with(func(g *GrantInput) { g.OpID = "short" }), CodeInvalidOpID},
		{"long op", fixed.Key.ID, with(func(g *GrantInput) { g.OpID = strings.Repeat("x", 65) }), CodeInvalidOpID},
		{"op with space", fixed.Key.ID, with(func(g *GrantInput) { g.OpID = "has space inside" }), CodeInvalidOpID},
		{"reason", fixed.Key.ID, with(func(g *GrantInput) { g.Reason = strings.Repeat("é", 501) }), CodeInvalidReason},
		{"limit not set", fixed.Key.ID, with(func(g *GrantInput) { g.Kind = GrantCredits }), CodeLimitNotSet},
		{"periodic", periodic.Key.ID, ok, CodePeriodicKey},
	}
	for _, tc := range cases {
		if _, err := s.Grant(tc.id, tc.in); refusedCode(err) != tc.code {
			t.Fatalf("%s: want %s, got %v", tc.name, tc.code, err)
		}
	}
	if _, err := s.Grant("missing", ok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown key: %v", err)
	}
	if got, _ := s.Get(fixed.Key.ID); got.Quota.TokenLimit != 100 || got.Quota.CreditLimit != 0 {
		t.Fatalf("a refused grant wrote: %+v", got.Quota)
	}
	if got, _ := s.Get(periodic.Key.ID); got.Quota.TokenLimit != 100 {
		t.Fatalf("a refused grant wrote: %+v", got.Quota)
	}
	if _, err := s.Grant(fixed.Key.ID, with(func(g *GrantInput) { g.Reason = strings.Repeat("é", 500) })); err != nil {
		t.Fatalf("a 500-character reason: %v", err)
	}
}

func TestLimitValidation(t *testing.T) {
	bad := []struct {
		name  string
		field string
		apply func(*CreateInput, *UpdateInput)
	}{
		{"negative tokens", "tokenLimit", func(c *CreateInput, u *UpdateInput) { c.TokenLimit = -1; u.TokenLimit = ptr(int64(-1)) }},
		{"tokens over max", "tokenLimit", func(c *CreateInput, u *UpdateInput) { c.TokenLimit = 1e16; u.TokenLimit = ptr(int64(1e16)) }},
		{"negative requests", "requestLimit", func(c *CreateInput, u *UpdateInput) { c.RequestLimit = -1; u.RequestLimit = ptr(int64(-1)) }},
		{"requests over max", "requestLimit", func(c *CreateInput, u *UpdateInput) { c.RequestLimit = 1e16; u.RequestLimit = ptr(int64(1e16)) }},
		{"negative credits", "creditLimit", func(c *CreateInput, u *UpdateInput) { c.CreditLimit = -1; u.CreditLimit = ptr(-1.0) }},
		{"NaN credits", "creditLimit", func(c *CreateInput, u *UpdateInput) { c.CreditLimit = math.NaN(); u.CreditLimit = ptr(math.NaN()) }},
		{"Inf credits", "creditLimit", func(c *CreateInput, u *UpdateInput) { c.CreditLimit = math.Inf(1); u.CreditLimit = ptr(math.Inf(1)) }},
		{"credits over max", "creditLimit", func(c *CreateInput, u *UpdateInput) { c.CreditLimit = 1e16; u.CreditLimit = ptr(1e16) }},
	}
	s := testService(t)
	rec := mustCreate(t, s, CreateInput{Name: "v", Enabled: true, TokenLimit: 5})
	check := func(what, field string, err error) {
		t.Helper()
		var le *LimitError
		if !errors.As(err, &le) || le.Field != field || !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%s: want LimitError on %s, got %v", what, field, err)
		}
	}
	for _, tc := range bad {
		var c CreateInput
		var u UpdateInput
		c.Name, c.Enabled = "bad", true
		tc.apply(&c, &u)
		_, _, err := s.Create(c)
		check(tc.name+" create", tc.field, err)
		_, err = s.CreateBatch(2, c)
		check(tc.name+" batch", tc.field, err)
		_, err = s.Update(rec.Key.ID, u)
		check(tc.name+" update", tc.field, err)
	}
	if n, _ := s.HasKeys(); !n {
		t.Fatal("store lost its key")
	}
	if items, total, _ := s.List(ListQuery{}); total != 1 || len(items) != 1 || items[0].Quota.TokenLimit != 5 {
		t.Fatalf("refused writes stored keys or limits: total=%d", total)
	}
	// The bounds themselves are accepted.
	if _, _, err := s.Create(CreateInput{Name: "max", TokenLimit: 1e15, CreditLimit: 1e15, RequestLimit: 1e15}); err != nil {
		t.Fatalf("limits of 1e15: %v", err)
	}
	if _, err := s.Update(rec.Key.ID, UpdateInput{TokenLimit: ptr(int64(0)), CreditLimit: ptr(0.0), RequestLimit: ptr(int64(0))}); err != nil {
		t.Fatalf("zero limits: %v", err)
	}
}

// A lifetime key cannot be reset: its counter is the lifetime total.
func TestResetUsageRefusesLifetimeKey(t *testing.T) {
	s := testService(t)
	rec := mustCreate(t, s, CreateInput{Name: "life", Enabled: true, TokenLimit: 100})
	if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 7}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResetUsage(rec.Key.ID, AdminMeta{}); refusedCode(err) != CodeResetLifetime {
		t.Fatalf("want reset_lifetime, got %v", err)
	}
	got, _ := s.Get(rec.Key.ID)
	if got.Usage.TotalTokens != 7 || got.Usage.RequestsTotal != 1 {
		t.Fatalf("refused reset changed usage %+v", got.Usage)
	}
	if n := len(mustEvents(t, s, rec.Key.ID)); n != 1 {
		t.Fatalf("refused reset recorded an event (%d events)", n)
	}
	if _, err := s.ResetUsage("missing", AdminMeta{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown key: %v", err)
	}
}

// Resetting a periodic key clears the current period row only; the lifetime
// row and earlier periods keep their counts, and the event keeps what was
// cleared.
func TestResetUsageClearsOnlyCurrentPeriod(t *testing.T) {
	s, clock := clockService(t, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))
	rec := mustCreate(t, s, CreateInput{Name: "daily", Enabled: true, TokenLimit: 1000, ResetPolicy: ResetDaily})
	id := rec.Key.ID
	if err := s.Commit(id, CommitInput{Outcome: OutcomeSuccess, InputTokens: 11, OutputTokens: 1, Credits: 2}); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(24 * time.Hour)
	if err := s.Commit(id, CommitInput{Outcome: OutcomeSuccess, InputTokens: 20, OutputTokens: 5, Credits: 3}); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(id, CommitInput{Outcome: OutcomeFailed}); err != nil {
		t.Fatal(err)
	}
	lifeBefore, _ := s.loadUsage(id, PeriodLifetime)
	got, err := s.ResetUsage(id, AdminMeta{IP: "192.0.2.1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage.Period != "2026-12-09" || got.Usage.TotalTokens != 0 || got.Usage.RequestsTotal != 0 || got.Usage.Credits != 0 {
		t.Fatalf("current period not cleared %+v", got.Usage)
	}
	lifeAfter, _ := s.loadUsage(id, PeriodLifetime)
	if lifeAfter.TotalTokens != lifeBefore.TotalTokens || lifeAfter.RequestsTotal != lifeBefore.RequestsTotal ||
		lifeAfter.Credits != lifeBefore.Credits || lifeAfter.TotalTokens != 37 || lifeAfter.RequestsTotal != 3 {
		t.Fatalf("lifetime row changed: %+v -> %+v", lifeBefore, lifeAfter)
	}
	if day1, _ := s.loadUsage(id, "2026-12-08"); day1.TotalTokens != 12 || day1.RequestsTotal != 1 {
		t.Fatalf("earlier period changed %+v", day1)
	}
	ev := mustEvents(t, s, id)[0]
	if ev.Action != AdminActionReset || ev.IP != "192.0.2.1" {
		t.Fatalf("event %+v", ev)
	}
	for field, want := range map[string]float64{"tokensUsed": 25, "requestsCount": 2, "requestsSuccess": 1, "requestsFailed": 1, "inputTokens": 20, "outputTokens": 5, "creditsUsed": 3} {
		if changeOf[float64](t, ev, field, false) != want || changeOf[float64](t, ev, field, true) != 0 {
			t.Fatalf("reset %s change %s", field, ev.Changes[field].From)
		}
	}
	if life, err := s.LifetimeUsage(id); err != nil || life.TotalTokens != 37 {
		t.Fatalf("LifetimeUsage %+v %v", life, err)
	}
}

// Every admin write records an event; history is newest first, paged, keeps
// existing after rotate and delete, and never holds secret material.
func TestAdminEventsHistory(t *testing.T) {
	s := testService(t)
	g := mustGroup(t, s, "VIP", "m1", "m2")
	rec, secret, err := s.Create(CreateInput{Name: "hist", Enabled: true, TokenLimit: 100, ModelGroups: []string{g.ID}, By: AdminMeta{IP: "198.51.100.4"}})
	if err != nil {
		t.Fatal(err)
	}
	id := rec.Key.ID
	digests := []string{Digest(secret, s.pepper)}
	secrets := []string{secret}
	if _, err := s.Update(id, UpdateInput{Enabled: ptr(false), Reason: "paused"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Grant(id, GrantInput{Kind: GrantTokens, Amount: 5, OpID: "history-grant"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssignModelGroups([]string{id}, nil, []string{g.ID}, AdminMeta{}); !errors.Is(err, ErrWouldUnrestrict) {
		t.Fatalf("assign: %v", err)
	}
	extra := []string{"m3"}
	if _, err := s.Update(id, UpdateInput{ExtraModels: &extra}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssignModelGroups([]string{id}, nil, []string{g.ID}, AdminMeta{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		_, sec, err := s.Rotate(id, AdminMeta{})
		if err != nil {
			t.Fatal(err)
		}
		secrets = append(secrets, sec)
		digests = append(digests, Digest(sec, s.pepper))
	}
	if err := s.Delete(id, AdminMeta{IP: "198.51.100.9"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(id, AdminMeta{}); err != nil {
		t.Fatalf("second delete: %v", err)
	}

	events := mustEvents(t, s, id)
	var actions []string
	for _, ev := range events {
		actions = append(actions, ev.Action)
	}
	want := "delete,rotate,rotate,update,update,grant,update,create"
	if strings.Join(actions, ",") != want {
		t.Fatalf("actions %s", strings.Join(actions, ","))
	}
	for i := 1; i < len(events); i++ {
		if events[i].ID >= events[i-1].ID {
			t.Fatalf("not newest first: %d then %d", events[i-1].ID, events[i].ID)
		}
	}
	if del := events[0]; changeOf[string](t, del, "name", false) != "hist" || string(del.Changes["name"].To) != "null" || del.IP != "198.51.100.9" {
		t.Fatalf("delete event %+v", del)
	}
	if len(events[1].Changes) != 0 {
		t.Fatalf("rotate recorded changes %+v", events[1].Changes)
	}
	if assign := events[3]; changeFields(assign) != "allowedModels,modelGroups" {
		t.Fatalf("assign event %q", changeFields(assign))
	} else if got := changeOf[[]string](t, assign, "modelGroups", true); len(got) != 0 {
		t.Fatalf("assign groups to %v", got)
	}
	if extraEv := events[4]; changeOf[[]string](t, extraEv, "extraModels", true)[0] != "m3" {
		t.Fatalf("extra models event %+v", extraEv.Changes)
	}
	toggle := events[6]
	if changeFields(toggle) != "enabled" || toggle.Reason != "paused" || changeOf[bool](t, toggle, "enabled", true) {
		t.Fatalf("toggle event %+v", toggle)
	}
	create := events[7]
	if create.IP != "198.51.100.4" || changeOf[int64](t, create, "tokenLimit", true) != 100 ||
		changeOf[string](t, create, "name", true) != "hist" || string(create.Changes["name"].From) != "null" ||
		changeOf[[]string](t, create, "modelGroups", true)[0] != g.ID {
		t.Fatalf("create event %+v", create)
	}

	// Paging walks the same list.
	var paged []int64
	var before int64
	for {
		page, more, err := s.ListAdminEvents(id, 3, before)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range page {
			paged = append(paged, ev.ID)
		}
		if !more {
			break
		}
		before = page[len(page)-1].ID
	}
	if len(paged) != len(events) || paged[0] != events[0].ID || paged[len(paged)-1] != events[len(events)-1].ID {
		t.Fatalf("paged %v", paged)
	}
	if page, more, _ := s.ListAdminEvents(id, 0, 0); len(page) != len(events) || more {
		t.Fatalf("default page %d more=%v", len(page), more)
	}
	if page, _, _ := s.ListAdminEvents("unknown", 10, 0); page == nil || len(page) != 0 {
		t.Fatalf("unknown key page %v", page)
	}

	rows, err := s.db.Query(`SELECT changes, reason, ip, actor, IFNULL(op_id,'') FROM api_key_admin_events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var changes, reason, ip, actor, op string
		if err := rows.Scan(&changes, &reason, &ip, &actor, &op); err != nil {
			t.Fatal(err)
		}
		row := changes + reason + ip + actor + op
		if actor != AdminActor || strings.Contains(row, "sk-") {
			t.Fatalf("event row %q", row)
		}
		for _, v := range append(append([]string{}, secrets...), digests...) {
			if strings.Contains(row, v) {
				t.Fatalf("event row holds secret material: %q", row)
			}
		}
	}
}

// A batch create records one create event per key.
func TestCreateBatchRecordsEachKey(t *testing.T) {
	s := testService(t)
	issued, err := s.CreateBatch(3, CreateInput{Name: "b", Enabled: true, RequestLimit: 4, By: AdminMeta{IP: "203.0.113.5"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range issued {
		events := mustEvents(t, s, item.Record.Key.ID)
		if len(events) != 1 || events[0].Action != AdminActionCreate || events[0].IP != "203.0.113.5" ||
			changeOf[string](t, events[0], "name", true) != item.Record.Key.Name {
			t.Fatalf("key %s events %+v", item.Record.Key.Name, events)
		}
	}
}

func TestListModeFilter(t *testing.T) {
	s := testService(t)
	mustCreate(t, s, CreateInput{Name: "fixed", Enabled: true, TokenLimit: 10})
	mustCreate(t, s, CreateInput{Name: "fixed-credits", Enabled: true, CreditLimit: 1})
	mustCreate(t, s, CreateInput{Name: "recurring", Enabled: true, RequestLimit: 3, ResetPolicy: ResetWeekly})
	mustCreate(t, s, CreateInput{Name: "unlimited", Enabled: true})
	mustCreate(t, s, CreateInput{Name: "unlimited-daily", Enabled: true, ResetPolicy: ResetDaily})
	for mode, want := range map[string]string{
		"fixed":     "fixed,fixed-credits",
		"recurring": "recurring",
		"unlimited": "unlimited,unlimited-daily",
	} {
		items, total, err := s.List(ListQuery{Mode: mode, Sort: "name"})
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range items {
			names = append(names, r.Key.Name)
		}
		if strings.Join(names, ",") != want || total != len(items) {
			t.Fatalf("mode %s: %v total=%d", mode, names, total)
		}
	}
	if _, total, _ := s.List(ListQuery{Mode: "fixed", Status: StatusDisabled}); total != 0 {
		t.Fatalf("mode combines with status: total=%d", total)
	}
}

// A name stored with surrounding spaces (older imports did not trim) still
// matches the name the client loaded, trimmed or not, so it can be renamed.
func TestUpdateExpectNameIgnoresSurroundingSpaces(t *testing.T) {
	s := testService(t)
	rec := mustCreate(t, s, CreateInput{Name: "Win", Enabled: true, TokenLimit: 10})
	if _, err := s.db.Exec(`UPDATE api_keys SET name=? WHERE id=?`, "Win ", rec.Key.ID); err != nil {
		t.Fatal(err)
	}
	for i, loaded := range []string{"Win ", "Win"} {
		name := []string{"Win 2", "Win 3"}[i]
		got, err := s.Update(rec.Key.ID, UpdateInput{Name: ptr(name), Expect: &UpdateExpect{Name: ptr(loaded)}})
		if err != nil || got.Key.Name != name {
			t.Fatalf("expect %q: %v %+v", loaded, err, got.Key)
		}
		if _, err := s.db.Exec(`UPDATE api_keys SET name=? WHERE id=?`, "Win ", rec.Key.ID); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.Update(rec.Key.ID, UpdateInput{Name: ptr("x"), Expect: &UpdateExpect{Name: ptr("Other")}})
	var conflict *ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("a different name must still conflict, got %v", err)
	}
}

// Changing the period does not reset anything by itself: returning to a
// period kind the key already used in the same period continues that period's
// counter. The admin UI warning describes exactly this.
func TestPolicyRoundTripContinuesThePeriodCounter(t *testing.T) {
	s, _ := clockService(t, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))
	rec := mustCreate(t, s, CreateInput{Name: "m", Enabled: true, TokenLimit: 500, ResetPolicy: ResetMonthly})
	id := rec.Key.ID
	if err := s.Commit(id, CommitInput{Outcome: OutcomeSuccess, InputTokens: 400}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(id, UpdateInput{ResetPolicy: ptr(ResetLifetime)}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Update(id, UpdateInput{ResetPolicy: ptr(ResetMonthly)})
	if err != nil || got.Usage.Period != "2026-12" || got.Usage.TotalTokens != 400 {
		t.Fatalf("round trip: %v %+v", err, got.Usage)
	}
	weekly, err := s.Update(id, UpdateInput{ResetPolicy: ptr(ResetWeekly)})
	if err != nil || weekly.Usage.TotalTokens != 0 {
		t.Fatalf("a period kind not used yet this period starts empty: %v %+v", err, weekly.Usage)
	}
}

// A bulk group assignment records the caller address on each key's event.
func TestAssignModelGroupsRecordsCallerIP(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	a := mustCreate(t, s, CreateInput{Name: "a", Enabled: true, AllowedModels: []string{"haiku"}})
	b := mustCreate(t, s, CreateInput{Name: "b", Enabled: true, AllowedModels: []string{"sonnet"}})
	if res, err := s.AssignModelGroups([]string{a.Key.ID, b.Key.ID}, []string{vip.ID}, nil, AdminMeta{IP: " 198.51.100.7 "}); err != nil || res.Updated != 2 {
		t.Fatalf("assign: %+v %v", res, err)
	}
	for _, id := range []string{a.Key.ID, b.Key.ID} {
		ev := mustEvents(t, s, id)[0]
		if ev.Action != AdminActionUpdate || ev.IP != "198.51.100.7" {
			t.Fatalf("key %s event %+v", id, ev)
		}
	}
}
