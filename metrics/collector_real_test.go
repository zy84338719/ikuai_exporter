package metrics

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 真机 payload 夹具的回放测试。
//
// metrics/testdata/ 里的文件是从真机（iKuai v4 固件）的 /monitoring/* 响应里
// 摘出来的：字段名、类型、嵌套与条数都照抄真机，只有标识符（MAC / 主机名 /
// IP / 设备 ID / SSID）换成了合成值，数值字段保留原值。
//
// 为什么要有它们：手写夹具只覆盖「我们以为固件长什么样」，而这台机器上
// 同一个字段在两个端点里是**两种形态**——clients 的 connect_num 是数字、
// interfaces 的是字符串。这种差异只有真机 payload 才看得出来，纯手写的夹具
// 永远发现不了。
//
// 全部离线回放，不碰真机。
//
// 夹具由 scripts/build_real_fixtures.py 从真机原始响应生成：合成值与真机
// 一样保持唯一性（19 台设备 = 19 个不同 MAC），否则按 MAC 去重的 collector
// 会把 19 台读成 1 台，夹具就会讲出与真机相反的故事。

// loadFixture 读一份真机 payload 夹具。
func loadFixture(t *testing.T, name string) json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return json.RawMessage(data)
}

// writeEnvelope 把 payload 包进 v4 信封（真机的信封形状）。
func writeEnvelope(w http.ResponseWriter, payload json.RawMessage) {
	_, _ = w.Write([]byte(`{"code":0,"message":"Success","results":`))
	_, _ = w.Write(payload)
	_, _ = w.Write([]byte(`}`))
}

// realRouter 按真机的行为伺服这些夹具：clients 列表第一页回整个集合加它的
// 行数，之后每一页回空数组（code 0，**不是**错误）。
func realRouter(t *testing.T) *httptest.Server {
	t.Helper()
	clients := loadFixture(t, "real_clients.json")
	ifaces := loadFixture(t, "real_interfaces.json")
	traffic := loadFixture(t, "real_traffic.json")
	physical := loadFixture(t, "real_physical.json")
	system := loadFixture(t, "real_system.json")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/monitoring/system"):
			writeEnvelope(w, system)
		case strings.HasSuffix(r.URL.Path, "/monitoring/interfaces-status"):
			writeEnvelope(w, ifaces)
		case strings.HasSuffix(r.URL.Path, "/monitoring/interfaces-traffic"):
			writeEnvelope(w, traffic)
		case strings.HasSuffix(r.URL.Path, "/monitoring/interfaces-physical"):
			writeEnvelope(w, physical)
		case strings.HasSuffix(r.URL.Path, "/monitoring/clients-online"):
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if page <= 1 {
				writeEnvelope(w, clients)
				return
			}
			writeEnvelope(w, json.RawMessage(`{"data":[]}`))
		default:
			writeEnvelope(w, json.RawMessage(`{"data":null}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestRealClientsPayloadDecodes pins that the real clients payload is fully
// consumable, and that the router's own row count is picked up.
//
// The row count is what makes the paging walk terminate on a router that
// ignores the page size: the firmware answers limit=20 with the same 19 rows
// it answers limit=100 with, so "a short page means the end" is not a safe
// rule on its own.
func TestRealClientsPayloadDecodes(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/monitoring/system"):
			writeEnvelope(w, loadFixture(t, "real_system.json"))
		case strings.HasSuffix(r.URL.Path, "/monitoring/clients-online"):
			requests++
			writeEnvelope(w, loadFixture(t, "real_clients.json"))
		default:
			writeEnvelope(w, json.RawMessage(`{"data":null}`))
		}
	}))
	defer srv.Close()

	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	total, ok := mfs["ikuai_devices_online_total"]
	if !ok {
		t.Fatal("ikuai_devices_online_total was not emitted")
	}
	want := 19.0
	if v := total.GetMetric()[0].GetGauge().GetValue(); v != want {
		t.Errorf("ikuai_devices_online_total = %v, want %v (the real payload's row count)", v, want)
	}
	info, ok := mfs["ikuai_device_info"]
	if !ok {
		t.Fatal("ikuai_device_info was not emitted")
	}
	if n := len(info.GetMetric()); n != int(want) {
		t.Errorf("ikuai_device_info series = %d, want %d", n, int(want))
	}
	// The real payload carries connect_num as a NUMBER here — the opposite of
	// the interfaces endpoint, which sends it as a string.
	conns, ok := mfs["ikuai_device_connections"]
	if !ok {
		t.Fatal("ikuai_device_connections was not emitted")
	}
	values := map[float64]bool{}
	for _, m := range conns.GetMetric() {
		values[m.GetGauge().GetValue()] = true
	}
	if len(values) == 0 {
		t.Error("ikuai_device_connections carries no value")
	}
	// Two lanes report the same population from the same snapshot: the
	// system lane counts the online users, the clients lane lists the
	// devices. On the real router they agree - 19 and 19.
	users, ok := mfs["ikuai_online_users_total"]
	if !ok {
		t.Fatal("ikuai_online_users_total was not emitted")
	}
	if v := users.GetMetric()[0].GetGauge().GetValue(); v != want {
		t.Errorf("ikuai_online_users_total = %v, want %v (the real payload reports the same count in both lanes)", v, want)
	}
}

// TestRealClientsPagingStopsOnRowCount pins the walk against the real
// firmware's paging behaviour: the row count is reached on the first page,
// so the walk must not ask for more.
func TestRealClientsPagingStopsOnRowCount(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/monitoring/system"):
			writeEnvelope(w, loadFixture(t, "real_system.json"))
		case strings.HasSuffix(r.URL.Path, "/monitoring/clients-online"):
			requests++
			writeEnvelope(w, loadFixture(t, "real_clients.json"))
		default:
			writeEnvelope(w, json.RawMessage(`{"data":null}`))
		}
	}))
	defer srv.Close()

	c := NewCollector("ikuai", "r1", newTestClient(t, srv))
	got := devicesOnlineTotal(t, collectValues(t, c))
	if got != 19 {
		t.Errorf("ikuai_devices_online_total = %v, want 19", got)
	}
	if requests != 1 {
		t.Errorf("the walk made %d requests, want 1 (the row count was reached on the first page)", requests)
	}
}

// TestRealClientsDuplicateMacKeepsBothEntries pins the duplicate-MAC case
// against a real payload.
//
// A second snapshot of the same router, taken minutes later, lists one
// client MAC twice - once per address, with different counters on the two
// rows. The router counts 18 entries (its own total says 18) and 17
// distinct MACs.
//
// Folding the rows by MAC alone drops one of them: the device count falls
// below what the router lists, and that row of traffic disappears from the
// scrape surface. The two rows are different series - they differ in
// address - so both have to survive. Only rows that would produce the
// SAME label set may be folded.
func TestRealClientsDuplicateMacKeepsBothEntries(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/monitoring/system"):
			writeEnvelope(w, loadFixture(t, "real_system.json"))
		case strings.HasSuffix(r.URL.Path, "/monitoring/clients-online"):
			requests++
			writeEnvelope(w, loadFixture(t, "real_clients_dup.json"))
		default:
			writeEnvelope(w, json.RawMessage(`{"data":null}`))
		}
	}))
	defer srv.Close()

	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	total, ok := mfs["ikuai_devices_online_total"]
	if !ok {
		t.Fatal("ikuai_devices_online_total was not emitted")
	}
	if v := total.GetMetric()[0].GetGauge().GetValue(); v != 18 {
		t.Errorf("ikuai_devices_online_total = %v, want 18 (the real payload lists 18 entries, one MAC twice)", v)
	}
	info, ok := mfs["ikuai_device_info"]
	if !ok {
		t.Fatal("ikuai_device_info was not emitted")
	}
	if n := len(info.GetMetric()); n != 18 {
		t.Errorf("ikuai_device_info series = %d, want 18", n)
	}
	// Both rows of the duplicated MAC carry their own counters, and both
	// have to be visible - they are different (mac, ip) series.
	dl, ok := mfs["ikuai_device_download_bytes_total"]
	if !ok {
		t.Fatal("ikuai_device_download_bytes_total was not emitted")
	}
	if n := len(seriesByKey(dl, "mac", "ip_addr")); n != 18 {
		t.Errorf("ikuai_device_download_bytes_total series = %d, want 18", n)
	}
	// The router reported its own row count and the first page carried it,
	// so the walk must not ask for another page.
	if requests != 1 {
		t.Errorf("the walk made %d requests, want 1 (the router row count was reached on the first page)", requests)
	}
}

// TestRealInterfacesPayloadDecodes pins the interfaces endpoint against the
// real payload.
//
// Its connect_num arrives as a STRING here, while the clients endpoint sends
// a number for the same field name — one firmware, two shapes. Both have to
// decode.
//
// The real payload also shows the third shape: four of the five interfaces
// send "--" — the count was not reported. Those interfaces must get no
// series at all rather than a fabricated zero.
func TestRealInterfacesPayloadDecodes(t *testing.T) {
	srv := realRouter(t)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	up, ok := mfs["ikuai_interface_up"]
	if !ok {
		t.Fatal("ikuai_interface_up was not emitted")
	}
	if n := len(up.GetMetric()); n != 5 {
		t.Errorf("ikuai_interface_up series = %d, want 5 (the real payload's interface count)", n)
	}
	conns, ok := mfs["ikuai_interface_connections"]
	if !ok {
		t.Fatal("ikuai_interface_connections was not emitted")
	}
	// The real payload reports a connection count for ONE interface only:
	// the other four send "--", which means "not reported". A count that
	// was never measured must not turn into a zero, so the metric exists
	// for wan1 alone - carrying the value the firmware sent, which here
	// is a numeric STRING.
	byIface := seriesByKey(conns, "interface")
	if n := len(byIface); n != 1 {
		t.Errorf("ikuai_interface_connections series = %d, want 1 (only the interface the router reported a count for)", n)
	}
	wan, ok := byIface["wan1"]
	if !ok {
		t.Fatal("ikuai_interface_connections{interface=wan1} missing")
	}
	if v := wan.GetGauge().GetValue(); v != 935 {
		t.Errorf("ikuai_interface_connections{interface=wan1} = %v, want 935 (the real payload numeric string)", v)
	}
	for _, iface := range []string{"lan1", "lan2", "doc_app_default", "doc_net"} {
		if m, ok := byIface[iface]; ok {
			t.Errorf("ikuai_interface_connections{interface=%s} = %v, want no series (the router reported no count)", iface, m.GetGauge().GetValue())
		}
	}
}

// TestRealWANTrafficPicksNewestSample pins the WAN quality selection against
// the real payload: 61 one-minute samples with strictly increasing
// timestamps, so the newest one must win.
func TestRealWANTrafficPicksNewestSample(t *testing.T) {
	srv := realRouter(t)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	rtt, ok := mfs["ikuai_wan_rtt_ms"]
	if !ok {
		t.Fatal("ikuai_wan_rtt_ms was not emitted")
	}
	m := seriesByKey(rtt, "interface", "router")["wan1|r1"]
	if m == nil {
		t.Fatal("ikuai_wan_rtt_ms{interface=wan1} missing")
	}
	// The newest sample of the real payload (the last one) must be the one
	// that is exported — not the first, not the oldest.
	var payload struct {
		WansStatHistory []struct {
			Interface string   `json:"interface"`
			Timestamp int64    `json:"timestamp"`
			RTT       *float64 `json:"rtt"`
		} `json:"wans_stat_history"`
	}
	if err := json.Unmarshal(loadFixture(t, "real_traffic.json"), &payload); err != nil {
		t.Fatalf("decode the real traffic fixture: %v", err)
	}
	last := payload.WansStatHistory[len(payload.WansStatHistory)-1]
	if last.RTT == nil {
		t.Fatal("the newest sample of the real payload has no rtt")
	}
	if v := m.GetGauge().GetValue(); v != *last.RTT {
		t.Errorf("ikuai_wan_rtt_ms = %v, want %v (the newest sample)", v, *last.RTT)
	}
}

// TestRealPhysicalPayloadDecodes pins the physical link endpoint against the
// real payload (five ports, the virtual bridge included).
func TestRealPhysicalPayloadDecodes(t *testing.T) {
	srv := realRouter(t)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	link, ok := mfs["ikuai_interface_link_up"]
	if !ok {
		t.Fatal("ikuai_interface_link_up was not emitted")
	}
	if n := len(link.GetMetric()); n != 5 {
		t.Errorf("ikuai_interface_link_up series = %d, want 5 (the real payload's port count)", n)
	}
	ports, ok := mfs["ikuai_interface_ports"]
	if !ok {
		t.Fatal("ikuai_interface_ports was not emitted")
	}
	if len(ports.GetMetric()) == 0 {
		t.Error("ikuai_interface_ports carries no series")
	}
	// The real ports bind to four logical interfaces, and lan2 holds TWO
	// of them - the aggregate view is where that shows up.
	byIface := seriesByKey(ports, "interface")
	for iface, want := range map[string]float64{"lan1": 1, "lan2": 2, "wan1": 1, "Null": 1} {
		m, ok := byIface[iface]
		if !ok {
			t.Errorf("ikuai_interface_ports{interface=%s} missing", iface)
			continue
		}
		if v := m.GetGauge().GetValue(); v != want {
			t.Errorf("ikuai_interface_ports{interface=%s} = %v, want %v", iface, v, want)
		}
	}
	// Every port of the real payload has carrier, so every logical
	// interface must read as usable.
	state, ok := mfs["ikuai_interface_link_state"]
	if !ok {
		t.Fatal("ikuai_interface_link_state was not emitted")
	}
	for iface, m := range seriesByKey(state, "interface") {
		if v := m.GetGauge().GetValue(); v != 1 {
			t.Errorf("ikuai_interface_link_state{interface=%s} = %v, want 1 (every real port has carrier)", iface, v)
		}
	}
}

// TestRealSystemPayloadDecodes pins the system endpoint against the real
// payload — the one the exporter wraps in sysinfo.
func TestRealSystemPayloadDecodes(t *testing.T) {
	srv := realRouter(t)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	up, ok := mfs["ikuai_up"]
	if !ok {
		t.Fatal("ikuai_up was not emitted")
	}
	if v := up.GetMetric()[0].GetGauge().GetValue(); v != 1 {
		t.Errorf("ikuai_up = %v, want 1", v)
	}
	if _, ok := mfs["ikuai_uptime_seconds"]; !ok {
		t.Error("ikuai_uptime_seconds was not emitted")
	}
	if _, ok := mfs["ikuai_memory_total_kibibytes"]; !ok {
		t.Error("ikuai_memory_total_kibibytes was not emitted")
	}
}
