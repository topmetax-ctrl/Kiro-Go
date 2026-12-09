package proxy

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"kiro-go/apikey"
	"kiro-go/metrics"
)

// Endpoint timing on a synthetic month of history. Skipped unless
// OVERVIEW_BENCH_DIR names a scratch directory; OVERVIEW_BENCH_KEYS lists the
// key counts to build stores for (default "12"). A store is built once per
// key count and reused on later runs; delete the directory when done.
//
//	OVERVIEW_BENCH_DIR=/tmp/overview-bench OVERVIEW_BENCH_KEYS=12,2000 \
//	  go test ./proxy/ -run TestOverviewEndpointTimings -v -timeout 30m

const (
	overviewBenchEvents = 750_000
	overviewBenchDays   = 30
	overviewBenchRounds = 25
	// overviewBenchP95 is the endpoint budget once the closed raw hours are
	// cached; the first call after a start fills that cache and is reported
	// separately.
	overviewBenchP95 = 200 * time.Millisecond
	// overviewBenchMaxBytes bounds the response size.
	overviewBenchMaxBytes = 64 << 10
)

// overviewBenchNow is the end of the synthetic history; fixed so a store built
// on an earlier run stays valid.
var overviewBenchNow = time.Date(2026, 12, 9, 18, 30, 0, 0, time.UTC)

func TestOverviewEndpointTimings(t *testing.T) {
	root := os.Getenv("OVERVIEW_BENCH_DIR")
	if root == "" {
		t.Skip("set OVERVIEW_BENCH_DIR to run the overview endpoint timings")
	}
	counts := os.Getenv("OVERVIEW_BENCH_KEYS")
	if counts == "" {
		counts = "12"
	}
	mustInitConfig(t)
	metrics.Reset()
	t.Cleanup(metrics.Reset)
	for _, c := range strings.Split(counts, ",") {
		keys, err := strconv.Atoi(strings.TrimSpace(c))
		if err != nil || keys <= 0 {
			t.Fatalf("OVERVIEW_BENCH_KEYS: %q", c)
		}
		t.Run(fmt.Sprintf("keys=%d", keys), func(t *testing.T) {
			path := filepath.Join(root, strconv.Itoa(keys), "apikeys.db")
			seedOverviewBenchStore(t, path, keys)
			svc, err := apikey.Open(path, []byte("bench-pepper-32-bytes-long!!!!!"), apikey.Options{Now: func() time.Time { return overviewBenchNow }})
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			h := &Handler{keys: svc}
			now := overviewBenchNow
			run := func(query string) (time.Duration, int) {
				q, err := parseOverviewQuery(httptestRequest(query), now)
				if err != nil {
					t.Fatal(err)
				}
				t0 := time.Now()
				resp := h.buildOverview(context.Background(), q, now)
				body, err := json.Marshal(resp)
				d := time.Since(t0)
				if err != nil {
					t.Fatal(err)
				}
				if resp.Status.State == overviewStateUnknown {
					t.Fatalf("%s: key store read failed", query)
				}
				return d, len(body)
			}
			cold, _ := run("hours=720")
			t.Logf("first call after open (fills a month of closed raw hours): %v", cold.Round(time.Millisecond))
			for _, query := range []string{"hours=1", "hours=24", "hours=168", "hours=720", ""} {
				var ds []time.Duration
				size := 0
				for i := 0; i < overviewBenchRounds; i++ {
					d, n := run(query)
					ds = append(ds, d)
					size = n
				}
				slices.Sort(ds)
				p50, p95 := ds[len(ds)/2], ds[int(float64(len(ds)-1)*0.95)]
				name := query
				if name == "" {
					name = "all time"
				}
				t.Logf("%-10s p50 %6.1f ms  p95 %6.1f ms  max %6.1f ms  body %5d B", name,
					ms(p50), ms(p95), ms(ds[len(ds)-1]), size)
				if p95 > overviewBenchP95 {
					t.Errorf("%s: p95 %v over %v", name, p95, overviewBenchP95)
				}
				if size > overviewBenchMaxBytes {
					t.Errorf("%s: body %d bytes over %d", name, size, overviewBenchMaxBytes)
				}
			}
		})
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func httptestRequest(rawQuery string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, "/admin/api/overview?"+rawQuery, nil)
	return r
}

var overviewBenchModels = []string{
	"claude-opus-5-thinking", "claude-opus-5-thinking", "claude-opus-5-thinking",
	"claude-sonnet-5", "claude-sonnet-5", "claude-haiku-5",
	"gpt-6.1-sol", "gpt-6.1-terra", "claude-opus-4.6", "claude-sonnet-4.5",
}

// seedOverviewBenchStore builds the synthetic store at path unless it exists:
// keys (some expiring, some disabled, some near their credit limit), three
// price book versions, raw events spread evenly over the month in time order
// the way settlement appends them, and the hourly rollup those events produce.
// It writes in one transaction through its own connection, which is how a
// month of history looks to the read path without paying for a month of
// commits.
func seedOverviewBenchStore(t *testing.T, path string, keys int) {
	t.Helper()
	if _, err := os.Stat(path); err == nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	svc, err := apikey.Open(path, []byte("bench-pepper-32-bytes-long!!!!!"), apikey.Options{Now: func() time.Time { return overviewBenchNow }})
	if err != nil {
		t.Fatal(err)
	}
	_ = svc.Close() // the schema is what was needed

	t0 := time.Now()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(q string, args ...interface{}) {
		t.Helper()
		if _, err := tx.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := overviewBenchNow
	start := now.Add(-overviewBenchDays * 24 * time.Hour).Unix()
	for v := 1; v <= 3; v++ {
		exec(`INSERT INTO price_books(version, created_at, author, note, body) VALUES(?,?,?,?,?)`,
			v, start+int64(v-1)*10*86400, "bench", "", fmt.Sprintf(`{"currency":"VND","unitPrice":%d}`, 4000+v*200))
	}
	rng := rand.New(rand.NewSource(42))
	ids := make([]string, keys)
	for i := range ids {
		ids[i] = fmt.Sprintf("key-%05d", i)
		created := start - 86400
		var expires interface{}
		if i%7 == 3 {
			expires = now.Add(time.Duration(i%10) * 24 * time.Hour).Unix()
		}
		enabled := 1
		if i%11 == 5 {
			enabled = 0
		}
		exec(`INSERT INTO api_keys(id,name,secret_digest,key_prefix,key_last4,enabled,created_at,updated_at,expires_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, ids[i], fmt.Sprintf("Key %d", i), "digest-"+ids[i], "sk-", "abcd", enabled, created, created, expires)
		limit, used := 0.0, 0.0
		if i%3 == 0 {
			limit = 1e9
		}
		if i%5 == 0 {
			used = 0.95e9
		}
		exec(`INSERT INTO api_key_quotas(key_id,credit_limit,reset_policy) VALUES(?,?,?)`, ids[i], limit, apikey.ResetLifetime)
		exec(`INSERT INTO api_key_usage(key_id,period,credits) VALUES(?,?,?)`, ids[i], apikey.PeriodLifetime, used)
	}
	stmt, err := tx.Prepare(`INSERT INTO request_events(request_id,key_id,ts,endpoint,client_model,status_code,status,
		input_tokens,output_tokens,total_tokens,credits,latency_ms,ttfb_ms,ttfb_known,stream,usage_source,
		cache_read_tokens,cache_write_tokens,price_version,cache_write_1h_tokens)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	span := now.Unix() - start
	for i := 0; i < overviewBenchEvents; i++ {
		ts := start + int64(i)*span/overviewBenchEvents
		key := ids[int(rng.ExpFloat64()*float64(keys)/4)%keys]
		model := overviewBenchModels[rng.Intn(len(overviewBenchModels))]
		status := apikey.OutcomeSuccess
		switch r := rng.Intn(1000); {
		case r < 30:
			status = apikey.OutcomeFailed
		case r < 35:
			status = apikey.OutcomeCancelled
		case r < 40:
			status = apikey.OutcomeRejected
		}
		var in, out int64
		var cr, cw, cw1h, pv interface{}
		credits := 0.0
		if status != apikey.OutcomeRejected {
			in, out = 20000+rng.Int63n(80000), 200+rng.Int63n(4000)
			if rng.Intn(10) > 0 {
				cr, cw, cw1h = in*9/10, in/20, in/80
			}
			if strings.HasPrefix(model, "claude") {
				version := int64(1 + (ts-start)/(10*86400))
				pv, credits = overviewMin(version, 3), float64(in/10+out*5)
			}
		}
		if _, err := stmt.Exec(fmt.Sprintf("r-%d", i), key, ts, "claude", model, 200, status,
			in, out, in+out, credits, 1000+rng.Int63n(60000), 500, 1, 1, apikey.UsageSourceUpstream,
			cr, cw, pv, cw1h); err != nil {
			t.Fatal(err)
		}
	}
	_ = stmt.Close()
	exec(`INSERT INTO usage_hourly(key_id,hour_utc,requests,requests_success,requests_failed,requests_cancelled,requests_rejected,
		input_tokens,output_tokens,total_tokens,credits,latency_ms_sum,cache_read_tokens,cache_write_tokens,cache_input_tokens)
		SELECT key_id, (ts/3600)*3600,
		SUM(status IN ('success','failed','cancelled')), SUM(status='success'), SUM(status='failed'), SUM(status='cancelled'), SUM(status='rejected'),
		SUM(input_tokens), SUM(output_tokens), SUM(total_tokens), SUM(credits), SUM(latency_ms),
		COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0),
		SUM(CASE WHEN cache_read_tokens IS NOT NULL OR cache_write_tokens IS NOT NULL THEN input_tokens ELSE 0 END)
		FROM request_events GROUP BY key_id, (ts/3600)*3600`)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	t.Logf("seeded %d keys and %d events in %v", keys, overviewBenchEvents, time.Since(t0).Round(time.Second))
}
