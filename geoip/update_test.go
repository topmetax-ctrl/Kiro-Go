package geoip

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maxmind/mmdbwriter/mmdbtype"
)

// release is what the fake download server serves for one DB-IP month.
type release struct {
	city, asn []byte // gzipped databases
}

func gz(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// makeRelease builds a release whose databases place 1.2.3.0/24 in region with
// owner org, and 5.6.7.0/24 under ASN 64512.
func makeRelease(t *testing.T, epoch int64, region, org string) release {
	t.Helper()
	city := dbBytes(t, "DBIP-City-Lite", epoch, map[string]mmdbtype.Map{
		"1.2.3.0/24": cityRec("VN", region),
	})
	asn := dbBytes(t, "DBIP-ASN-Lite (compat=GeoLite2-ASN)", epoch, map[string]mmdbtype.Map{
		"1.2.3.0/24": asnRec(7552, org),
		"5.6.7.0/24": asnRec(64512, "Example Hosting"),
	})
	return release{city: gz(t, city), asn: gz(t, asn)}
}

// fakeSources serves releases by month and two hosting lists, and points the
// package download URLs at it for the test.
type fakeSources struct {
	mu       sync.Mutex
	releases map[string]release
	badList  string
	x4bList  string
	gate     chan struct{} // when set, downloads wait for it to close
}

func newFakeSources(t *testing.T) *fakeSources {
	t.Helper()
	fs := &fakeSources{
		releases: map[string]release{},
		badList:  "ASN,Entity\n64512,\"Example Hosting\"\n",
		x4bList:  "AS9009 # M247\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.mu.Lock()
		gate := fs.gate
		fs.mu.Unlock()
		if gate != nil {
			<-gate
		}
		fs.mu.Lock()
		defer fs.mu.Unlock()
		switch {
		case r.URL.Path == "/bad.csv":
			w.Write([]byte(fs.badList))
		case r.URL.Path == "/x4b.txt":
			w.Write([]byte(fs.x4bList))
		case strings.HasPrefix(r.URL.Path, "/dbip-"):
			// /dbip-<kind>-lite-<month>.mmdb.gz
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/dbip-"), ".mmdb.gz")
			parts := strings.SplitN(name, "-lite-", 2)
			rel, ok := fs.releases[parts[1]]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if parts[0] == "city" {
				w.Write(rel.city)
			} else {
				w.Write(rel.asn)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	prevDB, prevLists := dbipURLFormat, hostingListURLs
	dbipURLFormat = srv.URL + "/dbip-%s-lite-%s.mmdb.gz"
	hostingListURLs = []string{srv.URL + "/bad.csv", srv.URL + "/x4b.txt"}
	t.Cleanup(func() { dbipURLFormat, hostingListURLs = prevDB, prevLists })
	return fs
}

var nov15 = time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)

func epochOf(y int, m time.Month, d int) int64 {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix()
}

func TestUpdateInstallsReleaseAndHostingList(t *testing.T) {
	fs := newFakeSources(t)
	fs.releases["2026-11"] = makeRelease(t, epochOf(2026, 11, 1), "Hanoi", "Viettel Group")
	dir := filepath.Join(t.TempDir(), "geoip") // the first install creates it
	r := New(dir)

	month, err := r.update(context.Background(), nov15, true)
	if err != nil || month != "2026-11" {
		t.Fatalf("update = %q, %v", month, err)
	}
	if got := r.Lookup("1.2.3.4"); got == nil || got.Org != "Viettel Group" || got.Region != "Hanoi" {
		t.Fatalf("Lookup = %+v", got)
	}
	if got := r.Lookup("5.6.7.8"); got == nil || !got.Hosting {
		t.Fatalf("hosting list not applied: %+v", got)
	}
	set, err := loadHosting(filepath.Join(dir, HostingFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []uint{64512, 9009, 13335} {
		if _, ok := set[n]; !ok {
			t.Errorf("hosting list lacks AS%d: %v", n, set)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".update-") {
			t.Errorf("staging dir left behind: %s", e.Name())
		}
	}
}

// Early in a month DB-IP may not have published yet. The button falls back to
// last month's release; the monthly check waits instead of downloading it.
func TestUpdateFallsBackToLastMonthOnlyWhenManual(t *testing.T) {
	fs := newFakeSources(t)
	fs.releases["2025-12"] = makeRelease(t, epochOf(2025, 12, 1), "Hanoi", "Viettel Group")
	r := New(t.TempDir())
	jan2 := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

	if _, err := r.update(context.Background(), jan2, false); !errors.Is(err, errNotPublished) {
		t.Fatalf("monthly update err = %v, want errNotPublished", err)
	}
	if r.Refresh() != nil {
		t.Fatal("monthly check installed an old release")
	}
	month, err := r.update(context.Background(), jan2, true)
	if err != nil || month != "2025-12" {
		t.Fatalf("manual update = %q, %v (year boundary)", month, err)
	}
}

// A bad download must leave every working file in place, not just the bad one.
func TestUpdateKeepsCurrentFilesWhenADownloadIsBad(t *testing.T) {
	fs := newFakeSources(t)
	fs.releases["2026-11"] = makeRelease(t, epochOf(2026, 11, 1), "Hanoi", "Viettel Group")
	r := New(t.TempDir())
	if _, err := r.update(context.Background(), nov15, true); err != nil {
		t.Fatal(err)
	}

	next := makeRelease(t, epochOf(2026, 11, 2), "Da Nang", "Viettel (new)")
	cases := map[string]func(){
		"garbage ASN database":    func() { fs.releases["2026-11"] = release{city: next.city, asn: gz(t, []byte("garbage"))} },
		"ASN file served as city": func() { fs.releases["2026-11"] = release{city: next.asn, asn: next.asn} },
		"hosting list changed format": func() {
			fs.releases["2026-11"] = next
			fs.x4bList = "<html>moved</html>"
		},
	}
	for name, breakIt := range cases {
		fs.mu.Lock()
		breakIt()
		fs.mu.Unlock()
		if _, err := r.update(context.Background(), nov15, true); err == nil {
			t.Fatalf("%s: update succeeded", name)
		}
		if got := r.Lookup("1.2.3.4"); got == nil || got.Org != "Viettel Group" || got.Region != "Hanoi" {
			t.Fatalf("%s: files changed: %+v", name, got)
		}
		fs.mu.Lock()
		fs.x4bList = "AS9009\n"
		fs.mu.Unlock()
	}
}

func TestMonthlyDue(t *testing.T) {
	r := New(t.TempDir())
	if r.monthlyDue(nov15) {
		t.Fatal("due with nothing installed: the first install is the operator's choice")
	}
	writeDB(t, filepath.Join(r.dir, CityFile), "DBIP-City-Lite", epochOf(2026, 10, 1), map[string]mmdbtype.Map{"1.2.3.0/24": cityRec("VN", "Hanoi")})
	if !r.monthlyDue(nov15) {
		t.Fatal("October data not due in November")
	}
	if r.monthlyDue(time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("October data due in October")
	}
	r.doneMonth = "2026-11"
	if r.monthlyDue(nov15) {
		t.Fatal("due again after this month's release was installed")
	}
}

func waitIdle(t *testing.T, r *Resolver) UpdateStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st := r.UpdateStatus(); !st.Running {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("update still running")
	return UpdateStatus{}
}

func TestStartUpdateRunsOnceAndReportsOutcome(t *testing.T) {
	fs := newFakeSources(t)
	fs.releases["2026-11"] = makeRelease(t, epochOf(2026, 11, 1), "Hanoi", "Viettel Group")
	gate := make(chan struct{})
	fs.gate = gate
	r := New(t.TempDir())

	if st := r.UpdateStatus(); st.AutoMonthly || st.Running {
		t.Fatalf("fresh status = %+v", st)
	}
	if !r.StartUpdate() {
		t.Fatal("first StartUpdate refused")
	}
	if r.StartUpdate() {
		t.Fatal("second StartUpdate started a parallel update")
	}
	if st := r.UpdateStatus(); !st.Running || st.LastAttemptAt == 0 {
		t.Fatalf("status while running = %+v", st)
	}
	close(gate)
	st := waitIdle(t, r)
	if st.LastSuccessAt == 0 || st.LastError != "" || !st.AutoMonthly {
		t.Fatalf("status after success = %+v", st)
	}

	fs.mu.Lock()
	fs.gate = nil
	fs.badList = "nothing here"
	fs.mu.Unlock()
	r.StartUpdate()
	st = waitIdle(t, r)
	if st.LastError == "" || !strings.Contains(st.LastError, "bad.csv") {
		t.Fatalf("status after failure = %+v", st)
	}
	if !st.AutoMonthly {
		t.Fatal("a failed update must not drop the installed data")
	}
}
