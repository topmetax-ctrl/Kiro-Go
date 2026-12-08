package metrics

// maxTrackedKeys caps the per-API-key table. Keys are minted by the operator,
// so the live set is small; the cap only bounds memory and the state file if
// keys are created and deleted in bulk over a long uptime.
const maxTrackedKeys = 2000

// maxIPsPerKey caps how many source IPs one key remembers. A key normally runs
// from one or two machines; the table exists to show when it runs from more
// (a shared or leaked key), and the cap keeps a key used from a rotating IPv6
// prefix from growing it without limit. When full, the IP seen least recently
// is dropped, as for User-Agents.
const maxIPsPerKey = 16

// The keys leaderboard is a topTable keyed by API key id, labelled with the
// key's name and remembering the source IPs. The empty key id collects requests
// that authenticated without a managed key (no keys configured, or the legacy
// single key), so the keys and IPs leaderboards add up to the same total.
func newKeyTable() *topTable { return newTopTable(maxTrackedKeys, maxIPsPerKey) }

// KeyStat is one API key's rollup for the keys leaderboard.
type KeyStat struct {
	// KeyID is the managed key's id; empty for unkeyed traffic.
	KeyID string `json:"keyId"`
	// Name is the key's label as of its latest request. The dashboard prefers
	// the current name from the key store and falls back to this one, which is
	// what still names a key that has since been deleted.
	Name         string `json:"name,omitempty"`
	Requests     int64  `json:"requests"`
	Success      int64  `json:"success"`
	Failed       int64  `json:"failed"`
	Canceled     int64  `json:"canceled"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	TotalTokens  int64  `json:"totalTokens"`
	AvgLatencyMs int64  `json:"avgLatencyMs"`
	LastUsed     int64  `json:"lastUsed"`
	// IPs are the source IPs that used the key, busiest first; in a windowed
	// view only those seen inside the window. Like IPStat.Agents the counts
	// are lifetime, because the table is not kept per time bucket.
	IPs []KeyIPStat `json:"ips"`
}

// KeyIPStat is one source IP an API key was used from.
type KeyIPStat struct {
	IP       string `json:"ip"`
	Requests int64  `json:"requests"`
	LastUsed int64  `json:"lastUsed"`
}

// recordKeyLocked folds one event into its key's row. Unkeyed traffic is kept
// only when it came from a resolved caller IP, the population the IP table
// counts, so internal events without a caller do not show up as an anonymous
// key. Caller holds s.mu.
func (s *store) recordKeyLocked(ev Event, minute, hour int64) {
	if ev.ApiKeyID == "" && ev.ClientIP == "" {
		return
	}
	s.byKey.record(ev.ApiKeyID, ev.ApiKeyName, ev.ClientIP, ev, minute, hour)
}

func keyStats(rows []topStat) []KeyStat {
	out := make([]KeyStat, len(rows))
	for i, r := range rows {
		ips := make([]KeyIPStat, len(r.seen))
		for j, e := range r.seen {
			ips[j] = KeyIPStat{IP: e.key, Requests: e.requests, LastUsed: e.lastUsed}
		}
		out[i] = KeyStat{
			KeyID:        r.id,
			Name:         r.label,
			Requests:     r.requests,
			Success:      r.success,
			Failed:       r.failed,
			Canceled:     r.canceled,
			InputTokens:  r.inputTokens,
			OutputTokens: r.outputTokens,
			TotalTokens:  r.inputTokens + r.outputTokens,
			AvgLatencyMs: r.avgLatencyMs,
			LastUsed:     r.lastUsed,
			IPs:          ips,
		}
	}
	return out
}

// TopKeys returns every key's lifetime rollup, busiest first. A limit of zero
// or less returns every tracked key.
func TopKeys(limit int) []KeyStat { return TopKeysWindow(0, limit) }

// TopKeysWindow returns per-key rollups for the last `hours`, busiest first;
// hours <= 0 is all-time.
func TopKeysWindow(hours, limit int) []KeyStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	return keyStats(s.byKey.query(topWindowHours(hours), limit))
}

// TopKeysRange returns per-key rollups over [fromMs, toMs] (Unix ms; toMs <= 0
// means now), busiest first.
func TopKeysRange(fromMs, toMs int64, limit int) []KeyStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	return keyStats(s.byKey.query(topWindowRange(fromMs, toMs), limit))
}

// persistedKey is one API key's saved state. Its JSON shape (name, hours, ips)
// is what files written since the keys leaderboard shipped contain.
type persistedKey struct {
	persistedCounter
	Name  string            `json:"name,omitempty"`
	Hours []persistedBucket `json:"hours,omitempty"`
	IPs   []persistedKeyIP  `json:"ips,omitempty"`
}

type persistedKeyIP struct {
	IP       string `json:"ip"`
	Requests int64  `json:"requests"`
	LastUsed int64  `json:"lastUsed"`
}

func toPersistedKeys(rows map[string]persistedTopRow) map[string]persistedKey {
	if rows == nil {
		return nil
	}
	out := make(map[string]persistedKey, len(rows))
	for id, r := range rows {
		pk := persistedKey{persistedCounter: r.persistedCounter, Name: r.Label, Hours: r.Hours}
		for _, e := range r.Seen {
			pk.IPs = append(pk.IPs, persistedKeyIP{IP: e.Key, Requests: e.Requests, LastUsed: e.LastUsed})
		}
		out[id] = pk
	}
	return out
}

func fromPersistedKeys(saved map[string]persistedKey) map[string]persistedTopRow {
	out := make(map[string]persistedTopRow, len(saved))
	for id, pk := range saved {
		r := persistedTopRow{persistedCounter: pk.persistedCounter, Label: pk.Name, Hours: pk.Hours}
		for _, e := range pk.IPs {
			r.Seen = append(r.Seen, persistedSeen{Key: e.IP, Requests: e.Requests, LastUsed: e.LastUsed})
		}
		out[id] = r
	}
	return out
}
