package geoip

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"

	"kiro-go/logger"
)

// Download sources. Variables so tests can point them at a local server.
var (
	// dbipURLFormat takes the edition ("city", "asn") and the release month.
	// DB-IP Lite is CC BY 4.0 and needs no account.
	dbipURLFormat = "https://download.db-ip.com/free/dbip-%s-lite-%s.mmdb.gz"
	// hostingListURLs are lists of hosting/cloud ASNs: brianhama/bad-asn-list
	// (MIT) and the datacenter input of X4BNet/lists_vpn.
	hostingListURLs = []string{
		"https://raw.githubusercontent.com/brianhama/bad-asn-list/master/bad-asn-list.csv",
		"https://raw.githubusercontent.com/X4BNet/lists_vpn/main/input/datacenter/ASN.txt",
	}
	// extraHostingASNs are networks those lists miss: Cloudflare's own AS
	// carries WARP (a consumer VPN) and Workers egress.
	extraHostingASNs = []uint{13335}
)

const (
	// maxDBBytes caps one uncompressed database (City Lite is ~130 MB).
	maxDBBytes = 512 << 20
	// maxListBytes caps one hosting list (each is tens of KB).
	maxListBytes = 4 << 20
	// updateTimeout bounds a whole update; ~70 MB on a slow line fits easily.
	updateTimeout = 15 * time.Minute
	// firstCheckDelay lets a fresh start settle before the monthly check.
	firstCheckDelay = 2 * time.Minute
	// checkInterval is how often the monthly check runs. A check that finds
	// nothing new costs one small HTTP request.
	checkInterval = 12 * time.Hour
)

// errNotPublished means DB-IP has not released the requested month yet.
var errNotPublished = errors.New("this month's DB-IP release is not published yet")

// UpdateStatus is what the admin page shows about the updater.
type UpdateStatus struct {
	Running       bool   `json:"running"`
	LastAttemptAt int64  `json:"lastAttemptAt,omitempty"` // ms
	LastSuccessAt int64  `json:"lastSuccessAt,omitempty"` // ms
	LastError     string `json:"lastError,omitempty"`
	// AutoMonthly is true once databases are installed: the server then keeps
	// them current by itself. Nothing is downloaded before the operator asks
	// for the first install.
	AutoMonthly bool `json:"autoMonthly"`
}

// UpdateStatus reports the updater state.
func (r *Resolver) UpdateStatus() UpdateStatus {
	r.updMu.Lock()
	st := r.upd
	r.updMu.Unlock()
	st.AutoMonthly = r.Refresh() != nil
	return st
}

// StartUpdate downloads the current databases in the background, falling back
// to last month's release early in a month. It reports false when an update is
// already running.
func (r *Resolver) StartUpdate() bool {
	return r.startUpdate(true)
}

func (r *Resolver) startUpdate(manual bool) bool {
	r.updMu.Lock()
	if r.upd.Running {
		r.updMu.Unlock()
		return false
	}
	r.upd.Running = true
	r.upd.LastAttemptAt = time.Now().UnixMilli()
	r.updMu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), updateTimeout)
		defer cancel()
		month, err := r.update(ctx, time.Now().UTC(), manual)

		r.updMu.Lock()
		defer r.updMu.Unlock()
		r.upd.Running = false
		switch {
		case err == nil:
			r.upd.LastSuccessAt = time.Now().UnixMilli()
			r.upd.LastError = ""
			r.doneMonth = month
			logger.Infof("[geoip] updated to the %s release", month)
		case !manual && errors.Is(err, errNotPublished):
			// The monthly check simply came early; try again next time.
		default:
			r.upd.LastError = err.Error()
			logger.Warnf("[geoip] update failed: %v", err)
		}
	}()
	return true
}

// RunMonthly keeps installed databases current until ctx ends: shortly after
// start, then every checkInterval, it installs DB-IP's release for the current
// month once it is out. It never performs the first install.
func (r *Resolver) RunMonthly(ctx context.Context) {
	timer := time.NewTimer(firstCheckDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if r.monthlyDue(time.Now().UTC()) {
			r.startUpdate(false)
		}
		timer.Reset(checkInterval)
	}
}

// monthlyDue reports whether installed databases predate the current month.
func (r *Resolver) monthlyDue(now time.Time) bool {
	src := r.Refresh()
	if src == nil || src.BuiltAt == 0 {
		return false
	}
	r.updMu.Lock()
	done := r.doneMonth == now.Format("2006-01")
	r.updMu.Unlock()
	if done {
		return false
	}
	built := time.UnixMilli(src.BuiltAt).UTC()
	return built.Year()*12+int(built.Month()) < now.Year()*12+int(now.Month())
}

// update fetches both databases from one release plus the hosting list, checks
// every file, and only then moves them in by rename (see the package comment:
// a mapped file must never be rewritten in place). It returns the installed
// release month.
func (r *Resolver) update(ctx context.Context, now time.Time, manual bool) (string, error) {
	months := []string{now.Format("2006-01")}
	if manual {
		months = append(months, time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, time.UTC).Format("2006-01"))
	}
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(r.dir, ".update-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	var month string
	staged := map[string]string{}
	for _, m := range months {
		city, err := r.fetchDB(ctx, "city", m, tmp)
		if errors.Is(err, errNotPublished) {
			continue
		}
		if err != nil {
			return "", err
		}
		asn, err := r.fetchDB(ctx, "asn", m, tmp)
		if err != nil {
			return "", err
		}
		month, staged[CityFile], staged[ASNFile] = m, city, asn
		break
	}
	if month == "" {
		return "", errNotPublished
	}
	list, err := r.fetchHostingList(ctx, tmp)
	if err != nil {
		return "", err
	}
	staged[HostingFile] = list

	for _, name := range []string{CityFile, ASNFile, HostingFile} {
		if err := os.Rename(staged[name], filepath.Join(r.dir, name)); err != nil {
			return "", err
		}
	}
	r.Refresh()
	return month, nil
}

func (r *Resolver) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "kiro-go-geoip")
	client := r.client
	if client == nil {
		client = http.DefaultClient
	}
	return client.Do(req)
}

// fetchDB downloads one gzipped DB-IP edition into dir and proves it opens as
// the expected kind of database before it may replace a working one.
func (r *Resolver) fetchDB(ctx context.Context, kind, month, dir string) (string, error) {
	url := fmt.Sprintf(dbipURLFormat, kind, month)
	resp, err := r.get(ctx, url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", errNotPublished
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("dbip-%s-lite %s: HTTP %d", kind, month, resp.StatusCode)
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return "", fmt.Errorf("dbip-%s-lite %s: %w", kind, month, err)
	}
	f, err := os.CreateTemp(dir, kind+"-*.mmdb")
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(gz, maxDBBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("dbip-%s-lite %s: %w", kind, month, err)
	}
	if n > maxDBBytes {
		return "", fmt.Errorf("dbip-%s-lite %s: larger than %d MB", kind, month, maxDBBytes>>20)
	}
	db, err := maxminddb.Open(f.Name())
	if err != nil {
		return "", fmt.Errorf("dbip-%s-lite %s: %w", kind, month, err)
	}
	dbType := db.Metadata.DatabaseType
	db.Close()
	if !strings.Contains(strings.ToLower(dbType), kind) {
		return "", fmt.Errorf("dbip-%s-lite %s: unexpected database type %q", kind, month, dbType)
	}
	return f.Name(), os.Chmod(f.Name(), 0o644)
}

// fetchHostingList merges the hosting-ASN lists into one file in dir. Every
// list must yield ASNs: an empty parse means the format changed, and the
// previous list is better than a silently shorter one.
func (r *Resolver) fetchHostingList(ctx context.Context, dir string) (string, error) {
	set := make(map[uint]struct{})
	for _, url := range hostingListURLs {
		resp, err := r.get(ctx, url)
		if err != nil {
			return "", err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxListBytes))
		resp.Body.Close()
		if err != nil {
			return "", err
		}
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
		}
		got, err := parseASNs(body)
		if err != nil {
			return "", fmt.Errorf("%s: %w", url, err)
		}
		for n := range got {
			set[n] = struct{}{}
		}
	}
	for _, n := range extraHostingASNs {
		set[n] = struct{}{}
	}
	asns := make([]uint, 0, len(set))
	for n := range set {
		asns = append(asns, n)
	}
	sort.Slice(asns, func(i, j int) bool { return asns[i] < asns[j] })

	var b strings.Builder
	fmt.Fprintf(&b, "# Hosting/cloud ASNs, generated %s by Kiro-Go.\n", time.Now().UTC().Format(time.RFC3339))
	b.WriteString("# Sources: brianhama/bad-asn-list (MIT), X4BNet/lists_vpn input/datacenter, AS13335.\n")
	for _, n := range asns {
		b.WriteString(strconv.FormatUint(uint64(n), 10))
		b.WriteByte('\n')
	}
	path := filepath.Join(dir, HostingFile)
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return "", err
	}
	return path, nil
}
