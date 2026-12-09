package apikey

import (
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testService(t *testing.T) *Service {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "apikeys.db"), []byte("test-pepper-32-bytes-long!!!!!!"), Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestCreateLookupRotateDelete(t *testing.T) {
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "alpha", Enabled: true, TokenLimit: 1000})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if secret == "" || rec.Key.ID == "" {
		t.Fatalf("missing secret or id")
	}
	got, err := s.Lookup(secret)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if got.Key.ID != rec.Key.ID {
		t.Fatalf("id mismatch")
	}
	if got.Masked() == secret {
		t.Fatalf("masked leaked plaintext")
	}

	rotated, newSecret, err := s.Rotate(rec.Key.ID, AdminMeta{})
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if rotated.Key.ID != rec.Key.ID {
		t.Fatalf("rotate must keep id")
	}
	if _, err := s.Lookup(secret); err == nil {
		t.Fatalf("old secret must fail")
	}
	if _, err := s.Lookup(newSecret); err != nil {
		t.Fatalf("new secret: %v", err)
	}

	if err := s.Delete(rec.Key.ID, AdminMeta{}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.Get(rec.Key.ID); err != ErrNotFound {
		t.Fatalf("expected not found, got %v", err)
	}
}

func TestRestartPreservesKeysEventsAndReservedZero(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "apikeys.db")
	pepper := []byte("test-pepper-32-bytes-long!!!!!!")
	s1, err := Open(path, pepper, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec, secret, err := s1.Create(CreateInput{Name: "persist", Enabled: true, RequestLimit: 4})
	if err != nil {
		t.Fatal(err)
	}
	_, held, err := s1.Admit(secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Commit(rec.Key.ID, CommitInput{Reservation: held, Outcome: OutcomeSuccess, Endpoint: "openai", RequestID: "keep", StatusCode: 200, InputTokens: 7}); err != nil {
		t.Fatal(err)
	}
	_ = s1.Close()

	s2, err := Open(path, pepper, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	got, err := s2.Lookup(secret)
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage.RequestsReserved != 0 {
		t.Fatalf("reserved leaked across restart: %d", got.Usage.RequestsReserved)
	}
	page, err := s2.ListEvents(got.Key.ID, EventQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range page.Items {
		if ev.RequestID == "keep" && ev.InputTokens == 7 {
			found = true
		}
	}
	if !found {
		t.Fatalf("event missing after restart: %+v", page.Items)
	}
	if UnsettledReservations() != 0 {
		t.Fatalf("unsettled %d", UnsettledReservations())
	}
}

func TestImportLegacyIdempotent(t *testing.T) {
	s := testService(t)
	entries := []LegacyKey{{
		ID: "keep-me", Name: "legacy", Key: "sk-legacy-plain", Enabled: true,
		CreatedAt: 1000, TokenLimit: 50, TokensUsed: 10, CreditsUsed: 1.5, RequestsCount: 3,
	}}
	r1, err := s.ImportLegacy(entries)
	if err != nil {
		t.Fatalf("import1: %v", err)
	}
	if r1.Imported != 1 {
		t.Fatalf("imported %d", r1.Imported)
	}
	r2, err := s.ImportLegacy(entries)
	if err != nil {
		t.Fatalf("import2: %v", err)
	}
	if r2 != (ImportResult{}) {
		t.Fatalf("second import must do nothing: %+v", r2)
	}
	got, err := s.Lookup("sk-legacy-plain")
	if err != nil {
		t.Fatalf("lookup migrated: %v", err)
	}
	if got.Key.ID != "keep-me" || got.Usage.TotalTokens != 10 || got.Usage.Credits != 1.5 || got.Usage.RequestsTotal != 3 {
		t.Fatalf("retained fields: %+v %+v", got.Key, got.Usage)
	}
}

func TestQuotaRequestReservation(t *testing.T) {
	s := testService(t)
	_, secret, err := s.Create(CreateInput{Name: "q", Enabled: true, RequestLimit: 2})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, _, err := s.Admit(secret); err != nil {
		t.Fatalf("auth1: %v", err)
	}
	if _, _, err := s.Admit(secret); err != nil {
		t.Fatalf("auth2: %v", err)
	}
	if _, _, err := s.Admit(secret); err == nil {
		t.Fatalf("expected request quota on third")
	} else if ae, ok := err.(*AuthError); !ok || ae.Message != "request limit exceeded" {
		t.Fatalf("want request limit error, got %v", err)
	}
}

func TestQuotaTokenSoftAndCommit(t *testing.T) {
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "t", Enabled: true, TokenLimit: 100})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, _, err := s.Admit(secret); err != nil {
		t.Fatalf("auth: %v", err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 60, OutputTokens: 50, Endpoint: "openai"}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	got, err := s.Get(rec.Key.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Usage.TotalTokens != 110 || got.Usage.RequestsSuccess != 1 {
		t.Fatalf("usage %+v", got.Usage)
	}
	if _, _, err := s.Admit(secret); err == nil {
		t.Fatalf("expected token limit after commit")
	}
}

func TestDisabledAndExpired(t *testing.T) {
	s := testService(t)
	exp := s.now().Add(-time.Hour)
	_, secret, err := s.Create(CreateInput{Name: "x", Enabled: false})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.Authenticate(secret); err == nil {
		t.Fatalf("disabled must fail")
	}
	on := true
	rec, _ := s.Lookup(secret)
	if _, err := s.Update(rec.Key.ID, UpdateInput{Enabled: &on, ExpiresAt: &exp}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if _, err := s.Authenticate(secret); err == nil {
		t.Fatalf("expired must fail")
	}
}

func TestCancelChargesKnownUsage(t *testing.T) {
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "c", Enabled: true})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, _, err := s.Admit(secret); err != nil {
		t.Fatalf("auth: %v", err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeCancelled, InputTokens: 9, OutputTokens: 9, Credits: 1, UsageSource: UsageSourceStreamObserved, UsageEstimated: true}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	got, _ := s.Get(rec.Key.ID)
	if got.Usage.TotalTokens != 18 || got.Usage.Credits != 1 || got.Usage.RequestsCancelled != 1 || got.Usage.RequestsTotal != 1 {
		t.Fatalf("cancel usage %+v", got.Usage)
	}
	if got.Usage.RequestsAttempted() != 1 || got.Usage.RequestsQuotaConsumed() != 1 {
		t.Fatalf("counter helpers %+v", got.Usage)
	}
}

func TestRejectedIgnoresTokens(t *testing.T) {
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "rj", Enabled: true, RequestLimit: 2})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	_, held, err := s.Admit(secret)
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{Reservation: held,
		Outcome: OutcomeRejected, InputTokens: 99, OutputTokens: 99, Credits: 5,
		StatusCode: 503, ErrorCode: ErrorNoAvailableAccounts,
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	got, _ := s.Get(rec.Key.ID)
	if got.Usage.TotalTokens != 0 || got.Usage.Credits != 0 || got.Usage.RequestsRejected != 1 || got.Usage.RequestsTotal != 0 {
		t.Fatalf("rejected charged usage %+v", got.Usage)
	}
}

func TestFailedChargesKnownUsage(t *testing.T) {
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "f2", Enabled: true})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, _, err := s.Admit(secret); err != nil {
		t.Fatalf("auth: %v", err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{
		Outcome: OutcomeFailed, InputTokens: 12, OutputTokens: 4, Endpoint: "openai",
		ClientModel: "claude-sonnet-4.5", EffectiveModel: "claude-sonnet-4.5",
		StatusCode: 500, ErrorCode: ErrorProviderError, UsageSource: UsageSourceStreamObserved, UsageEstimated: true,
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	got, _ := s.Get(rec.Key.ID)
	if got.Usage.TotalTokens != 16 || got.Usage.RequestsFailed != 1 {
		t.Fatalf("failed usage %+v", got.Usage)
	}
	page, err := s.ListEvents(rec.Key.ID, EventQuery{Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("events n=%d err=%v", len(page.Items), err)
	}
	if err := ValidatePublicEvent(page.Items[0]); err != nil {
		t.Fatalf("contract: %v %+v", err, page.Items[0])
	}
	if page.Items[0].ClientModel == "" || page.Items[0].UsageSource != UsageSourceStreamObserved {
		t.Fatalf("event fields %+v", page.Items[0])
	}
}

func TestCommitRejectedReleasesReservation(t *testing.T) {
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "r", Enabled: true, RequestLimit: 1})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	_, held, err := s.Admit(secret)
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	got, _ := s.Get(rec.Key.ID)
	if got.Usage.RequestsReserved != 1 {
		t.Fatalf("expected reserved=1, got %+v", got.Usage)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{Reservation: held,
		Outcome: OutcomeRejected, StatusCode: 503, ErrorCode: "api_error",
		SanitizedError: "No available accounts", Endpoint: "claude",
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	got, _ = s.Get(rec.Key.ID)
	if got.Usage.RequestsReserved != 0 {
		t.Fatalf("rejected leaked reserved %+v", got.Usage)
	}
	if got.Usage.RequestsTotal != 0 || got.Usage.RequestsRejected != 1 || got.Usage.TotalTokens != 0 {
		t.Fatalf("rejected must not consume quota %+v", got.Usage)
	}
	if _, _, err := s.Admit(secret); err != nil {
		t.Fatalf("slot should be free after rejected settle: %v", err)
	}
	page, err := s.ListEvents(rec.Key.ID, EventQuery{Limit: 10})
	if err != nil || len(page.Items) != 1 || page.Items[0].Status != OutcomeRejected || page.Items[0].StatusCode != 503 {
		t.Fatalf("event n=%d evs=%+v err=%v", len(page.Items), page.Items, err)
	}
}

func TestCommitFailedConsumesRequestSlot(t *testing.T) {
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "f", Enabled: true, RequestLimit: 1})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	_, held, err := s.Admit(secret)
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{Reservation: held, Outcome: OutcomeFailed, StatusCode: 500, ErrorCode: "api_error"}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	got, _ := s.Get(rec.Key.ID)
	if got.Usage.RequestsReserved != 0 || got.Usage.RequestsFailed != 1 || got.Usage.RequestsTotal != 1 {
		t.Fatalf("failed usage %+v", got.Usage)
	}
	if _, _, err := s.Admit(secret); err == nil {
		t.Fatalf("failed should consume the request slot")
	}
}

func TestPortalIsolationAndSession(t *testing.T) {
	s := testService(t)
	a, sa, _ := s.Create(CreateInput{Name: "a", Enabled: true})
	b, _, _ := s.Create(CreateInput{Name: "b", Enabled: true})
	_ = s.Commit(a.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 5})
	_ = s.Commit(b.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 99})

	sid, rec, err := s.OpenSessionByKey(sa)
	if err != nil || rec.Key.ID != a.Key.ID {
		t.Fatalf("session: %v %+v", err, rec)
	}
	got, err := s.SessionRecord(sid)
	if err != nil || got.Key.ID != a.Key.ID {
		t.Fatalf("session record: %v", err)
	}
	page, err := s.ListEvents(got.Key.ID, EventQuery{Limit: 10})
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	for _, ev := range page.Items {
		if ev.InputTokens == 99 {
			t.Fatalf("leaked key B event")
		}
	}

	tok, _, err := s.CreatePortalToken(a.Key.ID, time.Hour)
	if err != nil {
		t.Fatalf("portal token: %v", err)
	}
	sid2, rec2, err := s.OpenSessionByPortalToken(tok)
	if err != nil || rec2.Key.ID != a.Key.ID || sid2 == "" {
		t.Fatalf("open by token: %v", err)
	}
	if _, _, err := s.OpenSessionByPortalToken("pt-nope"); err == nil {
		t.Fatalf("bogus token")
	}
	_ = s.RevokePortalToken(a.Key.ID)
	if _, _, err := s.OpenSessionByPortalToken(tok); err == nil {
		t.Fatalf("revoked token still worked")
	}
}

func TestConcurrentRequestLimit(t *testing.T) {
	s := testService(t)
	_, secret, err := s.Create(CreateInput{Name: "race", Enabled: true, RequestLimit: 1})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var ok, denied int64
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := s.Admit(secret); err != nil {
				atomic.AddInt64(&denied, 1)
				return
			}
			atomic.AddInt64(&ok, 1)
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("expected exactly 1 reserved, got ok=%d denied=%d", ok, denied)
	}
}

func TestListFiltersAndPagination(t *testing.T) {
	s := testService(t)
	_, _, _ = s.Create(CreateInput{Name: "one", Enabled: true, TokenLimit: 10})
	disabled, _, _ := s.Create(CreateInput{Name: "two", Enabled: false})
	_ = disabled
	items, total, err := s.List(ListQuery{Status: "disabled", Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if total != 1 || len(items) != 1 || items[0].Key.Name != "two" {
		t.Fatalf("filter disabled: total=%d items=%d", total, len(items))
	}
}

// Reset clears the current period of a key that resets each period and
// keeps its lifetime count; a lifetime key is refused and keeps its usage.
func TestResetUsage(t *testing.T) {
	s := testService(t)
	rec, _, _ := s.Create(CreateInput{Name: "r", Enabled: true, ResetPolicy: ResetMonthly})
	_ = s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 7})
	got, err := s.ResetUsage(rec.Key.ID, AdminMeta{})
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if got.Usage.TotalTokens != 0 || got.Usage.RequestsTotal != 0 {
		t.Fatalf("not zeroed %+v", got.Usage)
	}
	if life, _ := s.loadUsage(rec.Key.ID, PeriodLifetime); life.TotalTokens != 7 || life.RequestsTotal != 1 {
		t.Fatalf("lifetime row cleared %+v", life)
	}

	life, _, _ := s.Create(CreateInput{Name: "l", Enabled: true})
	_ = s.Commit(life.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 7})
	var refused *AdminError
	if _, err := s.ResetUsage(life.Key.ID, AdminMeta{}); !errors.As(err, &refused) || refused.Code != CodeResetLifetime {
		t.Fatalf("lifetime reset: %v", err)
	}
	if got, _ := s.Get(life.Key.ID); got.Usage.TotalTokens != 7 || got.Usage.RequestsTotal != 1 {
		t.Fatalf("refused reset changed usage %+v", got.Usage)
	}
}

func TestCleanupRetention(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "apikeys.db"), []byte("pepper"), Options{
		Retention: time.Hour,
		Now:       func() time.Time { return time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()
	rec, _, _ := s.Create(CreateInput{Name: "old", Enabled: true})
	// Insert an old event directly.
	_, err = s.db.Exec(`INSERT INTO request_events(request_id,key_id,ts,status) VALUES('r',?,?,'success')`,
		rec.Key.ID, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix())
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	n, _, err := s.Cleanup()
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if n < 1 {
		t.Fatalf("expected to delete old event, n=%d", n)
	}
}

func TestFormatBatchName(t *testing.T) {
	if got := FormatBatchName("team", 1, 10); got != "team-01" {
		t.Fatalf("got %q", got)
	}
	if got := FormatBatchName("", 3, 100); got != "key-003" {
		t.Fatalf("empty prefix got %q", got)
	}
}

func TestCreateBatch(t *testing.T) {
	s := testService(t)
	issued, err := s.CreateBatch(3, CreateInput{Name: "vip", Enabled: true, TokenLimit: 500})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if len(issued) != 3 {
		t.Fatalf("count %d", len(issued))
	}
	if issued[0].Record.Key.Name != "vip-01" || issued[2].Record.Key.Name != "vip-03" {
		t.Fatalf("names %q %q", issued[0].Record.Key.Name, issued[2].Record.Key.Name)
	}
	seen := map[string]bool{}
	for _, item := range issued {
		if item.Secret == "" || seen[item.Secret] {
			t.Fatalf("bad secret %q", item.Secret)
		}
		seen[item.Secret] = true
		got, err := s.Lookup(item.Secret)
		if err != nil || got.Key.ID != item.Record.Key.ID || got.Quota.TokenLimit != 500 {
			t.Fatalf("lookup: %v %+v", err, got)
		}
	}
	if _, err := s.CreateBatch(0, CreateInput{Enabled: true}); err != ErrBatchCount {
		t.Fatalf("want ErrBatchCount, got %v", err)
	}
	if _, err := s.CreateBatch(MaxBatchCreate+1, CreateInput{Enabled: true}); err != ErrBatchCount {
		t.Fatalf("want ErrBatchCount for overflow, got %v", err)
	}
}

func TestOpenSessionByKeyTTL(t *testing.T) {
	s := testService(t)
	_, secret, err := s.Create(CreateInput{Name: "mem", Enabled: true})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	sid, _, err := s.OpenSessionByKeyTTL(secret, RememberSessionTTL)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	exp, err := s.SessionExpiry(sid)
	if err != nil {
		t.Fatalf("expiry: %v", err)
	}
	remain := time.Until(exp)
	if remain < 29*24*time.Hour || remain > 31*24*time.Hour {
		t.Fatalf("remember ttl %v", remain)
	}
}
