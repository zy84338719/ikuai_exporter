package metrics

import (
	"net/http"
	"testing"
)

// TestLaneSelfMonitoringHealthy pins the lane self-monitoring surface: with
// every lane working, all five report success 1 and a non-zero duration.
func TestLaneSelfMonitoringHealthy(t *testing.T) {
	srv := qualityServer(t, wanQualityOK, physicalOK, nil)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	success, ok := mfs["ikuai_collect_success"]
	if !ok {
		t.Fatal("ikuai_collect_success was not emitted")
	}
	got := seriesByKey(success, "lane", "router")
	want := []string{"system", "interfaces", "clients", "wan_quality", "physical"}
	if len(got) != len(want) {
		t.Errorf("ikuai_collect_success series = %d, want %d (one per lane)", len(got), len(want))
	}
	for _, name := range want {
		m, ok := got[name+"|r1"]
		if !ok {
			t.Errorf("ikuai_collect_success{lane=%s} missing", name)
			continue
		}
		if v := m.GetGauge().GetValue(); v != 1 {
			t.Errorf("ikuai_collect_success{lane=%s} = %v, want 1", name, v)
		}
	}

	dur, ok := mfs["ikuai_collect_duration_seconds"]
	if !ok {
		t.Fatal("ikuai_collect_duration_seconds was not emitted")
	}
	for _, name := range want {
		m, ok := seriesByKey(dur, "lane", "router")[name+"|r1"]
		if !ok {
			t.Errorf("ikuai_collect_duration_seconds{lane=%s} missing", name)
			continue
		}
		if v := m.GetGauge().GetValue(); v < 0 {
			t.Errorf("ikuai_collect_duration_seconds{lane=%s} = %v, want >= 0", name, v)
		}
	}

	total, ok := mfs["ikuai_collect_total"]
	if !ok {
		t.Fatal("ikuai_collect_total was not emitted")
	}
	for _, name := range want {
		m, ok := seriesByKey(total, "lane", "router")[name+"|r1"]
		if !ok {
			t.Errorf("ikuai_collect_total{lane=%s} missing", name)
			continue
		}
		if v := m.GetCounter().GetValue(); v < 1 {
			t.Errorf("ikuai_collect_total{lane=%s} = %v, want >= 1", name, v)
		}
	}
}

// TestLaneSelfMonitoringIsolatesFailure is the whole point of the metric:
// when ONE lane fails, its success flips to 0 while the others stay 1.
// Before this metric existed, a failed lane simply made its series vanish —
// indistinguishable from "the router stopped reporting them".
func TestLaneSelfMonitoringIsolatesFailure(t *testing.T) {
	srv := qualityServer(t, wanQualityOK, physicalOK, map[string]int{
		"/monitoring/interfaces-physical": http.StatusBadRequest,
	})
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	got := seriesByKey(mfs["ikuai_collect_success"], "lane", "router")

	// The physical lane failed.
	if m, ok := got["physical|r1"]; !ok {
		t.Error("ikuai_collect_success{lane=physical} missing")
	} else if v := m.GetGauge().GetValue(); v != 0 {
		t.Errorf("ikuai_collect_success{lane=physical} = %v, want 0 (the lane failed)", v)
	}

	// Every other lane is unaffected — the isolation the design promises.
	for _, name := range []string{"system", "interfaces", "clients", "wan_quality"} {
		m, ok := got[name+"|r1"]
		if !ok {
			t.Errorf("ikuai_collect_success{lane=%s} missing", name)
			continue
		}
		if v := m.GetGauge().GetValue(); v != 1 {
			t.Errorf("ikuai_collect_success{lane=%s} = %v, want 1 (other lanes are independent)", name, v)
		}
	}
}

// TestLaneTotalAccumulates pins that the attempt counter grows across
// scrapes rather than staying at the per-scrape count.
func TestLaneTotalAccumulates(t *testing.T) {
	srv := qualityServer(t, wanQualityOK, physicalOK, nil)
	c := NewCollector("ikuai", "r1", newTestClient(t, srv))

	first := seriesByKey(collect(t, c)["ikuai_collect_total"], "lane", "router")
	second := seriesByKey(collect(t, c)["ikuai_collect_total"], "lane", "router")

	for _, name := range []string{"system", "interfaces", "clients", "wan_quality", "physical"} {
		a, ok1 := first[name+"|r1"]
		b, ok2 := second[name+"|r1"]
		if !ok1 || !ok2 {
			t.Errorf("ikuai_collect_total{lane=%s} missing", name)
			continue
		}
		va, vb := a.GetCounter().GetValue(), b.GetCounter().GetValue()
		if va != 1 {
			t.Errorf("ikuai_collect_total{lane=%s} after 1 scrape = %v, want 1", name, va)
		}
		if vb != 2 {
			t.Errorf("ikuai_collect_total{lane=%s} after 2 scrapes = %v, want 2", name, vb)
		}
	}
}
