package proxy

import (
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"

	"kiro-go/apikey"
	"kiro-go/config"
)

// createKeyAPI creates a key through the admin API and returns its id.
func createKeyAPI(t *testing.T, h *Handler, body string) string {
	t.Helper()
	out := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", body)
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("create: %v", out)
	}
	return id
}

func viewOf(t *testing.T, body map[string]interface{}) map[string]interface{} {
	t.Helper()
	v, ok := body["apiKey"].(map[string]interface{})
	if !ok {
		t.Fatalf("no apiKey in %v", body)
	}
	return v
}

func num(v interface{}) float64 {
	f, _ := v.(float64)
	return f
}

func TestAdminQuotaGrantEndpoint(t *testing.T) {
	h, _ := testKeyHandler(t)
	id := createKeyAPI(t, h, `{"name":"g","tokenLimit":1000,"requestLimit":5}`)
	periodic := createKeyAPI(t, h, `{"name":"p","tokenLimit":1000,"resetPolicy":"daily"}`)
	path := "/admin/api/api-keys/" + id + "/quota-grant"

	code, body := adminDo(t, h, http.MethodPost, path, `{"kind":"tokens","amount":500,"reason":"top-up","opId":"grant-op-0001"}`)
	if code != http.StatusOK || body["success"] != true || body["replayed"] != false {
		t.Fatalf("grant: %d %v", code, body)
	}
	if v := viewOf(t, body); num(v["tokenLimit"]) != 1500 || num(v["requestLimit"]) != 5 || num(v["tokensUsed"]) != 0 {
		t.Fatalf("view after grant %v", v)
	}
	ev, _ := body["event"].(map[string]interface{})
	keys := make([]string, 0, len(ev))
	for k := range ev {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "action,actor,amount,changes,id,ip,kind,reason,ts" {
		t.Fatalf("event fields %v", keys)
	}
	if ev["action"] != "grant" || ev["kind"] != "tokens" || num(ev["amount"]) != 500 || ev["reason"] != "top-up" ||
		ev["actor"] != "admin" || ev["ip"] != "192.0.2.1" || num(ev["id"]) == 0 || num(ev["ts"]) == 0 {
		t.Fatalf("event %v", ev)
	}
	change, _ := ev["changes"].(map[string]interface{})["tokenLimit"].(map[string]interface{})
	if num(change["from"]) != 1000 || num(change["to"]) != 1500 {
		t.Fatalf("grant change %v", ev["changes"])
	}

	code, again := adminDo(t, h, http.MethodPost, path, `{"kind":"tokens","amount":500,"opId":"grant-op-0001"}`)
	replayed, _ := again["event"].(map[string]interface{})
	if code != http.StatusOK || again["replayed"] != true || num(replayed["id"]) != num(ev["id"]) || num(viewOf(t, again)["tokenLimit"]) != 1500 {
		t.Fatalf("replay: %d %v", code, again)
	}

	cases := []struct {
		name, path, body string
		status           int
		code             string
	}{
		{"op conflict", path, `{"kind":"tokens","amount":501,"opId":"grant-op-0001"}`, http.StatusConflict, "op_conflict"},
		{"kind", path, `{"kind":"usd","amount":1,"opId":"grant-op-0002"}`, http.StatusBadRequest, "invalid_kind"},
		{"kind type", path, `{"kind":7,"amount":1,"opId":"grant-op-0002"}`, http.StatusBadRequest, "invalid_kind"},
		{"amount missing", path, `{"kind":"tokens","opId":"grant-op-0002"}`, http.StatusBadRequest, "invalid_amount"},
		{"amount negative", path, `{"kind":"tokens","amount":-1,"opId":"grant-op-0002"}`, http.StatusBadRequest, "invalid_amount"},
		{"amount string", path, `{"kind":"tokens","amount":"5","opId":"grant-op-0002"}`, http.StatusBadRequest, "invalid_amount"},
		{"amount too large", path, `{"kind":"tokens","amount":1e400,"opId":"grant-op-0002"}`, http.StatusBadRequest, "invalid_amount"},
		{"op id", path, `{"kind":"tokens","amount":1,"opId":"x"}`, http.StatusBadRequest, "invalid_op_id"},
		{"reason", path, `{"kind":"tokens","amount":1,"opId":"grant-op-0002","reason":"` + strings.Repeat("r", 501) + `"}`, http.StatusBadRequest, "invalid_reason"},
		{"limit not set", path, `{"kind":"credits","amount":1,"opId":"grant-op-0002"}`, http.StatusConflict, "limit_not_set"},
		{"periodic", "/admin/api/api-keys/" + periodic + "/quota-grant", `{"kind":"tokens","amount":1,"opId":"grant-op-0002"}`, http.StatusConflict, "periodic_key"},
		{"unknown key", "/admin/api/api-keys/nope/quota-grant", `{"kind":"tokens","amount":1,"opId":"grant-op-0002"}`, http.StatusNotFound, ""},
	}
	for _, tc := range cases {
		code, body := adminDo(t, h, http.MethodPost, tc.path, tc.body)
		if code != tc.status || body["error"] == "" || (tc.code != "" && body["code"] != tc.code) {
			t.Fatalf("%s: %d %v", tc.name, code, body)
		}
	}
	if code, body := adminDo(t, h, http.MethodGet, "/admin/api/api-keys/"+id, ""); code != http.StatusOK || num(body["tokenLimit"]) != 1500 {
		t.Fatalf("refused grants changed the key: %v", body)
	}

	noStore := &Handler{}
	if code, _ := adminDo(t, noStore, http.MethodPost, path, `{"kind":"tokens","amount":1,"opId":"grant-op-0003"}`); code != http.StatusNotImplemented {
		t.Fatalf("without the key store: %d", code)
	}
}

func TestAdminApiKeyEventsEndpoint(t *testing.T) {
	h, _ := testKeyHandler(t)
	id := createKeyAPI(t, h, `{"name":"hist","tokenLimit":100}`)
	adminCall(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"enabled":false,"reason":"paused"}`)
	adminCall(t, h, http.MethodPost, "/admin/api/api-keys/"+id+"/quota-grant", `{"kind":"tokens","amount":5,"opId":"events-op-1"}`)
	rotated := adminCall(t, h, http.MethodPost, "/admin/api/api-keys/"+id+"/rotate", "")
	secret, _ := rotated["key"].(string)
	adminCall(t, h, http.MethodDelete, "/admin/api/api-keys/"+id, "")

	actions := func(body map[string]interface{}) (out []string, ids []int64) {
		list, _ := body["events"].([]interface{})
		for _, e := range list {
			m := e.(map[string]interface{})
			out = append(out, m["action"].(string))
			ids = append(ids, int64(num(m["id"])))
		}
		return out, ids
	}
	all := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+id+"/events", "")
	got, ids := actions(all)
	if strings.Join(got, ",") != "delete,rotate,grant,update,create" || all["hasMore"] != false {
		t.Fatalf("events of a deleted key: %v hasMore=%v", got, all["hasMore"])
	}
	first := all["events"].([]interface{})[3].(map[string]interface{})
	if first["reason"] != "paused" || first["ip"] != "192.0.2.1" || first["actor"] != "admin" {
		t.Fatalf("update event %v", first)
	}

	page := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+id+"/events?limit=2", "")
	if got, _ := actions(page); strings.Join(got, ",") != "delete,rotate" || page["hasMore"] != true {
		t.Fatalf("page 1 %v %v", got, page["hasMore"])
	}
	next := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+id+"/events?limit=2&before="+strconv.FormatInt(ids[1], 10), "")
	if got, _ := actions(next); strings.Join(got, ",") != "grant,update" || next["hasMore"] != true {
		t.Fatalf("page 2 %v %v", got, next["hasMore"])
	}
	empty := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/never-existed/events", "")
	if list, ok := empty["events"].([]interface{}); !ok || len(list) != 0 || empty["hasMore"] != false {
		t.Fatalf("unknown key %v", empty)
	}
	if code, body := adminDo(t, h, http.MethodGet, "/admin/api/api-keys/"+id+"/events?before=abc", ""); code != http.StatusBadRequest || body["code"] != "invalid_cursor" {
		t.Fatalf("bad cursor %d %v", code, body)
	}

	req := adminRaw(t, h, http.MethodGet, "/admin/api/api-keys/"+id+"/events", "")
	if strings.Contains(req, "sk-") || (secret != "" && strings.Contains(req, secret)) {
		t.Fatalf("events expose key material: %s", req)
	}
}

// adminRaw returns the raw body of an admin call that must succeed.
func adminRaw(t *testing.T, h *Handler, method, path, body string) string {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Admin-Password", config.GetPassword())
	rec := httptest.NewRecorder()
	h.handleAdminAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestAdminApiKeyUpdateExpectAndValidation(t *testing.T) {
	h, _ := testKeyHandler(t)
	id := createKeyAPI(t, h, `{"name":"k","tokenLimit":100,"creditLimit":2,"requestLimit":3}`)
	path := "/admin/api/api-keys/" + id
	adminCall(t, h, http.MethodPost, path+"/quota-grant", `{"kind":"tokens","amount":50,"opId":"expect-op-1"}`)

	code, body := adminDo(t, h, http.MethodPut, path, `{"name":"renamed","tokenLimit":120,"expect":{"name":"k","tokenLimit":100}}`)
	if code != http.StatusConflict || body["code"] != "conflict" || strList(body["fields"]) != "tokenLimit" {
		t.Fatalf("stale expect: %d %v", code, body)
	}
	if v := viewOf(t, body); v["name"] != "k" || num(v["tokenLimit"]) != 150 {
		t.Fatalf("conflict view %v", v)
	}

	// A form that only renames keeps every limit, including the grant.
	out := adminCall(t, h, http.MethodPut, path, `{"name":"renamed","reason":"tidy","expect":{"name":"k"}}`)
	if v := viewOf(t, out); v["name"] != "renamed" || num(v["tokenLimit"]) != 150 || num(v["creditLimit"]) != 2 || num(v["requestLimit"]) != 3 {
		t.Fatalf("rename view %v", v)
	}

	cases := []struct{ name, body, code, field string }{
		{"negative tokens", `{"tokenLimit":-1}`, "invalid_limit", "tokenLimit"},
		{"fractional tokens", `{"tokenLimit":1.5}`, "invalid_limit", "tokenLimit"},
		{"tokens over max", `{"tokenLimit":10000000000000000}`, "invalid_limit", "tokenLimit"},
		{"negative credits", `{"creditLimit":-0.5}`, "invalid_limit", "creditLimit"},
		{"credits over max", `{"creditLimit":1e16}`, "invalid_limit", "creditLimit"},
		{"credits overflow", `{"creditLimit":1e400}`, "invalid_limit", "creditLimit"},
		{"requests over max", `{"requestLimit":1e16}`, "invalid_limit", "requestLimit"},
		{"reason", `{"name":"x","reason":"` + strings.Repeat("r", 501) + `"}`, "invalid_reason", ""},
	}
	for _, tc := range cases {
		code, body := adminDo(t, h, http.MethodPut, path, tc.body)
		if code != http.StatusBadRequest || body["code"] != tc.code || (tc.field != "" && body["field"] != tc.field) {
			t.Fatalf("%s: %d %v", tc.name, code, body)
		}
	}
	if code, body := adminDo(t, h, http.MethodPut, "/admin/api/api-keys/nope", `{"name":"x"}`); code != http.StatusNotFound {
		t.Fatalf("unknown key %d %v", code, body)
	}
	got := adminCall(t, h, http.MethodGet, path, "")
	if got["name"] != "renamed" || num(got["tokenLimit"]) != 150 {
		t.Fatalf("refused updates wrote %v", got)
	}
}

func TestAdminApiKeyCreateValidation(t *testing.T) {
	h, _ := testKeyHandler(t)
	cases := []struct{ path, body, field string }{
		{"/admin/api/api-keys", `{"name":"a","tokenLimit":-1}`, "tokenLimit"},
		{"/admin/api/api-keys", `{"name":"a","creditLimit":1e16}`, "creditLimit"},
		{"/admin/api/api-keys", `{"name":"a","requestLimit":"many"}`, "requestLimit"},
		{"/admin/api/api-keys/batch", `{"count":2,"creditLimit":-1}`, "creditLimit"},
		{"/admin/api/api-keys/batch", `{"count":2,"tokenLimit":1.5}`, "tokenLimit"},
	}
	for _, tc := range cases {
		code, body := adminDo(t, h, http.MethodPost, tc.path, tc.body)
		if code != http.StatusBadRequest || body["code"] != "invalid_limit" || body["field"] != tc.field {
			t.Fatalf("%s %s: %d %v", tc.path, tc.body, code, body)
		}
	}
	if list := adminCall(t, h, http.MethodGet, "/admin/api/api-keys", ""); num(list["total"]) != 0 {
		t.Fatalf("refused creates stored keys: %v", list["total"])
	}

	// The config-file fallback checks the same limits.
	mustInitConfig(t)
	legacy := &Handler{}
	if code, body := adminDo(t, legacy, http.MethodPost, "/admin/api/api-keys", `{"name":"c","tokenLimit":-5}`); code != http.StatusBadRequest || body["code"] != "invalid_limit" {
		t.Fatalf("config create: %d %v", code, body)
	}
	created := adminCall(t, legacy, http.MethodPost, "/admin/api/api-keys", `{"name":"c","tokenLimit":5}`)
	cid, _ := created["id"].(string)
	if code, body := adminDo(t, legacy, http.MethodPut, "/admin/api/api-keys/"+cid, `{"creditLimit":-1}`); code != http.StatusBadRequest || body["field"] != "creditLimit" {
		t.Fatalf("config update: %d %v", code, body)
	}
	if code, body := adminDo(t, legacy, http.MethodPost, "/admin/api/api-keys/batch", `{"count":2,"tokenLimit":-1}`); code != http.StatusBadRequest || body["code"] != "invalid_limit" {
		t.Fatalf("config batch: %d %v", code, body)
	}
}

func TestAdminResetUsageEndpoint(t *testing.T) {
	h, svc := testKeyHandler(t)
	fixed := createKeyAPI(t, h, `{"name":"f","tokenLimit":100}`)
	daily := createKeyAPI(t, h, `{"name":"d","tokenLimit":100,"resetPolicy":"daily"}`)
	for _, id := range []string{fixed, daily} {
		if err := svc.Commit(id, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 9}); err != nil {
			t.Fatal(err)
		}
	}
	code, body := adminDo(t, h, http.MethodPost, "/admin/api/api-keys/"+fixed+"/reset-usage", "")
	if code != http.StatusConflict || body["code"] != "reset_lifetime" || body["error"] == "" {
		t.Fatalf("lifetime reset: %d %v", code, body)
	}
	if got := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+fixed, ""); num(got["tokensUsed"]) != 9 {
		t.Fatalf("refused reset changed usage %v", got)
	}

	out := adminCall(t, h, http.MethodPost, "/admin/api/api-keys/"+daily+"/reset-usage", "")
	v := viewOf(t, out)
	life, _ := v["lifetimeUsage"].(map[string]interface{})
	if num(v["tokensUsed"]) != 0 || num(v["requestsCount"]) != 0 || num(life["tokens"]) != 9 || num(life["requests"]) != 1 {
		t.Fatalf("periodic reset view %v", v)
	}
	if code, _ := adminDo(t, h, http.MethodPost, "/admin/api/api-keys/nope/reset-usage", ""); code != http.StatusNotFound {
		t.Fatalf("unknown key reset: %d", code)
	}
	events := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+daily+"/events", "")
	ev := events["events"].([]interface{})[0].(map[string]interface{})
	tokens, _ := ev["changes"].(map[string]interface{})["tokensUsed"].(map[string]interface{})
	if ev["action"] != "reset" || num(tokens["from"]) != 9 || num(tokens["to"]) != 0 {
		t.Fatalf("reset event %v", ev)
	}
}

func TestAdminApiKeyViewPeriodAndModeFilter(t *testing.T) {
	h, svc := testKeyHandler(t)
	fixed := createKeyAPI(t, h, `{"name":"fixed","tokenLimit":100}`)
	monthly := createKeyAPI(t, h, `{"name":"monthly","requestLimit":10,"resetPolicy":"monthly"}`)
	createKeyAPI(t, h, `{"name":"open"}`)
	if err := svc.Commit(fixed, apikey.CommitInput{Outcome: apikey.OutcomeSuccess, InputTokens: 4, Credits: 1}); err != nil {
		t.Fatal(err)
	}

	f := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+fixed, "")
	life, _ := f["lifetimeUsage"].(map[string]interface{})
	if pe, ok := f["periodEnd"]; !ok || num(pe) != 0 || num(life["tokens"]) != 4 || num(life["credits"]) != 1 || num(life["requests"]) != 1 {
		t.Fatalf("fixed view %v", f)
	}
	m := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+monthly, "")
	if num(m["periodEnd"]) <= 0 {
		t.Fatalf("monthly view periodEnd %v", m["periodEnd"])
	}
	for mode, want := range map[string]string{"fixed": "fixed", "recurring": "monthly", "unlimited": "open"} {
		list := adminCall(t, h, http.MethodGet, "/admin/api/api-keys?mode="+mode, "")
		items, _ := list["apiKeys"].([]interface{})
		var names []string
		for _, it := range items {
			names = append(names, it.(map[string]interface{})["name"].(string))
		}
		if strings.Join(names, ",") != want || num(list["total"]) != 1 {
			t.Fatalf("mode %s: %v", mode, names)
		}
		if _, ok := items[0].(map[string]interface{})["lifetimeUsage"]; !ok {
			t.Fatalf("list item without lifetimeUsage")
		}
	}
}

// Sub-paths never fall into the /api-keys/{id} handlers.
func TestAdminApiKeySubPathRouting(t *testing.T) {
	h, _ := testKeyHandler(t)
	id := createKeyAPI(t, h, `{"name":"r","tokenLimit":10}`)
	for _, tc := range []struct{ method, suffix, body string }{
		{http.MethodPut, "/quota-grant", `{"name":"hijack"}`},
		{http.MethodPut, "/events", `{"name":"hijack"}`},
		{http.MethodDelete, "/events", ""},
		{http.MethodDelete, "/quota-grant", ""},
		{http.MethodGet, "/quota-grant", ""},
		{http.MethodPost, "/events", ""},
	} {
		code, body := adminDo(t, h, tc.method, "/admin/api/api-keys/"+id+tc.suffix, tc.body)
		if code != http.StatusNotFound || body["error"] != "Not Found" {
			t.Fatalf("%s %s: %d %v", tc.method, tc.suffix, code, body)
		}
	}
	got := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+id, "")
	if got["name"] != "r" {
		t.Fatalf("key changed by a sub-path call: %v", got)
	}
}
