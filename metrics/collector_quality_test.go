package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dto "github.com/prometheus/client_model/go"
)

// The fixtures below mirror what a real iKuai 4.0.317 x64 router answers on
// /monitoring/interfaces-traffic and /monitoring/interfaces-physical — field
// names, nesting and types copied from live captures. Earlier bugs in this
// package came from fixtures that matched a guess instead of the device, so
// keep these in sync with real payloads.

// wanQualityOK is the interfaces-traffic envelope. The SDK unwraps
// "results", so the collector sees {"wans_stat_history":[...]}.
//
// Deliberate edge cases, all observed on real hardware:
//   - samples are unordered by timestamp (the router does not guarantee
//     order) — the newest per interface must win;
//   - wan1's newest sample omits jitter and drop_rate (2 of 61 real points
//     omit rtt/jitter/drop_rate) — those metrics must be absent, not 0;
//   - two interfaces so per-interface selection is exercised.
const wanQualityOK = `{"code":0,"message":"Success","results":{"wans_stat_history":[` +
	`{"download":"71.02","drop_rate":0,"rtt":4.66,"timestamp":1000,"interface":"wan1","jitter":0.23,"upload":"6243.48"},` +
	`{"download":"126.31","drop_rate":1,"rtt":4.73,"timestamp":2000,"interface":"wan1","jitter":0.35,"upload":"9770.14"},` +
	`{"download":"892.97","rtt":5.5,"timestamp":3000,"interface":"wan1","upload":"4558.29"},` +
	`{"download":"10.00","drop_rate":3,"rtt":9.9,"timestamp":1500,"interface":"wan2","jitter":1.5,"upload":"100.00"}` +
	`]}}`

// physicalOK is the interfaces-physical envelope: results.ether_info is a map
// keyed by kernel device name; the virtual bridge reports interface as the
// literal string "Null"; eth1 models a link-down port (link=0, speed=0).
const physicalOK = `{"code":0,"message":"Success","results":{"ether_info":` +
	`{"eth0":{"driver":"igc","type":"TP","mac":"00:d0:b4:01:1b:fc","link":1,"speed":1000,"duplex":1,` +
	`"model":"Intel Corporation Ethernet Controller I226-V","interface":"lan1","lock":0,"bindmod":0},` +
	`"eth1":{"driver":"igc","type":"TP","mac":"00:d0:b4:01:1b:fd","link":0,"speed":0,"duplex":0,` +
	`"model":"Intel Corporation Ethernet Controller I226-V","interface":"lan2","lock":0,"bindmod":0},` +
	`"eth3":{"driver":"igc","type":"TP","mac":"00:d0:b4:01:1b:ff","link":1,"speed":1000,"duplex":1,` +
	`"model":"Intel Corporation Ethernet Controller I226-V","interface":"wan1","lock":0,"bindmod":0},` +
	`"vnet":{"driver":"kvm","type":"TP","mac":"00:00:00:00:00:00","link":1,"speed":1000,"duplex":1,` +
	`"model":"Kvm Virtual Bridge Enternet Controller","interface":"Null","lock":0,"bindmod":0}}}}`

// qualityServer serves system/interfaces/clients normally plus the two new
// endpoints from the given bodies. badPaths maps a path suffix to an HTTP
// status so failure cases can be simulated per endpoint.
func qualityServer(t *testing.T, traffic, physical string, badPaths map[string]int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for suffix, code := range badPaths {
			if strings.HasSuffix(r.URL.Path, suffix) {
				w.WriteHeader(code)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/monitoring/system"):
			_, _ = w.Write([]byte(systemOK))
		case strings.HasSuffix(r.URL.Path, "/monitoring/interfaces-traffic"):
			_, _ = w.Write([]byte(traffic))
		case strings.HasSuffix(r.URL.Path, "/monitoring/interfaces-physical"):
			_, _ = w.Write([]byte(physical))
		case strings.HasSuffix(r.URL.Path, "/monitoring/interfaces-status"):
			_, _ = w.Write([]byte(`{"code":0,"results":{"iface_check":[{"interface":"wan1","result":"success"}],` +
				`"iface_stream":[{"interface":"wan1","ip_addr":"1.2.3.4","comment":"","total_up":1000,"total_down":2000,` +
				`"upload":50,"download":80,"connect_num":"5"}]}}`))
		case strings.HasSuffix(r.URL.Path, "/monitoring/clients-online"):
			_, _ = w.Write([]byte(`{"code":0,"results":{"data":[]}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"results":{"data":null}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// seriesByKey indexes a metric family's samples by the given label names.
// Key parts follow the order of names, not the metric's label order (the
// registry sorts labels alphabetically), joined with "|".
func seriesByKey(mf *dto.MetricFamily, names ...string) map[string]*dto.Metric {
	out := map[string]*dto.Metric{}
	for _, m := range mf.GetMetric() {
		labels := map[string]string{}
		for _, l := range m.GetLabel() {
			labels[l.GetName()] = l.GetValue()
		}
		parts := make([]string, len(names))
		for i, n := range names {
			parts[i] = labels[n]
		}
		out[strings.Join(parts, "|")] = m
	}
	return out
}

// TestCollectWANQuality pins the WAN quality metrics:
// newest sample per interface wins, a field the firmware omitted yields no
// metric (not a fabricated 0), and values pass through untouched.
func TestCollectWANQuality(t *testing.T) {
	srv := qualityServer(t, wanQualityOK, physicalOK, nil)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	rtt, ok := mfs["ikuai_wan_rtt_ms"]
	if !ok {
		t.Fatal("ikuai_wan_rtt_ms was not emitted")
	}
	got := seriesByKey(rtt, "interface", "router")
	if len(got) != 2 {
		t.Errorf("ikuai_wan_rtt_ms series = %d, want 2 (wan1+wan2)", len(got))
	}
	// wan1's newest sample (ts=3000) has rtt=5.5; the older 4.66/4.73 must
	// not leak through.
	if m := got["wan1|r1"]; m == nil {
		t.Error("ikuai_wan_rtt_ms{interface=wan1} missing")
	} else if v := m.GetGauge().GetValue(); v != 5.5 {
		t.Errorf("ikuai_wan_rtt_ms{interface=wan1} = %v, want 5.5 (newest sample)", v)
	}
	if m := got["wan2|r1"]; m == nil {
		t.Error("ikuai_wan_rtt_ms{interface=wan2} missing")
	} else if v := m.GetGauge().GetValue(); v != 9.9 {
		t.Errorf("ikuai_wan_rtt_ms{interface=wan2} = %v, want 9.9", v)
	}

	// wan1's newest sample omits jitter and drop_rate entirely: the metric
	// must be absent for wan1 while wan2 still reports its values.
	if mf, ok := mfs["ikuai_wan_jitter_ms"]; ok {
		if m := seriesByKey(mf, "interface", "router")["wan1|r1"]; m != nil {
			t.Errorf("ikuai_wan_jitter_ms{interface=wan1} = %v, want absent (sample has no jitter field)",
				m.GetGauge().GetValue())
		}
	}
	drop, ok := mfs["ikuai_wan_drop_rate"]
	if !ok {
		t.Fatal("ikuai_wan_drop_rate was not emitted")
	}
	dropGot := seriesByKey(drop, "interface", "router")
	if m := dropGot["wan2|r1"]; m == nil {
		t.Error("ikuai_wan_drop_rate{interface=wan2} missing")
	} else if v := m.GetGauge().GetValue(); v != 3 {
		t.Errorf("ikuai_wan_drop_rate{interface=wan2} = %v, want 3", v)
	}
	if m, ok := dropGot["wan1|r1"]; ok {
		t.Errorf("ikuai_wan_drop_rate{interface=wan1} = %v, want absent (newest sample omits drop_rate)",
			m.GetGauge().GetValue())
	}
}

// TestCollectPhysicalLinks pins the physical link metrics: per-port values,
// both labels (interface + eth), a link-down port exported as 0 rather than
// skipped, and the vnet "Null" interface passed through as-is.
func TestCollectPhysicalLinks(t *testing.T) {
	srv := qualityServer(t, wanQualityOK, physicalOK, nil)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	link, ok := mfs["ikuai_interface_link_up"]
	if !ok {
		t.Fatal("ikuai_interface_link_up was not emitted")
	}
	got := seriesByKey(link, "interface", "eth", "router")
	want := map[string]float64{
		"lan1|eth0|r1": 1,
		"lan2|eth1|r1": 0, // link-down port: exported, not skipped
		"wan1|eth3|r1": 1,
		"Null|vnet|r1": 1, // virtual bridge: interface label passes through
	}
	for key, wantVal := range want {
		m, ok := got[key]
		if !ok {
			t.Errorf("ikuai_interface_link_up{%s} missing (have %d series)", key, len(got))
			continue
		}
		if v := m.GetGauge().GetValue(); v != wantVal {
			t.Errorf("ikuai_interface_link_up{%s} = %v, want %v", key, v, wantVal)
		}
	}

	speed, ok := mfs["ikuai_interface_speed_mbps"]
	if !ok {
		t.Fatal("ikuai_interface_speed_mbps was not emitted")
	}
	speedGot := seriesByKey(speed, "interface", "eth", "router")
	if m := speedGot["lan1|eth0|r1"]; m == nil {
		t.Error("ikuai_interface_speed_mbps{interface=lan1,eth=eth0} missing")
	} else if v := m.GetGauge().GetValue(); v != 1000 {
		t.Errorf("speed = %v, want 1000", v)
	}
	if m := speedGot["lan2|eth1|r1"]; m == nil {
		t.Error("ikuai_interface_speed_mbps{interface=lan2,eth=eth1} missing")
	} else if v := m.GetGauge().GetValue(); v != 0 {
		t.Errorf("speed = %v, want 0 (link down)", v)
	}

	duplex, ok := mfs["ikuai_interface_duplex"]
	if !ok {
		t.Fatal("ikuai_interface_duplex was not emitted")
	}
	if m := seriesByKey(duplex, "interface", "eth", "router")["wan1|eth3|r1"]; m == nil {
		t.Error("ikuai_interface_duplex{interface=wan1,eth=eth3} missing")
	} else if v := m.GetGauge().GetValue(); v != 1 {
		t.Errorf("duplex = %v, want 1", v)
	}
}

// TestNewLanesFailWithoutDroppingUp locks the failure semantics: the two new
// endpoints failing must not touch up (system lane owns it) nor the existing
// interface metrics — only the new series disappear.
//
// HTTP 400 (not 500) keeps the test fast: the SDK retries 5xx with back-off
// but fails 4xx immediately.
func TestNewLanesFailWithoutDroppingUp(t *testing.T) {
	srv := qualityServer(t, wanQualityOK, physicalOK, map[string]int{
		"/monitoring/interfaces-traffic":  http.StatusBadRequest,
		"/monitoring/interfaces-physical": http.StatusBadRequest,
	})
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	up, ok := mfs["ikuai_up"]
	if !ok {
		t.Fatal("ikuai_up was not emitted")
	}
	if v := up.GetMetric()[0].GetGauge().GetValue(); v != 1 {
		t.Errorf("ikuai_up = %v, want 1 — a failed quality/physical lane must not own up", v)
	}
	if _, ok := mfs["ikuai_interface_up"]; !ok {
		t.Error("ikuai_interface_up disappeared — the interfaces lane must be independent")
	}
	if _, ok := mfs["ikuai_wan_rtt_ms"]; ok {
		t.Error("ikuai_wan_rtt_ms emitted despite /monitoring/interfaces-traffic failing")
	}
	if _, ok := mfs["ikuai_interface_link_up"]; ok {
		t.Error("ikuai_interface_link_up emitted despite /monitoring/interfaces-physical failing")
	}
}

// TestDecodeQualityToleratesEmptyResults guards the shape the SDK hands over
// when a router answers an empty/null payload: no metrics, no panic, no
// fabricated zeros.
func TestDecodeQualityToleratesEmptyResults(t *testing.T) {
	srv := qualityServer(t,
		`{"code":0,"results":{"wans_stat_history":null}}`,
		`{"code":0,"results":{"ether_info":null}}`,
		nil)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))
	for _, name := range []string{"ikuai_wan_rtt_ms", "ikuai_interface_link_up"} {
		if _, ok := mfs[name]; ok {
			t.Errorf("%s emitted for a null payload — want absent", name)
		}
	}
	if _, ok := mfs["ikuai_up"]; !ok {
		t.Fatal("ikuai_up missing")
	}
	if v := mfs["ikuai_up"].GetMetric()[0].GetGauge().GetValue(); v != 1 {
		t.Errorf("ikuai_up = %v, want 1", v)
	}
}
