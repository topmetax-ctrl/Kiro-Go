package metrics

import "strings"

// maxTrackedModels caps the per-model table. Client models are chosen by the
// caller, so a stream of junk names must not grow the table (and the state
// file) without limit; once full, only models already tracked update.
const maxTrackedModels = 500

// maxServedPerModel caps how many provider/model pairs one client model
// remembers. A route has a handful of targets; the least recently seen pair is
// dropped when the table is full.
const maxServedPerModel = 16

// maxModelNameLen bounds a stored model name, which is caller-controlled.
const maxModelNameLen = 120

// servedSep joins provider and model in a seen-table key; neither contains it.
const servedSep = "\x1f"

// The models leaderboard is a topTable keyed by the client model (the name the
// caller asked for, which is what routes match on), remembering which provider
// and upstream model actually served it.
func newModelTable() *topTable { return newTopTable(maxTrackedModels, maxServedPerModel) }

// TopModelStat is one client model's rollup for the models leaderboard.
type TopModelStat struct {
	Model        string `json:"model"`
	Requests     int64  `json:"requests"`
	Success      int64  `json:"success"`
	Failed       int64  `json:"failed"`
	Canceled     int64  `json:"canceled"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	TotalTokens  int64  `json:"totalTokens"`
	AvgLatencyMs int64  `json:"avgLatencyMs"`
	LastUsed     int64  `json:"lastUsed"`
	// Served lists the provider/model pairs that answered this model, busiest
	// first; in a windowed view only those seen inside the window, with
	// lifetime counts (as for IPStat.Agents).
	Served []TopModelServedStat `json:"served"`
}

// TopModelServedStat is one provider/upstream-model pair that served a model.
type TopModelServedStat struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Requests int64  `json:"requests"`
	LastUsed int64  `json:"lastUsed"`
}

// clampModelName trims and length-caps a model name on a rune boundary.
func clampModelName(m string) string {
	m = strings.TrimSpace(m)
	if len(m) <= maxModelNameLen {
		return m
	}
	cut := maxModelNameLen
	for cut > 0 && (m[cut]&0xC0) == 0x80 {
		cut--
	}
	return m[:cut]
}

// servedModel names what answered a request: the model the upstream reported,
// else the route's target, else the client model itself (the Kiro pool runs it
// under its own name).
func servedModel(ev Event) string {
	for _, m := range []string{ev.UpstreamModel, ev.TargetModel, ev.ClientModel} {
		if m = clampModelName(m); m != "" {
			return m
		}
	}
	return ""
}

// recordModelLocked folds one event into its client model's row. Events
// without a client model (none today) are left out. Caller holds s.mu.
func (s *store) recordModelLocked(ev Event, minute, hour int64) {
	model := clampModelName(ev.ClientModel)
	if model == "" {
		return
	}
	served := ""
	if ev.ProviderName != "" || ev.ProviderID != "" {
		prov := ev.ProviderName
		if prov == "" {
			prov = ev.ProviderID
		}
		served = strings.ReplaceAll(prov, servedSep, " ") + servedSep + servedModel(ev)
	}
	s.byModel.record(model, "", served, ev, minute, hour)
}

func modelStats(rows []topStat) []TopModelStat {
	out := make([]TopModelStat, len(rows))
	for i, r := range rows {
		served := make([]TopModelServedStat, len(r.seen))
		for j, e := range r.seen {
			prov, model, _ := strings.Cut(e.key, servedSep)
			served[j] = TopModelServedStat{Provider: prov, Model: model, Requests: e.requests, LastUsed: e.lastUsed}
		}
		out[i] = TopModelStat{
			Model:        r.id,
			Requests:     r.requests,
			Success:      r.success,
			Failed:       r.failed,
			Canceled:     r.canceled,
			InputTokens:  r.inputTokens,
			OutputTokens: r.outputTokens,
			TotalTokens:  r.inputTokens + r.outputTokens,
			AvgLatencyMs: r.avgLatencyMs,
			LastUsed:     r.lastUsed,
			Served:       served,
		}
	}
	return out
}

// TopModelsWindow returns per-model rollups for the last `hours`, busiest
// first; hours <= 0 is all-time.
func TopModelsWindow(hours, limit int) []TopModelStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	return modelStats(s.byModel.query(topWindowHours(hours), limit))
}

// TopModelsRange returns per-model rollups over [fromMs, toMs] (Unix ms; toMs
// <= 0 means now), busiest first.
func TopModelsRange(fromMs, toMs int64, limit int) []TopModelStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	return modelStats(s.byModel.query(topWindowRange(fromMs, toMs), limit))
}

// persistedModel is one client model's saved state.
type persistedModel struct {
	persistedCounter
	Hours  []persistedBucket     `json:"hours,omitempty"`
	Served []persistedModelServe `json:"served,omitempty"`
}

type persistedModelServe struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Requests int64  `json:"requests"`
	LastUsed int64  `json:"lastUsed"`
}

func toPersistedModels(rows map[string]persistedTopRow) map[string]persistedModel {
	if rows == nil {
		return nil
	}
	out := make(map[string]persistedModel, len(rows))
	for id, r := range rows {
		pm := persistedModel{persistedCounter: r.persistedCounter, Hours: r.Hours}
		for _, e := range r.Seen {
			prov, model, _ := strings.Cut(e.Key, servedSep)
			pm.Served = append(pm.Served, persistedModelServe{Provider: prov, Model: model, Requests: e.Requests, LastUsed: e.LastUsed})
		}
		out[id] = pm
	}
	return out
}

func fromPersistedModels(saved map[string]persistedModel) map[string]persistedTopRow {
	out := make(map[string]persistedTopRow, len(saved))
	for id, pm := range saved {
		r := persistedTopRow{persistedCounter: pm.persistedCounter, Hours: pm.Hours}
		for _, e := range pm.Served {
			key := strings.ReplaceAll(e.Provider, servedSep, " ") + servedSep + e.Model
			r.Seen = append(r.Seen, persistedSeen{Key: key, Requests: e.Requests, LastUsed: e.LastUsed})
		}
		out[id] = r
	}
	return out
}
