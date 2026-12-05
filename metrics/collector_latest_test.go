package metrics

import (
	"testing"
)

// TestWANQualityLatestSampleWithoutUsableTimestamps pins which sample the
// exporter calls "the latest one" when the router sends no usable
// timestamps.
//
// The history is a rolling buffer the router appends to, so the later entry
// is the newer sample. The selection rule used to compare timestamps only,
// and a timestamp of 0 never beat another 0 — so the first (oldest) entry
// won and the exporter reported stale rtt/jitter/drop_rate as if they were
// current. The freshness metric cannot catch it either: with no usable
// timestamp the age is 0 ("unknown"), so the numbers look perfectly healthy.
func TestWANQualityLatestSampleWithoutUsableTimestamps(t *testing.T) {
	body := `{"code":0,"message":"Success","results":{"wans_stat_history":[` +
		`{"download":"71.02","drop_rate":0,"rtt":4.66,"timestamp":0,"interface":"wan1","jitter":0.23,"upload":"6243.48"},` +
		`{"download":"10.00","drop_rate":1,"rtt":9.9,"timestamp":0,"interface":"wan1","jitter":1.5,"upload":"100.00"}` +
		`]}}`

	srv := qualityServer(t, body, physicalOK, nil)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	rtt, ok := mfs["ikuai_wan_rtt_ms"]
	if !ok {
		t.Fatal("ikuai_wan_rtt_ms was not emitted")
	}
	m := seriesByKey(rtt, "interface", "router")["wan1|r1"]
	if m == nil {
		t.Fatal("ikuai_wan_rtt_ms{interface=wan1} missing")
	}
	if v := m.GetGauge().GetValue(); v != 9.9 {
		t.Errorf("ikuai_wan_rtt_ms{interface=wan1} = %v, want 9.9 (the newest sample)", v)
	}
}
