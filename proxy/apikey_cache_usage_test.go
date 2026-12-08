package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"kiro-go/apikey"
)

// A forwarded request's prompt-cache figures reach the key's request history,
// the same ones the admin activity event shows, as parts of the input total.
func TestForwardRecordsCacheFiguresForKey(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"ok"}],` +
			`"stop_reason":"end_turn","usage":{"input_tokens":100,"cache_read_input_tokens":800,"cache_creation_input_tokens":150,"output_tokens":20}}`))
	}))
	defer upstream.Close()
	setupProviderWithKeys(t, upstream.URL, []string{"key-a"}, "")

	svc, err := apikey.Open(filepath.Join(t.TempDir(), "k.db"), []byte("pepper-32-bytes-long-for-tests!!!!"), apikey.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	rec, _, err := svc.Create(apikey.CreateInput{Name: "cache", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}

	h := &Handler{keys: svc}
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":false}`
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), apiKeyContextKey{}, rec.Key.ID))
	r = r.WithContext(context.WithValue(r.Context(), requestIDContextKey{}, "req-cache"))
	r = h.bindAPIKeyLease(r, "claude")
	w := httptest.NewRecorder()
	if !h.tryForwardUpstream(r, w, []byte(body), "m", false, "/messages", true, "") {
		t.Fatal("expected the route to forward")
	}
	h.settleAPIKeyLease(r.Context())

	page, err := svc.ListEvents(rec.Key.ID, apikey.EventQuery{Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("events: %v %+v", err, page.Items)
	}
	ev := page.Items[0]
	if ev.InputTokens != 1050 {
		t.Fatalf("input total = %d, want 1050 (cache parts included)", ev.InputTokens)
	}
	if ev.CacheReadTokens == nil || *ev.CacheReadTokens != 800 || ev.CacheWriteTokens == nil || *ev.CacheWriteTokens != 150 {
		t.Fatalf("cache figures: read=%v write=%v", ev.CacheReadTokens, ev.CacheWriteTokens)
	}
}

func TestLeaseMergeKeepsReportedCacheFigures(t *testing.T) {
	v := func(n int64) *int64 { return &n }
	dst := apikey.CommitInput{}
	mergeCommitUsage(&dst, apikey.CommitInput{CacheReadTokens: v(0)})
	mergeCommitUsage(&dst, apikey.CommitInput{})
	if dst.CacheReadTokens == nil || *dst.CacheReadTokens != 0 || dst.CacheWriteTokens != nil {
		t.Fatalf("a reported zero must survive an unreported merge: read=%v write=%v", dst.CacheReadTokens, dst.CacheWriteTokens)
	}
	mergeCommitUsage(&dst, apikey.CommitInput{CacheReadTokens: v(30), CacheWriteTokens: v(5)})
	mergeCommitUsage(&dst, apikey.CommitInput{CacheReadTokens: v(10)})
	if *dst.CacheReadTokens != 30 || *dst.CacheWriteTokens != 5 {
		t.Fatalf("merge kept read=%d write=%d, want 30/5", *dst.CacheReadTokens, *dst.CacheWriteTokens)
	}
}
