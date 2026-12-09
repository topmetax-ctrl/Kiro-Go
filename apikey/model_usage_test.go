package apikey

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// insertModelEvent stores one raw event at an exact time.
func insertModelEvent(t *testing.T, s *Service, keyID string, ts time.Time, endpoint, clientModel, effectiveModel, status string, credits float64, in, out int64) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO request_events(request_id,key_id,ts,endpoint,client_model,effective_model,status,input_tokens,output_tokens,total_tokens,credits)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		fmt.Sprintf("r-%d", time.Now().UnixNano()), keyID, ts.Unix(), endpoint, clientModel, effectiveModel, status, in, out, in+out, credits); err != nil {
		t.Fatal(err)
	}
}

func TestUsageByModelTotalsSortsAndFilters(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	s := frozenService(t, now, 2*time.Hour)
	recent := now.Add(-10 * time.Minute)
	ev := func(endpoint, client, effective, status string, credits float64, in, out int64) {
		insertModelEvent(t, s, "key-a", recent, endpoint, client, effective, status, credits, in, out)
	}
	ev("claude", "opus", "opus", "success", 100, 10, 5)
	ev("claude", "opus", "opus", "success", 100, 20, 5)
	for i := 0; i < 3; i++ {
		ev("openai", "sonnet", "sonnet-target", "success", 50, 1, 1)
	}
	ev("claude", "haiku", "haiku", "failed", 0, 3, 0)
	ev("claude", "haiku", "haiku", "cancelled", 0, 3, 1)
	ev("claude", "tie-b", "tie-b", "success", 0, 1, 0)
	ev("claude", "tie-a", "tie-a", "success", 0, 1, 0)
	ev("claude", "", "served-only", "success", 1, 1, 0)
	// A rejected request is never charged and does not make a row.
	ev("claude", "unpriced", "unpriced", "rejected", 0, 0, 0)
	// Another key's usage and an event older than raw retention stay out.
	insertModelEvent(t, s, "key-b", recent, "claude", "bob", "bob", "success", 999, 1, 1)
	insertModelEvent(t, s, "key-a", now.Add(-3*time.Hour), "claude", "old", "old", "success", 999, 1, 1)

	from, to := now.Add(-6*time.Hour), now
	res, err := s.UsageByModel("key-a", EventQuery{From: &from, To: &to}, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.From != now.Add(-2*time.Hour).Unix() {
		t.Fatalf("breakdown must start at raw retention: from %d", res.From)
	}
	want := []ModelUsage{
		{Model: "opus", Requests: 2, Credits: 200, InputTokens: 30, OutputTokens: 10, TotalTokens: 40},
		{Model: "sonnet", Requests: 3, Credits: 150, InputTokens: 3, OutputTokens: 3, TotalTokens: 6},
		{Model: "served-only", Requests: 1, Credits: 1, InputTokens: 1, TotalTokens: 1},
		{Model: "haiku", Requests: 2, InputTokens: 6, OutputTokens: 1, TotalTokens: 7},
		{Model: "tie-a", Requests: 1, InputTokens: 1, TotalTokens: 1},
		{Model: "tie-b", Requests: 1, InputTokens: 1, TotalTokens: 1},
	}
	if fmt.Sprint(res.Models) != fmt.Sprint(want) {
		t.Fatalf("rows\n got %+v\nwant %+v", res.Models, want)
	}

	// A range inside retention starts where it was asked to.
	from = now.Add(-time.Hour)
	if res, err := s.UsageByModel("key-a", EventQuery{From: &from, To: &to}, now); err != nil || res.From != from.Unix() {
		t.Fatalf("range inside retention: from %d err %v", res.From, err)
	}

	stream := false
	cases := []struct {
		name string
		q    EventQuery
		want string
	}{
		{"model matches the served model too", EventQuery{Model: "sonnet-target"}, "[{sonnet 3 150 3 3 6}]"},
		{"status", EventQuery{Status: "failed"}, "[{haiku 1 0 3 0 3}]"},
		{"endpoint", EventQuery{Endpoint: "openai"}, "[{sonnet 3 150 3 3 6}]"},
		{"stream", EventQuery{Stream: &stream, Model: "opus"}, "[{opus 2 200 30 10 40}]"},
		{"rejected only", EventQuery{Status: "rejected"}, "[]"},
	}
	for _, c := range cases {
		q := c.q
		f, tt := now.Add(-time.Hour), now
		q.From, q.To = &f, &tt
		res, err := s.UsageByModel("key-a", q, now)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := fmt.Sprint(res.Models); got != c.want {
			t.Fatalf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestUsageByModelCapsRowsAndClipsOldRanges(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	s := frozenService(t, now, 2*time.Hour)
	for i := 0; i < MaxModelUsageRows+5; i++ {
		model := fmt.Sprintf("m-%02d", i)
		insertModelEvent(t, s, "key-a", now.Add(-time.Minute), "claude", model, model, "success", float64(i), 1, 1)
	}
	from, to := now.Add(-time.Hour), now
	res, err := s.UsageByModel("key-a", EventQuery{From: &from, To: &to}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Models) != MaxModelUsageRows || res.Models[0].Model != "m-24" || res.Models[MaxModelUsageRows-1].Model != "m-05" {
		t.Fatalf("cap: %d rows, first %+v", len(res.Models), res.Models[0])
	}

	// A range that ends before raw retention has no rows, not an error.
	from, to = now.Add(-5*time.Hour), now.Add(-4*time.Hour)
	res, err = s.UsageByModel("key-a", EventQuery{From: &from, To: &to}, now)
	if err != nil || res.Models == nil || len(res.Models) != 0 || res.From != now.Add(-2*time.Hour).Unix() {
		t.Fatalf("range before retention: %+v %v", res, err)
	}

	from, to = now, now.Add(-time.Hour)
	var qe *QueryError
	if _, err := s.UsageByModel("key-a", EventQuery{From: &from, To: &to}, now); !errors.As(err, &qe) {
		t.Fatalf("inverted range: %v", err)
	}
	if _, err := s.UsageByModel("", EventQuery{}, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no key: %v", err)
	}
}

// The breakdown clips against the caller's clock, not a second read of its
// own: a range starting exactly at the retention boundary is not clipped
// even when the store's clock has moved on.
func TestUsageByModelUsesTheRequestClock(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	s := frozenService(t, now.Add(1500*time.Millisecond), 2*time.Hour)
	insertModelEvent(t, s, "key-a", now.Add(-time.Minute), "claude", "opus", "opus", "success", 5, 1, 1)
	from, to := now.Add(-2*time.Hour), now
	res, err := s.UsageByModel("key-a", EventQuery{From: &from, To: &to}, now)
	if err != nil || res.From != from.Unix() || len(res.Models) != 1 {
		t.Fatalf("boundary range: from %d (want %d) rows %+v err %v", res.From, from.Unix(), res.Models, err)
	}
}
