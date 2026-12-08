// Package geoip labels caller IPs with the network that owns them and a rough
// location, read from local MaxMind-format databases (DB-IP Lite). Lookups never
// leave the machine: the databases are plain files in <data>/geoip, which the
// updater (update.go) downloads and swaps in.
//
// Precision is deliberately coarse. An address resolves to its owner (ASN) and
// at best a province or state: home and mobile ranges are announced from
// regional gateways, so anything finer than the first-level subdivision is a
// guess and is not exposed.
//
// The databases are memory-mapped, so only the pages a lookup touches are read
// into memory. A file must be replaced by rename, never rewritten in place: a
// mapped file that shrinks under the reader faults the process.
package geoip

import (
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"

	"kiro-go/logger"
)

// File names inside the geoip directory.
const (
	CityFile    = "dbip-city-lite.mmdb"
	ASNFile     = "dbip-asn-lite.mmdb"
	HostingFile = "hosting-asn.txt"
)

// Info is what one address resolves to. Empty fields are unknown.
type Info struct {
	ASN     uint   `json:"asn,omitempty"`
	Org     string `json:"org,omitempty"`
	Country string `json:"country,omitempty"` // ISO 3166-1 alpha-2
	Region  string `json:"region,omitempty"`  // first-level subdivision: province, state
	// City is the locality below the province as DB-IP names it: a ward,
	// commune, town or former district. It is where the ISP's address block is
	// placed, not the caller, and is empty when it only repeats the province.
	City string `json:"city,omitempty"`
	// Hosting marks an ASN on the hosting/cloud list: the caller connects
	// through a VPN, a proxy or a server, not a home or mobile line.
	Hosting bool `json:"hosting,omitempty"`
	// Private marks loopback, LAN and link-local addresses, which no public
	// network owns.
	Private bool `json:"private,omitempty"`
}

// Source describes the loaded data, for the attribution DB-IP's licence
// (CC BY 4.0) requires and for spotting a stale download.
type Source struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	BuiltAt     int64  `json:"builtAt,omitempty"` // ms; the older of the loaded databases
	HostingASNs int    `json:"hostingAsns"`
}

// cityRecord and asnRecord decode only the fields shown; struct decoding skips
// the rest of the record (other languages, coordinates) without allocating it.
type cityRecord struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
	Subdivisions []struct {
		Names struct {
			En string `maxminddb:"en"`
		} `maxminddb:"names"`
	} `maxminddb:"subdivisions"`
	City struct {
		Names struct {
			En string `maxminddb:"en"`
		} `maxminddb:"names"`
	} `maxminddb:"city"`
}

type asnRecord struct {
	Number uint   `maxminddb:"autonomous_system_number"`
	Org    string `maxminddb:"autonomous_system_organization"`
}

// fileStamp identifies one version of a file; a zero stamp is "absent".
type fileStamp struct {
	size int64
	mod  time.Time
}

// Resolver serves lookups from the databases in one directory and picks up a
// replaced, added or removed file on the next Refresh, without a restart. It
// also owns the updater that refreshes those files (update.go).
type Resolver struct {
	dir string

	// client fetches the update downloads; nil means http.DefaultClient.
	client *http.Client
	// updMu guards the updater state below.
	updMu sync.Mutex
	upd   UpdateStatus
	// doneMonth is the DB-IP release ("2006-01") the monthly check last
	// installed, so a release built late in the previous month is not fetched
	// again every check.
	doneMonth string

	// reloadMu serialises reloads so two admin requests never both open the
	// same new file.
	reloadMu sync.Mutex

	// mu guards the readers: lookups hold it shared, a swap holds it
	// exclusively, so a reader is closed only once no lookup is using it.
	mu      sync.RWMutex
	city    *maxminddb.Reader
	asn     *maxminddb.Reader
	hosting map[uint]struct{}
	stamps  [3]fileStamp
}

// New returns a resolver for dir. Nothing is opened until the first Refresh.
func New(dir string) *Resolver {
	return &Resolver{dir: dir}
}

// Refresh reloads any file that appeared, changed or vanished since the last
// call and reports what is loaded. nil means no database is loaded, so callers
// should omit location entirely rather than show every row as unknown.
func (r *Resolver) Refresh() *Source {
	cur := r.statAll()
	r.mu.RLock()
	same := cur == r.stamps
	r.mu.RUnlock()
	if !same {
		r.reload()
	}
	return r.source()
}

func (r *Resolver) paths() [3]string {
	return [3]string{
		filepath.Join(r.dir, CityFile),
		filepath.Join(r.dir, ASNFile),
		filepath.Join(r.dir, HostingFile),
	}
}

func (r *Resolver) statAll() [3]fileStamp {
	var out [3]fileStamp
	for i, p := range r.paths() {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			out[i] = fileStamp{size: fi.Size(), mod: fi.ModTime()}
		}
	}
	return out
}

// reload opens the changed files outside the lock, swaps them in, then closes
// the replaced readers. A file that fails to open keeps the previous reader:
// a replaced file stays readable through its existing mapping, so a bad
// download degrades to "last good data" instead of "no data".
func (r *Resolver) reload() {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()

	cur := r.statAll()
	r.mu.RLock()
	prev := r.stamps
	city, asn, hosting := r.city, r.asn, r.hosting
	r.mu.RUnlock()
	if cur == prev {
		return
	}

	paths := r.paths()
	var retired []*maxminddb.Reader
	swapReader := func(i int, old *maxminddb.Reader) *maxminddb.Reader {
		if cur[i] == prev[i] {
			return old
		}
		if cur[i] == (fileStamp{}) {
			if old != nil {
				retired = append(retired, old)
				logger.Infof("[geoip] %s removed; lookups without it", filepath.Base(paths[i]))
			}
			return nil
		}
		next, err := maxminddb.Open(paths[i])
		if err != nil {
			logger.Warnf("[geoip] open %s: %v (keeping the previous data)", filepath.Base(paths[i]), err)
			return old
		}
		if old != nil {
			retired = append(retired, old)
		}
		logger.Infof("[geoip] loaded %s (%s, built %s)", filepath.Base(paths[i]),
			next.Metadata.DatabaseType, time.Unix(int64(next.Metadata.BuildEpoch), 0).UTC().Format("2006-01-02"))
		return next
	}
	city = swapReader(0, city)
	asn = swapReader(1, asn)
	if cur[2] != prev[2] {
		if cur[2] == (fileStamp{}) {
			hosting = nil
		} else if set, err := loadHosting(paths[2]); err != nil {
			logger.Warnf("[geoip] read %s: %v (keeping the previous list)", HostingFile, err)
		} else {
			hosting = set
		}
	}

	r.mu.Lock()
	r.city, r.asn, r.hosting, r.stamps = city, asn, hosting, cur
	r.mu.Unlock()
	// No lookup can still hold a retired reader: each one held mu shared,
	// and the exclusive Lock above waited for all of them.
	for _, old := range retired {
		old.Close()
	}
}

func (r *Resolver) source() *Source {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.city == nil && r.asn == nil {
		return nil
	}
	src := &Source{Name: "DB-IP", URL: "https://db-ip.com", HostingASNs: len(r.hosting)}
	for _, db := range []*maxminddb.Reader{r.city, r.asn} {
		if db == nil {
			continue
		}
		built := int64(db.Metadata.BuildEpoch) * 1000
		if src.BuiltAt == 0 || built < src.BuiltAt {
			src.BuiltAt = built
		}
	}
	return src
}

// Lookup resolves one address. It returns nil for a string that is not an IP
// and for a public address no loaded database knows.
func (r *Resolver) Lookup(ip string) *Info {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return nil
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsUnspecified() {
		return &Info{Private: true}
	}

	r.mu.RLock()
	defer r.mu.RUnlock()
	var info Info
	if r.asn != nil {
		var rec asnRecord
		if err := r.asn.Lookup(addr).Decode(&rec); err == nil {
			info.ASN, info.Org = rec.Number, rec.Org
		}
	}
	if r.city != nil {
		var rec cityRecord
		if err := r.city.Lookup(addr).Decode(&rec); err == nil {
			info.Country = rec.Country.ISOCode
			if len(rec.Subdivisions) > 0 {
				info.Region = rec.Subdivisions[0].Names.En
			}
			if city := rec.City.Names.En; !samePlace(city, info.Region) {
				info.City = city
			}
		}
	}
	if _, ok := r.hosting[info.ASN]; ok && info.ASN != 0 {
		info.Hosting = true
	}
	if info == (Info{}) {
		return nil
	}
	return &info
}

// samePlace reports whether a locality name only restates the province, as in
// "Hanoi" in "Hanoi" or "Da Nang" in "Da Nang City": DB-IP falls back to the
// province's own name when it knows nothing finer.
func samePlace(city, region string) bool {
	c, r := strings.ToLower(city), strings.ToLower(region)
	return c == "" || strings.Contains(r, c) || (r != "" && strings.Contains(c, r))
}

// loadHosting reads a hosting-ASN list file (see parseASNs).
func loadHosting(path string) (map[uint]struct{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseASNs(data)
}

// parseASNs reads one ASN per line: "13335", "AS13335", or a CSV row starting
// with the number. Anything after the number, header rows and lines starting
// with '#' are ignored.
func parseASNs(data []byte) (map[uint]struct{}, error) {
	set := make(map[uint]struct{})
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.FieldsFunc(line, func(c rune) bool {
			return c == ' ' || c == '\t' || c == ',' || c == '\r'
		})
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		tok := strings.TrimPrefix(strings.ToUpper(fields[0]), "AS")
		if n, err := strconv.ParseUint(tok, 10, 32); err == nil && n > 0 {
			set[uint(n)] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil, errors.New("no ASN found")
	}
	return set, nil
}
