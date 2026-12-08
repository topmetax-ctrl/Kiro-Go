package geoip

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
)

// dbBytes builds a MaxMind DB holding records.
func dbBytes(t *testing.T, dbType string, epoch int64, records map[string]mmdbtype.Map) []byte {
	t.Helper()
	tree, err := mmdbwriter.New(mmdbwriter.Options{
		DatabaseType:            dbType,
		BuildEpoch:              epoch,
		IncludeReservedNetworks: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for cidr, rec := range records {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		if err := tree.Insert(network, rec); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if _, err := tree.WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// writeDB builds a MaxMind DB and swaps it in by rename, the way the updater
// replaces a live file.
func writeDB(t *testing.T, path, dbType string, epoch int64, records map[string]mmdbtype.Map) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, dbBytes(t, dbType, epoch, records), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func cityRec(country, region string) mmdbtype.Map {
	return mmdbtype.Map{
		"country": mmdbtype.Map{"iso_code": mmdbtype.String(country)},
		"subdivisions": mmdbtype.Slice{mmdbtype.Map{
			"names": mmdbtype.Map{"en": mmdbtype.String(region), "de": mmdbtype.String(region + " (de)")},
		}},
	}
}

// withCity adds the locality below the province to a city record.
func withCity(rec mmdbtype.Map, city string) mmdbtype.Map {
	rec["city"] = mmdbtype.Map{"names": mmdbtype.Map{"en": mmdbtype.String(city)}}
	return rec
}

func asnRec(n uint32, org string) mmdbtype.Map {
	return mmdbtype.Map{
		"autonomous_system_number":       mmdbtype.Uint32(n),
		"autonomous_system_organization": mmdbtype.String(org),
	}
}

const (
	cityEpoch = int64(1790000000)
	asnEpoch  = int64(1791000000)
)

// fixture writes a city DB, an ASN DB and a hosting list into a fresh dir.
func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeDB(t, filepath.Join(dir, CityFile), "DBIP-City-Lite", cityEpoch, map[string]mmdbtype.Map{
		"1.2.3.0/24":    withCity(cityRec("VN", "Hanoi"), "Tây Mỗ"),
		"5.6.7.0/24":    cityRec("JP", "Tokyo"),
		"2402:800::/32": withCity(cityRec("VN", "Hanoi"), "Hanoi"),
		"14.225.0.0/16": withCity(cityRec("VN", "Da Nang City"), "Da Nang"),
	})
	writeDB(t, filepath.Join(dir, ASNFile), "DBIP-ASN-Lite", asnEpoch, map[string]mmdbtype.Map{
		"1.2.3.0/24":    asnRec(7552, "Viettel Group"),
		"5.6.7.0/24":    asnRec(212238, "Datacamp Limited"),
		"2402:800::/32": asnRec(7552, "Viettel Group"),
		"14.225.0.0/16": asnRec(45899, "VNPT Corp"),
	})
	if err := os.WriteFile(filepath.Join(dir, HostingFile), []byte("# hosting ASNs\n212238\nAS9009\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLookupResolvesOwnerRegionAndHosting(t *testing.T) {
	r := New(fixture(t))
	src := r.Refresh()
	if src == nil {
		t.Fatal("source = nil with both databases present")
	}
	// The older build is reported: that is the data that might be stale.
	if src.Name != "DB-IP" || src.BuiltAt != cityEpoch*1000 || src.HostingASNs != 2 {
		t.Fatalf("source = %+v", src)
	}

	viettel := Info{ASN: 7552, Org: "Viettel Group", Country: "VN", Region: "Hanoi", City: "Tây Mỗ"}
	cases := map[string]*Info{
		"1.2.3.4":        &viettel,
		"::ffff:1.2.3.4": &viettel, // IPv4-mapped form of the same caller
		// A locality that only restates the province is dropped.
		"2402:800:61c3:426c::1": {ASN: 7552, Org: "Viettel Group", Country: "VN", Region: "Hanoi"},
		"14.225.1.1":            {ASN: 45899, Org: "VNPT Corp", Country: "VN", Region: "Da Nang City"},
		"5.6.7.8":               {ASN: 212238, Org: "Datacamp Limited", Country: "JP", Region: "Tokyo", Hosting: true},
		"192.168.1.10":          {Private: true},
		"127.0.0.1":             {Private: true},
		"::1":                   {Private: true},
		"fe80::1":               {Private: true},
		"8.8.8.8":               nil, // public but in no database
		"not-an-ip":             nil,
		"":                      nil,
	}
	for ip, want := range cases {
		got := r.Lookup(ip)
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("Lookup(%q) = %+v, want %+v", ip, got, want)
		}
	}
}

func TestRefreshWithoutDatabasesReportsNothing(t *testing.T) {
	r := New(t.TempDir())
	if src := r.Refresh(); src != nil {
		t.Fatalf("source = %+v, want nil", src)
	}
	if got := r.Lookup("1.2.3.4"); got != nil {
		t.Fatalf("Lookup = %+v, want nil", got)
	}
}

// A monthly download swaps files under a running server: the next Refresh must
// serve the new data, and a removed file must stop contributing.
func TestRefreshPicksUpReplacedAndRemovedFiles(t *testing.T) {
	dir := fixture(t)
	r := New(dir)
	r.Refresh()

	asnPath := filepath.Join(dir, ASNFile)
	writeDB(t, asnPath, "DBIP-ASN-Lite", asnEpoch+1, map[string]mmdbtype.Map{
		"1.2.3.0/24": asnRec(7552, "Viettel Group (renamed)"),
	})
	// Same-second rewrites can keep the mtime; a size or mtime change is
	// what Refresh keys on, so make the change visible either way.
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(asnPath, later, later); err != nil {
		t.Fatal(err)
	}
	r.Refresh()
	if got := r.Lookup("1.2.3.4"); got == nil || got.Org != "Viettel Group (renamed)" || got.Region != "Hanoi" {
		t.Fatalf("after replace: %+v", got)
	}

	if err := os.Remove(filepath.Join(dir, CityFile)); err != nil {
		t.Fatal(err)
	}
	r.Refresh()
	if got := r.Lookup("1.2.3.4"); got == nil || got.Region != "" || got.Country != "" || got.ASN != 7552 {
		t.Fatalf("after city removed: %+v", got)
	}

	if err := os.Remove(asnPath); err != nil {
		t.Fatal(err)
	}
	if src := r.Refresh(); src != nil {
		t.Fatalf("source after both removed = %+v, want nil", src)
	}
}

// A truncated or garbage download must not blank the column: the replaced
// file's old mapping is still valid, so the last good data stays in use.
func TestRefreshKeepsLastGoodDataOnBadFile(t *testing.T) {
	dir := fixture(t)
	r := New(dir)
	r.Refresh()

	asnPath := filepath.Join(dir, ASNFile)
	tmp := asnPath + ".tmp"
	if err := os.WriteFile(tmp, []byte("not a maxmind database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, asnPath); err != nil {
		t.Fatal(err)
	}
	if src := r.Refresh(); src == nil {
		t.Fatal("source = nil after a bad download")
	}
	if got := r.Lookup("1.2.3.4"); got == nil || got.Org != "Viettel Group" {
		t.Fatalf("after bad file: %+v", got)
	}
}

// Lookups race reloads in production (two admin tabs); a reader must never be
// closed under a lookup that is still decoding from it. Run with -race.
func TestLookupConcurrentWithReload(t *testing.T) {
	dir := fixture(t)
	r := New(dir)
	r.Refresh()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if got := r.Lookup("1.2.3.4"); got == nil || got.ASN != 7552 {
					t.Errorf("Lookup during reload = %+v", got)
					return
				}
			}
		}()
	}
	asnPath := filepath.Join(dir, ASNFile)
	for i := 0; i < 20; i++ {
		writeDB(t, asnPath, "DBIP-ASN-Lite", asnEpoch+int64(i), map[string]mmdbtype.Map{
			"1.2.3.0/24": asnRec(7552, "Viettel Group"),
		})
		at := time.Now().Add(time.Duration(i+1) * time.Minute)
		if err := os.Chtimes(asnPath, at, at); err != nil {
			t.Fatal(err)
		}
		r.Refresh()
	}
	close(stop)
	wg.Wait()
}

func TestLoadHostingFormats(t *testing.T) {
	path := filepath.Join(t.TempDir(), HostingFile)
	body := "# comment\nAS13335 # Cloudflare WARP\n212238,\"Datacamp Limited\"\n\n9009\r\nbogus\nas20473\n0\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := loadHosting(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []uint{13335, 212238, 9009, 20473} {
		if _, ok := set[n]; !ok {
			t.Errorf("ASN %d missing from %v", n, set)
		}
	}
	if len(set) != 4 {
		t.Errorf("set = %v, want 4 entries", set)
	}
	if err := os.WriteFile(path, []byte("# nothing here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadHosting(path); err == nil {
		t.Error("an empty list must be an error, so the previous list is kept")
	}
}
