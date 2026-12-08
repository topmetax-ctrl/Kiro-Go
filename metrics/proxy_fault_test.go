package metrics

import "testing"

// A proxy fault is the gateway's own failure after the upstream answered. It
// must carry no reliability signal about the provider: the failure streak the
// forward cooldown reads stays where it was, and the provider's success/failed
// counters do not move, while the request still counts as volume.
func TestProxyFaultIsNeutralForProviderHealth(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	Record(Event{ProviderID: "p", ProviderName: "P", Status: 500, ErrorMsg: "upstream failure"})
	Record(Event{ProviderID: "p", ProviderName: "P", Status: 200, Ok: false, ProxyFault: true, ErrorMsg: "proxy fault"})

	if streak, _, _ := ProviderFailureStreak("p"); streak != 1 {
		t.Fatalf("streak = %d after failure + proxy fault, want 1", streak)
	}
	var stat *ProviderStat
	for _, s := range ProviderStats() {
		if s.ProviderID == "p" {
			stat = &s
		}
	}
	if stat == nil {
		t.Fatal("provider stat missing")
	}
	if stat.Requests != 2 || stat.Success != 0 || stat.Failed != 1 || stat.SuccessRate != 0 {
		t.Fatalf("requests/success/failed/rate = %d/%d/%d/%v, want 2/0/1/0", stat.Requests, stat.Success, stat.Failed, stat.SuccessRate)
	}

	Record(Event{ProviderID: "p", ProviderName: "P", Status: 200, Ok: true})
	Record(Event{ProviderID: "p", ProviderName: "P", Status: 200, ProxyFault: true})
	if streak, _, _ := ProviderFailureStreak("p"); streak != 0 {
		t.Fatalf("streak = %d after success + proxy fault, want 0", streak)
	}
}
