package proxy

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"

	"kiro-go/geoip"
	"kiro-go/metrics"
)

// useGeoDir points the top-ips endpoint at dir for one test.
func useGeoDir(t *testing.T, dir string) {
	t.Helper()
	prev := topIPGeo
	r := geoip.New(dir)
	topIPGeo = func() *geoip.Resolver { return r }
	t.Cleanup(func() { topIPGeo = prev })
}

// recordCallers puts one request from each address into a fresh store.
func recordCallers(t *testing.T, ips ...string) {
	t.Helper()
	initStatsConfig(t)
	metrics.Reset()
	t.Cleanup(metrics.Reset)
	now := time.Now().UnixMilli()
	for _, ip := range ips {
		metrics.Record(metrics.Event{TimeMs: now, ProviderID: "up-1", Ok: true, Status: 200, LatencyMs: 10, ClientIP: ip})
	}
}

func getTopIPs(t *testing.T) (map[string]json.RawMessage, map[string]map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	(&Handler{}).apiGetTopIPs(rec, httptest.NewRequest(http.MethodGet, "/admin/api/top-ips?limit=0", nil))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &top); err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(top["ips"], &rows); err != nil {
		t.Fatal(err)
	}
	byIP := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		byIP[row["ip"].(string)] = row
	}
	return top, byIP
}

func TestTopIPsCarriesGeoWhenDatabasesPresent(t *testing.T) {
	recordCallers(t, "1.2.3.4", "192.168.1.5", "8.8.8.8")
	dir := t.TempDir()
	tree, err := mmdbwriter.New(mmdbwriter.Options{DatabaseType: "DBIP-ASN-Lite", IncludeReservedNetworks: true})
	if err != nil {
		t.Fatal(err)
	}
	_, network, _ := net.ParseCIDR("1.2.3.0/24")
	if err := tree.Insert(network, mmdbtype.Map{
		"autonomous_system_number":       mmdbtype.Uint32(212238),
		"autonomous_system_organization": mmdbtype.String("Datacamp Limited"),
	}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, geoip.ASNFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tree.WriteTo(f); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.WriteFile(filepath.Join(dir, geoip.HostingFile), []byte("212238\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	useGeoDir(t, dir)

	top, rows := getTopIPs(t)
	var src geoip.Source
	if err := json.Unmarshal(top["geo"], &src); err != nil || src.Name != "DB-IP" || src.HostingASNs != 1 {
		t.Fatalf("geo source = %s (%v)", top["geo"], err)
	}
	// The row keeps every stats field and gains the lookup.
	dc := rows["1.2.3.4"]
	if dc["requests"] != float64(1) || dc["agents"] == nil {
		t.Fatalf("stats fields lost: %v", dc)
	}
	geo, _ := dc["geo"].(map[string]any)
	if geo["asn"] != float64(212238) || geo["org"] != "Datacamp Limited" || geo["hosting"] != true {
		t.Fatalf("1.2.3.4 geo = %v", dc["geo"])
	}
	if geo, _ := rows["192.168.1.5"]["geo"].(map[string]any); geo["private"] != true {
		t.Fatalf("LAN geo = %v", rows["192.168.1.5"]["geo"])
	}
	if _, ok := rows["8.8.8.8"]["geo"]; ok {
		t.Fatalf("unknown address must carry no geo: %v", rows["8.8.8.8"])
	}
}

// Without databases the response is exactly the pre-geo shape, so the page
// hides the column instead of listing every caller as unknown.
func TestTopIPsOmitsGeoWithoutDatabases(t *testing.T) {
	recordCallers(t, "1.2.3.4", "192.168.1.5")
	useGeoDir(t, t.TempDir())

	top, rows := getTopIPs(t)
	if _, ok := top["geo"]; ok {
		t.Fatalf("top-level geo present without databases: %s", top["geo"])
	}
	for ip, row := range rows {
		if _, ok := row["geo"]; ok {
			t.Fatalf("%s carries geo without databases: %v", ip, row)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %v", rows)
	}
}

// The page needs to know the server can download geo data even before any is
// installed: that is when it offers the button.
func TestTopIPsReportsGeoUpdaterWithoutDatabases(t *testing.T) {
	recordCallers(t, "1.2.3.4")
	useGeoDir(t, t.TempDir())

	top, _ := getTopIPs(t)
	var st geoip.UpdateStatus
	if err := json.Unmarshal(top["geoUpdate"], &st); err != nil {
		t.Fatalf("geoUpdate = %s (%v)", top["geoUpdate"], err)
	}
	if st.Running || st.AutoMonthly {
		t.Fatalf("fresh updater status = %+v", st)
	}

	rec := httptest.NewRecorder()
	(&Handler{}).apiGetGeoStatus(rec, httptest.NewRequest(http.MethodGet, "/admin/api/geoip/status", nil))
	var out map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if _, ok := out["status"]; !ok {
		t.Fatalf("status endpoint = %s", rec.Body.String())
	}
	if _, ok := out["geo"]; ok {
		t.Fatalf("geo source without databases: %s", rec.Body.String())
	}
}
