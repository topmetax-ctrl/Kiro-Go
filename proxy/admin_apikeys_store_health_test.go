package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"kiro-go/apikey"
)

func TestAdminListReportsStoreHealth(t *testing.T) {
	apikey.ResetObservabilityForTest()
	t.Cleanup(apikey.ResetObservabilityForTest)
	h, _ := testKeyHandler(t)
	rec := httptest.NewRecorder()
	h.apiListApiKeys(rec, httptest.NewRequest(http.MethodGet, "/admin/api/api-keys", nil))
	var body struct {
		StoreHealth *apikey.StoreHealth `json:"storeHealth"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.StoreHealth == nil || body.StoreHealth.Status != apikey.StoreStatusOK {
		t.Fatalf("storeHealth missing or not ok: %s", rec.Body.String())
	}
}
