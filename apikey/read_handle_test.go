package apikey

import (
	"path/filepath"
	"testing"
	"time"
)

// A long portal analytics read runs on the read-only pool, so auth,
// admission and settle on the main connection never queue behind it. Before
// the split they shared one connection, and a read with its rows still open
// held it until the rows closed.
func TestAnalyticsReadDoesNotHoldTheMainConnection(t *testing.T) {
	s := testService(t)
	if s.ro == nil {
		t.Fatal("the read-only analytics pool did not open")
	}
	rec, secret, err := s.Create(CreateInput{Name: "k", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess, Endpoint: "claude", ClientModel: "m", InputTokens: 1, StatusCode: 200}); err != nil {
			t.Fatal(err)
		}
	}

	// Hold a read transaction on the analytics pool with its rows still open.
	tx, err := s.reader().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id FROM request_events WHERE key_id=?`, rec.Key.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("the held read found no rows")
	}

	done := make(chan error, 1)
	go func() {
		if _, err := s.HasKeys(); err != nil {
			done <- err
			return
		}
		if _, err := s.Lookup(secret); err != nil {
			done <- err
			return
		}
		_, res, err := s.Admit(secret)
		if err != nil {
			done <- err
			return
		}
		// Settling writes while the read's snapshot is still open: WAL lets
		// the writer go ahead.
		done <- s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeSuccess, Endpoint: "claude", ClientModel: "m",
			InputTokens: 1, StatusCode: 200, Reservation: res})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("main connection work failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("auth and admission waited behind an analytics read")
	}

	// The analytics pool cannot write, even by mistake.
	if _, err := s.ro.Exec(`DELETE FROM request_events`); err == nil {
		t.Fatal("the read-only pool deleted rows")
	}
	// Once the held read ends, the analytics pool sees the new commit.
	_ = rows.Close()
	_ = tx.Rollback()
	page, err := s.ListEvents(rec.Key.ID, EventQuery{})
	if err != nil || len(page.Items) != 4 {
		t.Fatalf("events after the held read: %d err %v", len(page.Items), err)
	}
}

// The read-only pool needs the database to exist; when it cannot open, the
// store falls back to the main connection for analytics reads.
func TestReadHandleFallsBackToTheMainConnection(t *testing.T) {
	if db, err := openReadHandle(filepath.Join(t.TempDir(), "missing.db")); err == nil {
		_ = db.Close()
		t.Fatal("a read-only pool opened on a missing file")
	}
	s := testService(t)
	_ = s.ro.Close()
	s.ro = nil
	if s.reader() != s.db {
		t.Fatal("without the read pool, reads must use the main connection")
	}
	if _, err := s.ListEvents("any", EventQuery{}); err != nil {
		t.Fatalf("analytics read on the main connection: %v", err)
	}
}
