package apikey

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

var testPepper = []byte("test-pepper-32-bytes-long!!!!!!")

// corruptIndexRoot overwrites the page-type byte of an index's root page in a
// closed database file, the same damage SQLite reports on a torn write:
// "btreeInitPage() returns error code 11" / "database disk image is malformed".
func corruptIndexRoot(t *testing.T, path, index string) {
	t.Helper()
	s, err := Open(path, testPepper, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var root, pageSize int64
	if err := s.db.QueryRow(`SELECT rootpage FROM sqlite_master WHERE name=?`, index).Scan(&root); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`PRAGMA page_size`).Scan(&pageSize); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil { // last connection: checkpoints and removes the WAL
		t.Fatal(err)
	}
	if fi, err := os.Stat(path + "-wal"); err == nil && fi.Size() > 0 {
		t.Fatalf("WAL not checkpointed (%d bytes)", fi.Size())
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0xFF}, (root-1)*pageSize); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCommitKeepsUsageWhenEventIndexIsCorrupt(t *testing.T) {
	ResetObservabilityForTest()
	t.Cleanup(ResetObservabilityForTest)
	path := filepath.Join(t.TempDir(), "apikeys.db")
	s, err := Open(path, testPepper, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec, secret, err := s.Create(CreateInput{Name: "k", Enabled: true, RequestLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess, InputTokens: 10, OutputTokens: 5}); err != nil {
		t.Fatalf("healthy commit: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	corruptIndexRoot(t, path, "idx_events_key_ts_id")

	s, err = Open(path, testPepper, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	_, held, err := s.Admit(secret)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	err = s.Commit(rec.Key.ID, CommitInput{Reservation: held, Outcome: OutcomeSuccess, InputTokens: 100, OutputTokens: 50})
	var he *HistoryError
	if !errors.As(err, &he) {
		t.Fatalf("want *HistoryError, got %v", err)
	}
	if !IsCorrupt(err) {
		t.Fatalf("corruption not recognised: %v", err)
	}

	got, err := s.Get(rec.Key.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage.RequestsTotal != 2 || got.Usage.RequestsSuccess != 2 || got.Usage.TotalTokens != 165 {
		t.Fatalf("usage lost: %+v", got.Usage)
	}
	if got.Usage.RequestsReserved != 0 {
		t.Fatalf("reservation leaked: %d", got.Usage.RequestsReserved)
	}
	var hourly int64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(total_tokens),0) FROM usage_hourly WHERE key_id=?`, rec.Key.ID).Scan(&hourly); err != nil {
		t.Fatal(err)
	}
	if hourly != 165 {
		t.Fatalf("hourly bucket should still be written, got %d tokens", hourly)
	}

	// The failed statement must not poison the connection for the next settle.
	if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeCancelled, OutputTokens: 3}); !errors.As(err, &he) {
		t.Fatalf("second commit: want *HistoryError, got %v", err)
	}
	if got, _ = s.Get(rec.Key.ID); got.Usage.RequestsTotal != 3 || got.Usage.RequestsCancelled != 1 || got.Usage.TotalTokens != 168 {
		t.Fatalf("second commit usage lost: %+v", got.Usage)
	}

	h := StoreHealthSnapshot()
	if h.Status != StoreStatusCorrupt || h.HistoryErrors != 2 || h.CorruptErrors != 2 || h.UsageErrors != 0 {
		t.Fatalf("health %+v", h)
	}
	if h.LastErrorOp != storeOpHistory || h.LastErrorAt == 0 || h.LastError == "" {
		t.Fatalf("last error %+v", h)
	}
}

func TestCommitKeepsUsageWhenEventInsertFails(t *testing.T) {
	ResetObservabilityForTest()
	t.Cleanup(ResetObservabilityForTest)
	s := testService(t)
	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_event BEFORE INSERT ON request_events
		BEGIN SELECT RAISE(ABORT, 'event table unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	err = s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeFailed, InputTokens: 7})
	var he *HistoryError
	if !errors.As(err, &he) || IsCorrupt(err) {
		t.Fatalf("want non-corrupt *HistoryError, got %v", err)
	}
	got, _ := s.Get(rec.Key.ID)
	if got.Usage.RequestsFailed != 1 || got.Usage.InputTokens != 7 || got.Usage.LastUsedAt == nil {
		t.Fatalf("usage lost: %+v", got.Usage)
	}
	if h := StoreHealthSnapshot(); h.Status != StoreStatusDegraded || h.HistoryErrors != 1 || h.CorruptErrors != 0 {
		t.Fatalf("health %+v", h)
	}

	if _, err := s.db.Exec(`DROP TRIGGER fail_event`); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess}); err != nil {
		t.Fatalf("commit after recovery: %v", err)
	}
	var events int
	if err := s.db.QueryRow(`SELECT count(*) FROM request_events WHERE key_id=?`, rec.Key.ID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("events = %d, want 1 (only the commit after recovery)", events)
	}
}

func TestCommitStoreErrorAccounting(t *testing.T) {
	ResetObservabilityForTest()
	t.Cleanup(ResetObservabilityForTest)
	s := testService(t)
	if err := s.Commit("no-such-key", CommitInput{Outcome: OutcomeSuccess}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if h := StoreHealthSnapshot(); h.Status != StoreStatusOK || h.UsageErrors != 0 {
		t.Fatalf("a deleted key is not a store error: %+v", h)
	}
	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	err = s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess})
	var he *HistoryError
	if err == nil || errors.As(err, &he) {
		t.Fatalf("want a plain settle error, got %v", err)
	}
	if h := StoreHealthSnapshot(); h.UsageErrors != 1 || h.LastErrorOp != storeOpUsage || h.Status != StoreStatusDegraded {
		t.Fatalf("health %+v", h)
	}
}
