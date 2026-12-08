package proxy

import (
	"io"
	"net/http"
	"sync"
	"time"

	"kiro-go/config"
	"kiro-go/logger"
	"kiro-go/providererr"
)

// sseKeepalive writes a protocol-native heartbeat into an SSE response that has
// been silent for the configured interval, so a proxy with a read-idle timeout
// (Cloudflare closes after 125 s without bytes) does not cut a stream whose
// upstream is legitimately quiet — for example while the model buffers a large
// tool input, during which a translating upstream may send nothing at all.
//
// Invariants:
//   - Heartbeats land only between events. Every data write goes through Write
//     under the same mutex, and a heartbeat requires the bytes written so far
//     to end with a blank line (or nothing written yet), so a frame streamed in
//     pieces never gets a heartbeat spliced into it.
//   - Nothing is written before the stream is armed. The forward relay arms at
//     its commit point; the Kiro-pool handlers arm on their first byte, which is
//     their commit point, so a pre-commit retry still sees an untouched
//     response.
//   - Nothing is written after End (a stream-end frame went out) or Stop (the
//     handler returned).
//   - Heartbeats bypass the API-key lease writer, so they never count as the
//     response's first byte: they are transport, not model output.
//   - Heartbeats vouch for at most heartbeatMaxDataSilence without any data.
//     Past that the stream goes quiet again, so a stalled upstream still meets
//     the client's own idle watchdog (and any proxy timeout) instead of being
//     kept open forever by pings.
type sseKeepalive struct {
	http.ResponseWriter

	beatDst  io.Writer
	flusher  http.Flusher
	beat     []byte
	interval time.Duration

	mu         sync.Mutex
	armOnWrite bool
	armed      bool
	ended      bool
	lastWrite  time.Time // any byte, heartbeats included
	lastData   time.Time // data only
	maxSilence time.Duration
	paused     bool   // past maxSilence; logged once
	tail       []byte // last bytes written, enough to see a trailing blank line
	beats      int

	done     chan struct{}
	stopOnce sync.Once
}

// sseHeartbeat returns the heartbeat bytes for a stream dialect: Anthropic's
// own ping event for Claude clients, an SSE comment (ignored by every
// spec-compliant parser) for OpenAI chat and Responses clients.
func sseHeartbeat(d providererr.Dialect) []byte {
	if d == providererr.DialectClaude {
		return []byte("event: ping\ndata: {\"type\": \"ping\"}\n\n")
	}
	return []byte(": keep-alive\n\n")
}

// wrapSSEKeepalive returns w wrapped with a heartbeat writer, or w unchanged
// (and a nil keepalive, whose methods are no-ops) when heartbeats are off or w
// cannot flush. armOnWrite arms the heartbeat on the first data byte; otherwise
// the caller arms it with Arm.
func wrapSSEKeepalive(w http.ResponseWriter, d providererr.Dialect, armOnWrite bool) (http.ResponseWriter, *sseKeepalive) {
	return newSSEKeepalive(w, d, armOnWrite, streamHeartbeatInterval())
}

// streamHeartbeatInterval is the configured interval; a variable so tests can
// use intervals below the config's 5 s floor.
var streamHeartbeatInterval = config.GetStreamHeartbeatInterval

// heartbeatMaxDataSilence bounds how long heartbeats keep a stream with no data
// alive. A legitimately silent upstream is one buffering a single large tool
// input; at the ~125 tokens/s measured for Opus on this gateway a 64k-token
// input takes about 9 minutes. Longer silence is treated as a stall and left
// to the client's watchdog and proxy timeouts, as before heartbeats existed.
// A variable for tests.
var heartbeatMaxDataSilence = 20 * time.Minute

func newSSEKeepalive(w http.ResponseWriter, d providererr.Dialect, armOnWrite bool, interval time.Duration) (http.ResponseWriter, *sseKeepalive) {
	fl, ok := w.(http.Flusher)
	if interval <= 0 || !ok {
		return w, nil
	}
	k := &sseKeepalive{
		ResponseWriter: w,
		beatDst:        w,
		flusher:        fl,
		beat:           sseHeartbeat(d),
		interval:       interval,
		maxSilence:     heartbeatMaxDataSilence,
		armOnWrite:     armOnWrite,
		done:           make(chan struct{}),
	}
	if lw, ok := w.(*leaseResponseWriter); ok {
		k.beatDst = lw.ResponseWriter
	}
	go k.run()
	return k, k
}

func (k *sseKeepalive) Write(p []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	n, err := k.ResponseWriter.Write(p)
	if n > 0 {
		k.noteWritten(p[:n])
		k.lastData = k.lastWrite
		k.paused = false
		if k.armOnWrite {
			k.armed = true
		}
	}
	return n, err
}

func (k *sseKeepalive) Flush() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.flusher.Flush()
}

// Unwrap lets http.ResponseController and the lease lookup reach the writer
// underneath.
func (k *sseKeepalive) Unwrap() http.ResponseWriter { return k.ResponseWriter }

// Arm starts the silence clock: the first heartbeat may follow one interval
// later. Called by a relay at its commit point.
func (k *sseKeepalive) Arm() {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.armed {
		k.armed = true
		k.lastWrite = time.Now()
		k.lastData = k.lastWrite
	}
}

// End stops heartbeats because the stream's final frame has been written.
func (k *sseKeepalive) End() {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.ended = true
}

// Stop ends heartbeats for good and releases the timer goroutine. It returns
// how many heartbeats were written. Safe to call more than once.
func (k *sseKeepalive) Stop() int {
	if k == nil {
		return 0
	}
	k.stopOnce.Do(func() { close(k.done) })
	k.mu.Lock()
	defer k.mu.Unlock()
	k.ended = true
	return k.beats
}

func (k *sseKeepalive) noteWritten(p []byte) {
	k.lastWrite = time.Now()
	k.tail = append(k.tail, p[max(0, len(p)-3):]...)
	if len(k.tail) > 3 {
		k.tail = k.tail[len(k.tail)-3:]
	}
}

// atEventBoundary reports whether the bytes written so far end with a blank
// line ("\n\n" or "\n\r\n"), or nothing has been written yet.
func (k *sseKeepalive) atEventBoundary() bool {
	t := k.tail
	n := len(t)
	switch {
	case n == 0:
		return true
	case n >= 2 && t[n-1] == '\n' && t[n-2] == '\n':
		return true
	case n >= 3 && t[n-1] == '\n' && t[n-2] == '\r' && t[n-3] == '\n':
		return true
	}
	return false
}

func (k *sseKeepalive) run() {
	// Checking four times per interval bounds the worst-case silence at 1.25
	// intervals (about 19 s at the 15 s default).
	t := time.NewTicker(k.interval / 4)
	defer t.Stop()
	for {
		select {
		case <-k.done:
			return
		case <-t.C:
			if !k.beatIfIdle() {
				return
			}
		}
	}
}

// beatIfIdle writes one heartbeat when the stream is armed, open, idle for a
// full interval and at an event boundary. It returns false once the stream can
// take no more heartbeats (ended, or the client is gone).
func (k *sseKeepalive) beatIfIdle() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.ended {
		return false
	}
	if !k.armed || time.Since(k.lastWrite) < k.interval || !k.atEventBoundary() {
		return true
	}
	if time.Since(k.lastData) >= k.maxSilence {
		if !k.paused {
			k.paused = true
			logger.Warnf("[SSE] no data for %s; heartbeats paused so client and proxy idle timeouts apply again", k.maxSilence)
		}
		return true
	}
	if _, err := k.beatDst.Write(k.beat); err != nil {
		k.ended = true
		return false
	}
	k.flusher.Flush()
	k.beats++
	k.noteWritten(k.beat)
	return true
}
