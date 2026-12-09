package proxy

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kiro-go/apikey"
	"kiro-go/billing"
	"kiro-go/config"
)

func portalGet(t *testing.T, h *Handler, ck *http.Cookie, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	h.handlePortal(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", path, rec.Code, rec.Body.String())
	}
	return rec
}

// The summary carries the list price only once the book is published, the
// same rule as the public pricing page; a key without a credit limit still
// gets it, so the buyer can value what was spent.
func TestPortalSummaryCreditPrice(t *testing.T) {
	h, svc := testKeyHandler(t)
	_, secret, err := svc.Create(apikey.CreateInput{Name: "unlimited", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	ck := portalCookie(t, h, secret)
	summary := func() map[string]json.RawMessage {
		var body map[string]json.RawMessage
		if err := json.Unmarshal(portalGet(t, h, ck, "/portal/api/summary").Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}

	// No pricing set up at all, then the unpublished seed: no price.
	if got := string(summary()["creditPrice"]); got != "null" {
		t.Fatalf("no book: creditPrice %s", got)
	}
	h.initPricing()
	if got := string(summary()["creditPrice"]); got != "null" {
		t.Fatalf("unpublished book: creditPrice %s", got)
	}

	book := billing.Default()
	book.Published = true
	saved, err := svc.SavePriceBook(book, "admin", "publish")
	if err != nil {
		t.Fatal(err)
	}
	h.pricing.Set(saved)
	body := summary()
	if got, want := string(body["creditPrice"]), fmt.Sprintf(`{"unitPrice":4400,"currency":"VND","unitName":"credit","version":%d}`, saved.Version); got != want {
		t.Fatalf("published book: creditPrice %s, want %s", got, want)
	}
	if string(body["creditLimit"]) != "0" {
		t.Fatalf("an unlimited key reports no credit limit: %s", body["creditLimit"])
	}
}

// The usage answer adds the per-model credit breakdown over the same range
// and filters as the series, from this key's raw events only.
func TestPortalUsageByModel(t *testing.T) {
	h, svc := testKeyHandler(t)
	a, secret, err := svc.Create(apikey.CreateInput{Name: "alice", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := svc.Create(apikey.CreateInput{Name: "bob", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	commit := func(keyID, model string, credits float64, in, out int64) {
		t.Helper()
		if err := svc.Commit(keyID, apikey.CommitInput{
			Outcome: apikey.OutcomeSuccess, Endpoint: "claude", ClientModel: model, EffectiveModel: model,
			InputTokens: in, OutputTokens: out, Credits: credits, StatusCode: 200,
		}); err != nil {
			t.Fatal(err)
		}
	}
	commit(a.Key.ID, "claude-sonnet-5", 1000, 100, 10)
	commit(a.Key.ID, "claude-opus-5-thinking", 5000, 200, 20)
	commit(a.Key.ID, "claude-opus-5-thinking", 5000, 200, 20)
	commit(b.Key.ID, "claude-fable-5-2", 99999, 1, 1)
	ck := portalCookie(t, h, secret)

	var body struct {
		From        int64               `json:"from"`
		ByModel     []apikey.ModelUsage `json:"byModel"`
		ByModelFrom int64               `json:"byModelFrom"`
	}
	rec := portalGet(t, h, ck, "/portal/api/usage?range=24H")
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := "[{claude-opus-5-thinking 2 10000 400 40 440} {claude-sonnet-5 1 1000 100 10 110}]"
	if got := fmt.Sprint(body.ByModel); got != want {
		t.Fatalf("byModel %s, want %s", got, want)
	}
	if body.ByModelFrom != body.From {
		t.Fatalf("a range inside retention starts where asked: byModelFrom %d from %d", body.ByModelFrom, body.From)
	}

	rec = portalGet(t, h, ck, "/portal/api/usage?range=24H&model=claude-sonnet-5")
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(body.ByModel); got != "[{claude-sonnet-5 1 1000 100 10 110}]" {
		t.Fatalf("filtered byModel %s", got)
	}

	// A range older than raw retention starts at the retention boundary, and
	// an empty breakdown is an empty list.
	now := time.Now().Unix()
	from := now - 40*24*3600
	rec = portalGet(t, h, ck, fmt.Sprintf("/portal/api/usage?range=CUSTOM&from=%d&to=%d", from, now-35*24*3600))
	if !strings.Contains(rec.Body.String(), `"byModel":[]`) {
		t.Fatalf("empty breakdown must be []: %s", rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if retention := now - 30*24*3600; body.ByModelFrom < retention-5 || body.ByModelFrom > retention+5 {
		t.Fatalf("byModelFrom %d, want the raw retention start near %d", body.ByModelFrom, retention)
	}
}

// The per-model breakdown is an add-on to the usage answer: when it cannot be
// read, the series still answers and the breakdown is null, instead of the
// whole page failing.
func TestPortalUsageSurvivesBreakdownFailure(t *testing.T) {
	mustInitConfig(t)
	on := true
	if err := config.UpdateSettingsPatch(nil, &on, ""); err != nil {
		t.Fatal(err)
	}
	pepper, err := config.GetOrCreateAPIKeyPepper()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "apikeys.db")
	svc, err := apikey.Open(path, pepper, apikey.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	h := &Handler{keys: svc}
	a, secret, err := svc.Create(apikey.CreateInput{Name: "alice", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Commit(a.Key.ID, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, Endpoint: "claude",
		ClientModel: "m", InputTokens: 5, Credits: 5, StatusCode: 200}); err != nil {
		t.Fatal(err)
	}
	ck := portalCookie(t, h, secret)

	// Lose the raw events table only. A 30-day series reads the hourly
	// rollup, so it still works; the breakdown reads raw events and fails.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`ALTER TABLE request_events RENAME TO request_events_lost`); err != nil {
		t.Fatal(err)
	}

	rec := portalGet(t, h, ck, "/portal/api/usage?range=30D")
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if string(body["byModel"]) != "null" || string(body["byModelFrom"]) != "null" {
		t.Fatalf("breakdown must be null: byModel=%s byModelFrom=%s", body["byModel"], body["byModelFrom"])
	}
	var points []apikey.SeriesPoint
	if err := json.Unmarshal(body["points"], &points); err != nil || len(points) == 0 || string(body["source"]) != `"`+apikey.SourceHourly+`"` {
		t.Fatalf("the series must still answer: source=%s points=%d err=%v", body["source"], len(points), err)
	}
	var credits float64
	for _, p := range points {
		credits += p.Credits
	}
	if credits != 5 {
		t.Fatalf("series credits %v, want 5", credits)
	}
}
