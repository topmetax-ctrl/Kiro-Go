package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kiro-go/config"
)

// adminDo calls the admin API and returns the status and decoded body,
// whatever the status.
func adminDo(t *testing.T, h *Handler, method, path, body string) (int, map[string]interface{}) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Admin-Password", config.GetPassword())
	rec := httptest.NewRecorder()
	h.handleAdminAPI(rec, req)
	out := map[string]interface{}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: status=%d body=%q: %v", method, path, rec.Code, rec.Body.String(), err)
	}
	return rec.Code, out
}

func strList(v interface{}) string {
	list, _ := v.([]interface{})
	parts := make([]string, len(list))
	for i, x := range list {
		parts[i], _ = x.(string)
	}
	return strings.Join(parts, ",")
}

func createGroupAPI(t *testing.T, h *Handler, name string, models ...string) string {
	t.Helper()
	b, _ := json.Marshal(map[string]interface{}{"name": name, "models": models})
	out := adminCall(t, h, http.MethodPost, "/admin/api/model-groups", string(b))
	g, _ := out["group"].(map[string]interface{})
	id, _ := g["id"].(string)
	if id == "" {
		t.Fatalf("create group: %v", out)
	}
	return id
}

func postAs(h *Handler, secret, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Adding a model to a group lets every key holding it call the model at once,
// while a key holding only another group is still refused.
func TestModelGroupEditReachesGate(t *testing.T) {
	env := newReservationEnv(t, 0)
	vip := createGroupAPI(t, env.h, "VIP", "claude-opus-5")
	pub := createGroupAPI(t, env.h, "Công khai", "claude-haiku-4-5")

	adminCall(t, env.h, http.MethodPut, "/admin/api/api-keys/"+env.rec.Key.ID, `{"modelGroups":["`+vip+`"],"extraModels":[]}`)
	created := adminCall(t, env.h, http.MethodPost, "/admin/api/api-keys", `{"name":"public","modelGroups":["`+pub+`"]}`)
	pubSecret, _ := created["key"].(string)

	if rec := postAs(env.h, env.secret, "/v1/messages", reservationClaudeBody); rec.Code != http.StatusForbidden {
		t.Fatalf("before edit: status=%d body=%s", rec.Code, rec.Body.String())
	}

	out := adminCall(t, env.h, http.MethodPut, "/admin/api/model-groups/"+vip,
		`{"name":"VIP","description":"","models":["claude-opus-5","claude-sonnet-4.5"]}`)
	if n, _ := out["keysUpdated"].(float64); n != 1 {
		t.Fatalf("keysUpdated: %v", out)
	}

	// Past the gate there is no Kiro account, so 503 proves the gate let it in.
	if rec := postAs(env.h, env.secret, "/v1/messages", reservationClaudeBody); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("VIP key after edit: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec := postAs(env.h, pubSecret, "/v1/chat/completions", reservationOpenAIBody)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "administrator") {
		t.Fatalf("public key: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminModelGroupsCRUD(t *testing.T) {
	h, _ := testKeyHandler(t)

	out := adminCall(t, h, http.MethodPost, "/admin/api/model-groups",
		`{"name":" VIP ","description":"paid","models":["m2","m1","m2"]}`)
	if out["success"] != true {
		t.Fatalf("create: %v", out)
	}
	g, _ := out["group"].(map[string]interface{})
	vip, _ := g["id"].(string)
	if !strings.HasPrefix(vip, "mg_") || g["name"] != "VIP" || g["description"] != "paid" || strList(g["models"]) != "m1,m2" {
		t.Fatalf("group view: %v", g)
	}
	if g["keyCount"] != float64(0) || g["createdAt"] == float64(0) || g["updatedAt"] == float64(0) {
		t.Fatalf("group view counters: %v", g)
	}
	pub := createGroupAPI(t, h, "basic", "m3")

	list := adminCall(t, h, http.MethodGet, "/admin/api/model-groups", "")
	groups, _ := list["groups"].([]interface{})
	if len(groups) != 2 || groups[0].(map[string]interface{})["name"] != "basic" {
		t.Fatalf("list: %v", list)
	}

	code, body := adminDo(t, h, http.MethodPost, "/admin/api/model-groups", `{"name":"vip","models":["m1"]}`)
	if code != http.StatusConflict || body["code"] != "name_taken" || body["error"] == "" {
		t.Fatalf("duplicate: %d %v", code, body)
	}
	code, body = adminDo(t, h, http.MethodPost, "/admin/api/model-groups", `{"name":"empty","models":[]}`)
	if code != http.StatusBadRequest || body["error"] == "" {
		t.Fatalf("zero models: %d %v", code, body)
	}
	code, _ = adminDo(t, h, http.MethodPost, "/admin/api/model-groups", `{"name":`)
	if code != http.StatusBadRequest {
		t.Fatalf("bad JSON: %d", code)
	}
	code, _ = adminDo(t, h, http.MethodPut, "/admin/api/model-groups/mg_nope", `{"name":"x","models":["m1"]}`)
	if code != http.StatusNotFound {
		t.Fatalf("update missing: %d", code)
	}
	code, body = adminDo(t, h, http.MethodPut, "/admin/api/model-groups/"+vip, `{"name":"BASIC","models":["m1"]}`)
	if code != http.StatusConflict || body["code"] != "name_taken" {
		t.Fatalf("rename onto another: %d %v", code, body)
	}
	code, _ = adminDo(t, h, http.MethodDelete, "/admin/api/model-groups/mg_nope", "")
	if code != http.StatusNotFound {
		t.Fatalf("delete missing: %d", code)
	}

	key := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"k","modelGroups":["`+vip+`"]}`)
	keyID, _ := key["id"].(string)
	code, body = adminDo(t, h, http.MethodDelete, "/admin/api/model-groups/"+vip, "")
	if code != http.StatusConflict || body["code"] != "group_in_use" || body["keyCount"] != float64(1) {
		t.Fatalf("delete in use: %d %v", code, body)
	}

	upd := adminCall(t, h, http.MethodPut, "/admin/api/model-groups/"+vip, `{"name":"VIP","models":["m1","m4"]}`)
	ug, _ := upd["group"].(map[string]interface{})
	if upd["keysUpdated"] != float64(1) || ug["keyCount"] != float64(1) || strList(ug["models"]) != "m1,m4" {
		t.Fatalf("update: %v", upd)
	}
	got := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+keyID, "")
	if strList(got["allowedModels"]) != "m1,m4" {
		t.Fatalf("member key after group edit: %v", got)
	}

	// Swap the key to the other group, then the first one can go.
	adminCall(t, h, http.MethodPost, "/admin/api/model-groups/assign", `{"keyIds":["`+keyID+`"],"add":["`+pub+`"],"remove":["`+vip+`"]}`)
	if out := adminCall(t, h, http.MethodDelete, "/admin/api/model-groups/"+vip, ""); out["success"] != true {
		t.Fatalf("delete: %v", out)
	}
}

func TestAdminModelGroupsAssign(t *testing.T) {
	h, _ := testKeyHandler(t)
	vip := createGroupAPI(t, h, "VIP", "opus")
	pub := createGroupAPI(t, h, "Public", "haiku")
	a := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"a","allowedModels":["old"]}`)
	b := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"b"}`)
	c := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"c","modelGroups":["`+vip+`"]}`)
	aID, _ := a["id"].(string)
	bID, _ := b["id"].(string)
	cID, _ := c["id"].(string)
	stillOpen := func(step string) {
		t.Helper()
		bv := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+bID, "")
		if strList(bv["allowedModels"]) != "" || strList(bv["modelGroups"]) != "" || strList(bv["extraModels"]) != "" {
			t.Fatalf("%s: open key was narrowed: %v", step, bv)
		}
	}

	// Adding a group skips the key that allows every model and lists it.
	out := adminCall(t, h, http.MethodPost, "/admin/api/model-groups/assign", `{"keyIds":["`+aID+`","`+bID+`"],"add":["`+vip+`"]}`)
	if out["success"] != true || out["updated"] != float64(1) || strList(out["skippedOpen"]) != bID {
		t.Fatalf("assign: %v", out)
	}
	av := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+aID, "")
	if strList(av["modelGroups"]) != vip || strList(av["extraModels"]) != "old" || strList(av["allowedModels"]) != "old,opus" {
		t.Fatalf("legacy key after assign: %v", av)
	}
	stillOpen("add")

	// Only open keys selected and nothing removed: a success that writes nothing.
	out = adminCall(t, h, http.MethodPost, "/admin/api/model-groups/assign", `{"keyIds":["`+bID+`"],"add":["`+pub+`"]}`)
	if out["success"] != true || out["updated"] != float64(0) || strList(out["skippedOpen"]) != bID {
		t.Fatalf("assign to open key only: %v", out)
	}
	stillOpen("add to open key only")

	// Removing VIP would leave c with nothing: refused as a whole.
	code, body := adminDo(t, h, http.MethodPost, "/admin/api/model-groups/assign", `{"keyIds":["`+aID+`","`+bID+`","`+cID+`"],"remove":["`+vip+`"]}`)
	if code != http.StatusConflict || body["code"] != "would_unrestrict" || strList(body["keyIds"]) != cID {
		t.Fatalf("would unrestrict: %d %v", code, body)
	}
	if av := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+aID, ""); strList(av["modelGroups"]) != vip {
		t.Fatalf("refused assign changed a key: %v", av)
	}

	// Mixed call: restricted keys gain Public, the open key is skipped.
	out = adminCall(t, h, http.MethodPost, "/admin/api/model-groups/assign", `{"keyIds":["`+aID+`","`+bID+`","`+cID+`"],"add":["`+pub+`"]}`)
	if out["success"] != true || out["updated"] != float64(2) || strList(out["skippedOpen"]) != bID {
		t.Fatalf("mixed assign: %v", out)
	}
	if cv := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+cID, ""); strList(cv["allowedModels"]) != "haiku,opus" {
		t.Fatalf("restricted key after mixed assign: %v", cv)
	}
	stillOpen("mixed")

	// Without open keys skippedOpen is an empty list, not null.
	out = adminCall(t, h, http.MethodPost, "/admin/api/model-groups/assign", `{"keyIds":["`+aID+`"],"add":["`+pub+`"]}`)
	if skipped, ok := out["skippedOpen"].([]interface{}); !ok || len(skipped) != 0 || out["updated"] != float64(0) {
		t.Fatalf("no open keys: %v", out)
	}

	// A selected key deleted since: refused with its id, nothing written.
	code, body = adminDo(t, h, http.MethodPost, "/admin/api/model-groups/assign", `{"keyIds":["`+cID+`","gone"],"remove":["`+pub+`"]}`)
	if code != http.StatusBadRequest || body["code"] != "unknown_keys" || strList(body["keyIds"]) != "gone" {
		t.Fatalf("unknown keys: %d %v", code, body)
	}
	if cv := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+cID, ""); strList(cv["allowedModels"]) != "haiku,opus" {
		t.Fatalf("refused assign changed a key: %v", cv)
	}

	for name, body := range map[string]string{
		"unknown key":   `{"keyIds":["nope"],"add":["` + vip + `"]}`,
		"unknown group": `{"keyIds":["` + aID + `"],"add":["mg_nope"]}`,
		"no keys":       `{"keyIds":[],"add":["` + pub + `"]}`,
		"nothing to do": `{"keyIds":["` + aID + `"]}`,
		"bad JSON":      `{"keyIds":`,
	} {
		if code, _ := adminDo(t, h, http.MethodPost, "/admin/api/model-groups/assign", body); code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d", name, code)
		}
	}

	list := adminCall(t, h, http.MethodGet, "/admin/api/api-keys?modelGroup="+vip, "")
	keys, _ := list["apiKeys"].([]interface{})
	if len(keys) != 2 || list["total"] != float64(2) {
		t.Fatalf("filter by group: %v", list)
	}
	other := createGroupAPI(t, h, "Other", "m9")
	list = adminCall(t, h, http.MethodGet, "/admin/api/api-keys?modelGroup="+other, "")
	if list["total"] != float64(0) {
		t.Fatalf("filter by unused group: %v", list)
	}
}

func TestAdminApiKeyModelGroupFields(t *testing.T) {
	h, _ := testKeyHandler(t)
	vip := createGroupAPI(t, h, "VIP", "opus", "sonnet")

	// An unrestricted key reports empty arrays, not null.
	req := httptest.NewRequest(http.MethodPost, "/admin/api/api-keys", strings.NewReader(`{"name":"open"}`))
	req.Header.Set("X-Admin-Password", config.GetPassword())
	rec := httptest.NewRecorder()
	h.handleAdminAPI(rec, req)
	if raw := rec.Body.String(); !strings.Contains(raw, `"modelGroups":[]`) || !strings.Contains(raw, `"extraModels":[]`) || strings.Contains(raw, `"allowedModels"`) {
		t.Fatalf("open key view: %s", raw)
	}

	created := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"k","modelGroups":["`+vip+`"],"extraModels":["haiku"]}`)
	v, _ := created["apiKey"].(map[string]interface{})
	if strList(v["modelGroups"]) != vip || strList(v["extraModels"]) != "haiku" || strList(v["allowedModels"]) != "haiku,opus,sonnet" {
		t.Fatalf("create view: %v", v)
	}
	id, _ := created["id"].(string)

	// Only extras sent: groups kept.
	upd := adminCall(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"extraModels":[]}`)
	v, _ = upd["apiKey"].(map[string]interface{})
	if strList(v["modelGroups"]) != vip || strList(v["allowedModels"]) != "opus,sonnet" {
		t.Fatalf("extras-only PUT: %v", v)
	}
	// Older client: allowedModels alone replaces the selection.
	upd = adminCall(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"allowedModels":["haiku"]}`)
	v, _ = upd["apiKey"].(map[string]interface{})
	if strList(v["modelGroups"]) != "" || strList(v["extraModels"]) != "haiku" || strList(v["allowedModels"]) != "haiku" {
		t.Fatalf("legacy PUT: %v", v)
	}

	code, _ := adminDo(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"bad","modelGroups":["mg_nope"]}`)
	if code != http.StatusBadRequest {
		t.Fatalf("unknown group on create: %d", code)
	}
	code, _ = adminDo(t, h, http.MethodPost, "/admin/api/api-keys/batch", `{"count":2,"name":"bad","modelGroups":["mg_nope"]}`)
	if code != http.StatusBadRequest {
		t.Fatalf("unknown group on batch: %d", code)
	}
	code, _ = adminDo(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"modelGroups":["mg_nope"]}`)
	if code != http.StatusBadRequest {
		t.Fatalf("unknown group on update: %d", code)
	}

	batch := adminCall(t, h, http.MethodPost, "/admin/api/api-keys/batch", `{"count":2,"name":"team","modelGroups":["`+vip+`"]}`)
	keys, _ := batch["keys"].([]interface{})
	if len(keys) != 2 {
		t.Fatalf("batch: %v", batch)
	}
	for _, k := range keys {
		bv, _ := k.(map[string]interface{})["apiKey"].(map[string]interface{})
		if strList(bv["modelGroups"]) != vip || strList(bv["allowedModels"]) != "opus,sonnet" {
			t.Fatalf("batch view: %v", bv)
		}
	}
}

// Without the SQLite store there are no groups: the group API and any key
// request that names a group answer 501; extras still work as the single list.
func TestAdminModelGroupsNeedKeyStore(t *testing.T) {
	mustInitConfig(t)
	h := &Handler{}
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/admin/api/model-groups", ""},
		{http.MethodPost, "/admin/api/model-groups", `{"name":"VIP","models":["m1"]}`},
		{http.MethodPut, "/admin/api/model-groups/mg_x", `{"name":"VIP","models":["m1"]}`},
		{http.MethodDelete, "/admin/api/model-groups/mg_x", ""},
		{http.MethodPost, "/admin/api/model-groups/assign", `{"keyIds":["k"],"add":["mg_x"]}`},
		{http.MethodPost, "/admin/api/api-keys", `{"name":"k","modelGroups":["mg_x"]}`},
		{http.MethodPost, "/admin/api/api-keys/batch", `{"count":1,"name":"k","modelGroups":["mg_x"]}`},
	} {
		if code, _ := adminDo(t, h, c.method, c.path, c.body); code != http.StatusNotImplemented {
			t.Fatalf("%s %s: status=%d", c.method, c.path, code)
		}
	}

	created := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"k","modelGroups":[],"extraModels":["m2","m1"]}`)
	v, _ := created["apiKey"].(map[string]interface{})
	if strList(v["allowedModels"]) != "m1,m2" || strList(v["extraModels"]) != "m1,m2" || v["modelGroups"] == nil {
		t.Fatalf("config key view: %v", v)
	}
	id, _ := created["id"].(string)
	if code, _ := adminDo(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"modelGroups":["mg_x"]}`); code != http.StatusNotImplemented {
		t.Fatalf("config PUT with groups: %d", code)
	}
	upd := adminCall(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"modelGroups":[],"extraModels":["m3"]}`)
	if v, _ := upd["apiKey"].(map[string]interface{}); strList(v["allowedModels"]) != "m3" {
		t.Fatalf("config PUT extras: %v", upd)
	}
	upd = adminCall(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"allowedModels":["m4"]}`)
	if v, _ := upd["apiKey"].(map[string]interface{}); strList(v["allowedModels"]) != "m4" {
		t.Fatalf("config legacy PUT: %v", upd)
	}
	if list := adminCall(t, h, http.MethodGet, "/admin/api/api-keys?modelGroup=mg_x", ""); list["total"] != float64(0) {
		t.Fatalf("config list filtered by group: %v", list)
	}
}

// A PUT that sends only one selection field cannot lift a restriction; both
// fields sent empty (or the older allowedModels sent empty) still can.
func TestAdminApiKeyPartialPutCannotUnrestrict(t *testing.T) {
	h, _ := testKeyHandler(t)
	vip := createGroupAPI(t, h, "VIP", "opus")
	grouped := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"g","modelGroups":["`+vip+`"]}`)
	legacy := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"l","allowedModels":["a"]}`)
	gID, _ := grouped["id"].(string)
	lID, _ := legacy["id"].(string)

	for id, body := range map[string]string{gID: `{"modelGroups":[]}`, lID: `{"extraModels":[]}`} {
		code, out := adminDo(t, h, http.MethodPut, "/admin/api/api-keys/"+id, body)
		if code != http.StatusConflict || out["code"] != "would_unrestrict" || strList(out["keyIds"]) != id || out["error"] == "" {
			t.Fatalf("partial PUT %s: %d %v", body, code, out)
		}
	}
	if v := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+gID, ""); strList(v["allowedModels"]) != "opus" {
		t.Fatalf("refused PUT changed the key: %v", v)
	}

	upd := adminCall(t, h, http.MethodPut, "/admin/api/api-keys/"+gID, `{"modelGroups":[],"extraModels":[]}`)
	if v, _ := upd["apiKey"].(map[string]interface{}); v["allowedModels"] != nil {
		t.Fatalf("both empty must lift: %v", v)
	}
	upd = adminCall(t, h, http.MethodPut, "/admin/api/api-keys/"+lID, `{"allowedModels":[]}`)
	if v, _ := upd["apiKey"].(map[string]interface{}); v["allowedModels"] != nil {
		t.Fatalf("older allowedModels [] must lift: %v", v)
	}
}

// Lists that hold only blank entries are a 400 everywhere a selection or a
// group's models are sent.
func TestAdminApiKeyBlankListsRejected(t *testing.T) {
	h, _ := testKeyHandler(t)
	vip := createGroupAPI(t, h, "VIP", "opus")
	key := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"k","modelGroups":["`+vip+`"]}`)
	id, _ := key["id"].(string)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/admin/api/api-keys", `{"name":"b","modelGroups":[" "]}`},
		{http.MethodPost, "/admin/api/api-keys", `{"name":"b","extraModels":[""]}`},
		{http.MethodPost, "/admin/api/api-keys", `{"name":"b","modelGroups":[" "],"extraModels":[""]}`},
		{http.MethodPost, "/admin/api/api-keys/batch", `{"count":2,"name":"b","modelGroups":[" "]}`},
		{http.MethodPost, "/admin/api/api-keys/batch", `{"count":2,"name":"b","extraModels":["  "]}`},
		{http.MethodPut, "/admin/api/api-keys/" + id, `{"modelGroups":[" "]}`},
		{http.MethodPut, "/admin/api/api-keys/" + id, `{"extraModels":[""]}`},
		{http.MethodPost, "/admin/api/model-groups", `{"name":"blank","models":[" "]}`},
		{http.MethodPut, "/admin/api/model-groups/" + vip, `{"name":"VIP","models":["",""]}`},
	} {
		if code, out := adminDo(t, h, c.method, c.path, c.body); code != http.StatusBadRequest {
			t.Fatalf("%s %s %s: %d %v", c.method, c.path, c.body, code, out)
		}
	}
	if v := adminCall(t, h, http.MethodGet, "/admin/api/api-keys/"+id, ""); strList(v["allowedModels"]) != "opus" {
		t.Fatalf("refused PUT changed the key: %v", v)
	}
	if list := adminCall(t, h, http.MethodGet, "/admin/api/api-keys", ""); list["total"] != float64(1) {
		t.Fatalf("refused creates stored keys: %v", list)
	}
}

// The config fallback applies the same two guards to its single list.
func TestAdminApiKeyConfigFallbackSelectionGuards(t *testing.T) {
	mustInitConfig(t)
	h := &Handler{}
	for _, body := range []string{`{"name":"k","extraModels":[" "]}`, `{"name":"k","modelGroups":[" "]}`} {
		if code, _ := adminDo(t, h, http.MethodPost, "/admin/api/api-keys", body); code != http.StatusBadRequest {
			t.Fatalf("config create %s: %d", body, code)
		}
	}
	created := adminCall(t, h, http.MethodPost, "/admin/api/api-keys", `{"name":"k","allowedModels":["m1"]}`)
	id, _ := created["id"].(string)
	if code, _ := adminDo(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"extraModels":[""]}`); code != http.StatusBadRequest {
		t.Fatalf("config PUT blank extras: %d", code)
	}
	code, out := adminDo(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"extraModels":[]}`)
	if code != http.StatusConflict || out["code"] != "would_unrestrict" || strList(out["keyIds"]) != id {
		t.Fatalf("config partial PUT: %d %v", code, out)
	}
	upd := adminCall(t, h, http.MethodPut, "/admin/api/api-keys/"+id, `{"modelGroups":[],"extraModels":[]}`)
	if v, _ := upd["apiKey"].(map[string]interface{}); v["allowedModels"] != nil {
		t.Fatalf("config both empty must lift: %v", v)
	}
}
