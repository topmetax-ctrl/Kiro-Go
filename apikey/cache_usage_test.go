package apikey

import (
	"testing"
	"time"
)

func i64(v int64) *int64 { return &v }

// Cache figures are recorded per request when the upstream reported them, stay
// unknown (absent) when it did not, and are never kept for a rejected request.
// The series sums them and the input of only the requests that reported them,
// which is the base a hit rate is taken over.
func TestCommitRecordsCacheFigures(t *testing.T) {
	s := testService(t)
	rec, _, err := s.Create(CreateInput{Name: "cache", Enabled: true})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	commits := []CommitInput{
		{RequestID: "r-cached", Outcome: OutcomeSuccess, InputTokens: 1000, OutputTokens: 10, CacheReadTokens: i64(800), CacheWriteTokens: i64(150)},
		{RequestID: "r-zero", Outcome: OutcomeSuccess, InputTokens: 200, OutputTokens: 5, CacheReadTokens: i64(0), CacheWriteTokens: i64(0)},
		{RequestID: "r-unknown", Outcome: OutcomeSuccess, InputTokens: 300, OutputTokens: 5},
		{RequestID: "r-rejected", Outcome: OutcomeRejected, InputTokens: 50, CacheReadTokens: i64(40)},
	}
	for _, in := range commits {
		if err := s.Commit(rec.Key.ID, in); err != nil {
			t.Fatalf("commit %s: %v", in.RequestID, err)
		}
	}
	page, err := s.ListEvents(rec.Key.ID, EventQuery{Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	byID := map[string]PublicEvent{}
	for _, ev := range page.Items {
		byID[ev.RequestID] = ev
	}
	eq := func(p *int64, want int64) bool { return p != nil && *p == want }
	if ev := byID["r-cached"]; !eq(ev.CacheReadTokens, 800) || !eq(ev.CacheWriteTokens, 150) {
		t.Fatalf("cached event: %+v", ev)
	}
	if ev := byID["r-zero"]; !eq(ev.CacheReadTokens, 0) || !eq(ev.CacheWriteTokens, 0) {
		t.Fatalf("a reported zero must stay zero, not unknown: %+v", ev)
	}
	for _, id := range []string{"r-unknown", "r-rejected"} {
		if ev := byID[id]; ev.CacheReadTokens != nil || ev.CacheWriteTokens != nil {
			t.Fatalf("%s must have no cache figures: %+v", id, ev)
		}
	}

	check := func(name string, points []SeriesPoint) {
		t.Helper()
		var read, write, input int64
		for _, p := range points {
			read += p.CacheReadTokens
			write += p.CacheWriteTokens
			input += p.CacheInputTokens
		}
		if read != 800 || write != 150 || input != 1200 {
			t.Fatalf("%s: read=%d write=%d input=%d, want 800/150/1200", name, read, write, input)
		}
	}
	now := time.Now().UTC()
	from, to := now.Add(-time.Hour), now.Add(time.Minute)
	raw, err := s.UsageSeries(rec.Key.ID, EventQuery{From: &from, To: &to})
	if err != nil || raw.Source != SourceEvents {
		t.Fatalf("raw series: %v source=%s", err, raw.Source)
	}
	check("events", raw.Points)
	weekAgo := now.Add(-7 * 24 * time.Hour)
	hourly, err := s.UsageSeries(rec.Key.ID, EventQuery{From: &weekAgo, To: &to})
	if err != nil || hourly.Source != SourceHourly {
		t.Fatalf("hourly series: %v source=%s", err, hourly.Source)
	}
	check("hourly", hourly.Points)
}

// A database from before the cache columns opens, gains them, and keeps its
// rows, which read back as "not reported".
func TestMigrateV6AddsCacheColumns(t *testing.T) {
	path := t.TempDir() + "/apikeys.db"
	pepper := []byte("test-pepper-32-bytes-long!!!!!!")
	s, err := Open(path, pepper, Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	rec, _, err := s.Create(CreateInput{Name: "old", Enabled: true})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{RequestID: "before", InputTokens: 7}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	for _, q := range []string{
		`ALTER TABLE request_events DROP COLUMN cache_read_tokens`,
		`ALTER TABLE request_events DROP COLUMN cache_write_tokens`,
		`ALTER TABLE usage_hourly DROP COLUMN cache_read_tokens`,
		`ALTER TABLE usage_hourly DROP COLUMN cache_write_tokens`,
		`ALTER TABLE usage_hourly DROP COLUMN cache_input_tokens`,
		`DELETE FROM schema_migrations WHERE version>=6`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("downgrade %q: %v", q, err)
		}
	}
	_ = s.Close()

	s, err = Open(path, pepper, Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	var v int
	if err := s.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v); err != nil || v != schemaVersion {
		t.Fatalf("schema version %d err=%v", v, err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{RequestID: "after", InputTokens: 9, CacheReadTokens: i64(4)}); err != nil {
		t.Fatalf("commit after migrate: %v", err)
	}
	page, err := s.ListEvents(rec.Key.ID, EventQuery{Limit: 10})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("list: %v %+v", err, page.Items)
	}
	for _, ev := range page.Items {
		switch ev.RequestID {
		case "before":
			if ev.CacheReadTokens != nil {
				t.Fatalf("old row gained a cache figure: %+v", ev)
			}
		case "after":
			if ev.CacheReadTokens == nil || *ev.CacheReadTokens != 4 {
				t.Fatalf("new row lost its cache figure: %+v", ev)
			}
		}
	}
}
