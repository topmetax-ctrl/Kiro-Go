package apikey

import (
	"context"
	"testing"
	"time"
)

// A refused request was served by the provider and declined by the model. It
// consumes the request like a success (request count, tokens, credits as
// priced), is counted on its own, and is in the success rate's denominator but
// not its numerator.
func TestCommitRefusedIsServedButNotSuccess(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	key := overviewKey(t, s, CreateInput{Name: "k"})
	h0 := overviewH0
	commitAt(t, s, clock, h0.Add(1*time.Minute), key, CommitInput{RequestID: "ok", Outcome: OutcomeSuccess,
		ClientModel: "m", InputTokens: 100, OutputTokens: 20, Credits: 50, PriceVersion: 3,
		Finish: Finish{Protocol: "anthropic", StopReason: "end_turn"}})
	commitAt(t, s, clock, h0.Add(2*time.Minute), key, CommitInput{RequestID: "no", Outcome: OutcomeRefused,
		ClientModel: "m", InputTokens: 4000, OutputTokens: 0, Credits: 0, PriceVersion: 3,
		Finish: Finish{Protocol: "anthropic", StopReason: "refusal", Category: "cyber", Refused: true}})
	commitAt(t, s, clock, h0.Add(3*time.Minute), key, CommitInput{RequestID: "cut", Outcome: OutcomeSuccess,
		ClientModel: "m", InputTokens: 10, OutputTokens: 64, Credits: 9, PriceVersion: 3,
		Finish: Finish{Protocol: "anthropic", StopReason: "max_tokens"}})
	commitAt(t, s, clock, h0.Add(4*time.Minute), key, CommitInput{RequestID: "bad", Outcome: OutcomeFailed,
		ClientModel: "m", ErrorCode: ErrorProviderError, StatusCode: 502})

	rec, err := s.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	u := rec.Usage
	if u.RequestsTotal != 4 || u.RequestsSuccess != 2 || u.RequestsRefused != 1 || u.RequestsFailed != 1 {
		t.Fatalf("usage counters = %+v", u)
	}
	if u.InputTokens != 4110 || u.Credits != 59 {
		t.Fatalf("refused usage must still count: %+v", u)
	}
	if u.RequestsAttempted() != 4 {
		t.Fatalf("attempted = %d", u.RequestsAttempted())
	}

	page, err := s.ListEvents(key, EventQuery{Limit: 10, From: ptrTime(h0), To: ptrTime(h0.Add(time.Hour))})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]PublicEvent{}
	for _, ev := range page.Items {
		byID[ev.RequestID] = ev
	}
	if ev := byID["no"]; ev.Status != OutcomeRefused || ev.Result != OutcomeRefused || ev.StopReason != "refusal" ||
		ev.RefusalCategory != "cyber" || !ev.CreditsWaived || ev.InputTokens != 4000 {
		t.Fatalf("refused event = %+v", ev)
	}
	if ev := byID["cut"]; ev.Status != OutcomeSuccess || ev.Result != ResultIncomplete || ev.CreditsWaived {
		t.Fatalf("limit-stopped event = %+v", ev)
	}
	if ev := byID["ok"]; ev.Result != OutcomeSuccess || ev.StopReason != "end_turn" || ev.RefusalCategory != "" {
		t.Fatalf("success event = %+v", ev)
	}
	if ev := byID["bad"]; ev.Result != OutcomeFailed || ev.StopReason != "" {
		t.Fatalf("failed event = %+v", ev)
	}
	for _, ev := range page.Items {
		if err := ValidatePublicEvent(ev); err != nil {
			t.Fatalf("contract %s: %v", ev.RequestID, err)
		}
	}

	for status, want := range map[string]string{OutcomeRefused: "no", ResultIncomplete: "cut"} {
		got, err := s.ListEvents(key, EventQuery{Limit: 10, Status: status, From: ptrTime(h0), To: ptrTime(h0.Add(time.Hour))})
		if err != nil {
			t.Fatalf("filter %s: %v", status, err)
		}
		if len(got.Items) != 1 || got.Items[0].RequestID != want {
			t.Fatalf("filter %s = %+v", status, got.Items)
		}
	}
	if err := validateEventQuery(EventQuery{Status: OutcomeRefused}); err != nil {
		t.Fatalf("refused filter rejected: %v", err)
	}

	// Raw events and the hourly rollup agree on the split.
	for name, q := range map[string]EventQuery{
		"events": {From: ptrTime(h0), To: ptrTime(h0.Add(time.Hour)), Model: "m"},
		"hourly": {From: ptrTime(h0.Add(-40 * 24 * time.Hour)), To: ptrTime(h0.Add(time.Hour))},
	} {
		*clock = h0.Add(2 * time.Hour)
		res, err := s.UsageSeries(key, q)
		if err != nil {
			t.Fatalf("%s series: %v", name, err)
		}
		var succ, refused, quota, attempted int64
		for _, p := range res.Points {
			succ += p.RequestsSuccess
			refused += p.RequestsRefused
			quota += p.RequestsQuotaConsumed
			attempted += p.RequestsAttempted
			if p.RequestsAttempted > 0 && p.SuccessRate == nil {
				t.Fatalf("%s: point without success rate: %+v", name, p)
			}
		}
		if succ != 2 || refused != 1 || quota != 4 || attempted != 4 {
			t.Fatalf("%s series: success=%d refused=%d quota=%d attempted=%d", name, succ, refused, quota, attempted)
		}
	}

	hours, err := s.UsageHours(context.Background(), h0.Unix(), h0.Unix(), h0.Add(5*time.Hour))
	if err != nil || len(hours) != 1 {
		t.Fatalf("usage hours: %v %+v", err, hours)
	}
	if got := hours[0].UsageTotals; got.Requests != 4 || got.Success != 2 || got.Refused != 1 || got.Failed != 1 {
		t.Fatalf("hourly totals = %+v", got)
	}
	open, err := s.UsageHours(context.Background(), h0.Unix(), h0.Unix(), h0.Add(10*time.Minute))
	if err != nil || len(open) != 1 || open[0].Refused != 1 || open[0].Success != 2 {
		t.Fatalf("open-hour totals from raw rows: %v %+v", err, open)
	}
	models, err := s.UsageByModel(key, EventQuery{From: ptrTime(h0), To: ptrTime(h0.Add(time.Hour))}, h0.Add(2*time.Hour))
	if err != nil || len(models.Models) != 1 || models.Models[0].Requests != 4 {
		t.Fatalf("model usage: %v %+v", err, models.Models)
	}
}

// A reset zeroes the refused counter with the others and records it.
func TestResetUsageClearsRefused(t *testing.T) {
	s := testService(t)
	rec, _, err := s.Create(CreateInput{Name: "daily", Enabled: true, ResetPolicy: ResetDaily})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(rec.Key.ID, CommitInput{Outcome: OutcomeRefused, ClientModel: "m", InputTokens: 5,
		Finish: Finish{Protocol: "anthropic", StopReason: "refusal", Refused: true}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(rec.Key.ID)
	if err != nil || got.Usage.RequestsRefused != 1 {
		t.Fatalf("before reset: %v %+v", err, got.Usage)
	}
	got, err = s.ResetUsage(rec.Key.ID, AdminMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage.RequestsRefused != 0 || got.Usage.RequestsTotal != 0 {
		t.Fatalf("after reset: %+v", got.Usage)
	}
}

func TestResultForAndFinishTokens(t *testing.T) {
	for _, c := range []struct{ status, stop, want string }{
		{OutcomeSuccess, "end_turn", OutcomeSuccess},
		{OutcomeSuccess, "", OutcomeSuccess},
		{OutcomeSuccess, "max_tokens", ResultIncomplete},
		{OutcomeSuccess, "length", ResultIncomplete},
		{OutcomeSuccess, "max_output_tokens", ResultIncomplete},
		{OutcomeSuccess, "model_context_window_exceeded", ResultIncomplete},
		{OutcomeSuccess, "content_filter", OutcomeSuccess},
		{OutcomeRefused, "refusal", OutcomeRefused},
		{OutcomeFailed, "max_tokens", OutcomeFailed},
		{OutcomeCancelled, "", OutcomeCancelled},
	} {
		if got := ResultFor(c.status, c.stop); got != c.want {
			t.Errorf("ResultFor(%q, %q) = %q, want %q", c.status, c.stop, got, c.want)
		}
	}
	for in, want := range map[string]string{
		"Cyber":                        "cyber",
		" end_turn ":                   "end_turn",
		"general harms":                "general_harms",
		"<script>alert(1)</script>":    "scriptalert1script",
		"PROHIBITED_CONTENT":           "prohibited_content",
		"":                             "",
		"x" + string(make([]byte, 80)): "x",
	} {
		if got := SanitizeFinishToken(in); got != want {
			t.Errorf("SanitizeFinishToken(%q) = %q, want %q", in, got, want)
		}
	}
	long := SanitizeFinishToken("abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwxyz0123456789")
	if len(long) > 48 {
		t.Errorf("token not capped: %d bytes", len(long))
	}
}

// A file written by the V7 binary opens as V8: the new columns appear with
// their defaults, old rows keep their stored status and read as "not
// reported", and a refused commit lands on the new columns. Opening again is
// a no-op.
func TestMigrateV8AddsResultColumns(t *testing.T) {
	path := t.TempDir() + "/apikeys.db"
	pepper := []byte("test-pepper-32-bytes-long!!!!!!")
	s, err := Open(path, pepper, Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	rec, _, err := s.Create(CreateInput{Name: "old", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE api_key_usage DROP COLUMN requests_refused`,
		`ALTER TABLE usage_hourly DROP COLUMN requests_refused`,
		`ALTER TABLE request_events DROP COLUMN stop_reason`,
		`ALTER TABLE request_events DROP COLUMN refusal_category`,
		`DELETE FROM schema_migrations WHERE version>=8`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("downgrade %q: %v", q, err)
		}
	}
	// What a V7 binary writes: the V7 column set, status success.
	now := time.Now().Unix()
	if _, err := s.db.Exec(`INSERT INTO request_events(request_id,key_id,ts,endpoint,client_model,status,input_tokens,output_tokens,total_tokens,credits)
		VALUES('v7-row',?,?,'claude','m','success',300,0,300,66)`, rec.Key.ID, now); err != nil {
		t.Fatalf("insert v7 event: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE api_key_usage SET requests_total=1, requests_success=1, input_tokens=300, total_tokens=300, credits=66 WHERE key_id=?`, rec.Key.ID); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	for round := 1; round <= 2; round++ {
		s, err = Open(path, pepper, Options{})
		if err != nil {
			t.Fatalf("open round %d: %v", round, err)
		}
		var v int
		if err := s.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v); err != nil || v != 8 {
			t.Fatalf("round %d: schema version %d err=%v", round, v, err)
		}
		for _, col := range []struct{ table, column string }{
			{"api_key_usage", "requests_refused"}, {"usage_hourly", "requests_refused"},
			{"request_events", "stop_reason"}, {"request_events", "refusal_category"},
		} {
			if has, err := columnExists(s.db, col.table, col.column); err != nil || !has {
				t.Fatalf("round %d: missing %s.%s (err=%v)", round, col.table, col.column, err)
			}
		}
		if round == 1 {
			if err := s.Commit(rec.Key.ID, CommitInput{RequestID: "v8-row", Outcome: OutcomeRefused, ClientModel: "m",
				InputTokens: 300, Finish: Finish{Protocol: "anthropic", StopReason: "refusal", Category: "cyber", Refused: true}}); err != nil {
				t.Fatalf("commit after migrate: %v", err)
			}
		}
		got, err := s.Get(rec.Key.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Usage.RequestsTotal != 2 || got.Usage.RequestsSuccess != 1 || got.Usage.RequestsRefused != 1 || got.Usage.Credits != 66 {
			t.Fatalf("round %d: usage %+v", round, got.Usage)
		}
		page, err := s.ListEvents(rec.Key.ID, EventQuery{Limit: 10})
		if err != nil || len(page.Items) != 2 {
			t.Fatalf("round %d: list %v %+v", round, err, page.Items)
		}
		for _, ev := range page.Items {
			switch ev.RequestID {
			case "v7-row":
				if ev.Status != OutcomeSuccess || ev.Result != OutcomeSuccess || ev.StopReason != "" || ev.RefusalCategory != "" || ev.CreditsWaived {
					t.Fatalf("round %d: old row reclassified: %+v", round, ev)
				}
			case "v8-row":
				if ev.Result != OutcomeRefused || ev.RefusalCategory != "cyber" {
					t.Fatalf("round %d: new row %+v", round, ev)
				}
			}
		}
		_ = s.Close()
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
