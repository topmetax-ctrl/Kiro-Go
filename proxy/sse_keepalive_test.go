package proxy

// SSE heartbeat behaviour: when it writes, what it writes, and — just as
// important — when it must stay quiet (before commit, inside a frame, after the
// stream ended).

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kiro-go/metrics"
	"kiro-go/providererr"
)

// syncRecorder is a goroutine-safe ResponseWriter + Flusher for tests that read
// the body while heartbeats may still be written.
type syncRecorder struct {
	mu  sync.Mutex
	hdr http.Header
	b   bytes.Buffer
}

func newSyncRecorder() *syncRecorder { return &syncRecorder{hdr: http.Header{}} }

func (r *syncRecorder) Header() http.Header { return r.hdr }
func (r *syncRecorder) WriteHeader(int)     {}
func (r *syncRecorder) Flush()              {}
func (r *syncRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.b.Write(p)
}
func (r *syncRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.b.String()
}

const testBeatInterval = 40 * time.Millisecond

func TestSSEKeepaliveBeatsOnlyWhenIdleAtBoundary(t *testing.T) {
	rec := newSyncRecorder()
	w, k := newSSEKeepalive(rec, providererr.DialectOpenAI, false, testBeatInterval)
	k.Arm()
	defer k.Stop()

	_, _ = w.Write([]byte("data: {\"n\":1}\n\n"))
	time.Sleep(6 * testBeatInterval)
	beatsIdle := strings.Count(rec.String(), ": keep-alive\n\n")
	if beatsIdle < 2 {
		t.Fatalf("idle stream got %d heartbeats, want at least 2", beatsIdle)
	}

	// A frame written in pieces: no heartbeat may land inside it.
	_, _ = w.Write([]byte("data: {\"a\":"))
	time.Sleep(6 * testBeatInterval)
	if got := strings.Count(rec.String(), ": keep-alive\n\n"); got != beatsIdle {
		t.Fatalf("heartbeat written mid-frame (%d -> %d)", beatsIdle, got)
	}
	_, _ = w.Write([]byte("1}\n\n"))
	time.Sleep(6 * testBeatInterval)
	out := rec.String()
	if !strings.Contains(out, "data: {\"a\":1}\n\n") {
		t.Fatalf("split frame was not delivered contiguously: %q", out)
	}
	if strings.Count(out, ": keep-alive\n\n") <= beatsIdle {
		t.Fatal("heartbeats did not resume after the frame completed")
	}
}

// With CRLF framing the boundary rule is the same.
func TestSSEKeepaliveCRLFBoundary(t *testing.T) {
	rec := newSyncRecorder()
	w, k := newSSEKeepalive(rec, providererr.DialectOpenAI, false, testBeatInterval)
	k.Arm()
	defer k.Stop()
	_, _ = w.Write([]byte("data: x\r\n"))
	time.Sleep(5 * testBeatInterval)
	if strings.Contains(rec.String(), "keep-alive") {
		t.Fatal("heartbeat written after a single CRLF line, inside the frame")
	}
	_, _ = w.Write([]byte("\r\n"))
	time.Sleep(5 * testBeatInterval)
	if !strings.Contains(rec.String(), "keep-alive") {
		t.Fatal("no heartbeat after the CRLF frame ended")
	}
}

// Armed on first write: a silent pre-commit phase gets no heartbeat, so a retry
// before the first byte still finds an untouched response.
func TestSSEKeepaliveArmsOnFirstWrite(t *testing.T) {
	rec := newSyncRecorder()
	w, k := newSSEKeepalive(rec, providererr.DialectClaude, true, testBeatInterval)
	defer k.Stop()
	time.Sleep(6 * testBeatInterval)
	if rec.String() != "" {
		t.Fatalf("bytes written before the first data byte: %q", rec.String())
	}
	_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\n"))
	time.Sleep(6 * testBeatInterval)
	if !strings.Contains(rec.String(), "event: ping\ndata: {\"type\": \"ping\"}\n\n") {
		t.Fatalf("Claude stream got no ping after commit: %q", rec.String())
	}
}

func TestSSEKeepaliveQuietAfterEndAndStop(t *testing.T) {
	rec := newSyncRecorder()
	w, k := newSSEKeepalive(rec, providererr.DialectOpenAI, false, testBeatInterval)
	k.Arm()
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	k.End()
	time.Sleep(6 * testBeatInterval)
	if strings.Contains(rec.String(), "keep-alive") {
		t.Fatal("heartbeat after the stream ended")
	}
	if n := k.Stop(); n != 0 {
		t.Fatalf("Stop reported %d heartbeats, want 0", n)
	}
	if n := k.Stop(); n != 0 {
		t.Fatal("second Stop must be a no-op")
	}
}

// Off (interval 0) or a writer that cannot flush: no wrapper at all, and the
// nil keepalive's methods are safe no-ops.
func TestSSEKeepaliveDisabled(t *testing.T) {
	rec := newSyncRecorder()
	w, k := newSSEKeepalive(rec, providererr.DialectOpenAI, false, 0)
	if k != nil || w != http.ResponseWriter(rec) {
		t.Fatal("interval 0 must leave the writer unwrapped")
	}
	k.Arm()
	k.End()
	if k.Stop() != 0 {
		t.Fatal("nil keepalive Stop must report 0")
	}
}

// Heartbeats go to the writer beneath the API-key lease writer, so they are
// never recorded as the response's first byte; data still goes through it.
func TestSSEKeepaliveBypassesLeaseWriter(t *testing.T) {
	inner := newSyncRecorder()
	lw := &leaseResponseWriter{ResponseWriter: inner, ctx: context.Background()}
	w, k := newSSEKeepalive(lw, providererr.DialectOpenAI, false, testBeatInterval)
	defer k.Stop()
	if k.beatDst != http.ResponseWriter(inner) {
		t.Fatal("heartbeats must be written below the lease writer")
	}
	if leaseContextFromWriter(w) == nil {
		t.Fatal("the lease context must stay reachable through the heartbeat writer")
	}
}

// Many concurrent heartbeats and data writes never interleave inside a frame.
func TestSSEKeepaliveConcurrentWritesKeepFramesWhole(t *testing.T) {
	rec := newSyncRecorder()
	w, k := newSSEKeepalive(rec, providererr.DialectOpenAI, false, 2*time.Millisecond)
	k.Arm()
	frame := "data: {\"chunk\":\"" + strings.Repeat("z", 512) + "\"}\n\n"
	for i := 0; i < 200; i++ {
		_, _ = w.Write([]byte(frame[:100]))
		_, _ = w.Write([]byte(frame[100:]))
		if i%20 == 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	k.Stop()
	out := strings.ReplaceAll(rec.String(), ": keep-alive\n\n", "")
	if out != strings.Repeat(frame, 200) {
		t.Fatal("a heartbeat was spliced into a frame")
	}
}

// End to end through the forward relay: an upstream silent between frames gets
// heartbeats in the stream's dialect, frames stay intact, and none follows the
// final frame even while the upstream keeps the connection open.
func TestForwardRelayHeartbeatDuringUpstreamSilence(t *testing.T) {
	old := streamHeartbeatInterval
	streamHeartbeatInterval = func() time.Duration { return testBeatInterval }
	t.Cleanup(func() { streamHeartbeatInterval = old })

	frames := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3}}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		_, _ = w.Write([]byte(frames[0]))
		fl.Flush()
		time.Sleep(8 * testBeatInterval)
		_, _ = w.Write([]byte(frames[1] + frames[2]))
		fl.Flush()
		time.Sleep(8 * testBeatInterval) // still open after the final frame
	}))
	defer upstream.Close()
	setupForwardRoute(t, upstream.URL, "m-heartbeat", "")
	metrics.Reset()
	t.Cleanup(metrics.Reset)

	body := forwardStreamOnce(t, "m-heartbeat").Body.String()
	pings := strings.Count(body, "event: ping\ndata: {\"type\": \"ping\"}\n\n")
	if pings < 3 {
		t.Fatalf("got %d pings during 8 intervals of upstream silence, want at least 3: %q", pings, body)
	}
	without := strings.ReplaceAll(body, "event: ping\ndata: {\"type\": \"ping\"}\n\n", "")
	if without != strings.Join(frames, "") {
		t.Fatalf("relayed frames changed: %q", without)
	}
	if !strings.HasSuffix(body, frames[2]) {
		t.Fatal("a heartbeat followed the final frame")
	}

	// The event records the heartbeats and the upstream's own silence; the
	// heartbeats are transport only and leave the outcome untouched.
	evs, _ := metrics.Events(metrics.EventFilter{ProviderID: "up-1"})
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	e := evs[0]
	if e.Heartbeats != pings {
		t.Errorf("event heartbeats = %d, client saw %d", e.Heartbeats, pings)
	}
	if min := (8 * testBeatInterval).Milliseconds(); e.MaxUpstreamGapMs < min {
		t.Errorf("maxUpstreamGapMs = %d, want >= %d", e.MaxUpstreamGapMs, min)
	}
	if !e.Ok || e.StreamOutcome != "completed" {
		t.Errorf("outcome = ok:%v %q, want ok completed", e.Ok, e.StreamOutcome)
	}
}

func TestForwardRelayNoHeartbeatWhenOff(t *testing.T) {
	old := streamHeartbeatInterval
	streamHeartbeatInterval = func() time.Duration { return 0 }
	t.Cleanup(func() { streamHeartbeatInterval = old })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\n"))
		w.(http.Flusher).Flush()
		time.Sleep(5 * testBeatInterval)
		_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	defer upstream.Close()
	setupForwardRoute(t, upstream.URL, "m-heartbeat-off", "")
	if body := forwardStreamOnce(t, "m-heartbeat-off").Body.String(); strings.Contains(body, "ping") {
		t.Fatalf("heartbeat written while off: %q", body)
	}
}

// Heartbeats only vouch for a bounded silence: past it the stream goes quiet so
// a stalled upstream meets the client's own watchdog; data revives them.
func TestSSEKeepalivePausesAfterLongDataSilence(t *testing.T) {
	old := heartbeatMaxDataSilence
	heartbeatMaxDataSilence = 6 * testBeatInterval
	t.Cleanup(func() { heartbeatMaxDataSilence = old })

	rec := newSyncRecorder()
	w, k := newSSEKeepalive(rec, providererr.DialectOpenAI, false, testBeatInterval)
	k.Arm()
	defer k.Stop()
	time.Sleep(14 * testBeatInterval)
	paused := strings.Count(rec.String(), "keep-alive")
	if paused < 2 || paused > 7 {
		t.Fatalf("got %d heartbeats over a 14-interval silence with a 6-interval cap, want 2..7", paused)
	}
	time.Sleep(6 * testBeatInterval)
	if n := strings.Count(rec.String(), "keep-alive"); n != paused {
		t.Fatalf("heartbeats continued past the silence cap (%d -> %d)", paused, n)
	}
	_, _ = w.Write([]byte("data: {}\n\n"))
	time.Sleep(4 * testBeatInterval)
	if n := strings.Count(rec.String(), "keep-alive"); n <= paused {
		t.Fatal("heartbeats did not resume after data")
	}
}
