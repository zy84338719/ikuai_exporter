package metrics

import (
	"strconv"
	"testing"
	"time"
)

// TestWANSampleAge pins the freshness metric: the age of the newest sample
// the router reported, in seconds.
//
// The router refreshes this history about once a minute, so a healthy age is
// small. A router that stopped refreshing would otherwise keep reporting the
// same old values forever — healthy-looking numbers, no alert.
func TestWANSampleAge(t *testing.T) {
	now := time.Now().Unix()
	age := now - 42

	body := `{"code":0,"message":"Success","results":{"wans_stat_history":[` +
		`{"download":"71.02","drop_rate":0,"rtt":4.66,"timestamp":` + strconv.FormatInt(now-100, 10) + `,"interface":"wan1","jitter":0.23,"upload":"6243.48"},` +
		`{"download":"10.00","drop_rate":1,"rtt":9.9,"timestamp":` + strconv.FormatInt(age, 10) + `,"interface":"wan1","jitter":1.5,"upload":"100.00"}]}}`

	srv := qualityServer(t, body, physicalOK, nil)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	mf, ok := mfs["ikuai_wan_sample_age_seconds"]
	if !ok {
		t.Fatal("ikuai_wan_sample_age_seconds was not emitted")
	}
	m := seriesByKey(mf, "interface", "router")["wan1|r1"]
	if m == nil {
		t.Fatal("ikuai_wan_sample_age_seconds{interface=wan1} missing")
	}
	// The newest sample wins (age 42, not 100). Allow a couple of seconds of
	// slack for the clock reading between building the fixture and scraping.
	v := m.GetGauge().GetValue()
	if v < 40 || v > 50 {
		t.Errorf("ikuai_wan_sample_age_seconds = %v, want ~42 (newest sample)", v)
	}
}

// TestSampleAgeEdgeCases pins the boundary handling: a missing or
// implausible timestamp yields 0 ("unknown"), never a fabricated age and
// never a negative one.
func TestSampleAgeEdgeCases(t *testing.T) {
	now := int64(1_800_000_000)
	cases := []struct {
		name string
		ts   int64
		want float64
	}{
		{"zero timestamp", 0, 0},
		{"negative timestamp", -5, 0},
		{"one second old", now - 1, 1},
		{"one minute old", now - 60, 60},
		{"millisecond timestamp", (now - 30) * 1000, 30},
		{"microsecond timestamp", (now - 30) * 1_000_000, 30},
		{"nanosecond timestamp", (now - 30) * 1_000_000_000, 30},
		{"router clock ahead", now + 120, 0},
	}
	for _, tc := range cases {
		got := sampleAge(tc.ts, now)
		if got != tc.want {
			t.Errorf("sampleAge(%d) = %v, want %v (%s)", tc.ts, got, tc.want, tc.name)
		}
	}
}

// TestWANSampleAgeAbsentForMissingHistory makes sure a router that reports no
// history at all produces no age metric — absence of data is not "age 0".
func TestWANSampleAgeAbsentForMissingHistory(t *testing.T) {
	srv := qualityServer(t, `{"code":0,"results":{"wans_stat_history":null}}`, physicalOK, nil)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))
	if _, ok := mfs["ikuai_wan_sample_age_seconds"]; ok {
		t.Error("ikuai_wan_sample_age_seconds emitted for a null history — want absent")
	}
}
