package metrics

import (
	"testing"
)

// physicalAggregateOK mirrors the interfaces-physical payload of a router whose
// lan1 is an AGGREGATE interface: three kernel ports are bound to it —
// eth0 is an unplugged RJ45 member (link=0), eth3/eth4 are two 10G fibre
// ports that carry the traffic.
//
// Captured from a real iKuai 4.0.317 device (lan1 bound to eth0,eth3,eth4
// per /interfaces/lan-config's bandeth, with 16 online devices served over
// it). This is the case that makes a per-port reading of link_up misleading:
// eth0 reads 0 while the interface itself is perfectly healthy.
const physicalAggregateOK = `{"code":0,"message":"Success","results":{"ether_info":` +
	`{"eth0":{"driver":"igc","type":"TP","mac":"00:e0:b4:68:db:71","link":0,"speed":0,"duplex":0,` +
	`"model":"Intel Corporation Ethernet Controller I226-V","interface":"lan1","lock":0,"bindmod":0},` +
	`"eth1":{"driver":"igc","type":"TP","mac":"00:e0:b4:68:db:72","link":1,"speed":2500,"duplex":1,` +
	`"model":"Intel Corporation Ethernet Controller I226-V","interface":"wan2","lock":0,"bindmod":0},` +
	`"eth2":{"driver":"igc","type":"TP","mac":"00:e0:b4:68:db:73","link":1,"speed":1000,"duplex":1,` +
	`"model":"Intel Corporation Ethernet Controller I226-V","interface":"wan1","lock":0,"bindmod":0},` +
	`"eth3":{"driver":"ixgbe","type":"FIBRE","mac":"00:e0:b4:68:f7:9a","link":1,"speed":10000,"duplex":1,` +
	`"model":"Intel Corporation 82599ES 10-Gigabit SFI/SFP+ Network Connection","interface":"lan1","lock":0,"bindmod":0},` +
	`"eth4":{"driver":"ixgbe","type":"FIBRE","mac":"00:e0:b4:68:f7:9b","link":1,"speed":10000,"duplex":1,` +
	`"model":"Intel Corporation 82599ES 10-Gigabit SFI/SFP+ Network Connection","interface":"lan1","lock":0,"bindmod":0},` +
	`"vnet":{"driver":"kvm","type":"TP","mac":"00:00:00:00:00:00","link":1,"speed":1000,"duplex":1,` +
	`"model":"Kvm Virtual Bridge Enternet Controller","interface":"Null","lock":0,"bindmod":0}}}}`

// TestCollectInterfaceAggregate pins the interface-level view of the physical
// links: an aggregate interface is usable when at least one member port has
// carrier, and the port counts expose the redundancy behind that verdict.
func TestCollectInterfaceAggregate(t *testing.T) {
	srv := qualityServer(t, wanQualityOK, physicalAggregateOK, nil)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	state, ok := mfs["ikuai_interface_link_state"]
	if !ok {
		t.Fatal("ikuai_interface_link_state was not emitted")
	}
	got := seriesByKey(state, "interface", "router")

	// lan1 binds eth0 (unplugged), eth3 and eth4 (both up): the interface
	// itself is healthy, so link_state must be 1 — not 0.
	want := map[string]float64{
		"lan1|r1": 1, // aggregate: eth0 down but eth3/eth4 carry the traffic
		"wan1|r1": 1,
		"wan2|r1": 1,
		"Null|r1": 1, // virtual bridge
	}
	for key, wantVal := range want {
		m, ok := got[key]
		if !ok {
			t.Errorf("ikuai_interface_link_state{%s} missing (have %d series)", key, len(got))
			continue
		}
		if v := m.GetGauge().GetValue(); v != wantVal {
			t.Errorf("ikuai_interface_link_state{%s} = %v, want %v", key, v, wantVal)
		}
	}
	if len(got) != len(want) {
		t.Errorf("ikuai_interface_link_state series = %d, want %d", len(got), len(want))
	}

	ports, ok := mfs["ikuai_interface_ports"]
	if !ok {
		t.Fatal("ikuai_interface_ports was not emitted")
	}
	portsGot := seriesByKey(ports, "interface", "router")
	wantPorts := map[string]float64{
		"lan1|r1": 3, // eth0 + eth3 + eth4
		"wan1|r1": 1,
		"wan2|r1": 1,
		"Null|r1": 1,
	}
	for key, wantVal := range wantPorts {
		m, ok := portsGot[key]
		if !ok {
			t.Errorf("ikuai_interface_ports{%s} missing", key)
			continue
		}
		if v := m.GetGauge().GetValue(); v != wantVal {
			t.Errorf("ikuai_interface_ports{%s} = %v, want %v", key, v, wantVal)
		}
	}

	portsUp, ok := mfs["ikuai_interface_ports_up"]
	if !ok {
		t.Fatal("ikuai_interface_ports_up was not emitted")
	}
	upGot := seriesByKey(portsUp, "interface", "router")
	wantUp := map[string]float64{
		"lan1|r1": 2, // eth3 + eth4
		"wan1|r1": 1,
		"wan2|r1": 1,
		"Null|r1": 1,
	}
	for key, wantVal := range wantUp {
		m, ok := upGot[key]
		if !ok {
			t.Errorf("ikuai_interface_ports_up{%s} missing", key)
			continue
		}
		if v := m.GetGauge().GetValue(); v != wantVal {
			t.Errorf("ikuai_interface_ports_up{%s} = %v, want %v", key, v, wantVal)
		}
	}
}

// TestCollectInterfaceAggregateAllDown pins the failure direction: when EVERY
// member port of an interface is down, link_state must be 0 so the interface
// reads as unusable.
func TestCollectInterfaceAggregateAllDown(t *testing.T) {
	const allDown = `{"code":0,"message":"Success","results":{"ether_info":` +
		`{"eth0":{"driver":"igc","type":"TP","mac":"00:d0:b4:01:1b:fc","link":0,"speed":0,"duplex":0,` +
		`"model":"Intel Corporation Ethernet Controller I226-V","interface":"lan1","lock":0,"bindmod":0},` +
		`"eth1":{"driver":"igc","type":"TP","mac":"00:d0:b4:01:1b:fd","link":0,"speed":0,"duplex":0,` +
		`"model":"Intel Corporation Ethernet Controller I226-V","interface":"lan2","lock":0,"bindmod":0}}}}`

	srv := qualityServer(t, wanQualityOK, allDown, nil)
	mfs := collect(t, NewCollector("ikuai", "r1", newTestClient(t, srv)))

	state, ok := mfs["ikuai_interface_link_state"]
	if !ok {
		t.Fatal("ikuai_interface_link_state was not emitted")
	}
	got := seriesByKey(state, "interface", "router")
	for _, key := range []string{"lan1|r1", "lan2|r1"} {
		m, ok := got[key]
		if !ok {
			t.Errorf("ikuai_interface_link_state{%s} missing", key)
			continue
		}
		if v := m.GetGauge().GetValue(); v != 0 {
			t.Errorf("ikuai_interface_link_state{%s} = %v, want 0 (all ports down)", key, v)
		}
	}

	upGot := seriesByKey(mfs["ikuai_interface_ports_up"], "interface", "router")
	for _, key := range []string{"lan1|r1", "lan2|r1"} {
		if m, ok := upGot[key]; !ok {
			t.Errorf("ikuai_interface_ports_up{%s} missing", key)
		} else if v := m.GetGauge().GetValue(); v != 0 {
			t.Errorf("ikuai_interface_ports_up{%s} = %v, want 0", key, v)
		}
	}
}
