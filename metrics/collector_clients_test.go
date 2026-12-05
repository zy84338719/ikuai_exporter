package metrics

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// clientsServer serves the exporter's endpoints, with the clients-online
// body produced by the caller. The other lanes answer with the shared
// systemOK fixture so a scrape is not disturbed by them.
func clientsServer(t *testing.T, clients func(page, limit int) string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/monitoring/system"):
			_, _ = w.Write([]byte(systemOK))
		case strings.HasSuffix(r.URL.Path, "/monitoring/clients-online"):
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			_, _ = w.Write([]byte(clients(page, limit)))
		default:
			_, _ = w.Write([]byte(`{"code":0,"results":{"data":null}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// clientRow renders one clients-online row.
func clientRow(mac string, n int) string {
	return fmt.Sprintf(`{"mac":%q,"hostname":"dev%d","ip_addr":"192.168.1.%d","interface":"lan1",`+
		`"comment":"","total_up":1,"total_down":2,"upload":0,"download":0,"connect_num":0}`, mac, n, n%250)
}

// gatherErr runs one scrape and returns the registry's error instead of
// failing the test: the point of these cases is what the registry does with
// the collector's output.
func gatherErr(t *testing.T, c *Collector) error {
	t.Helper()
	ch := make(chan *prometheus.Desc, 64)
	c.Describe(ch)
	close(ch)
	reg := prometheus.NewRegistry()
	if err := reg.Register(c); err != nil {
		t.Fatalf("register: %v", err)
	}
	_, err := reg.Gather()
	return err
}

// TestClientsOnlineCappedPageSizeKeepsWholeList pins the paging walk against
// a router that caps the page size below the limit we ask for.
//
// The exporter asks for 100 rows per page. A router that answers with 20
// rows regardless used to end the walk right there — the "a short page means
// the collection is exhausted" rule — so a 45-device household was reported
// as 20 devices. The router's own row count ("<group>_total") says how many
// there are, so the walk has to keep going until that count is reached.
func TestClientsOnlineCappedPageSizeKeepsWholeList(t *testing.T) {
	const total = 45
	const cap = 20 // the router caps the page size below the requested limit

	srv := clientsServer(t, func(page, _ int) string {
		start := (page - 1) * cap
		end := start + cap
		if start > total {
			start = total
		}
		if end > total {
			end = total
		}
		var items []string
		for i := start; i < end; i++ {
			items = append(items, clientRow(fmt.Sprintf("aa:bb:cc:00:00:%02x", i), i))
		}
		// The group shape: the row count sits beside the members.
		return fmt.Sprintf(`{"code":0,"results":{"clients_online_data":[%s],"clients_online_total":%d}}`,
			strings.Join(items, ","), total)
	})

	c := NewCollector("ikuai", "r1", newTestClient(t, srv))
	got := devicesOnlineTotal(t, collectValues(t, c))
	if got != total {
		t.Errorf("devices_online_total = %v, want %v (the walk stopped at the router's page cap)", got, total)
	}
}

// TestClientsOnlineDuplicateRowsCountedOnce pins that the same device
// reported twice is one device.
//
// A router can list the same MAC twice (two leases, a stale entry next to a
// fresh one). Counting it twice inflates devices_online_total, and the
// duplicated series has the same label set — which makes the whole scrape
// fail to gather.
func TestClientsOnlineDuplicateRowsCountedOnce(t *testing.T) {
	srv := clientsServer(t, func(page, _ int) string {
		if page > 1 {
			return `{"code":0,"results":{"clients_online_data":[],"clients_online_total":1}}`
		}
		row := clientRow("aa:bb:cc:dd:ee:ff", 1)
		return `{"code":0,"results":{"clients_online_data":[` + row + `,` + row + `],"clients_online_total":1}}`
	})

	c := NewCollector("ikuai", "r1", newTestClient(t, srv))
	got := devicesOnlineTotal(t, collectValues(t, c))
	if got != 1 {
		t.Errorf("devices_online_total = %v, want 1 (the same MAC is one device)", got)
	}
}

// TestClientsOnlineDuplicateSeriesDoNotBreakTheScrape is the blast-radius
// test: one duplicated series must not take down the whole scrape.
//
// The Prometheus registry rejects a metric family that carries the same
// label set twice, and it reports that as a gather error — which the default
// handler turns into a 500 for the whole /metrics response. One router
// listing one device twice would then take down every series of the
// exporter, and Prometheus would report the exporter itself as down.
func TestClientsOnlineDuplicateSeriesDoNotBreakTheScrape(t *testing.T) {
	srv := clientsServer(t, func(page, _ int) string {
		switch page {
		case 1:
			var items []string
			for i := 0; i < clientPageSize; i++ {
				items = append(items, clientRow(fmt.Sprintf("aa:bb:cc:00:00:%02x", i), i))
			}
			return `{"code":0,"results":{"clients_online_data":[` + strings.Join(items, ",") + `]}}`
		case 2:
			// The first row of page 1 shows up again — the list shifted
			// between the two requests.
			var items []string
			items = append(items, clientRow("aa:bb:cc:00:00:00", 0))
			for i := clientPageSize; i < clientPageSize+50; i++ {
				items = append(items, clientRow(fmt.Sprintf("aa:bb:cc:00:00:%02x", i), i))
			}
			return `{"code":0,"results":{"clients_online_data":[` + strings.Join(items, ",") + `]}}`
		default:
			return `{"code":0,"results":{"clients_online_data":[]}}`
		}
	})

	c := NewCollector("ikuai", "r1", newTestClient(t, srv))
	if err := gatherErr(t, c); err != nil {
		t.Fatalf("gather failed on a duplicated device series: %v", err)
	}
}

// TestClientsOnlineEmptyMacSameAddressFolds pins that two rows without a MAC
// but with the same address are one series.
//
// The device series are labelled (mac, ip_addr) - the traffic ones most of
// all. Two rows sharing that pair produce the SAME label set, and the
// Prometheus registry rejects a family that carries one label set twice: it
// reports a gather error, and the default handler turns that into a 500 for
// the whole /metrics response.
//
// So a router listing one client twice without a MAC used to take down every
// series of the exporter. Rows are folded by (mac, ip_addr) now - the pair
// the series actually carry.
func TestClientsOnlineEmptyMacSameAddressFolds(t *testing.T) {
	row := func(iface string) string {
		return `{"mac":"","hostname":"","ip_addr":"192.168.1.7","interface":"` + iface + `",` +
			`"comment":"","total_up":1,"total_down":2,"upload":0,"download":0,"connect_num":0}`
	}
	srv := clientsServer(t, func(page, _ int) string {
		if page > 1 {
			return `{"code":0,"results":{"clients_online_data":[],"clients_online_total":2}}`
		}
		return `{"code":0,"results":{"clients_online_data":[` + row("lan1") + `,` + row("lan2") + `],` +
			`"clients_online_total":2}}`
	})

	c := NewCollector("ikuai", "r1", newTestClient(t, srv))
	if err := gatherErr(t, c); err != nil {
		t.Fatalf("gather failed on rows sharing the same (mac, ip): %v", err)
	}
	if got := devicesOnlineTotal(t, collectValues(t, c)); got != 1 {
		t.Errorf("devices_online_total = %v, want 1 (the same series, listed twice)", got)
	}
}

// TestClientsOnlineRouterIgnoringPagingStops bounds the walk when the router
// ignores the page parameter and keeps answering with the whole collection.
//
// Without a stop condition the walk would page up to the cap (100 requests
// per scrape) and collect the same rows over and over.
func TestClientsOnlineRouterIgnoringPagingStops(t *testing.T) {
	var requests int
	body := func(page, _ int) string {
		requests++
		var items []string
		for i := 0; i < clientPageSize; i++ {
			items = append(items, clientRow(fmt.Sprintf("aa:bb:cc:00:00:%02x", i), i))
		}
		return `{"code":0,"results":{"clients_online_data":[` + strings.Join(items, ",") + `]}}`
	}
	srv := clientsServer(t, body)

	c := NewCollector("ikuai", "r1", newTestClient(t, srv))
	got := devicesOnlineTotal(t, collectValues(t, c))
	if got != clientPageSize {
		t.Errorf("devices_online_total = %v, want %v (the router repeats the same page)", got, clientPageSize)
	}
	if requests > 3 {
		t.Errorf("the walk made %d requests against a router that ignores paging; want at most 3", requests)
	}
}

// TestClientsOnlineRepeatedPageStopsEvenWithRowCount pins the walk against a
// router that honours the limit but ignores the page parameter, answers with
// fewer rows than the limit and still reports a row count.
//
// The "no progress" stop used to require a FULL page, so a router that caps
// the page size below the limit never triggered it: every page carried the
// same devices, the row count was never reached, and the walk ran to the
// 100-page cap — a hundred requests per scrape (the pre-fix code stopped
// after one).
func TestClientsOnlineRepeatedPageStopsEvenWithRowCount(t *testing.T) {
	const perPage = 20

	var requests int
	srv := clientsServer(t, func(page, _ int) string {
		requests++
		var items []string
		for i := 0; i < perPage; i++ {
			items = append(items, clientRow(fmt.Sprintf("aa:bb:cc:00:00:%02x", i), i))
		}
		// The same page every time, plus a row count that says there are
		// more devices than the router is willing to page through.
		return fmt.Sprintf(`{"code":0,"results":{"clients_online_data":[%s],"clients_online_total":45}}`,
			strings.Join(items, ","))
	})

	c := NewCollector("ikuai", "r1", newTestClient(t, srv))
	got := devicesOnlineTotal(t, collectValues(t, c))
	if got != perPage {
		t.Errorf("devices_online_total = %v, want %v (the router only ever serves one page)", got, perPage)
	}
	if requests > 3 {
		t.Errorf("the walk made %d requests against a router that repeats its page; want at most 3", requests)
	}
}
