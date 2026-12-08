package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"kiro-go/metrics"
)

// Kiro-pool outcomes carry the key's name as well as its id, so the keys
// leaderboard can still label a key after it is deleted.
func TestTopKeysEndpointListsPoolTrafficByKey(t *testing.T) {
	metrics.Reset()
	t.Cleanup(metrics.Reset)
	recordKiroMetric(kiroMetric{Endpoint: "claude", Ok: true, ClientIP: "10.0.0.1", ApiKeyID: "k1", ApiKeyName: "laptop", InputTokens: 10, OutputTokens: 5})
	recordKiroMetric(kiroMetric{Endpoint: "claude", Ok: true, ClientIP: "10.0.0.1", ApiKeyID: "k1", ApiKeyName: "laptop"})

	rec := httptest.NewRecorder()
	(&Handler{}).apiGetTopKeys(rec, httptest.NewRequest(http.MethodGet, "/admin/api/top-keys?limit=0&hours=24", nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Keys []metrics.KeyStat `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Keys) != 1 {
		t.Fatalf("keys = %+v, want one", body.Keys)
	}
	k := body.Keys[0]
	if k.KeyID != "k1" || k.Name != "laptop" || k.Requests != 2 || k.TotalTokens != 15 {
		t.Fatalf("row = %+v", k)
	}
	if len(k.IPs) != 1 || k.IPs[0].IP != "10.0.0.1" {
		t.Fatalf("ips = %+v", k.IPs)
	}
}

func TestTopModelsEndpointListsModels(t *testing.T) {
	metrics.Reset()
	t.Cleanup(metrics.Reset)
	recordKiroMetric(kiroMetric{Endpoint: "claude", Model: "claude-sonnet-5-5", Ok: true, ClientIP: "10.0.0.1"})

	rec := httptest.NewRecorder()
	(&Handler{}).apiGetTopModels(rec, httptest.NewRequest(http.MethodGet, "/admin/api/top-models?limit=0&hours=24", nil))
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Models []metrics.TopModelStat `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Models) != 1 || body.Models[0].Model != "claude-sonnet-5-5" || body.Models[0].Requests != 1 {
		t.Fatalf("models = %+v", body.Models)
	}
	if s := body.Models[0].Served; len(s) != 1 || s[0].Provider != metrics.KiroPoolName {
		t.Fatalf("served = %+v, want the Kiro pool", s)
	}
}
