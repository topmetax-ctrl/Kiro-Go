package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"kiro-go/apikey"
	"kiro-go/billing"
	"kiro-go/config"
)

func pricingCall(t *testing.T, h *Handler, method, path, body string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Admin-Password", config.GetPassword())
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func pricedAdminHandler(t *testing.T) *Handler {
	t.Helper()
	h, _ := testKeyHandler(t)
	h.initPricing()
	return h
}

// A fresh store is seeded with the default book as version 1, unpublished, by
// "system"; the admin read returns it with its preview, versions and the
// route models the editor can offer.
func TestAdminPricingGetSeedsDefaultBook(t *testing.T) {
	h := pricedAdminHandler(t)
	rec := pricingCall(t, h, http.MethodGet, "/admin/api/pricing", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got adminPricingResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Book.Version != 1 || got.Book.Published || len(got.Book.Models) == 0 {
		t.Fatalf("book version=%d published=%v models=%d", got.Book.Version, got.Book.Published, len(got.Book.Models))
	}
	if len(got.Versions) != 1 || got.Versions[0].Author != "system" || got.Versions[0].Note != "initial price book" {
		t.Fatalf("versions %+v", got.Versions)
	}
	if got.RouteModels == nil || len(got.Preview.Models) != len(got.Book.Models) {
		t.Fatalf("routeModels=%v preview models=%d", got.RouteModels, len(got.Preview.Models))
	}
	if !strings.Contains(rec.Body.String(), `"routeModels":[`) {
		t.Fatalf("routeModels must be an array: %s", rec.Body.String())
	}

	// A restart loads the saved book instead of seeding another one.
	h.initPricing()
	if b := h.priceBook(); b == nil || b.Version != 1 {
		t.Fatalf("reload %+v", b)
	}
}

// Saving publishes a new immutable version that the request path uses at
// once; an invalid book is refused with every field problem.
func TestAdminPricingPutValidatesAndPublishes(t *testing.T) {
	h := pricedAdminHandler(t)

	bad := billing.Default()
	bad.Models[0].Multiplier = 0
	bad.Currency = "dollars"
	body, _ := json.Marshal(map[string]interface{}{"book": bad, "note": "broken"})
	rec := pricingCall(t, h, http.MethodPut, "/admin/api/pricing", string(body), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid book: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var fe pricingFieldsError
	if err := json.Unmarshal(rec.Body.Bytes(), &fe); err != nil {
		t.Fatal(err)
	}
	fields := map[string]bool{}
	for _, f := range fe.Fields {
		fields[f.Field] = true
	}
	if fe.Error == "" || !fields["currency"] || !fields["models[0].multiplier"] {
		t.Fatalf("fields %+v", fe)
	}
	if rec := pricingCall(t, h, http.MethodPut, "/admin/api/pricing", `{"book":`, nil); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), `"fields"`) {
		t.Fatalf("malformed body: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if b := h.priceBook(); b.Version != 1 {
		t.Fatalf("a refused save changed the active book to %d", b.Version)
	}

	good := billing.Default()
	good.Published = true
	good.Models[1].Multiplier = 1.5
	body, _ = json.Marshal(map[string]interface{}{"book": good, "note": "go live"})
	rec = pricingCall(t, h, http.MethodPut, "/admin/api/pricing", string(body), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("save: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var saved struct {
		Book    billing.Book       `json:"book"`
		Preview billing.PublicBook `json:"preview"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Book.Version != 2 || !saved.Book.Published || saved.Preview.Version != 2 {
		t.Fatalf("saved %+v", saved.Book)
	}
	if b := h.priceBook(); b.Version != 2 || !b.Published {
		t.Fatalf("active book not replaced: %+v", b)
	}
	m, ok := h.priceBook().Lookup("claude-sonnet-5")
	if !ok || m.Multiplier != 1.5 {
		t.Fatalf("new price not active: %+v", m)
	}

	// Versions stay readable and unchanged; unknown ones are 404.
	rec = pricingCall(t, h, http.MethodGet, "/admin/api/pricing/versions/1", "", nil)
	var v1 struct {
		Book billing.Book `json:"book"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &v1) != nil || v1.Book.Version != 1 || v1.Book.Published {
		t.Fatalf("version 1: status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, p := range []string{"/admin/api/pricing/versions/99", "/admin/api/pricing/versions/abc", "/admin/api/pricing/versions/0"} {
		if rec := pricingCall(t, h, http.MethodGet, p, "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status=%d", p, rec.Code)
		}
	}
	rec = pricingCall(t, h, http.MethodGet, "/admin/api/pricing", "", nil)
	var list adminPricingResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Versions) != 2 || list.Versions[0].Version != 2 || list.Versions[0].Author != "admin (192.0.2.1)" || list.Versions[0].Note != "go live" {
		t.Fatalf("versions %+v", list.Versions)
	}
}

// Preview prices an unsaved draft without storing it.
func TestAdminPricingPreview(t *testing.T) {
	h := pricedAdminHandler(t)
	draft := billing.Default()
	draft.Models[1].Multiplier = 3
	body, _ := json.Marshal(map[string]interface{}{"book": draft})
	rec := pricingCall(t, h, http.MethodPost, "/admin/api/pricing/preview", string(body), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var pb billing.PublicBook
	if err := json.Unmarshal(rec.Body.Bytes(), &pb); err != nil {
		t.Fatal(err)
	}
	if len(pb.Models) != len(draft.Models) {
		t.Fatalf("preview must include hidden rows: %d of %d", len(pb.Models), len(draft.Models))
	}
	if h.priceBook().Version != 1 {
		t.Fatal("preview saved the draft")
	}
	draft.Models[0].Model = ""
	body, _ = json.Marshal(map[string]interface{}{"book": draft})
	if rec := pricingCall(t, h, http.MethodPost, "/admin/api/pricing/preview", string(body), nil); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "models[0].model") {
		t.Fatalf("invalid draft: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// The public read model is 404 until a published book exists, then cacheable
// with a version ETag that revalidates with 304. Only visible rows are shown.
func TestPublicPricingPublishedOnlyWithETag(t *testing.T) {
	h := pricedAdminHandler(t)
	rec := pricingCall(t, h, http.MethodGet, "/api/pricing", "", nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"pricing_not_published"`) {
		t.Fatalf("unpublished: status=%d body=%s", rec.Code, rec.Body.String())
	}

	good := billing.Default()
	good.Published = true
	body, _ := json.Marshal(map[string]interface{}{"book": good})
	if rec := pricingCall(t, h, http.MethodPut, "/admin/api/pricing", string(body), nil); rec.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body.String())
	}

	rec = pricingCall(t, h, http.MethodGet, "/api/pricing", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("published: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("ETag") != `"pricing-v2"` || rec.Header().Get("Cache-Control") != "public, max-age=60" {
		t.Fatalf("headers %v", rec.Header())
	}
	var pb billing.PublicBook
	if err := json.Unmarshal(rec.Body.Bytes(), &pb); err != nil {
		t.Fatal(err)
	}
	for _, m := range pb.Models {
		if !m.Visible {
			t.Fatalf("hidden row %s is public", m.Model)
		}
	}
	if pb.Version != 2 || len(pb.Models) == 0 || len(pb.Models) == len(good.Models) {
		t.Fatalf("public book version=%d models=%d", pb.Version, len(pb.Models))
	}

	for _, inm := range []string{`"pricing-v2"`, `W/"pricing-v2"`, `"x", "pricing-v2"`} {
		rec = pricingCall(t, h, http.MethodGet, "/api/pricing", "", map[string]string{"If-None-Match": inm})
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("If-None-Match %s: status=%d", inm, rec.Code)
		}
	}
	rec = pricingCall(t, h, http.MethodGet, "/api/pricing", "", map[string]string{"If-None-Match": `"pricing-v1"`})
	if rec.Code != http.StatusOK {
		t.Fatalf("stale tag: status=%d", rec.Code)
	}
	if rec := pricingCall(t, h, http.MethodPost, "/api/pricing", "{}", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: status=%d", rec.Code)
	}
}

// The public page serves only its own files.
func TestPricingPageServesOnlyItsFiles(t *testing.T) {
	h := pricedAdminHandler(t)
	for _, p := range []string{"/pricing/app.js", "/pricing/admin.html", "/pricing/pricing.js.map", "/pricing/locales/en.json"} {
		if rec := pricingCall(t, h, http.MethodGet, p, "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status=%d", p, rec.Code)
		}
	}
}

// Values beyond the editor's caps are refused with a field error instead of
// being saved and breaking the public read model; an oversized body is
// refused before it is decoded.
func TestAdminPricingRefusesOutOfRangeValues(t *testing.T) {
	h := pricedAdminHandler(t)
	huge := billing.Default()
	huge.UnitPrice = 1.7e308
	huge.Published = true
	body, _ := json.Marshal(map[string]interface{}{"book": huge})
	for _, call := range []struct{ method, path string }{
		{http.MethodPut, "/admin/api/pricing"},
		{http.MethodPost, "/admin/api/pricing/preview"},
	} {
		rec := pricingCall(t, h, call.method, call.path, string(body), nil)
		var fe pricingFieldsError
		if rec.Code != http.StatusBadRequest || json.Unmarshal(rec.Body.Bytes(), &fe) != nil {
			t.Fatalf("%s %s: status=%d body=%s", call.method, call.path, rec.Code, rec.Body.String())
		}
		found := false
		for _, f := range fe.Fields {
			found = found || (f.Field == "unitPrice" && f.Code == billing.CodeMaxValue)
		}
		if !found {
			t.Fatalf("%s %s: fields %+v, want unitPrice max_value", call.method, call.path, fe.Fields)
		}
	}
	if h.priceBook().Version != 1 {
		t.Fatal("an out-of-range book was saved")
	}

	big := `{"book":{"currency":"USD","note":"` + strings.Repeat("x", maxPricingBody) + `"}}`
	for _, call := range []struct{ method, path string }{
		{http.MethodPut, "/admin/api/pricing"},
		{http.MethodPost, "/admin/api/pricing/preview"},
	} {
		rec := pricingCall(t, h, call.method, call.path, big, nil)
		if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), `"fields"`) {
			t.Fatalf("%s %s oversized: status=%d body=%.200s", call.method, call.path, rec.Code, rec.Body.String())
		}
	}
}

// pricingSave stores book through the admin API and returns its version.
func pricingSave(t *testing.T, h *Handler, book billing.Book, note string) int64 {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{"book": book, "note": note})
	rec := pricingCall(t, h, http.MethodPut, "/admin/api/pricing", string(body), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("save: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var saved struct {
		Book billing.Book `json:"book"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	return saved.Book.Version
}

func pricingChanges(t *testing.T, h *Handler, path string) (pricingChangesResponse, string) {
	t.Helper()
	rec := pricingCall(t, h, http.MethodGet, path, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", path, rec.Code, rec.Body.String())
	}
	var got pricingChangesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got, rec.Body.String()
}

// Each version lists what changed against the one before it (or a chosen
// one) and what that does to the typical request on every model.
func TestAdminPricingChanges(t *testing.T) {
	h := pricedAdminHandler(t)

	// The seed has nothing to compare: no base, no changes, and the turn
	// cost of every model on the new side only.
	first, raw := pricingChanges(t, h, "/admin/api/pricing/versions/1/changes")
	if first.Version.Version != 1 || first.Version.Author != "system" || first.Base != nil || len(first.Changes) != 0 {
		t.Fatalf("first version %+v", first)
	}
	if !strings.Contains(raw, `"base":null`) || !strings.Contains(raw, `"changes":[]`) {
		t.Fatalf("first version must encode base null and changes []: %s", raw)
	}
	if len(first.TurnCost) != len(billing.Default().Models) || first.TurnCost[0].BeforeCredits != nil || first.TurnCost[0].AfterCredits == nil {
		t.Fatalf("first version turn cost %+v", first.TurnCost)
	}

	edited := billing.Default()
	edited.UnitPrice = 5000
	edited.Packages[1].Price = 200_000
	edited.Models = append(edited.Models[:5], billing.ModelPrice{Model: "claude-x-1", Multiplier: 1, Visible: true})
	v2 := pricingSave(t, h, edited, "raise list price")

	got, _ := pricingChanges(t, h, "/admin/api/pricing/versions/2/changes")
	if got.Version.Version != v2 || got.Version.Author != "admin (192.0.2.1)" || got.Version.Note != "raise list price" || got.Version.Models != 6 {
		t.Fatalf("version meta %+v", got.Version)
	}
	if got.Base == nil || got.Base.Version != 1 || got.Base.Author != "system" {
		t.Fatalf("base meta %+v", got.Base)
	}
	want := []billing.Change{
		{Scope: billing.ScopeBook, Field: "unitPrice", Kind: billing.ChangeChanged, Before: 4400.0, After: 5000.0},
		{Scope: billing.ScopeModel, Key: "claude-x-1", Kind: billing.ChangeAdded},
		{Scope: billing.ScopeModel, Key: "claude-fable-5", Kind: billing.ChangeRemoved},
		{Scope: billing.ScopePackage, Key: "Pro", Field: "price", Kind: billing.ChangeChanged, Before: 210_000.0, After: 200_000.0},
	}
	if !reflect.DeepEqual(got.Changes, want) {
		t.Fatalf("changes\n got %#v\nwant %#v", got.Changes, want)
	}
	byModel := map[string]billing.TurnCost{}
	for _, r := range got.TurnCost {
		byModel[r.Model] = r
	}
	fable := byModel["claude-fable-5-2"]
	if fable.BeforeCredits == nil || *fable.BeforeCredits != 193600 || fable.DeltaPct == nil || *fable.DeltaPct != 13.64 {
		t.Fatalf("fable turn cost %+v", fable)
	}
	if r := byModel["claude-x-1"]; r.BeforeCredits != nil || r.AfterCredits == nil || r.DeltaPct != nil {
		t.Fatalf("added model turn cost %+v", r)
	}
	if r := byModel["claude-fable-5"]; r.AfterCredits != nil || r.BeforeCredits == nil || r.DeltaPct != nil {
		t.Fatalf("removed model turn cost %+v", r)
	}
	if last := got.TurnCost[len(got.TurnCost)-1]; last.Model != "claude-fable-5" {
		t.Fatalf("removed models come last: %+v", got.TurnCost)
	}

	// An unchanged save lists nothing; against= compares with any version.
	v3 := pricingSave(t, h, edited, "")
	same, _ := pricingChanges(t, h, "/admin/api/pricing/versions/3/changes")
	if v3 != 3 || same.Base == nil || same.Base.Version != 2 || len(same.Changes) != 0 {
		t.Fatalf("unchanged save %+v", same)
	}
	chosen, _ := pricingChanges(t, h, "/admin/api/pricing/versions/3/changes?against=1")
	if chosen.Base == nil || chosen.Base.Version != 1 || !reflect.DeepEqual(chosen.Changes, want) {
		t.Fatalf("against=1 %+v", chosen)
	}

	// The plain version read still works next to the changes route.
	if rec := pricingCall(t, h, http.MethodGet, "/admin/api/pricing/versions/3", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("version read: status=%d", rec.Code)
	}
}

func TestAdminPricingChangesErrors(t *testing.T) {
	h := pricedAdminHandler(t)
	cases := []struct {
		path   string
		status int
		code   string
	}{
		{"/admin/api/pricing/versions/abc/changes", http.StatusBadRequest, "invalid_version"},
		{"/admin/api/pricing/versions/0/changes", http.StatusBadRequest, "invalid_version"},
		{"/admin/api/pricing/versions/-2/changes", http.StatusBadRequest, "invalid_version"},
		{"/admin/api/pricing/versions//changes", http.StatusBadRequest, "invalid_version"},
		{"/admin/api/pricing/versions/1/changes?against=x", http.StatusBadRequest, "invalid_version"},
		{"/admin/api/pricing/versions/1/changes?against=0", http.StatusBadRequest, "invalid_version"},
		{"/admin/api/pricing/versions/1/changes?against=", http.StatusBadRequest, "invalid_version"},
		{"/admin/api/pricing/versions/99/changes", http.StatusNotFound, "version_not_found"},
		{"/admin/api/pricing/versions/1/changes?against=99", http.StatusNotFound, "version_not_found"},
	}
	for _, c := range cases {
		rec := pricingCall(t, h, http.MethodGet, c.path, "", nil)
		var body struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if rec.Code != c.status || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Code != c.code || body.Error == "" {
			t.Errorf("%s: status=%d body=%s, want %d %s", c.path, rec.Code, rec.Body.String(), c.status, c.code)
		}
	}
	if rec := pricingCall(t, h, http.MethodPost, "/admin/api/pricing/versions/1/changes", "", nil); rec.Code == http.StatusOK {
		t.Fatalf("POST must not answer the changes route: %d", rec.Code)
	}
}

// Every field problem the save and preview endpoints report carries a code
// the admin UI can translate.
func TestAdminPricingFieldErrorsCarryCodes(t *testing.T) {
	h := pricedAdminHandler(t)
	long, _ := json.Marshal(map[string]interface{}{"book": billing.Default(), "note": strings.Repeat("n", apikey.MaxPriceBookNote+1)})
	cases := []struct {
		name, method, path, body string
		field, code              string
	}{
		{"save without book", http.MethodPut, "/admin/api/pricing", `{"note":"x"}`, "book", billing.CodeRequired},
		{"preview without book", http.MethodPost, "/admin/api/pricing/preview", `{}`, "book", billing.CodeRequired},
		{"malformed save", http.MethodPut, "/admin/api/pricing", `{"book":`, "book", billing.CodeInvalidJSON},
		{"malformed preview", http.MethodPost, "/admin/api/pricing/preview", `[1]`, "book", billing.CodeInvalidJSON},
		{"long note", http.MethodPut, "/admin/api/pricing", string(long), "note", billing.CodeTooLong},
	}
	for _, c := range cases {
		rec := pricingCall(t, h, c.method, c.path, c.body, nil)
		var fe pricingFieldsError
		if rec.Code != http.StatusBadRequest || json.Unmarshal(rec.Body.Bytes(), &fe) != nil || len(fe.Fields) != 1 {
			t.Fatalf("%s: status=%d body=%s", c.name, rec.Code, rec.Body.String())
		}
		if f := fe.Fields[0]; f.Field != c.field || f.Code != c.code || f.Message == "" {
			t.Fatalf("%s: field error %+v, want %s %s", c.name, f, c.field, c.code)
		}
	}
	rec := pricingCall(t, h, http.MethodPut, "/admin/api/pricing", string(long), nil)
	var fe pricingFieldsError
	_ = json.Unmarshal(rec.Body.Bytes(), &fe)
	if args := fe.Fields[0].Args; len(args) != 1 || args[0] != float64(apikey.MaxPriceBookNote) {
		t.Fatalf("note error must carry its limit: %v", args)
	}
}

// The author of a save is the admin and the address the allowlist checked;
// an address that does not parse is left out.
func TestPricingAuthorNamesTheClientAddress(t *testing.T) {
	mustInitConfig(t)
	cases := map[string]string{
		"203.0.113.5:4433":  "admin (203.0.113.5)",
		"[2001:db8::1]:443": "admin (2001:db8::1)",
		"not-an-address":    "admin",
	}
	for remote, want := range cases {
		req := httptest.NewRequest(http.MethodPut, "/admin/api/pricing", nil)
		req.RemoteAddr = remote
		if got := pricingAuthor(req); got != want {
			t.Errorf("%s: author %q, want %q", remote, got, want)
		}
	}

	// Behind a trusted proxy the address comes from a header, which can carry
	// anything: an IPv6 zone is free text and is dropped, junk is left out.
	on, off := true, false
	if err := config.UpdateSecuritySettings(nil, &on, nil, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = config.UpdateSecuritySettings(nil, &off, nil, nil) })
	headers := map[string]string{
		"198.51.100.7":                         "admin (198.51.100.7)",
		"fe80::1%<img src=x onerror=1>":        "admin (fe80::1)",
		"fe80::1%" + strings.Repeat("z", 5000): "admin (fe80::1)",
		"<script>":                             "admin",
	}
	for header, want := range headers {
		req := httptest.NewRequest(http.MethodPut, "/admin/api/pricing", nil)
		req.Header.Set("CF-Connecting-IP", header)
		if got := pricingAuthor(req); got != want {
			t.Errorf("CF-Connecting-IP %.40q: author %q, want %q", header, got, want)
		}
	}
}
