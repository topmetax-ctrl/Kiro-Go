package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kiro-go/apikey"
	"kiro-go/config"
)

func restrictKey(t *testing.T, env *reservationEnv, models ...string) {
	t.Helper()
	list := append([]string{}, models...)
	if _, err := env.svc.Update(env.rec.Key.ID, apikey.UpdateInput{AllowedModels: &list}); err != nil {
		t.Fatal(err)
	}
}

// A key limited to other models is refused on every inference endpoint with a
// 403 that names the model and points at the administrator. The refusal is a
// rejected admission: it holds no reservation and consumes no request quota.
func TestModelAccess_DeniedOnEveryInferenceEndpoint(t *testing.T) {
	env := newReservationEnv(t, 10)
	restrictKey(t, env, "claude-opus-5")

	cases := []struct {
		path, body, errType string
	}{
		{"/v1/messages", reservationClaudeBody, "permission_error"},
		{"/v1/chat/completions", reservationOpenAIBody, "permission_error"},
		{"/v1/responses", reservationResponsesBody, "permission_error"},
	}
	for _, tc := range cases {
		rec := env.post(tc.path, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, tc.errType) || !strings.Contains(body, "claude-sonnet-4.5") || !strings.Contains(body, "administrator") {
			t.Fatalf("%s: body=%s", tc.path, body)
		}
	}

	u := env.usage()
	if u.RequestsReserved != 0 || u.RequestsTotal != 0 || u.RequestsRejected != 3 {
		t.Fatalf("usage after denials: %+v", u)
	}
	events := env.events()
	if len(events) != 3 {
		t.Fatalf("events=%d", len(events))
	}
	for _, ev := range events {
		if ev.ErrorCode != apikey.ErrorModelNotAllowed || ev.ClientModel != "claude-sonnet-4.5" || ev.Status != apikey.OutcomeRejected {
			t.Fatalf("event %+v", ev)
		}
	}
}

// A listed model passes the gate and reaches normal handling (here: no Kiro
// account, so 503), proving the check does not block granted models.
func TestModelAccess_GrantedModelPassesGate(t *testing.T) {
	env := newReservationEnv(t, 10)
	restrictKey(t, env, "claude-sonnet-4.5", "claude-opus-5")
	rec := env.post("/v1/messages", reservationClaudeBody)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// Without a list the key keeps today's behaviour.
func TestModelAccess_UnrestrictedKeyUnchanged(t *testing.T) {
	env := newReservationEnv(t, 10)
	rec := env.post("/v1/chat/completions", reservationOpenAIBody)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("unrestricted key refused: %s", rec.Body.String())
	}
}

// /v1/models is not filtered by the key's list.
func TestModelAccess_ModelListingNotFiltered(t *testing.T) {
	env := newReservationEnv(t, 10)
	restrictKey(t, env, "claude-opus-5")
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+env.secret)
	rec := httptest.NewRecorder()
	env.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	other := 0
	for _, m := range body.Data {
		if m.ID != "claude-opus-5" {
			other++
		}
	}
	if other == 0 {
		t.Fatalf("listing was filtered: %s", rec.Body.String())
	}
}

func adminCall(t *testing.T, h *Handler, method, path, body string) map[string]interface{} {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Admin-Password", config.GetPassword())
	rec := httptest.NewRecorder()
	h.handleAdminAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s: status=%d body=%s", method, path, rec.Code, rec.Body.String())
	}
	out := map[string]interface{}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func viewModels(v interface{}) string {
	m, _ := v.(map[string]interface{})
	list, _ := m["allowedModels"].([]interface{})
	parts := make([]string, len(list))
	for i, x := range list {
		parts[i], _ = x.(string)
	}
	return strings.Join(parts, ",")
}

func TestAdminApiKeyAllowedModelsRoundTrip(t *testing.T) {
	h, _ := testKeyHandler(t)
	created := adminCall(t, h, http.MethodPost, "/admin/api/api-keys",
		`{"name":"scoped","allowedModels":["m2"," m1 ","m2"]}`)
	if got := viewModels(created["apiKey"]); got != "m1,m2" {
		t.Fatalf("create view: %q", got)
	}
	id, _ := created["id"].(string)

	// The list toggle sends only "enabled"; the list must survive it.
	updated := adminCall(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"enabled":false}`)
	if got := viewModels(updated["apiKey"]); got != "m1,m2" {
		t.Fatalf("toggle dropped list: %q", got)
	}
	updated = adminCall(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"allowedModels":[]}`)
	if got := viewModels(updated["apiKey"]); got != "" {
		t.Fatalf("clear: %q", got)
	}

	batch := adminCall(t, h, http.MethodPost, "/admin/api/api-keys/batch",
		`{"count":2,"name":"team","allowedModels":["m1"]}`)
	keys, _ := batch["keys"].([]interface{})
	if len(keys) != 2 {
		t.Fatalf("batch: %v", batch)
	}
	for _, k := range keys {
		if got := viewModels(k.(map[string]interface{})["apiKey"]); got != "m1" {
			t.Fatalf("batch view: %q", got)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/admin/api/api-keys",
		strings.NewReader(`{"name":"bad","allowedModels":["`+strings.Repeat("x", 300)+`"]}`))
	req.Header.Set("X-Admin-Password", config.GetPassword())
	rec := httptest.NewRecorder()
	h.handleAdminAPI(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("over-long model name: status=%d", rec.Code)
	}
}

func TestAdminApiKeyModelOptions(t *testing.T) {
	h, _ := testKeyHandler(t)
	providers := []config.UpstreamProvider{{ID: "u1", Name: "u1", BaseURL: "http://127.0.0.1:1", Enabled: true}}
	routes := []config.ModelRoute{
		{ID: "r1", Model: "live-model", Enabled: true, Targets: []config.RouteTarget{{UpstreamID: "u1", Enabled: true}}},
		{ID: "r2", Model: "parked-model", Enabled: false, Targets: []config.RouteTarget{{UpstreamID: "u1", Enabled: true}}},
	}
	if err := config.UpdateUpstreamConfig(providers, routes); err != nil {
		t.Fatal(err)
	}
	out := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/model-options", "")
	join := func(v interface{}) string {
		list, _ := v.([]interface{})
		parts := []string{}
		for _, x := range list {
			s, _ := x.(string)
			parts = append(parts, s)
		}
		return strings.Join(parts, ",")
	}
	models, unlisted := join(out["models"]), join(out["unlisted"])
	if !strings.Contains(models, "live-model") || !strings.Contains(models, "parked-model") {
		t.Fatalf("models=%q", models)
	}
	if unlisted != "parked-model" {
		t.Fatalf("unlisted=%q", unlisted)
	}
}
