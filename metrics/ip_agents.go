package metrics

import (
	"sort"
	"strings"
)

// maxAgentsPerIP caps how many distinct User-Agent strings one source IP keeps.
// A real caller presents one or two (a CLI and the occasional probe); the cap is
// there for the caller that rotates its User-Agent on every request, which
// would otherwise grow the table by one entry per request. When full, the agent
// seen least recently is dropped, so a client upgrade (claude-cli/2.1.279 ->
// 2.1.280) replaces the old version instead of being refused.
const maxAgentsPerIP = 8

// maxUserAgentLen bounds one stored User-Agent. The header is caller-controlled
// and lands in the event ring, the per-IP table and the persisted state file,
// so its length must not be the caller's choice. Real agents are far shorter.
const maxUserAgentLen = 200

// agentSeen is one User-Agent observed from one source IP.
type agentSeen struct {
	requests int64
	lastUsed int64
}

// AgentStat is one User-Agent a source IP presented. Requests is a lifetime
// count for that (IP, agent) pair, also in windowed views: agents are not kept
// per time bucket, so a window can only say which agents were seen in it, not
// how often.
type AgentStat struct {
	UserAgent string `json:"ua"`
	Requests  int64  `json:"requests"`
	LastUsed  int64  `json:"lastUsed"`
}

// NormalizeUserAgent makes a raw User-Agent header safe to store: control
// characters become spaces, runs of whitespace collapse, and the result is cut
// to maxUserAgentLen bytes on a rune boundary. Empty means the caller sent no
// User-Agent at all, which is itself worth showing.
func NormalizeUserAgent(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	space := false
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || r == '�' {
			r = ' '
		}
		if r == ' ' || r == '\t' {
			if space {
				continue
			}
			space = true
			r = ' '
		} else {
			space = false
		}
		if b.Len()+len(string(r)) > maxUserAgentLen {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// noteAgent counts one request from ua for this IP, evicting the least recently
// seen agent when the table is full.
func (a *ipAgg) noteAgent(ua string, timeMs int64) {
	a.agents = noteSeen(a.agents, ua, timeMs, maxAgentsPerIP)
}

// noteSeen counts one sighting of key in a bounded "seen" table (an IP's
// User-Agents, a key's source IPs) and returns the table, allocating it on
// first use. When the table holds max entries, the entry seen least recently
// is evicted, so a new value replaces a stale one instead of being refused.
func noteSeen(m map[string]*agentSeen, key string, timeMs int64, max int) map[string]*agentSeen {
	if m == nil {
		m = make(map[string]*agentSeen)
	}
	seen := m[key]
	if seen == nil {
		if len(m) >= max {
			var oldest string
			var oldestAt int64 = -1
			for k, v := range m {
				if oldestAt < 0 || v.lastUsed < oldestAt || (v.lastUsed == oldestAt && k < oldest) {
					oldest, oldestAt = k, v.lastUsed
				}
			}
			delete(m, oldest)
		}
		seen = &agentSeen{}
		m[key] = seen
	}
	seen.requests++
	if timeMs > seen.lastUsed {
		seen.lastUsed = timeMs
	}
	return m
}

// seenEntry is one row of a seen table, flattened for sorting.
type seenEntry struct {
	key      string
	requests int64
	lastUsed int64
}

// sortedSeen lists the entries last seen at or after sinceMs (0 = all),
// busiest first, then most recent, then by key.
func sortedSeen(m map[string]*agentSeen, sinceMs int64) []seenEntry {
	out := make([]seenEntry, 0, len(m))
	for k, v := range m {
		if v.lastUsed < sinceMs {
			continue
		}
		out = append(out, seenEntry{key: k, requests: v.requests, lastUsed: v.lastUsed})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].requests != out[j].requests {
			return out[i].requests > out[j].requests
		}
		if out[i].lastUsed != out[j].lastUsed {
			return out[i].lastUsed > out[j].lastUsed
		}
		return out[i].key < out[j].key
	})
	return out
}

// agentStats lists the agents last seen at or after sinceMs (0 = all), busiest
// first, so the first entry is the client this IP mostly runs. Ranking by
// recency instead would let a single curl probe or header-less request take
// the top spot. A client upgrade does not keep the old version on top for long
// in a windowed view: once the old version is unused for the whole window it
// drops out of the list.
//
// For a window that is "seen in this window" only when the agent's latest
// request falls inside it; an agent whose latest request is newer than a
// custom range's end may or may not have been used inside the range, and is
// listed, because hiding the caller's real client is the worse error.
func (a *ipAgg) agentStats(sinceMs int64) []AgentStat {
	seen := sortedSeen(a.agents, sinceMs)
	out := make([]AgentStat, len(seen))
	for i, e := range seen {
		out[i] = AgentStat{UserAgent: e.key, Requests: e.requests, LastUsed: e.lastUsed}
	}
	return out
}
