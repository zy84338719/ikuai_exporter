package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// dupCollector emits the same series twice — the shape the Prometheus
// registry rejects with a gather error.
type dupCollector struct {
	desc *prometheus.Desc
}

func (d dupCollector) Describe(ch chan<- *prometheus.Desc) { ch <- d.desc }

func (d dupCollector) Collect(ch chan<- prometheus.Metric) {
	ch <- prometheus.MustNewConstMetric(d.desc, prometheus.GaugeValue, 1, "r1")
	ch <- prometheus.MustNewConstMetric(d.desc, prometheus.GaugeValue, 1, "r1")
}

// TestMetricsEndpointSurvivesGatherError pins the blast radius of one bad
// series.
//
// The registry rejects a metric family that carries the same label set
// twice and reports that as a gather error. The default handler turns such
// an error into a 500 for the WHOLE response — so one duplicated device row
// from the router would take down every series of the exporter, and
// Prometheus would report the exporter itself as down. The scrape surface
// has to keep serving the metrics that did gather.
func TestMetricsEndpointSurvivesGatherError(t *testing.T) {
	reg := prometheus.NewRegistry()
	if err := reg.Register(dupCollector{desc: prometheus.NewDesc("ikuai_dup_test", "test", []string{"router"}, nil)}); err != nil {
		t.Fatalf("register: %v", err)
	}

	mux, err := newMux(reg, nil, "/metrics", "ikuai-test")
	if err != nil {
		t.Fatalf("newMux: %v", err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))

	if rec.Code != 200 {
		t.Fatalf("/metrics status = %d, want 200 (one bad series must not take down the whole surface)", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "ikuai_dup_test") {
		t.Errorf("/metrics body missing the series that did gather: %s", rec.Body.String())
	}
}

// TestNewMuxRejectsInvalidMetricsPath pins that an unusable metrics path is
// an error message, not a panic.
//
// The mux rejects an invalid pattern when the route is registered, so
// panicking inside newMux would crash the process on startup — with a stack
// trace that says nothing about the configuration value that caused it.
func TestNewMuxRejectsInvalidMetricsPath(t *testing.T) {
	for _, path := range []string{"", "metrics", "metrics/"} {
		if _, err := newMux(prometheus.NewRegistry(), nil, path, "ikuai-test"); err == nil {
			t.Errorf("newMux(%q) accepted an invalid metrics path", path)
		}
	}
}
