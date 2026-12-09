package apikey

import (
	"context"
	"math"
	"math/rand"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"kiro-go/billing"
)

// newOverviewTestStore opens a store whose clock the test moves, so every
// commit lands at a chosen time through the real settlement path.
func newOverviewTestStore(t *testing.T, retention time.Duration) (*Service, *time.Time) {
	t.Helper()
	clock := new(time.Time)
	*clock = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s, err := Open(filepath.Join(t.TempDir(), "apikeys.db"), []byte("overview-test-pepper-32-bytes!!!"),
		Options{Now: func() time.Time { return *clock }, Retention: retention})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, clock
}

func overviewKey(t *testing.T, s *Service, in CreateInput) string {
	t.Helper()
	in.Enabled = true
	rec, _, err := s.Create(in)
	if err != nil {
		t.Fatalf("create %s: %v", in.Name, err)
	}
	return rec.Key.ID
}

func commitAt(t *testing.T, s *Service, clock *time.Time, at time.Time, keyID string, in CommitInput) {
	t.Helper()
	*clock = at
	if in.Endpoint == "" {
		in.Endpoint = "claude"
	}
	if err := s.Commit(keyID, in); err != nil {
		t.Fatalf("commit at %v: %v", at, err)
	}
}

var overviewH0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// The hourly sums cover every key, and an hour without a row is absent rather
// than a zero row: the overview tells "nothing recorded" from "nothing used".
func TestUsageHoursSumsEveryKeyPerHour(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	a := overviewKey(t, s, CreateInput{Name: "a"})
	b := overviewKey(t, s, CreateInput{Name: "b"})
	h0 := overviewH0
	commitAt(t, s, clock, h0.Add(5*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 100, OutputTokens: 10, Credits: 7})
	commitAt(t, s, clock, h0.Add(20*time.Minute), b, CommitInput{Outcome: OutcomeFailed, InputTokens: 50})
	commitAt(t, s, clock, h0.Add(2*time.Hour+time.Minute), a, CommitInput{Outcome: OutcomeCancelled, InputTokens: 30})
	commitAt(t, s, clock, h0.Add(2*time.Hour+2*time.Minute), b, CommitInput{Outcome: OutcomeRejected})

	if _, ok, err := s.FirstUsageHour(); err != nil || !ok {
		t.Fatalf("FirstUsageHour: ok=%v err=%v", ok, err)
	}
	if first, _, _ := s.FirstUsageHour(); first != h0.Unix() {
		t.Fatalf("FirstUsageHour = %d, want %d", first, h0.Unix())
	}
	hours, err := s.UsageHours(context.Background(), h0.Unix(), h0.Add(3*time.Hour).Unix(), h0.Add(5*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(hours) != 2 || hours[0].Hour != h0.Unix() || hours[1].Hour != h0.Add(2*time.Hour).Unix() {
		t.Fatalf("hours = %+v, want rows for h0 and h0+2h only", hours)
	}
	first, third := hours[0].UsageTotals, hours[1].UsageTotals
	if first.Requests != 2 || first.Success != 1 || first.Failed != 1 || first.InputTokens != 150 ||
		first.OutputTokens != 10 || first.TotalTokens != 160 || first.Credits != 7 {
		t.Fatalf("first hour = %+v", first)
	}
	if third.Requests != 1 || third.Cancelled != 1 || third.Rejected != 1 || third.InputTokens != 30 {
		t.Fatalf("third hour = %+v", third)
	}
	if later, _ := s.UsageHours(context.Background(), h0.Add(time.Hour).Unix(), h0.Add(3*time.Hour).Unix(), h0.Add(5*time.Hour)); len(later) != 1 {
		t.Fatalf("fromHour must exclude earlier hours, got %d rows", len(later))
	}
	if before, err := s.UsageRecordedBefore(h0.Unix()); err != nil || before {
		t.Fatalf("UsageRecordedBefore(first hour) = %v, %v; want false", before, err)
	}
	if before, err := s.UsageRecordedBefore(h0.Add(time.Hour).Unix()); err != nil || !before {
		t.Fatalf("UsageRecordedBefore(after first hour) = %v, %v; want true", before, err)
	}
}

// Closed hours are read once and then served from memory; the hours not
// closed yet come from the raw rows on every call.
func TestUsageHoursCachesClosedHoursAndReadsOpenHoursLive(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	a := overviewKey(t, s, CreateInput{Name: "a"})
	h0 := overviewH0
	now := h0.Add(3*time.Hour + 30*time.Minute)
	ctx := context.Background()
	commitAt(t, s, clock, h0.Add(10*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 10})
	commitAt(t, s, clock, h0.Add(3*time.Hour+5*time.Minute), a, CommitInput{Outcome: OutcomeFailed, InputTokens: 20})
	byHour := func(from, to int64) map[int64]UsageTotals {
		t.Helper()
		got, err := s.UsageHours(ctx, from, to, now)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64]UsageTotals{}
		for i, h := range got {
			if i > 0 && got[i-1].Hour >= h.Hour {
				t.Fatalf("hours out of order: %+v", got)
			}
			out[h.Hour] = h.UsageTotals
		}
		return out
	}
	open := h0.Add(3 * time.Hour).Unix()
	got := byHour(h0.Unix(), open)
	if len(got) != 2 || got[h0.Unix()].Success != 1 || got[open].Failed != 1 || got[open].InputTokens != 20 {
		t.Fatalf("hours = %+v", got)
	}
	// A cached closed hour is not read again; the open hour is.
	if _, err := s.db.Exec(`UPDATE usage_hourly SET requests = requests + 100 WHERE hour_utc = ?`, h0.Unix()); err != nil {
		t.Fatal(err)
	}
	commitAt(t, s, clock, h0.Add(3*time.Hour+20*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 5})
	got = byHour(h0.Unix(), open)
	if got[h0.Unix()].Requests != 1 || got[open].Requests != 2 {
		t.Fatalf("second read = %+v, want the cached closed hour and a live open hour", got)
	}
	// Widening the window backwards reads only the hours before the cached span.
	commitAt(t, s, clock, h0.Add(-5*time.Hour), a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 1})
	got = byHour(h0.Add(-6*time.Hour).Unix(), open)
	if len(got) != 3 || got[h0.Add(-5*time.Hour).Unix()].Requests != 1 || got[h0.Unix()].Requests != 1 {
		t.Fatalf("widened = %+v", got)
	}
}

func TestFirstUsageHourOnEmptyStore(t *testing.T) {
	s, _ := newOverviewTestStore(t, 0)
	if _, ok, err := s.FirstUsageHour(); err != nil || ok {
		t.Fatalf("empty store: ok=%v err=%v", ok, err)
	}
	if before, err := s.UsageRecordedBefore(math.MaxInt64); err != nil || before {
		t.Fatalf("empty store recorded before: %v %v", before, err)
	}
}

// Each key's credits are valued hour by hour; the inline CASE and the
// many-spans fallback agree, and an hour no span covers is worth nothing.
func TestUsageByKeyValuesCreditsPerHour(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	a := overviewKey(t, s, CreateInput{Name: "alpha"})
	b := overviewKey(t, s, CreateInput{Name: "beta"})
	h0, h1 := overviewH0, overviewH0.Add(time.Hour)
	commitAt(t, s, clock, h0.Add(time.Minute), a, CommitInput{Outcome: OutcomeSuccess, Credits: 100, InputTokens: 1})
	commitAt(t, s, clock, h1.Add(time.Minute), a, CommitInput{Outcome: OutcomeSuccess, Credits: 50, InputTokens: 1})
	commitAt(t, s, clock, h0.Add(2*time.Minute), b, CommitInput{Outcome: OutcomeSuccess, Credits: 10, InputTokens: 1})

	check := func(name string, rates []RateSpan, wantA, wantB float64) {
		t.Helper()
		rows, err := s.UsageByKey(h0.Unix(), h1.Unix(), 0, rates)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := map[string]KeyUsage{}
		for _, r := range rows {
			got[r.KeyID] = r
		}
		if len(rows) != 2 || got[a].Name != "alpha" || got[a].Credits != 150 || got[b].Credits != 10 {
			t.Fatalf("%s: rows = %+v", name, rows)
		}
		if math.Abs(got[a].Amount-wantA) > 1e-9 || math.Abs(got[b].Amount-wantB) > 1e-9 {
			t.Fatalf("%s: amounts a=%v b=%v, want %v %v", name, got[a].Amount, got[b].Amount, wantA, wantB)
		}
	}
	check("no rates", nil, 0, 0)
	check("inline", []RateSpan{{FromHour: h0.Unix(), ToHour: h0.Unix(), Rate: 2}, {FromHour: h1.Unix(), ToHour: math.MaxInt64, Rate: 3}}, 350, 20)
	check("uncovered hour", []RateSpan{{FromHour: h1.Unix(), ToHour: h1.Unix(), Rate: 3}}, 150, 0)

	var many []RateSpan
	for i := maxRateSpans + 5; i > 0; i-- {
		hour := h0.Unix() - int64(i)*3600
		many = append(many, RateSpan{FromHour: hour, ToHour: hour, Rate: 9})
	}
	many = append(many, RateSpan{FromHour: h0.Unix(), ToHour: h0.Unix(), Rate: 2}, RateSpan{FromHour: h1.Unix(), ToHour: h1.Unix(), Rate: 3})
	check("fallback past maxRateSpans", many, 350, 20)
}

// Credits before creditsFromHour are another unit: they are left out of the
// sum, and the amount is the caller's spans' business.
func TestUsageByKeyLeavesOutCreditsBeforeTheCut(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	a := overviewKey(t, s, CreateInput{Name: "alpha"})
	h0, h1 := overviewH0, overviewH0.Add(time.Hour)
	commitAt(t, s, clock, h0.Add(time.Minute), a, CommitInput{Outcome: OutcomeSuccess, Credits: 0.5, InputTokens: 1})
	commitAt(t, s, clock, h1.Add(time.Minute), a, CommitInput{Outcome: OutcomeSuccess, Credits: 50, PriceVersion: 1, InputTokens: 1})
	for _, many := range []bool{false, true} {
		rates := []RateSpan{{FromHour: h1.Unix(), ToHour: math.MaxInt64, Rate: 2}}
		if many {
			for i := maxRateSpans + 1; i > 0; i-- {
				hour := h0.Unix() - int64(i)*3600
				rates = append([]RateSpan{{FromHour: hour, ToHour: hour, Rate: 9}}, rates...)
			}
		}
		rows, err := s.UsageByKey(h0.Unix(), h1.Unix(), h1.Unix(), rates)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Requests != 2 || rows[0].Credits != 50 || rows[0].Amount != 100 {
			t.Fatalf("many spans %v: rows = %+v, want both requests and only the priced credits", many, rows)
		}
	}
}

// Credits become price-book credits at the first row charged under a book.
func TestPricedCreditsFrom(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	a := overviewKey(t, s, CreateInput{Name: "alpha"})
	h0 := overviewH0
	start := h0.Add(10 * time.Minute).Unix()
	commitAt(t, s, clock, h0.Add(5*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, Credits: 0.5, InputTokens: 1})
	commitAt(t, s, clock, h0.Add(12*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 1}) // unpriced model
	now := h0.Add(time.Hour)
	if _, ok, err := s.PricedCreditsFrom(context.Background(), start, now); err != nil || ok {
		t.Fatalf("nothing priced yet: ok=%v err=%v", ok, err)
	}
	commitAt(t, s, clock, h0.Add(20*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, Credits: 40, PriceVersion: 1, InputTokens: 1})
	commitAt(t, s, clock, h0.Add(30*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, Credits: 40, PriceVersion: 1, InputTokens: 1})
	want := h0.Add(20 * time.Minute).Unix()
	for round := 0; round < 2; round++ { // the second answer comes from memory
		ts, ok, err := s.PricedCreditsFrom(context.Background(), start, now)
		if err != nil || !ok || ts != want {
			t.Fatalf("round %d: ts=%d ok=%v err=%v, want %d", round, ts, ok, err, want)
		}
	}
	if _, ok, err := s.PricedCreditsFrom(context.Background(), 0, now); err != nil || ok {
		t.Fatalf("no book: ok=%v err=%v", ok, err)
	}
	// Past the raw retention the first row may be gone: the book's creation
	// is the answer.
	later := time.Unix(start, 0).Add(s.retain + time.Hour)
	if ts, ok, err := s.PricedCreditsFrom(context.Background(), start, later); err != nil || !ok || ts != start {
		t.Fatalf("past retention: ts=%d ok=%v err=%v, want the book's creation %d", ts, ok, err, start)
	}
}

func TestPriceUnitsListsEveryVersion(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	if units, err := s.PriceUnits(); err != nil || len(units) != 0 {
		t.Fatalf("no books: %v %v", units, err)
	}
	t1, t2 := overviewH0, overviewH0.Add(26*time.Hour)
	book := billing.Default()
	book.UnitPrice = 4000
	*clock = t1
	v1, err := s.SavePriceBook(book, "admin", "first")
	if err != nil {
		t.Fatal(err)
	}
	book.UnitPrice = 5000
	*clock = t2
	v2, err := s.SavePriceBook(book, "admin", "second")
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ { // the second round reads decoded versions from memory
		units, err := s.PriceUnits()
		if err != nil {
			t.Fatal(err)
		}
		want := []PriceUnit{
			{Version: v1.Version, CreatedAt: t1.Unix(), Currency: "VND", UnitPrice: 4000},
			{Version: v2.Version, CreatedAt: t2.Unix(), Currency: "VND", UnitPrice: 5000},
		}
		if !slices.Equal(units, want) {
			t.Fatalf("round %d: units = %+v, want %+v", round, units, want)
		}
	}
}

// Whole closed hours are aggregated once and then served from memory; a
// window that cuts an hour reads that part live, exactly by ts.
func TestRawHoursAggregatesAndCachesClosedHours(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	a := overviewKey(t, s, CreateInput{Name: "a"})
	b := overviewKey(t, s, CreateInput{Name: "b"})
	h0 := overviewH0
	pricingStart := h0.Add(30 * time.Minute).Unix()
	commitAt(t, s, clock, h0.Add(10*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, ClientModel: "m1", InputTokens: 100, LatencyMs: 300,
		CacheReadTokens: i64(50), CacheWriteTokens: i64(20), CacheWrite1hTokens: i64(5)})
	commitAt(t, s, clock, h0.Add(40*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, ClientModel: "m1", InputTokens: 100, LatencyMs: 100,
		Credits: 9, PriceVersion: 1})
	commitAt(t, s, clock, h0.Add(50*time.Minute), b, CommitInput{Outcome: OutcomeFailed, ClientModel: "m2", InputTokens: 10, LatencyMs: 999})
	commitAt(t, s, clock, h0.Add(70*time.Minute), b, CommitInput{Outcome: OutcomeSuccess, ClientModel: "m2", InputTokens: 10, LatencyMs: 200})
	commitAt(t, s, clock, h0.Add(125*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, EffectiveModel: "m3", InputTokens: 10, LatencyMs: 400})
	now := h0.Add(5 * time.Hour)
	ctx := context.Background()

	got, err := s.RawHours(ctx, h0.Unix(), h0.Add(3*time.Hour).Unix(), now, pricingStart)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("hours = %d, want 3", len(got))
	}
	first := got[0]
	m1 := first.Models[ModelVersion{Model: "m1"}]
	m1v1 := first.Models[ModelVersion{Model: "m1", Version: 1}]
	m2 := first.Models[ModelVersion{Model: "m2"}]
	if m1 == nil || m1v1 == nil || m2 == nil || len(first.Models) != 3 {
		t.Fatalf("first hour models = %+v", first.Models)
	}
	if m1.Success != 1 || m1.CacheWrite1h != 5 || m1.CacheWrite5m != 15 || m1.SplitRows != 1 || m1.SuccessSincePrices != 0 ||
		m1.CacheReadTokens != 50 || m1.CacheInputTokens != 100 {
		t.Fatalf("m1 unpriced = %+v", *m1)
	}
	if m1v1.SuccessSincePrices != 1 || m1v1.Credits != 9 || m1v1.SplitRows != 0 || m1v1.CacheInputTokens != 0 {
		t.Fatalf("m1 v1 = %+v", *m1v1)
	}
	if m2.Failed != 1 || m2.Requests != 1 || m2.SuccessSincePrices != 0 {
		t.Fatalf("m2 = %+v", *m2)
	}
	if !slices.Equal(first.Latencies, []int32{100, 300}) {
		t.Fatalf("latencies = %v, want successes only, sorted", first.Latencies)
	}
	if first.FirstTs != h0.Add(10*time.Minute).Unix() || first.FirstPricedTs != h0.Add(40*time.Minute).Unix() ||
		first.FirstSplitTs != h0.Add(10*time.Minute).Unix() {
		t.Fatalf("first timestamps = %d %d %d", first.FirstTs, first.FirstPricedTs, first.FirstSplitTs)
	}
	if v := got[1].Models[ModelVersion{Model: "m2"}]; v == nil || v.SuccessSincePrices != 1 {
		t.Fatalf("second hour m2 = %+v", got[1].Models)
	}
	if v := got[2].Models[ModelVersion{Model: "m3"}]; v == nil || v.Success != 1 {
		t.Fatalf("an empty client model falls back to the effective model: %+v", got[2].Models)
	}

	again, err := s.RawHours(ctx, h0.Unix(), h0.Add(3*time.Hour).Unix(), now, pricingStart)
	if err != nil {
		t.Fatal(err)
	}
	if again[0] != first {
		t.Fatal("a closed hour must be served from the cache the second time")
	}

	part, err := s.RawHours(ctx, h0.Add(30*time.Minute).Unix(), h0.Add(90*time.Minute).Unix(), now, pricingStart)
	if err != nil {
		t.Fatal(err)
	}
	if len(part) != 2 || part[0].From != h0.Add(30*time.Minute).Unix() || part[0].To != h0.Add(time.Hour).Unix() ||
		part[1].From != h0.Add(time.Hour).Unix() || part[1].To != h0.Add(90*time.Minute).Unix() {
		t.Fatalf("partial spans = %+v", part)
	}
	if tot := part[0].Totals(); tot.Requests != 2 || tot.Success != 1 || tot.Failed != 1 {
		t.Fatalf("cut first hour = %+v, want the 10:40 success and the 10:50 failure", tot)
	}
	if part[0] == first {
		t.Fatal("a cut hour must be read live, not taken from the cache")
	}

	// A different pricing start changes SuccessSincePrices, so the cache is rebuilt.
	early, err := s.RawHours(ctx, h0.Unix(), h0.Add(time.Hour).Unix(), now, h0.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if v := early[0].Models[ModelVersion{Model: "m1"}]; v.SuccessSincePrices != 1 {
		t.Fatalf("pricing start moved: m1 SuccessSincePrices = %d", v.SuccessSincePrices)
	}
}

// The open hour, and an hour that closed too recently for every settlement
// to have landed, are read live on every call.
func TestRawHoursReadsOpenHourLive(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	a := overviewKey(t, s, CreateInput{Name: "a"})
	h0 := overviewH0
	now := h0.Add(time.Hour + 5*time.Minute) // h0 closed five minutes ago
	ctx := context.Background()
	count := func() int64 {
		t.Helper()
		got, err := s.RawHours(ctx, h0.Unix(), now.Unix()+1, now, 0)
		if err != nil {
			t.Fatal(err)
		}
		var n int64
		for _, h := range got {
			n += h.Totals().Requests
		}
		return n
	}
	commitAt(t, s, clock, h0.Add(50*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 1})
	commitAt(t, s, clock, now, a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 1})
	if n := count(); n != 2 {
		t.Fatalf("requests = %d, want 2", n)
	}
	// A settlement that took its timestamp before the hour ended lands late.
	commitAt(t, s, clock, h0.Add(59*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 1})
	commitAt(t, s, clock, now, a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 1})
	if n := count(); n != 4 {
		t.Fatalf("requests = %d, want 4 (recently closed and open hours are live)", n)
	}
}

func TestRawHoursStopsAtRetention(t *testing.T) {
	s, clock := newOverviewTestStore(t, 48*time.Hour)
	a := overviewKey(t, s, CreateInput{Name: "a"})
	now := overviewH0.Add(30 * time.Minute)
	commitAt(t, s, clock, now.Add(-72*time.Hour), a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 1})
	commitAt(t, s, clock, now.Add(-time.Hour), a, CommitInput{Outcome: OutcomeSuccess, InputTokens: 1})
	*clock = now
	if got, want := s.RawCoverageStart(now), now.Add(-48*time.Hour+30*time.Minute).Unix(); got != want {
		t.Fatalf("RawCoverageStart = %d, want %d (first whole hour inside retention)", got, want)
	}
	if s.RawRetentionDays() != 2 {
		t.Fatalf("RawRetentionDays = %d", s.RawRetentionDays())
	}
	got, err := s.RawHours(context.Background(), now.Add(-100*time.Hour).Unix(), now.Unix()+1, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	for _, h := range got {
		if h.Hour < s.RawCoverageStart(now) {
			t.Fatalf("hour %d is before raw coverage", h.Hour)
		}
		n += h.Totals().Requests
	}
	if n != 1 {
		t.Fatalf("requests = %d, want only the one inside retention", n)
	}
}

// The percentiles over per-hour sorted lists equal the percentiles of the
// merged list with the metrics index rule.
func TestLatencyPercentilesMatchMergedSort(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for trial := 0; trial < 50; trial++ {
		var hours []*RawHour
		var all []int32
		for h := 0; h < 1+rng.Intn(6); h++ {
			lat := make([]int32, rng.Intn(40))
			for i := range lat {
				lat[i] = int32(rng.Intn(5000))
			}
			slices.Sort(lat)
			all = append(all, lat...)
			hours = append(hours, &RawHour{Latencies: lat})
		}
		p50, p95, p99, n := LatencyPercentiles(hours)
		if n != len(all) {
			t.Fatalf("n = %d, want %d", n, len(all))
		}
		if n == 0 {
			if p50 != 0 || p95 != 0 || p99 != 0 {
				t.Fatal("no samples must give zeros")
			}
			continue
		}
		slices.Sort(all)
		at := func(p float64) int64 { return int64(all[int(float64(n-1)*p)]) }
		if p50 != at(0.50) || p95 != at(0.95) || p99 != at(0.99) {
			t.Fatalf("trial %d: got %d/%d/%d, want %d/%d/%d", trial, p50, p95, p99, at(0.50), at(0.95), at(0.99))
		}
	}
}

func insertRawEvent(t *testing.T, s *Service, keyID string, ts int64, status string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO request_events(key_id, ts, endpoint, status, input_tokens, total_tokens) VALUES(?,?,?,?,1,1)`,
		keyID, ts, "claude", status); err != nil {
		t.Fatal(err)
	}
}

// Rows are appended as settlements finish, so ts can trail a later row's ts
// by a few seconds. The rowid search must still find every row of a window.
func TestRawWindowToleratesSettlementOrder(t *testing.T) {
	s, _ := newOverviewTestStore(t, 0)
	h0 := overviewH0.Unix()
	// Around the h0+1h boundary, rows are out of ts order by up to 8 seconds.
	tss := []int64{h0 + 3590, h0 + 3605, h0 + 3597, h0 + 3610, h0 + 3599, h0 + 3620, h0 + 7200}
	for _, ts := range tss {
		insertRawEvent(t, s, "k", ts, OutcomeSuccess)
	}
	ctx := context.Background()
	now := time.Unix(h0+5*3600, 0)
	got, err := s.RawHours(ctx, h0, h0+3*3600, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n := got[0].Totals().Requests; n != 3 {
		t.Fatalf("first hour = %d rows, want 3 (3590, 3597, 3599)", n)
	}
	if n := got[1].Totals().Requests; n != 3 {
		t.Fatalf("second hour = %d rows, want 3 (3605, 3610, 3620)", n)
	}
	if ts, ok, err := s.FirstEventInRange(ctx, h0+3600, h0+7200); err != nil || !ok || ts != h0+3605 {
		t.Fatalf("FirstEventInRange = %d %v %v, want %d", ts, ok, err, h0+3605)
	}
	if _, ok, err := s.FirstEventInRange(ctx, h0+7201, h0+9000); err != nil || ok {
		t.Fatalf("empty window: ok=%v err=%v", ok, err)
	}
}

func TestRawUsageByKeySplitsPriceVersions(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	a := overviewKey(t, s, CreateInput{Name: "alpha"})
	h0 := overviewH0
	commitAt(t, s, clock, h0.Add(time.Minute), a, CommitInput{Outcome: OutcomeSuccess, Credits: 10, PriceVersion: 1, InputTokens: 5})
	commitAt(t, s, clock, h0.Add(2*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, Credits: 20, PriceVersion: 2, InputTokens: 5})
	commitAt(t, s, clock, h0.Add(3*time.Minute), a, CommitInput{Outcome: OutcomeFailed, InputTokens: 5})
	commitAt(t, s, clock, h0.Add(40*time.Minute), a, CommitInput{Outcome: OutcomeSuccess, Credits: 99, PriceVersion: 2, InputTokens: 5})
	rows, err := s.RawUsageByKey(context.Background(), h0.Unix(), h0.Add(30*time.Minute).Unix())
	if err != nil {
		t.Fatal(err)
	}
	byVersion := map[int64]KeyVersionUsage{}
	for _, r := range rows {
		if r.KeyID != a || r.Name != "alpha" {
			t.Fatalf("row = %+v", r)
		}
		byVersion[r.Version] = r
	}
	if len(rows) != 3 || byVersion[1].Credits != 10 || byVersion[2].Credits != 20 || byVersion[0].Failed != 1 {
		t.Fatalf("rows = %+v", rows)
	}
}

// Key records come with their current period's usage, never a secret, and
// QuotaLeftBelow looks at every finite limit.
func TestOverviewKeyRecordsAndQuotaLeft(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	now := overviewH0
	*clock = now.Add(-48 * time.Hour)
	credit := overviewKey(t, s, CreateInput{Name: "credit", CreditLimit: 100, ResetPolicy: ResetLifetime})
	daily := overviewKey(t, s, CreateInput{Name: "daily", TokenLimit: 1000, ResetPolicy: ResetDaily})
	requests := overviewKey(t, s, CreateInput{Name: "requests", RequestLimit: 20, ResetPolicy: ResetLifetime})
	free := overviewKey(t, s, CreateInput{Name: "free"})
	commitAt(t, s, clock, now.Add(-time.Hour), credit, CommitInput{Outcome: OutcomeSuccess, Credits: 95})
	commitAt(t, s, clock, now.Add(-30*time.Hour), daily, CommitInput{Outcome: OutcomeSuccess, InputTokens: 950})
	commitAt(t, s, clock, now.Add(-time.Hour), daily, CommitInput{Outcome: OutcomeSuccess, InputTokens: 100})
	for i := 0; i < 19; i++ {
		commitAt(t, s, clock, now.Add(-time.Hour), requests, CommitInput{Outcome: OutcomeSuccess})
	}
	commitAt(t, s, clock, now.Add(-time.Hour), free, CommitInput{Outcome: OutcomeSuccess, InputTokens: 1 << 40, Credits: 1e12})

	records, err := s.OverviewKeyRecords(now)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Record{}
	for _, r := range records {
		if r.Key.KeyPrefix != "" || r.Key.KeyLast4 != "" {
			t.Fatalf("record %s carries secret material", r.Key.Name)
		}
		byName[r.Key.Name] = r
	}
	if len(records) != 4 {
		t.Fatalf("records = %d", len(records))
	}
	if r := byName["daily"]; r.Usage.TotalTokens != 100 {
		t.Fatalf("daily key reads today's period only: %d tokens", r.Usage.TotalTokens)
	}
	for name, want := range map[string]bool{"credit": true, "daily": false, "requests": true, "free": false} {
		if got := byName[name].QuotaLeftBelow(0.10); got != want {
			t.Fatalf("%s: QuotaLeftBelow = %v, want %v", name, got, want)
		}
	}
	if n, err := s.CountModelGroups(); err != nil || n != 0 {
		t.Fatalf("CountModelGroups = %d %v", n, err)
	}
	if _, err := s.CreateModelGroup(ModelGroupInput{Name: "VIP", Models: []string{"m1"}}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountModelGroups(); err != nil || n != 1 {
		t.Fatalf("CountModelGroups = %d %v", n, err)
	}
}

// assertOverviewReadsUnavailable checks that every overview read refuses
// with ErrUnavailable.
func assertOverviewReadsUnavailable(t *testing.T, s *Service) {
	t.Helper()
	ctx, now := context.Background(), time.Now()
	for name, err := range map[string]error{
		"UsageHours":       second(s.UsageHours(ctx, 0, 3600, now)),
		"RawHours":         second(s.RawHours(ctx, 0, 3600, now, 0)),
		"OverviewKeys":     second(s.OverviewKeyRecords(now)),
		"CountModelGroups": second(s.CountModelGroups()),
		"PriceUnits":       second(s.PriceUnits()),
		"UsageByKey":       second(s.UsageByKey(0, 3600, 0, nil)),
		"RawUsageByKey":    second(s.RawUsageByKey(ctx, 0, 3600)),
		"UsageBefore":      second(s.UsageRecordedBefore(3600)),
		"PricedFrom":       second2(s.PricedCreditsFrom(ctx, 3600, now)),
	} {
		if err != ErrUnavailable {
			t.Errorf("%s: err = %v, want ErrUnavailable", name, err)
		}
	}
	if _, _, err := s.FirstUsageHour(); err != ErrUnavailable {
		t.Errorf("FirstUsageHour: err = %v, want ErrUnavailable", err)
	}
	if _, _, err := s.FirstEventInRange(ctx, 0, 3600); err != ErrUnavailable {
		t.Errorf("FirstEventInRange: err = %v, want ErrUnavailable", err)
	}
}

func second[T any](_ T, err error) error { return err }

func second2[T, U any](_ T, _ U, err error) error { return err }

func TestOverviewReadsOnNilService(t *testing.T) {
	var s *Service
	if s.OverviewReadable() {
		t.Fatal("a nil service is not readable")
	}
	assertOverviewReadsUnavailable(t, s)
}

// Without the read-only pool the overview never scans on the writer
// connection: every read refuses. Portal reads keep their fallback.
func TestOverviewReadsRefuseWithoutReadPool(t *testing.T) {
	s, clock := newOverviewTestStore(t, 0)
	id := overviewKey(t, s, CreateInput{Name: "k"})
	commitAt(t, s, clock, overviewH0.Add(10*time.Minute), id, CommitInput{Outcome: OutcomeSuccess, InputTokens: 100, Credits: 1})
	if !s.OverviewReadable() {
		t.Fatal("a store with its read pool must be readable")
	}
	_ = s.ro.Close()
	s.ro = nil
	if s.OverviewReadable() {
		t.Fatal("a store without its read pool must not be readable")
	}
	assertOverviewReadsUnavailable(t, s)
	if s.reader() != s.db {
		t.Fatal("portal reads must still fall back to the main connection")
	}
}
