package apikey

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// After the first import, config.json keys are never copied again: a key the
// administrator deleted must not come back from the config mirror on restart.
func TestImportLegacyRunsOnlyOnce(t *testing.T) {
	s := testService(t)
	entries := []LegacyKey{{ID: "legacy-1", Name: "legacy", Key: "sk-legacy-plain", Enabled: true, CreatedAt: 1000, TokenLimit: 50, TokensUsed: 10}}
	r1, err := s.ImportLegacy(entries)
	if err != nil || r1.Imported != 1 {
		t.Fatalf("first import %+v err=%v", r1, err)
	}
	if err := s.Delete("legacy-1", AdminMeta{}); err != nil {
		t.Fatal(err)
	}
	r2, err := s.ImportLegacy(entries)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Imported != 0 {
		t.Fatalf("second import brought keys back: %+v", r2)
	}
	if _, err := s.Lookup("sk-legacy-plain"); err == nil {
		t.Fatal("deleted legacy key authenticates again after a re-import")
	}
	if _, err := s.Authenticate("sk-legacy-plain"); err == nil {
		t.Fatal("deleted legacy key passes Authenticate")
	}
}

// A request admitted just before a daily reset settles on the row it was
// admitted on. Its settlement, whatever the outcome, must not free a slot that
// a request of the next day holds, and its usage counts against the old day.
func TestReservationSettlesOnItsAdmissionPeriod(t *testing.T) {
	for _, outcome := range []string{OutcomeSuccess, OutcomeRejected} {
		t.Run(outcome, func(t *testing.T) {
			ResetObservabilityForTest()
			t.Cleanup(ResetObservabilityForTest)
			clock := time.Date(2026, 12, 8, 23, 59, 59, 0, time.UTC)
			s, err := Open(filepath.Join(t.TempDir(), "k.db"), []byte("test-pepper-32-bytes-long!!!!!!"), Options{Now: func() time.Time { return clock }})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			rec, secret, err := s.Create(CreateInput{Name: "d", Enabled: true, RequestLimit: 2, ResetPolicy: ResetDaily})
			if err != nil {
				t.Fatal(err)
			}
			id := rec.Key.ID

			_, heldA, err := s.Admit(secret)
			if err != nil {
				t.Fatal(err)
			}
			if heldA.Period != "2026-12-08" || !heldA.Request {
				t.Fatalf("day A reservation %+v", heldA)
			}
			clock = clock.Add(2 * time.Second)
			var heldB []Reservation
			for i := 0; i < 2; i++ {
				_, h, err := s.Admit(secret)
				if err != nil {
					t.Fatalf("day B admission %d: %v", i, err)
				}
				heldB = append(heldB, h)
			}
			if _, _, err := s.Admit(secret); err == nil {
				t.Fatal("third day B admission with a limit of 2")
			}

			if err := s.Commit(id, CommitInput{Reservation: heldA, Outcome: outcome, InputTokens: 10, StatusCode: 200}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.Admit(secret); err == nil {
				t.Fatal("settling the day A request freed a day B slot")
			}
			a, err := s.loadUsage(id, "2026-12-08")
			if err != nil {
				t.Fatal(err)
			}
			if a.RequestsReserved != 0 {
				t.Fatalf("day A slot not released: %+v", a)
			}
			wantA := int64(1)
			if outcome == OutcomeRejected {
				wantA = 0
			}
			if a.RequestsTotal != wantA || a.TotalTokens != 10*wantA {
				t.Fatalf("day A usage %+v, want %d request(s)", a, wantA)
			}
			b, err := s.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			if b.Usage.Period != "2026-12-09" || b.Usage.RequestsReserved != 2 || b.Usage.RequestsTotal != 0 || b.Usage.TotalTokens != 0 {
				t.Fatalf("day B row changed by a day A settlement: %+v", b.Usage)
			}

			for _, h := range heldB {
				if err := s.Commit(id, CommitInput{Reservation: h, Outcome: OutcomeSuccess, StatusCode: 200}); err != nil {
					t.Fatal(err)
				}
			}
			b, _ = s.Get(id)
			life, _ := s.loadUsage(id, PeriodLifetime)
			if b.Usage.RequestsReserved != 0 || b.Usage.RequestsTotal != 2 || life.RequestsReserved != 0 {
				t.Fatalf("day B %+v lifetime %+v", b.Usage, life)
			}
			if ReservationsActive() != 0 {
				t.Fatalf("reservation gauge %d", ReservationsActive())
			}
		})
	}
}

// Resetting a period's usage clears what was consumed but not what in-flight
// requests hold; each request releases its own share when it settles.
func TestResetUsageKeepsInFlightReservations(t *testing.T) {
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "r", Enabled: true, RequestLimit: 1, CreditLimit: 1000, EnforcementMode: EnforceStrict, ResetPolicy: ResetMonthly})
	if err != nil {
		t.Fatal(err)
	}
	id := rec.Key.ID
	_, held, err := s.Admit(secret)
	if err != nil {
		t.Fatal(err)
	}
	if held, err = s.Reserve(id, held, 400, 0); err != nil {
		t.Fatal(err)
	}
	got, err := s.ResetUsage(id, AdminMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage.RequestsReserved != 1 || got.Usage.CreditsReserved != 400 {
		t.Fatalf("reset dropped in-flight reservations: %+v", got.Usage)
	}
	if _, _, err := s.Admit(secret); err == nil {
		t.Fatal("reset freed the slot of a request still in flight")
	}
	if err := s.Commit(id, CommitInput{Reservation: held, Outcome: OutcomeSuccess, Credits: 120}); err != nil {
		t.Fatal(err)
	}
	p, l := usageRows(t, s, id)
	for name, u := range map[string]Usage{"period": p, "lifetime": l} {
		if u.RequestsReserved != 0 || u.CreditsReserved != 0 || u.Credits != 120 || u.RequestsTotal != 1 {
			t.Fatalf("%s after settle %+v", name, u)
		}
	}
}

// A request admitted while the key had no request limit holds no slot, so
// settling it after the limit was raised must not free a slot that a later
// request took.
func TestRaisingRequestLimitMidFlightReleasesOnlyHeldSlots(t *testing.T) {
	ResetObservabilityForTest()
	t.Cleanup(ResetObservabilityForTest)
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "u", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	id := rec.Key.ID
	_, unlimited, err := s.Admit(secret)
	if err != nil {
		t.Fatal(err)
	}
	if unlimited.Request {
		t.Fatalf("a key without a request limit took a slot: %+v", unlimited)
	}
	limit := int64(5)
	if _, err := s.Update(id, UpdateInput{RequestLimit: &limit}); err != nil {
		t.Fatal(err)
	}
	_, limited, err := s.Admit(secret)
	if err != nil {
		t.Fatal(err)
	}
	if !limited.Request {
		t.Fatalf("a limited key took no slot: %+v", limited)
	}
	if err := s.Commit(id, CommitInput{Reservation: unlimited, Outcome: OutcomeSuccess}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(id)
	if got.Usage.RequestsReserved != 1 || ReservationsActive() != 1 {
		t.Fatalf("unlimited settle freed another slot: reserved=%d gauge=%d", got.Usage.RequestsReserved, ReservationsActive())
	}
	if err := s.Commit(id, CommitInput{Reservation: limited, Outcome: OutcomeSuccess}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get(id)
	if got.Usage.RequestsReserved != 0 || got.Usage.RequestsTotal != 2 || ReservationsActive() != 0 {
		t.Fatalf("after both settle reserved=%d total=%d gauge=%d", got.Usage.RequestsReserved, got.Usage.RequestsTotal, ReservationsActive())
	}
}

// When the ledger cannot be written even on the retry, the charge is lost and
// counted in store health, but the reservation is still released so the key
// keeps its quota.
func TestCommitReleasesReservationWhenLedgerFails(t *testing.T) {
	ResetObservabilityForTest()
	t.Cleanup(ResetObservabilityForTest)
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{
		Name: "l", Enabled: true, RequestLimit: 3, CreditLimit: 1000,
		ResetPolicy: ResetDaily, EnforcementMode: EnforceStrict,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := rec.Key.ID
	_, held, err := s.Admit(secret)
	if err != nil {
		t.Fatal(err)
	}
	if held, err = s.Reserve(id, held, 500, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER refuse_settlement BEFORE UPDATE OF last_used_at ON api_keys
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	err = s.Commit(id, CommitInput{Reservation: held, Outcome: OutcomeSuccess, InputTokens: 10, Credits: 50})
	if err == nil {
		t.Fatal("commit succeeded with an unwritable ledger")
	}
	var he *HistoryError
	if errors.As(err, &he) {
		t.Fatalf("a ledger failure reported as a history failure: %v", err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER refuse_settlement`); err != nil {
		t.Fatal(err)
	}
	p, l := usageRows(t, s, id)
	for name, u := range map[string]Usage{"period": p, "lifetime": l} {
		if u.RequestsReserved != 0 || u.CreditsReserved != 0 {
			t.Fatalf("%s row kept the reservation: %+v", name, u)
		}
		if u.RequestsTotal != 0 || u.Credits != 0 {
			t.Fatalf("%s row recorded a failed settlement: %+v", name, u)
		}
	}
	if ReservationsActive() != 0 {
		t.Fatalf("reservation gauge %d", ReservationsActive())
	}
	if h := StoreHealthSnapshot(); h.UsageErrors < 1 || h.Status == StoreStatusOK {
		t.Fatalf("store health %+v", h)
	}
	if EventPersistErrors() < 1 {
		t.Fatal("lost settlement not counted")
	}
}

// A settlement for a key that cannot be read records nothing, but it still
// frees what the request holds.
func TestCommitReleasesReservationWhenKeyCannotBeRead(t *testing.T) {
	ResetObservabilityForTest()
	t.Cleanup(ResetObservabilityForTest)
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "g", Enabled: true, RequestLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, held, err := s.Admit(secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE api_keys RENAME TO api_keys_unreadable`); err != nil {
		t.Fatal(err)
	}
	commitErr := s.Commit(rec.Key.ID, CommitInput{Reservation: held, Outcome: OutcomeSuccess})
	if _, err := s.db.Exec(`ALTER TABLE api_keys_unreadable RENAME TO api_keys`); err != nil {
		t.Fatal(err)
	}
	if commitErr == nil {
		t.Fatal("commit succeeded without the key")
	}
	got, err := s.Get(rec.Key.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage.RequestsReserved != 0 || ReservationsActive() != 0 {
		t.Fatalf("slot still held: reserved=%d gauge=%d", got.Usage.RequestsReserved, ReservationsActive())
	}
	if _, _, err := s.Admit(secret); err != nil {
		t.Fatalf("slot not usable again: %v", err)
	}
}
