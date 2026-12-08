package proxy

// The admin round-trip contract for UpstreamProvider.CapabilityCatalog: the
// panel GETs every provider and POSTs them all back, so the field must be in the
// GET projection or any unrelated edit would clear it. An unknown catalog name is
// refused at the write boundary instead of being stored and silently ignored.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"kiro-go/config"
)

func adminUpstreamsCall(t *testing.T, h *Handler, method string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/admin/api/upstreams", bytes.NewReader(body))
	req.Header.Set("X-Admin-Password", "pw")
	h.handleAdminAPI(rec, req)
	return rec
}

func TestCapabilityCatalogSurvivesAdminRoundTrip(t *testing.T) {
	if err := config.Init(filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatalf("config.Init: %v", err)
	}
	if err := config.UpdateSettings("", false, "pw"); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	providers := []config.UpstreamProvider{
		{ID: "p-cat", Name: "with-catalog", BaseURL: "http://a", ApiKey: "secret-a", Enabled: true, CapabilityCatalog: "anthropic"},
		{ID: "p-none", Name: "without", BaseURL: "http://b", ApiKey: "secret-b", Enabled: true},
	}
	if err := config.UpdateUpstreamConfig(providers, nil); err != nil {
		t.Fatalf("UpdateUpstreamConfig: %v", err)
	}
	h := &Handler{}

	getRec := adminUpstreamsCall(t, h, http.MethodGet, nil)
	if getRec.Code != 200 {
		t.Fatalf("GET status = %d: %s", getRec.Code, getRec.Body.String())
	}
	var loaded struct {
		Providers []map[string]interface{} `json:"providers"`
		Routes    []config.ModelRoute      `json:"routes"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &loaded); err != nil {
		t.Fatalf("GET body: %v", err)
	}
	for _, p := range loaded.Providers {
		if _, present := p["capabilityCatalog"]; !present {
			t.Fatalf("capabilityCatalog missing from the GET projection of %v", p["id"])
		}
		delete(p, "connections")
	}

	body, _ := json.Marshal(map[string]interface{}{"providers": loaded.Providers, "routes": loaded.Routes})
	if rec := adminUpstreamsCall(t, h, http.MethodPost, body); rec.Code != 200 {
		t.Fatalf("POST status = %d: %s", rec.Code, rec.Body.String())
	}
	stored, _ := config.GetUpstreamConfig()
	got := map[string]string{}
	for _, p := range stored {
		got[p.ID] = p.CapabilityCatalog
	}
	if got["p-cat"] != "anthropic" || got["p-none"] != "" {
		t.Errorf("catalogs after round trip = %v", got)
	}

	// An unknown catalog is refused and nothing is written.
	loaded.Providers[0]["capabilityCatalog"] = "no-such-catalog"
	body, _ = json.Marshal(map[string]interface{}{"providers": loaded.Providers, "routes": loaded.Routes})
	if rec := adminUpstreamsCall(t, h, http.MethodPost, body); rec.Code != 400 {
		t.Fatalf("unknown catalog: status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	stored, _ = config.GetUpstreamConfig()
	for _, p := range stored {
		if p.ID == "p-cat" && p.CapabilityCatalog != "anthropic" {
			t.Errorf("a refused save must not change the stored catalog, got %q", p.CapabilityCatalog)
		}
	}
}
