package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kiro-go/apikey"
	"kiro-go/billing"
)

func i64p(v int64) *int64 { return &v }

// commitPriced prices in with book the way the request path does, then stores it.
func commitPriced(t *testing.T, svc *apikey.Service, keyID string, book *billing.Book, in apikey.CommitInput) {
	t.Helper()
	applyPricing(book, &in)
	if err := svc.Commit(keyID, in); err != nil {
		t.Fatal(err)
	}
}

type creditTestEvent struct {
	RequestID string  `json:"requestId"`
	Credits   float64 `json:"credits"`
	Credit    *struct {
		Model      string         `json:"model"`
		Version    int64          `json:"version"`
		Multiplier float64        `json:"multiplier"`
		Lines      []billing.Line `json:"lines"`
		Raw        float64        `json:"raw"`
		Credits    int64          `json:"credits"`
		UnitPrice  float64        `json:"unitPrice"`
		Currency   string         `json:"currency"`
	} `json:"credit"`
}

func TestPortalEventsExplainCreditsWithTheirOwnPriceVersion(t *testing.T) {
	h, svc := testKeyHandler(t)
	key, secret, err := svc.Create(apikey.CreateInput{Name: "buyer", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	v1, err := svc.SavePriceBook(billing.Default(), "test", "")
	if err != nil {
		t.Fatal(err)
	}
	h.pricing = billing.NewCatalog(v1)

	// Opus 5.5 under v1: 626,300 cache read × 0.05 + 2,300 1h write × 2 + 125 output × 5 = 36,540, × 2.
	opusTurn := apikey.CommitInput{
		RequestID: "opus-v1", Outcome: apikey.OutcomeSuccess, Endpoint: "claude", StatusCode: 200,
		ClientModel: "claude-opus-5-thinking", EffectiveModel: "claude-opus-5-5",
		InputTokens: 628600, OutputTokens: 125, CacheReadTokens: i64p(626300), CacheWriteTokens: i64p(2300), CacheWrite1hTokens: i64p(2300),
	}
	commitPriced(t, svc, key.Key.ID, h.priceBook(), opusTurn)

	// A price change must not re-explain the old request with the new prices.
	edited := billing.Default()
	edited.Published = true
	for i := range edited.Models {
		if edited.Models[i].Model == "claude-opus-5-5" {
			edited.Models[i].Multiplier = 3
		}
	}
	v2, err := svc.SavePriceBook(edited, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	h.pricing.Set(v2)
	// Write tier not reported: billed at the 5-minute weight.
	commitPriced(t, svc, key.Key.ID, h.priceBook(), apikey.CommitInput{
		RequestID: "fable-v2", Outcome: apikey.OutcomeSuccess, Endpoint: "claude", StatusCode: 200,
		ClientModel: "claude-fable-5-2", InputTokens: 1000, OutputTokens: 10, CacheReadTokens: i64p(900), CacheWriteTokens: i64p(50),
	})
	commitPriced(t, svc, key.Key.ID, h.priceBook(), apikey.CommitInput{
		RequestID: "unpriced", Outcome: apikey.OutcomeSuccess, Endpoint: "openai", StatusCode: 200,
		ClientModel: "gpt-unpriced", InputTokens: 500, OutputTokens: 5,
	})
	// Recorded before credit pricing: no version, no breakdown.
	if err := svc.Commit(key.Key.ID, apikey.CommitInput{
		RequestID: "legacy", Outcome: apikey.OutcomeSuccess, Endpoint: "claude", StatusCode: 200,
		ClientModel: "claude-opus-5-5", InputTokens: 10, OutputTokens: 1,
	}); err != nil {
		t.Fatal(err)
	}

	rec := portalGet(t, h, portalCookie(t, h, secret), "/portal/api/events?range=24H")
	body := rec.Body.String()
	for _, internal := range []string{"priceVersion", "PriceVersion", "cacheWrite1hTokens", "CacheWrite1hTokens"} {
		if strings.Contains(body, internal) {
			t.Fatalf("internal field %q leaked: %s", internal, body)
		}
	}
	var page struct {
		Items []creditTestEvent `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	got := map[string]creditTestEvent{}
	for _, ev := range page.Items {
		got[ev.RequestID] = ev
	}

	opus := got["opus-v1"]
	if opus.Credit == nil || opus.Credits != 73080 {
		t.Fatalf("opus event %+v", opus)
	}
	c := opus.Credit
	if c.Version != v1.Version || c.Model != "claude-opus-5-5" || c.Multiplier != 2 || c.Credits != 73080 || c.Raw != 73080 {
		t.Fatalf("opus breakdown %+v", *c)
	}
	// v1 is the unpublished seed: no list price for it.
	if c.UnitPrice != 0 || c.Currency != "" {
		t.Fatalf("unpublished version must not carry a price: %+v", *c)
	}
	wantLines := []billing.Line{
		{Kind: billing.KindCacheRead, Tokens: 626300, Weight: 0.05, Units: 31315},
		{Kind: billing.KindCacheWrite1h, Tokens: 2300, Weight: 2, Units: 4600},
		{Kind: billing.KindOutput, Tokens: 125, Weight: 5, Units: 625},
	}
	if len(c.Lines) != len(wantLines) {
		t.Fatalf("opus lines %+v", c.Lines)
	}
	for i := range wantLines {
		if c.Lines[i] != wantLines[i] {
			t.Fatalf("opus line %d = %+v, want %+v", i, c.Lines[i], wantLines[i])
		}
	}

	fable := got["fable-v2"]
	if fable.Credit == nil || fable.Credit.Version != v2.Version || fable.Credit.UnitPrice != 4400 || fable.Credit.Currency != "VND" {
		t.Fatalf("fable breakdown %+v", fable.Credit)
	}
	// 50 uncached + 900 × 0.05 + 50 × 1.25 (5m) + 10 × 5 = 207.5, × 4 = 830.
	if fable.Credits != 830 || fable.Credit.Credits != 830 || fable.Credit.Lines[2].Kind != billing.KindCacheWrite5m {
		t.Fatalf("fable %v credits, lines %+v", fable.Credits, fable.Credit.Lines)
	}

	for _, id := range []string{"unpriced", "legacy"} {
		if ev, ok := got[id]; !ok || ev.Credit != nil {
			t.Fatalf("%s must have no breakdown: %+v", id, ev)
		}
	}
}

func TestExplainCreditsHidesBreakdownsThatDoNotAddUp(t *testing.T) {
	book := billing.Default()
	book.Version = 5
	book.Prepare()
	ev := apikey.PublicEvent{
		ClientModel: "claude-sonnet-5-5", InputTokens: 2000, OutputTokens: 100,
		CacheReadTokens: i64p(1000), CacheWriteTokens: i64p(500), PriceVersion: 5,
	}
	// 500 + 1000 × 0.05 + 500 × 1.25 + 100 × 5 = 1,675
	ev.Credits = 1675
	if got := explainCredits(&book, ev); got == nil || got.Credits != 1675 {
		t.Fatalf("matching charge: %+v", got)
	}
	for name, mutate := range map[string]func(*apikey.PublicEvent){
		"charged differently": func(e *apikey.PublicEvent) { e.Credits = 1676 },
		"other version":       func(e *apikey.PublicEvent) { e.PriceVersion = 4 },
		"not priced":          func(e *apikey.PublicEvent) { e.PriceVersion = 0 },
		"model not in book":   func(e *apikey.PublicEvent) { e.ClientModel = "gone" },
	} {
		e := ev
		mutate(&e)
		if got := explainCredits(&book, e); got != nil {
			t.Fatalf("%s: breakdown %+v must be hidden", name, got)
		}
	}
	if explainCredits(nil, ev) != nil {
		t.Fatal("no book, no breakdown")
	}
}

func TestPriceBookAtReadsEachVersionOnce(t *testing.T) {
	h, svc := testKeyHandler(t)
	old, err := svc.SavePriceBook(billing.Default(), "test", "")
	if err != nil {
		t.Fatal(err)
	}
	active, err := svc.SavePriceBook(billing.Default(), "test", "")
	if err != nil {
		t.Fatal(err)
	}
	h.pricing = billing.NewCatalog(active)
	if b := h.priceBookAt(active.Version); b != h.priceBook() {
		t.Fatal("the active version must come from the catalog")
	}
	first := h.priceBookAt(old.Version)
	if first == nil || first.Version != old.Version {
		t.Fatalf("old version %+v", first)
	}
	if again := h.priceBookAt(old.Version); again != first {
		t.Fatal("a loaded version must be served from memory")
	}
	if h.priceBookAt(999) != nil || h.priceBookAt(0) != nil {
		t.Fatal("unknown and zero versions have no book")
	}
	h.portalBooks.mu.Lock()
	e, ok := h.portalBooks.books[999]
	h.portalBooks.mu.Unlock()
	if !ok || e.book != nil || !e.retryAt.IsZero() {
		t.Fatalf("a version that is not stored is remembered as missing: %+v %v", e, ok)
	}
	if (&Handler{}).priceBookAt(1) != nil {
		t.Fatal("bare handler")
	}

	// A full cache makes room for one version instead of forgetting them all.
	h.portalBooks.mu.Lock()
	h.portalBooks.books = make(map[int64]portalBookEntry, portalBookCacheCap)
	for v := int64(1000); len(h.portalBooks.books) < portalBookCacheCap; v++ {
		h.portalBooks.books[v] = portalBookEntry{}
	}
	h.portalBooks.mu.Unlock()
	if b := h.priceBookAt(old.Version); b == nil || b.Version != old.Version {
		t.Fatalf("reload into a full cache: %+v", b)
	}
	h.portalBooks.mu.Lock()
	n, has := len(h.portalBooks.books), h.portalBooks.books[old.Version].book != nil
	h.portalBooks.mu.Unlock()
	if n != portalBookCacheCap || !has {
		t.Fatalf("cache size %d (cap %d), holds the new version: %v", n, portalBookCacheCap, has)
	}
}

func TestPortalSSECarriesCreditBreakdown(t *testing.T) {
	h, svc := testKeyHandler(t)
	key, secret, err := svc.Create(apikey.CreateInput{Name: "buyer", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	book, err := svc.SavePriceBook(billing.Default(), "test", "")
	if err != nil {
		t.Fatal(err)
	}
	h.pricing = billing.NewCatalog(book)

	srv := httptest.NewServer(http.HandlerFunc(h.handlePortal))
	t.Cleanup(srv.Close)
	res, err := http.Post(srv.URL+"/portal/api/session", "application/json", strings.NewReader(`{"key":"`+secret+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	cookies := res.Cookies()
	_ = res.Body.Close()
	stream, cancel := openPortalSSE(t, srv, cookies, "", "")
	defer cancel()
	defer stream.Body.Close()

	commitPriced(t, svc, key.Key.ID, h.priceBook(), apikey.CommitInput{
		RequestID: "live-1", Outcome: apikey.OutcomeSuccess, Endpoint: "claude", StatusCode: 200,
		ClientModel: "claude-sonnet-5-5", InputTokens: 100, OutputTokens: 10,
	})
	frames := readSSE(stream.Body, func(fs []sseFrame) bool {
		for _, f := range fs {
			if f.Event == "request" {
				return true
			}
		}
		return false
	}, 3*time.Second)
	var live creditTestEvent
	for _, f := range frames {
		if f.Event == "request" {
			if err := json.Unmarshal([]byte(f.Data), &live); err != nil {
				t.Fatal(err)
			}
		}
	}
	// 100 input + 10 output × 5 = 150
	if live.RequestID != "live-1" || live.Credit == nil || live.Credit.Credits != 150 || len(live.Credit.Lines) != 2 {
		t.Fatalf("live event %+v (frames %+v)", live, frames)
	}
}
