package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestClientsLaneSurvivesStringConnectNum pins the clients lane against a
// firmware that sends connect_num as a string.
//
// The v4 API sends that field as a number here and as a string on
// /monitoring/interfaces-status. A plain int field does not merely lose the
// one value — the WHOLE page fails to decode, the lane dies, and every
// device metric disappears with it.
func TestClientsLaneSurvivesStringConnectNum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/monitoring/system"):
			_, _ = w.Write([]byte(systemOK))
		case strings.HasSuffix(r.URL.Path, "/monitoring/clients-online"):
			_, _ = w.Write([]byte(`{"code":0,"results":{"data":[{"mac":"aa:bb:cc:dd:ee:ff","hostname":"pc",` +
				`"ip_addr":"192.168.1.10","interface":"lan1","comment":"","total_up":1,"total_down":2,` +
				`"upload":0,"download":0,"connect_num":"3"}]}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"results":{"data":null}}`))
		}
	}))
	defer srv.Close()

	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	total, ok := mfs["ikuai_devices_online_total"]
	if !ok {
		t.Fatal("ikuai_devices_online_total was not emitted — the clients lane died on the payload")
	}
	if v := total.GetMetric()[0].GetGauge().GetValue(); v != 1 {
		t.Errorf("ikuai_devices_online_total = %v, want 1", v)
	}
	conns, ok := mfs["ikuai_device_connections"]
	if !ok {
		t.Fatal("ikuai_device_connections was not emitted")
	}
	if v := conns.GetMetric()[0].GetGauge().GetValue(); v != 3 {
		t.Errorf("ikuai_device_connections = %v, want 3 (the string form must be read)", v)
	}
}

// TestInterfacesLaneSurvivesNumericConnectNum is the mirror image: the
// interfaces endpoint answers connect_num as a number on some firmware
// revisions.
func TestInterfacesLaneSurvivesNumericConnectNum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/monitoring/system"):
			_, _ = w.Write([]byte(systemOK))
		case strings.HasSuffix(r.URL.Path, "/monitoring/interfaces-status"):
			_, _ = w.Write([]byte(`{"code":0,"results":{"iface_check":[{"interface":"wan1","result":"success"}],` +
				`"iface_stream":[{"interface":"wan1","ip_addr":"1.2.3.4","comment":"","total_up":1000,` +
				`"total_down":2000,"upload":50,"download":80,"connect_num":5}]}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"results":{"data":null}}`))
		}
	}))
	defer srv.Close()

	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	if _, ok := mfs["ikuai_interface_up"]; !ok {
		t.Fatal("ikuai_interface_up was not emitted — the interfaces lane died on the payload")
	}
	conns, ok := mfs["ikuai_interface_connections"]
	if !ok {
		t.Fatal("ikuai_interface_connections was not emitted")
	}
	if v := conns.GetMetric()[0].GetGauge().GetValue(); v != 5 {
		t.Errorf("ikuai_interface_connections = %v, want 5 (the numeric form must be read)", v)
	}
}

// TestUnreportedConnectNumIsOmitted pins that a connection count the
// firmware did not report is not published as zero.
//
// Zero means "measured, and there are none". A field that was never reported
// means "unknown" — and the two must not look the same on the dashboard.
func TestUnreportedConnectNumIsOmitted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/monitoring/system"):
			_, _ = w.Write([]byte(systemOK))
		case strings.HasSuffix(r.URL.Path, "/monitoring/interfaces-status"):
			_, _ = w.Write([]byte(`{"code":0,"results":{"iface_check":[{"interface":"wan1","result":"success"}],` +
				`"iface_stream":[{"interface":"wan1","ip_addr":"1.2.3.4","comment":"","total_up":1000,` +
				`"total_down":2000,"upload":50,"download":80}]}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"results":{"data":null}}`))
		}
	}))
	defer srv.Close()

	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	if _, ok := mfs["ikuai_interface_connections"]; ok {
		t.Error("ikuai_interface_connections was emitted although the firmware reported no connect_num")
	}
	// The rest of the interface metrics must still be there.
	if _, ok := mfs["ikuai_interface_up"]; !ok {
		t.Error("ikuai_interface_up was not emitted — one missing field must not cost the lane the rest")
	}
}

// TestCollectTimeoutBoundsTheScrape pins the collection budget.
//
// A router that stops answering must not hold the scrape past Prometheus's
// scrape_timeout: the exporter has to answer in time and say what is wrong
// (ikuai_up=0), instead of letting the scrape fail on the client side where
// it reads as "the exporter is down".
func TestCollectTimeoutBoundsTheScrape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(systemOK))
	}))
	defer srv.Close()

	c := NewCollector("ikuai", "r1", newTestClient(t, srv), WithCollectTimeout(200*time.Millisecond))

	start := time.Now()
	values := collectValues(t, c)
	elapsed := time.Since(start)

	if elapsed > time.Second {
		t.Errorf("the scrape took %s, want well under the router's 2s answer time", elapsed)
	}
	up := -1.0
	for desc, v := range values {
		if strings.Contains(desc, "ikuai_up") {
			up = v
			break
		}
	}
	if up != 0 {
		t.Errorf("ikuai_up = %v, want 0 (the router did not answer in time)", up)
	}
}
