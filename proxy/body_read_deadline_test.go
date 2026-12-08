package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// slowBodyServer starts a server whose ReadTimeout is far shorter than the time
// the client takes to upload its body. When extend is true the handler applies
// extendBodyReadDeadline first, as the authenticated inference paths do.
func slowBodyServer(t *testing.T, extend bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if extend {
			extendBodyReadDeadline(w, 5*time.Second)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "Failed to read request body", http.StatusBadRequest)
			return
		}
		w.Write([]byte(strconv.Itoa(len(body))))
	}))
	srv.Config.ReadTimeout = 200 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// postSlowly uploads chunks*chunkSize bytes, pausing between chunks so the whole
// upload takes several times the server ReadTimeout.
func postSlowly(t *testing.T, url string, chunks, chunkSize int, pause time.Duration) (int, string) {
	t.Helper()
	pr, pw := io.Pipe()
	go func() {
		chunk := []byte(strings.Repeat("a", chunkSize))
		for i := 0; i < chunks; i++ {
			if _, err := pw.Write(chunk); err != nil {
				pw.CloseWithError(err)
				return
			}
			time.Sleep(pause)
		}
		pw.Close()
	}()
	resp, err := http.Post(url, "application/json", pr)
	if err != nil {
		// The server may close the connection mid-upload once its deadline fires.
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestExtendBodyReadDeadlineAllowsSlowUpload(t *testing.T) {
	srv := slowBodyServer(t, true)
	// 8 chunks x 100 ms = ~800 ms of upload against a 200 ms ReadTimeout.
	status, body := postSlowly(t, srv.URL, 8, 1024, 100*time.Millisecond)
	if status != http.StatusOK || body != strconv.Itoa(8*1024) {
		t.Fatalf("extended deadline: got status=%d body=%q, want 200 %d", status, body, 8*1024)
	}
}

func TestServerReadTimeoutStillCutsSlowUploadWithoutExtension(t *testing.T) {
	srv := slowBodyServer(t, false)
	status, body := postSlowly(t, srv.URL, 8, 1024, 100*time.Millisecond)
	if status == http.StatusOK {
		t.Fatalf("without extension the 200 ms ReadTimeout must cut the upload; got 200 body=%q", body)
	}
}
