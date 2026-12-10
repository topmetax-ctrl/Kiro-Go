package apikey

import (
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kiro-go/billing"
)

// A database in the V6 shape (no price book table, no reservation, price
// version or one-hour cache columns) opens with the current code, gains every
// V7 column with its default, and keeps all of its rows. Opening it again is a
// no-op.
func TestMigrateV7FromV6Shape(t *testing.T) {
	path := t.TempDir() + "/apikeys.db"
	pepper := []byte("test-pepper-32-bytes-long!!!!!!")
	s, err := Open(path, pepper, Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	rec, _, err := s.Create(CreateInput{Name: "old", Enabled: true, CreditLimit: 5000})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Turn the fresh file into exactly what a V6 binary leaves behind.
	for _, q := range []string{
		`DROP TABLE price_books`,
		`ALTER TABLE api_key_usage DROP COLUMN credits_reserved`,
		`ALTER TABLE api_key_usage DROP COLUMN tokens_reserved`,
		`ALTER TABLE request_events DROP COLUMN price_version`,
		`ALTER TABLE request_events DROP COLUMN cache_write_1h_tokens`,
		`DELETE FROM schema_migrations WHERE version>=7`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("downgrade %q: %v", q, err)
		}
	}
	// A V6 binary writes rows with the V6 column set.
	if _, err := s.db.Exec(`UPDATE api_key_usage SET credits=12.5, total_tokens=300 WHERE key_id=?`, rec.Key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO request_events(request_id,key_id,ts,endpoint,client_model,status,input_tokens,output_tokens,total_tokens,credits,cache_read_tokens,cache_write_tokens)
		VALUES('v6-row',?,?,'claude','claude-opus-5','success',200,100,300,12.5,150,20)`, rec.Key.ID, time.Now().Unix()); err != nil {
		t.Fatalf("insert v6 event: %v", err)
	}
	for _, col := range []struct{ table, column string }{
		{"api_key_usage", "credits_reserved"}, {"request_events", "price_version"},
	} {
		if has, _ := columnExists(s.db, col.table, col.column); has {
			t.Fatalf("downgrade left %s.%s", col.table, col.column)
		}
	}
	_ = s.Close()

	for round := 1; round <= 2; round++ {
		s, err = Open(path, pepper, Options{})
		if err != nil {
			t.Fatalf("open round %d: %v", round, err)
		}
		var v int
		if err := s.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v); err != nil || v != schemaVersion {
			t.Fatalf("round %d: schema version %d err=%v", round, v, err)
		}
		for _, col := range []struct{ table, column string }{
			{"api_key_usage", "credits_reserved"}, {"api_key_usage", "tokens_reserved"},
			{"request_events", "price_version"}, {"request_events", "cache_write_1h_tokens"},
			{"price_books", "body"},
		} {
			if has, err := columnExists(s.db, col.table, col.column); err != nil || !has {
				t.Fatalf("round %d: missing %s.%s (err=%v)", round, col.table, col.column, err)
			}
		}
		got, err := s.Get(rec.Key.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Usage.Credits != 12.5 || got.Usage.TotalTokens != 300 || got.Usage.CreditsReserved != 0 || got.Usage.TokensReserved != 0 {
			t.Fatalf("round %d: usage after migrate %+v", round, got.Usage)
		}
		var pv, cw1 sql.NullInt64
		var credits float64
		if err := s.db.QueryRow(`SELECT credits, price_version, cache_write_1h_tokens FROM request_events WHERE request_id='v6-row'`).
			Scan(&credits, &pv, &cw1); err != nil {
			t.Fatalf("round %d: read old event: %v", round, err)
		}
		if credits != 12.5 || pv.Valid || cw1.Valid {
			t.Fatalf("round %d: old event credits=%v price_version=%v cache_write_1h=%v", round, credits, pv, cw1)
		}
		if round == 1 {
			if _, err := s.SavePriceBook(billing.Default(), "system", "initial price book"); err != nil {
				t.Fatalf("save after migrate: %v", err)
			}
		} else if vs, err := s.PriceBookVersions(0); err != nil || len(vs) != 1 {
			t.Fatalf("price book did not survive reopen: %v %+v", err, vs)
		}
		_ = s.Close()
	}
}

func TestPriceBookSaveLoadAndVersions(t *testing.T) {
	s := testService(t)
	if _, ok, err := s.ActivePriceBook(); err != nil || ok {
		t.Fatalf("empty store: ok=%v err=%v", ok, err)
	}
	if vs, err := s.PriceBookVersions(10); err != nil || len(vs) != 0 || vs == nil {
		t.Fatalf("empty versions must be an empty list: %v %#v", err, vs)
	}

	first, err := s.SavePriceBook(billing.Default(), "system", "initial price book")
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if first.Version != 1 || first.UpdatedAt.IsZero() || first.Published {
		t.Fatalf("first save: version=%d updatedAt=%v published=%v", first.Version, first.UpdatedAt, first.Published)
	}

	edited := billing.Default()
	edited.Published = true
	edited.Version = 999 // ignored: the store assigns versions
	edited.Models = append(edited.Models, billing.ModelPrice{Model: " gpt-6 ", Multiplier: 3, Visible: true})
	second, err := s.SavePriceBook(edited, " admin ", " publish ")
	if err != nil {
		t.Fatalf("save edited: %v", err)
	}
	if second.Version != 2 || !second.Published {
		t.Fatalf("second save: %+v", second)
	}

	active, ok, err := s.ActivePriceBook()
	if err != nil || !ok || active.Version != 2 || !active.Published || len(active.Models) != len(edited.Models) {
		t.Fatalf("active: ok=%v err=%v version=%d models=%d", ok, err, active.Version, len(active.Models))
	}
	if _, found := active.Lookup("gpt-6"); !found {
		t.Fatal("the saved book must be normalized and indexed")
	}
	if !active.UpdatedAt.Equal(second.UpdatedAt) {
		t.Fatalf("updatedAt round trip: %v vs %v", active.UpdatedAt, second.UpdatedAt)
	}

	vs, err := s.PriceBookVersions(10)
	if err != nil || len(vs) != 2 {
		t.Fatalf("versions: %v %+v", err, vs)
	}
	if vs[0].Version != 2 || vs[1].Version != 1 {
		t.Fatalf("versions must be newest first: %+v", vs)
	}
	if vs[0].Author != "admin" || vs[0].Note != "publish" || !vs[0].Published || vs[0].Models != len(edited.Models) {
		t.Fatalf("newest meta: %+v", vs[0])
	}
	if vs[1].Author != "system" || vs[1].Published || vs[1].Models != len(billing.Default().Models) || vs[1].CreatedAt.IsZero() {
		t.Fatalf("oldest meta: %+v", vs[1])
	}
	if vs, err := s.PriceBookVersions(1); err != nil || len(vs) != 1 || vs[0].Version != 2 {
		t.Fatalf("limit: %v %+v", err, vs)
	}

	old, err := s.PriceBookVersion(1)
	if err != nil || old.Version != 1 || old.Published || len(old.Models) != len(billing.Default().Models) {
		t.Fatalf("version 1: %v %+v", err, old)
	}
	if _, err := s.PriceBookVersion(42); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing version: %v", err)
	}
}

func TestPriceBookSaveRejectsInvalidBook(t *testing.T) {
	s := testService(t)
	bad := billing.Default()
	bad.Models[0].Multiplier = 0
	_, err := s.SavePriceBook(bad, "admin", "")
	var ve *billing.ValidationError
	if !errors.As(err, &ve) || len(ve.Fields) == 0 || ve.Fields[0].Field != "models[0].multiplier" {
		t.Fatalf("want a validation error on models[0].multiplier, got %v", err)
	}
	_, err = s.SavePriceBook(billing.Default(), "admin", strings.Repeat("n", MaxPriceBookNote+1))
	if !errors.As(err, &ve) || ve.Fields[0].Field != "note" {
		t.Fatalf("want a validation error on note, got %v", err)
	}
	if _, ok, err := s.ActivePriceBook(); err != nil || ok {
		t.Fatalf("a rejected book must not be stored: ok=%v err=%v", ok, err)
	}
}

func strictKey(t *testing.T, s *Service, creditLimit float64, tokenLimit int64, policy string) Record {
	t.Helper()
	rec, _, err := s.Create(CreateInput{
		Name: "strict", Enabled: true, CreditLimit: creditLimit, TokenLimit: tokenLimit,
		ResetPolicy: policy, EnforcementMode: EnforceStrict,
	})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func usageRows(t *testing.T, s *Service, id string) (period, lifetime Usage) {
	t.Helper()
	rec, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	life, err := s.loadUsage(id, PeriodLifetime)
	if err != nil {
		t.Fatal(err)
	}
	return rec.Usage, life
}

func TestReserveHoldsAndMirrorsAndRefuses(t *testing.T) {
	s := testService(t)
	rec := strictKey(t, s, 1000, 0, ResetMonthly)

	if _, err := s.Reserve(rec.Key.ID, Reservation{}, 400, 0); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	p, l := usageRows(t, s, rec.Key.ID)
	if p.Period == PeriodLifetime {
		t.Fatalf("monthly key must read its period row, got %q", p.Period)
	}
	if p.CreditsReserved != 400 || l.CreditsReserved != 400 {
		t.Fatalf("reserved period=%v lifetime=%v, want 400 on both", p.CreditsReserved, l.CreditsReserved)
	}

	_, err := s.Reserve(rec.Key.ID, Reservation{}, 700, 0)
	var iq *InsufficientQuotaError
	if !errors.As(err, &iq) || iq.Kind != "credits" || iq.Needed != 700 || iq.Remaining != 600 {
		t.Fatalf("want insufficient credits 700/600, got %v", err)
	}
	if got := ClassifyPublicError(429, "rate_limit_error", err.Error()); got != ErrorInsufficientQuota {
		t.Fatalf("message %q classified as %s", err.Error(), got)
	}
	if p, _ := usageRows(t, s, rec.Key.ID); p.CreditsReserved != 400 {
		t.Fatalf("a refused reservation must hold nothing: %v", p.CreditsReserved)
	}

	// A limit that is not set does not reserve or refuse.
	if _, err := s.Reserve(rec.Key.ID, Reservation{}, 0, 1_000_000); err != nil {
		t.Fatalf("token reservation without a token limit: %v", err)
	}
	if p, _ := usageRows(t, s, rec.Key.ID); p.TokensReserved != 0 {
		t.Fatalf("tokens reserved without a limit: %d", p.TokensReserved)
	}

	// Fill the rest; a used-up balance answers with the credit quota error.
	if _, err := s.Reserve(rec.Key.ID, Reservation{}, 600, 0); err != nil {
		t.Fatalf("reserve to the limit: %v", err)
	}
	var ae *AuthError
	if _, err := s.Reserve(rec.Key.ID, Reservation{}, 1, 0); !errors.As(err, &ae) || ae.Machine != "credit_quota_exceeded" {
		t.Fatalf("want credit_quota_exceeded, got %v", err)
	}
}

func TestReserveTokens(t *testing.T) {
	s := testService(t)
	rec := strictKey(t, s, 0, 500, ResetLifetime)
	if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 100}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Reserve(rec.Key.ID, Reservation{}, 50, 600)
	var iq *InsufficientQuotaError
	if !errors.As(err, &iq) || iq.Kind != "tokens" || iq.Needed != 600 || iq.Remaining != 400 {
		t.Fatalf("want insufficient tokens 600/400, got %v", err)
	}
	if _, err := s.Reserve(rec.Key.ID, Reservation{}, 50, 400); err != nil {
		t.Fatalf("reserve within the token limit: %v", err)
	}
	p, _ := usageRows(t, s, rec.Key.ID)
	if p.TokensReserved != 400 || p.CreditsReserved != 0 {
		t.Fatalf("lifetime key reserved tokens=%d credits=%v", p.TokensReserved, p.CreditsReserved)
	}
}

// Commit releases exactly what was reserved whatever the outcome, on both the
// period and lifetime rows, and charges the credits it is given except for a
// rejected admission.
func TestCommitReleasesReservationForEveryOutcome(t *testing.T) {
	for _, outcome := range []string{OutcomeSuccess, OutcomeFailed, OutcomeCancelled, OutcomeRejected} {
		t.Run(outcome, func(t *testing.T) {
			s := testService(t)
			rec := strictKey(t, s, 10_000, 100_000, ResetDaily)
			held, err := s.Reserve(rec.Key.ID, Reservation{}, 3000, 40_000)
			if err != nil {
				t.Fatal(err)
			}
			if held.Credits != 3000 || held.Tokens != 40_000 || held.Period == "" {
				t.Fatalf("held %+v", held)
			}
			err = s.Commit(rec.Key.ID, CommitInput{
				Outcome: outcome, InputTokens: 900, OutputTokens: 100, Credits: 1234,
				Reservation: held, PriceVersion: 3,
				CacheWriteTokens: i64(50), CacheWrite1hTokens: i64(20),
			})
			if err != nil {
				t.Fatal(err)
			}
			p, l := usageRows(t, s, rec.Key.ID)
			for name, u := range map[string]Usage{"period": p, "lifetime": l} {
				if u.CreditsReserved != 0 || u.TokensReserved != 0 {
					t.Fatalf("%s row kept a reservation: credits=%v tokens=%d", name, u.CreditsReserved, u.TokensReserved)
				}
				wantCredits := 1234.0
				if outcome == OutcomeRejected {
					wantCredits = 0
				}
				if u.Credits != wantCredits {
					t.Fatalf("%s credits=%v want %v", name, u.Credits, wantCredits)
				}
			}
			var pv, cw1 sql.NullInt64
			if err := s.db.QueryRow(`SELECT price_version, cache_write_1h_tokens FROM request_events WHERE key_id=?`, rec.Key.ID).Scan(&pv, &cw1); err != nil {
				t.Fatal(err)
			}
			if outcome == OutcomeRejected {
				if pv.Valid || cw1.Valid {
					t.Fatalf("rejected row stored price_version=%v cache_write_1h=%v", pv, cw1)
				}
				return
			}
			if !pv.Valid || pv.Int64 != 3 || !cw1.Valid || cw1.Int64 != 20 {
				t.Fatalf("row price_version=%v cache_write_1h=%v", pv, cw1)
			}
		})
	}
}

func TestCommitStoresNullPriceVersionWhenUnpriced(t *testing.T) {
	s := testService(t)
	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 5}); err != nil {
		t.Fatal(err)
	}
	var pv, cw1 sql.NullInt64
	if err := s.db.QueryRow(`SELECT price_version, cache_write_1h_tokens FROM request_events WHERE key_id=?`, rec.Key.ID).Scan(&pv, &cw1); err != nil {
		t.Fatal(err)
	}
	if pv.Valid || cw1.Valid {
		t.Fatalf("unpriced row price_version=%v cache_write_1h=%v, want NULL", pv, cw1)
	}
}

// Concurrent reservations never hold more than the limit: the conditional
// UPDATE is the only admission gate.
func TestReserveConcurrentNeverExceedsLimit(t *testing.T) {
	s := testService(t)
	rec := strictKey(t, s, 1000, 0, ResetWeekly)
	const n = 50
	var ok, refused int64
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			switch _, err := s.Reserve(rec.Key.ID, Reservation{}, 100, 0); {
			case err == nil:
				atomic.AddInt64(&ok, 1)
			default:
				var iq *InsufficientQuotaError
				var ae *AuthError
				if !errors.As(err, &iq) && !errors.As(err, &ae) {
					t.Errorf("unexpected error: %v", err)
				}
				atomic.AddInt64(&refused, 1)
			}
		}()
	}
	wg.Wait()
	if ok != 10 || refused != n-10 {
		t.Fatalf("admitted %d refused %d, want 10/%d", ok, refused, n-10)
	}
	p, l := usageRows(t, s, rec.Key.ID)
	if p.CreditsReserved != 1000 || l.CreditsReserved != 1000 {
		t.Fatalf("reserved period=%v lifetime=%v, want 1000", p.CreditsReserved, l.CreditsReserved)
	}
}

// A strict key whose balance is fully held by in-flight requests is refused at
// authentication; a soft key with the same figures is not.
func TestAuthenticateStrictCountsReservations(t *testing.T) {
	s := testService(t)
	strict, strictSecret, err := s.Create(CreateInput{Name: "s", Enabled: true, CreditLimit: 100, EnforcementMode: EnforceStrict})
	if err != nil {
		t.Fatal(err)
	}
	soft, softSecret, err := s.Create(CreateInput{Name: "f", Enabled: true, CreditLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reserve(strict.Key.ID, Reservation{}, 100, 0); err != nil {
		t.Fatal(err)
	}
	var ae *AuthError
	if _, _, err := s.Admit(strictSecret); !errors.As(err, &ae) || ae.Machine != "credit_quota_exceeded" {
		t.Fatalf("strict key with a fully reserved balance: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE api_key_usage SET credits_reserved=100 WHERE key_id=?`, soft.Key.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Admit(softSecret); err != nil {
		t.Fatalf("soft key must ignore reservations: %v", err)
	}
}

func TestOpenClearsCreditAndTokenReservations(t *testing.T) {
	path := t.TempDir() + "/apikeys.db"
	pepper := []byte("test-pepper-32-bytes-long!!!!!!")
	s, err := Open(path, pepper, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec := strictKey(t, s, 1000, 1000, ResetLifetime)
	if _, err := s.Reserve(rec.Key.ID, Reservation{}, 300, 300); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s, err = Open(path, pepper, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Get(rec.Key.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage.CreditsReserved != 0 || got.Usage.TokensReserved != 0 {
		t.Fatalf("reservations survived a restart: %+v", got.Usage)
	}
}

func TestPricingErrorCodesClassify(t *testing.T) {
	for _, code := range []string{ErrorModelNotPriced, ErrorInsufficientQuota} {
		if !KnownErrorCode(code) {
			t.Fatalf("%s must be a known public error code", code)
		}
	}
	// The model name may contain words other cases look for.
	for _, model := range []string{"claude-opus-5", "disabled-expired-model"} {
		msg := ModelNotPricedMessage(model)
		if got := ClassifyPublicError(403, "permission_error", msg); got != ErrorModelNotPriced {
			t.Fatalf("%q classified as %s", msg, got)
		}
	}
	want := `Model "gpt-6" has no price yet, so this credit-limited key cannot use it. Ask the administrator to add it to the price list.`
	if got := ModelNotPricedMessage(" gpt-6 "); got != want {
		t.Fatalf("message %q", got)
	}
	if got := InsufficientQuotaMessage("credits", 5000, 1200); got != "This request may cost up to 5000 credits but the key has 1200 left." {
		t.Fatalf("message %q", got)
	}
	if got := ClassifyPublicError(429, "rate_limit_error", InsufficientQuotaMessage("tokens", 9, 0)); got != ErrorInsufficientQuota {
		t.Fatalf("tokens message classified as %s", got)
	}
	if TokenCreditEnforcementFor(EnforceStrict) != EnforceStrict || TokenCreditEnforcementFor("") != EnforceSoft {
		t.Fatal("enforcement label")
	}
}

// A negative amount is a caller bug, not a request to reserve nothing: it is
// refused before anything is held.
func TestReserveRefusesNegativeAmount(t *testing.T) {
	s := testService(t)
	rec := strictKey(t, s, 1000, 1000, ResetMonthly)
	for _, amt := range []struct{ credits, tokens int64 }{{-1, 0}, {0, -1}} {
		if _, err := s.Reserve(rec.Key.ID, Reservation{}, amt.credits, amt.tokens); !errors.Is(err, ErrNegativeReservation) {
			t.Fatalf("Reserve(%d, %d) = %v, want ErrNegativeReservation", amt.credits, amt.tokens, err)
		}
	}
	if p, _ := usageRows(t, s, rec.Key.ID); p.CreditsReserved != 0 || p.TokensReserved != 0 {
		t.Fatalf("a refused reservation held credits=%v tokens=%d", p.CreditsReserved, p.TokensReserved)
	}
}

// The fallback loader skips a newest version whose body no longer decodes and
// returns the newest one that does; with nothing decodable it reports so.
func TestNewestDecodablePriceBookSkipsUnreadableVersions(t *testing.T) {
	s := testService(t)
	if _, ok, err := s.NewestDecodablePriceBook(); ok || err != nil {
		t.Fatalf("empty store: ok=%v err=%v", ok, err)
	}
	saved, err := s.SavePriceBook(billing.Default(), "admin", "good")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO price_books(created_at,author,note,body) VALUES(?,?,?,?)`,
		time.Now().Unix(), "admin", "broken", `{"models":`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ActivePriceBook(); err == nil {
		t.Fatal("the unreadable newest version must fail the active load")
	}
	got, ok, err := s.NewestDecodablePriceBook()
	if err != nil || !ok || got.Version != saved.Version {
		t.Fatalf("got version %d ok=%v err=%v, want %d", got.Version, ok, err, saved.Version)
	}
	if _, err := s.db.Exec(`UPDATE price_books SET body='not json'`); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.NewestDecodablePriceBook(); ok || err != nil {
		t.Fatalf("nothing decodable: ok=%v err=%v", ok, err)
	}
}
