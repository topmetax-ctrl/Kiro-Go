package proxy

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"kiro-go/metrics"
)

// topQuery reads the parameters every Top leaderboard endpoint shares with
// apiGetTopIPs: ?limit= (default 50, <=0 returns all), ?hours= (absent or <=0
// is all-time) and a ?from=/?to= custom window that wins over hours. A bad
// window is answered with 400 here and ok=false.
func topQuery(w http.ResponseWriter, r *http.Request) (limit, hours int, fromMs, toMs int64, hasWindow, ok bool) {
	limit = 50
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	if v := strings.TrimSpace(r.URL.Query().Get("hours")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			hours = n
		}
	}
	fromMs, toMs, hasWindow, err := windowQuery(r)
	if err != nil {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return 0, 0, 0, 0, false, false
	}
	return limit, hours, fromMs, toMs, hasWindow, true
}

// apiGetTopKeys returns the API keys ranked by request volume, the key-side
// twin of apiGetTopIPs, from the same metrics store.
//
// It reads the in-memory metrics store (persisted to forward_stats.json)
// rather than the key store's usage tables, so it answers even when the SQLite
// usage settlement is failing, and it carries the source IPs each key was used
// from, which the key store does not keep. Rows carry the key id and its last
// seen name only; the dashboard joins them with the key list it already loads
// for status and quota.
func (h *Handler) apiGetTopKeys(w http.ResponseWriter, r *http.Request) {
	limit, hours, fromMs, toMs, hasWindow, ok := topQuery(w, r)
	if !ok {
		return
	}
	var keys []metrics.KeyStat
	if hasWindow {
		keys = metrics.TopKeysRange(fromMs, toMs, limit)
	} else {
		keys = metrics.TopKeysWindow(hours, limit)
	}
	json.NewEncoder(w).Encode(map[string]interface{}{"keys": keys})
}

// apiGetTopModels returns the client models ranked by request volume, each
// with the provider/model pairs that served it. Same parameters and store as
// apiGetTopKeys.
func (h *Handler) apiGetTopModels(w http.ResponseWriter, r *http.Request) {
	limit, hours, fromMs, toMs, hasWindow, ok := topQuery(w, r)
	if !ok {
		return
	}
	var models []metrics.TopModelStat
	if hasWindow {
		models = metrics.TopModelsRange(fromMs, toMs, limit)
	} else {
		models = metrics.TopModelsWindow(hours, limit)
	}
	json.NewEncoder(w).Encode(map[string]interface{}{"models": models})
}
