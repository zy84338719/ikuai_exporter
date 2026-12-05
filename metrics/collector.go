package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	ikuaiapi "github.com/zy84338719/ikuai-api"
	"github.com/zy84338719/ikuai-api/service"

	"github.com/oekit/concurrency/syncx"
	"github.com/oekit/logx"
	oekerrors "github.com/oekit/pkg/errors"

	"github.com/prometheus/client_golang/prometheus"
)

// log is a lazily-resolved package logger. Delegating (rather than capturing
// Default() at init) is what makes it follow the backend main installs via
// logx.UseSlog — a package-level Default() would be frozen before main runs,
// and would diverge from the ikuai-api logger, which uses the same trick.
var log = logx.Delegating("ikuai-exporter/metrics")

// logAPIError logs err with the iKuai business code when the SDK produced a
// BizError. Since v1.2.0 every APIError embeds one, so a router rejection
// ("token expired", code 3007) reads as such instead of as a bare transport
// string.
func logAPIError(ctx context.Context, msg string, err error) {
	if be, ok := oekerrors.AsBizError(err); ok {
		log.CtxError(ctx, msg,
			"biz_code", be.BizCode,
			"http_code", be.HTTPCode,
			"reason", be.Message,
			"err", err,
		)
		return
	}
	log.CtxError(ctx, msg, "err", err)
}

const (
	// defaultCollectTimeout bounds the collection of one scrape.
	//
	// It has to stay BELOW Prometheus's default scrape_timeout (10s): a
	// router that stops answering would otherwise push the scrape past
	// the client's deadline, and the scrape would fail client-side — read
	// as "the exporter is down" instead of "the router is unreachable"
	// (ikuai_up=0). At 9s the exporter answers in time and says what is
	// actually wrong.
	//
	// Operators who raised Prometheus's scrape_timeout (a slow router
	// needs it) can raise this with -collect-timeout to match.
	defaultCollectTimeout = 9 * time.Second

	// clientPageSize is the per-page size requested from the paged
	// /monitoring/clients-online endpoint.
	clientPageSize = 100

	// maxClientPages bounds the paging walk. At the default page size that is
	// 10k clients, far beyond any household or small-office router, and it
	// keeps a misbehaving router that keeps echoing a full page from spinning
	// the collector forever.
	maxClientPages = 100
)

// v4 REST API response shapes.
//
// The v4-only SDK returns the inner data payload of each endpoint as a
// json.RawMessage; the exporter decodes it into these locally-defined
// structs (the SDK intentionally ships no typed models). Field names and
// nesting match what the iKuai v4 firmware actually emits.

// v4VerInfo mirrors sysinfo.verinfo.
//
// The firmware spells two of these fields without the underscore that the
// exporter originally assumed: a 4.0.313 router answers "verstring" and
// "modelname", not "ver_string"/"model_name". Both spellings are decoded so
// the metric works across firmware revisions — with only the underscored ones
// wired up, ikuai_version_info was silently never emitted.
type v4VerInfo struct {
	Version      string `json:"version"`
	Arch         string `json:"arch"`
	VerString    string `json:"verstring"`
	VerStringAlt string `json:"ver_string"`
	ModelName    string `json:"modelname"`
	ModelNameAlt string `json:"model_name"`
}

// verString coalesces the two spellings the firmware uses.
func (v v4VerInfo) verString() string {
	if v.VerString != "" {
		return v.VerString
	}
	return v.VerStringAlt
}

// modelName coalesces the two spellings the firmware uses.
func (v v4VerInfo) modelName() string {
	if v.ModelName != "" {
		return v.ModelName
	}
	return v.ModelNameAlt
}

// v4MemInfo mirrors sysinfo.memory.
//
// Note the router's own "used" field is a percentage *string* ("86%"), not a
// byte count, so used memory has to be derived: total - available. The field
// is "available", not "avail" — reading the latter yields zero and makes
// ikuai_memory_used_kibibytes report the full total as used.
type v4MemInfo struct {
	Total     int64 `json:"total"`
	Available int64 `json:"available"`
	AvailAlt  int64 `json:"avail"`
	Cached    int64 `json:"cached"`
	Buffers   int64 `json:"buffers"`
}

// available coalesces the two spellings the firmware uses.
func (m v4MemInfo) available() int64 {
	if m.Available != 0 {
		return m.Available
	}
	return m.AvailAlt
}

type v4OnlineUser struct {
	Count int `json:"count"`
}

// v4SystemStream mirrors sysinfo.stream on /monitoring/system — real-time
// connection counters and totals (a point value, unlike the /connections
// timeseries endpoint).
type v4SystemStream struct {
	ConnectNum flexInt `json:"connect_num"`
	TCP        int     `json:"tcp_connect_num"`
	UDP        int     `json:"udp_connect_num"`
	ICMP       int     `json:"icmp_connect_num"`
}

// flexInt reads an integer the firmware may send as a JSON number or as a
// string.
//
// The v4 API is not consistent about this: /monitoring/interfaces-status
// sends connect_num as a string ("42") while /monitoring/clients-online sends
// it as a number. A plain int field does not merely lose that one value —
// the WHOLE page fails to decode, and with it every metric of that lane.
//
// A value that is not a number at all is reported as "not available" rather
// than as an error: one odd field must not cost the lane everything else on
// the page. The caller then leaves the metric out instead of reporting a
// value that was never measured.
type flexInt struct {
	value int
	ok    bool
}

// UnmarshalJSON accepts a JSON number or a numeric string.
func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		*f = flexInt{}
		return nil
	}
	s = strings.Trim(s, string('"'))
	s = strings.TrimSpace(s)
	if s == "" {
		*f = flexInt{}
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		// Not a number: the value is simply not available.
		*f = flexInt{}
		return nil
	}
	*f = flexInt{value: n, ok: true}
	return nil
}

// v4SystemData mirrors /monitoring/system's data object.
// The router returns {"results":{"sysinfo":{...}}} — after the SDK unwraps the
// envelope the collector sees {"sysinfo":{...}}, so the real fields live one
// level down inside SysInfo.
type v4SystemData struct {
	Uptime     int64          `json:"uptime"`
	VerInfo    v4VerInfo      `json:"verinfo"`
	CPU        []string       `json:"cpu"`
	CPUTemp    []float64      `json:"cputemp"`
	Memory     v4MemInfo      `json:"memory"`
	OnlineUser v4OnlineUser   `json:"online_user"`
	Stream     v4SystemStream `json:"stream"`
	SysInfo    *v4SystemData  `json:"sysinfo,omitempty"` // v4 nests the payload here
}

// v4IFaceCheck is one entry of /monitoring/interfaces-status[iface_check].
type v4IFaceCheck struct {
	Interface string `json:"interface"`
	Result    string `json:"result"`
}

type v4IFaceStream struct {
	Interface  string  `json:"interface"`
	IPAddr     string  `json:"ip_addr"`
	Comment    string  `json:"comment"`
	TotalUp    int64   `json:"total_up"`
	TotalDown  int64   `json:"total_down"`
	Upload     int64   `json:"upload"`
	Download   int64   `json:"download"`
	ConnectNum flexInt `json:"connect_num"`
}

// v4InterfacesData mirrors /monitoring/interfaces-status data object.
type v4InterfacesData struct {
	IFaceCheck  []v4IFaceCheck  `json:"iface_check"`
	IFaceStream []v4IFaceStream `json:"iface_stream"`
}

// v4WanStatPoint is one sample of /monitoring/interfaces-traffic's
// results.wans_stat_history — a one-minute WAN quality sample. upload and
// download are strings in the firmware's payload and carry no metric here
// (the interfaces-status lane already exports traffic), so they are omitted.
//
// rtt/jitter/drop_rate are pointers because the real firmware occasionally
// omits them from individual samples (observed: 2 of 61 points on a
// 4.0.317 router) — a plain float64 would silently report 0 for "no reading".
type v4WanStatPoint struct {
	Interface string   `json:"interface"`
	Timestamp int64    `json:"timestamp"`
	RTT       *float64 `json:"rtt"`
	Jitter    *float64 `json:"jitter"`
	DropRate  *float64 `json:"drop_rate"`
}

// v4InterfacesTrafficData mirrors /monitoring/interfaces-traffic's data object.
type v4InterfacesTrafficData struct {
	WansStatHistory []v4WanStatPoint `json:"wans_stat_history"`
}

// v4EtherInfo mirrors one entry of /monitoring/interfaces-physical's
// results.ether_info map (keyed eth0…eth3, vnet). link/speed/duplex are
// numbers on real firmware; the virtual bridge reports its interface as the
// literal string "Null".
type v4EtherInfo struct {
	MAC       string  `json:"mac"`
	Interface string  `json:"interface"`
	Link      float64 `json:"link"`
	Speed     float64 `json:"speed"`
	Duplex    float64 `json:"duplex"`
}

// v4InterfacesPhysicalData mirrors /monitoring/interfaces-physical's data object.
type v4InterfacesPhysicalData struct {
	EtherInfo map[string]v4EtherInfo `json:"ether_info"`
}

// v4Client mirrors one entry of /monitoring/clients-online.
type v4Client struct {
	Mac        string  `json:"mac"`
	Hostname   string  `json:"hostname"`
	IPAddr     string  `json:"ip_addr"`
	Interface  string  `json:"interface"`
	Comment    string  `json:"comment"`
	TotalUp    int64   `json:"total_up"`
	TotalDown  int64   `json:"total_down"`
	Upload     int64   `json:"upload"`
	Download   int64   `json:"download"`
	ConnectNum flexInt `json:"connect_num"`
}

// Collector fetches metrics from the iKuai v4 REST API using a Bearer token.
// Every series carries a "router" label identifying the target instance, so a
// single Prometheus job scraping multiple exporters (or one exporter per
// router) can distinguish them.
type Collector struct {
	mu         sync.Mutex
	router     string // value of the "router" label
	client     *ikuaiapi.Client
	monitoring *service.MonitoringService
	// collectTimeout bounds one scrape's collection.
	collectTimeout time.Duration

	up      *prometheus.Desc
	uptime  *prometheus.Desc
	version *prometheus.Desc

	cpuUsage *prometheus.Desc
	cpuTemp  *prometheus.Desc

	memTotal   *prometheus.Desc
	memUsed    *prometheus.Desc
	memCached  *prometheus.Desc
	memBuffers *prometheus.Desc

	onlineUsers *prometheus.Desc

	connections      *prometheus.Desc
	connectionsProto *prometheus.Desc

	ifaceUp          *prometheus.Desc
	ifaceUploadTotal *prometheus.Desc
	ifaceDlTotal     *prometheus.Desc
	ifaceUploadSpeed *prometheus.Desc
	ifaceDlSpeed     *prometheus.Desc
	ifaceConns       *prometheus.Desc

	ifaceLinkUp *prometheus.Desc
	ifaceSpeed  *prometheus.Desc
	ifaceDuplex *prometheus.Desc

	// Interface-level (aggregated) view of the physical links. One logical
	// interface can bind several kernel ports (the firmware's bandeth), so a
	// per-port series needs PromQL aggregation to answer "is this interface
	// usable". These carry the answer directly.
	ifaceLinkState *prometheus.Desc
	ifacePorts     *prometheus.Desc
	ifacePortsUp   *prometheus.Desc

	// Lane-level self-monitoring. A lane that fails emits no business
	// metrics, so without these the scrape surface simply loses series and
	// nothing says why — "the metrics disappeared" is indistinguishable from
	// "the router stopped reporting them".
	laneSuccess  *prometheus.Desc
	laneDuration *prometheus.Desc
	laneTotal    *prometheus.Desc

	// laneCounts counts attempts per lane since process start. It is a plain
	// counter kept here rather than a prometheus.CounterVec so the whole lane
	// surface travels through this collector's Collect — no second registry
	// registration, no chance of the two drifting apart.
	laneCounts map[string]uint64

	wanRTT      *prometheus.Desc
	wanJitter   *prometheus.Desc
	wanAge      *prometheus.Desc
	wanDropRate *prometheus.Desc

	devicesTotal *prometheus.Desc
	devInfo      *prometheus.Desc
	devUpTotal   *prometheus.Desc
	devDlTotal   *prometheus.Desc
	devUpSpeed   *prometheus.Desc
	devDlSpeed   *prometheus.Desc
	devConns     *prometheus.Desc
}

// Option customises a Collector.
type Option func(*Collector)

// WithCollectTimeout sets the budget for one scrape's collection.
//
// It has to stay below Prometheus's scrape_timeout: a router that stops
// answering must not push the scrape past the client's deadline, or the
// failure is reported as "the exporter is down" instead of "the router is
// unreachable" (ikuai_up=0).
//
// A value that is not positive is ignored — the collector keeps its default.
func WithCollectTimeout(d time.Duration) Option {
	return func(c *Collector) {
		if d > 0 {
			c.collectTimeout = d
		}
	}
}

// NewCollector builds a v4-only collector wired to the given SDK client.
// router is the value used for the "router" label on every series; pass an
// empty string to omit the dimension (legacy single-instance behaviour).
func NewCollector(ns, router string, client *ikuaiapi.Client, opts ...Option) *Collector {
	api := service.NewAPIClient(client)
	// lbl builds a Desc whose label set always ends with "router".
	lbl := func(name, help string, labels ...string) *prometheus.Desc {
		all := append(append([]string{}, labels...), "router")
		return prometheus.NewDesc(prometheus.BuildFQName(ns, "", name), help, all, nil)
	}
	// lblN builds a Desc with no variable labels except router.
	lblN := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc(prometheus.BuildFQName(ns, "", name), help, []string{"router"}, nil)
	}

	c := &Collector{
		router:         router,
		client:         client,
		monitoring:     api.Monitoring(),
		collectTimeout: defaultCollectTimeout,

		up:      lblN("up", "1 if the router's /monitoring/system endpoint responded successfully, 0 otherwise"),
		uptime:  lblN("uptime_seconds", "Router uptime in seconds"),
		version: lbl("version_info", "Router version info (always 1)", "version", "arch", "ver_string", "model_name"),

		cpuUsage: lbl("cpu_usage_ratio", "CPU core usage ratio (0–1)", "core"),
		cpuTemp:  lblN("cpu_temperature_celsius", "CPU temperature in Celsius"),

		memTotal:   lblN("memory_total_kibibytes", "Total memory in KiB"),
		memUsed:    lblN("memory_used_kibibytes", "Used memory in KiB"),
		memCached:  lblN("memory_cached_kibibytes", "Cached memory in KiB"),
		memBuffers: lblN("memory_buffers_kibibytes", "Buffers memory in KiB"),

		onlineUsers: lblN("online_users_total", "Number of online users"),

		connections:      lblN("connections_total", "Total active connections"),
		connectionsProto: lbl("connections", "Active connections by protocol/state", "protocol"),

		ifaceUp:          lbl("interface_up", "1 if the interface passed iKuai's line check; only WAN lines are checked, so LAN interfaces are always 0", "interface", "ip_addr", "comment"),
		ifaceUploadTotal: lbl("interface_upload_bytes_total", "Total bytes uploaded via interface", "interface", "ip_addr", "comment"),
		ifaceDlTotal:     lbl("interface_download_bytes_total", "Total bytes downloaded via interface", "interface", "ip_addr", "comment"),
		ifaceUploadSpeed: lbl("interface_upload_speed_bytes", "Current upload speed in bytes/s", "interface", "ip_addr", "comment"),
		ifaceDlSpeed:     lbl("interface_download_speed_bytes", "Current download speed in bytes/s", "interface", "ip_addr", "comment"),
		ifaceConns:       lbl("interface_connections", "Active connections via interface", "interface", "ip_addr", "comment"),

		// Physical link state, from /monitoring/interfaces-physical — unlike
		// ifaceUp (the WAN line check) these cover LAN ports too.
		ifaceLinkUp: lbl("interface_link_up", "1 if the port's physical link (carrier) is up; from /monitoring/interfaces-physical, covers LAN ports unlike ikuai_interface_up", "interface", "eth"),
		ifaceSpeed:  lbl("interface_speed_mbps", "Negotiated physical link speed in Mbit/s", "interface", "eth"),
		ifaceDuplex: lbl("interface_duplex", "Physical duplex mode as reported by the router (1 = full duplex)", "interface", "eth"),

		// Interface-level view of the same physical data, aggregated over the
		// kernel ports bound to one logical interface.
		//
		// link_state is 1 when AT LEAST ONE member port has carrier — the same
		// semantics as a Linux bond's MII status, and the only reading that
		// avoids false alarms on an aggregate interface whose spare member port
		// is left unplugged. ports/ports_up expose the redundancy behind it.
		ifaceLinkState: lbl("interface_link_state", "1 if the logical interface has at least one physical port with carrier; aggregate over all ports bound to the interface (bond MII semantics)", "interface"),
		ifacePorts:     lbl("interface_ports", "Number of physical ports bound to the logical interface", "interface"),
		ifacePortsUp:   lbl("interface_ports_up", "Number of the interface's physical ports that currently have carrier", "interface"),

		// Lane self-monitoring. "lane" names the collection lane:
		// system / interfaces / clients / wan_quality / physical.
		laneSuccess:  lbl("collect_success", "1 if the collection lane completed successfully in the last scrape, 0 otherwise", "lane"),
		laneDuration: lbl("collect_duration_seconds", "Duration of the collection lane in the last scrape", "lane"),
		laneTotal:    lbl("collect_total", "Total number of collection lane attempts since the exporter started", "lane"),

		// WAN quality, from /monitoring/interfaces-traffic's one-minute history.
		wanRTT:      lbl("wan_rtt_ms", "Latest WAN round-trip time in milliseconds", "interface"),
		wanAge:      lbl("wan_sample_age_seconds", "Age in seconds of the newest WAN quality sample the router reported (0 when the router timestamp is missing or unparsable); the router refreshes this history about once a minute", "interface"),
		wanJitter:   lbl("wan_jitter_ms", "Latest WAN jitter in milliseconds", "interface"),
		wanDropRate: lbl("wan_drop_rate", "Latest WAN packet drop rate as reported by the router (observed 0–100; unit undocumented by the firmware, presumed percent)", "interface"),

		devicesTotal: lblN("devices_online_total", "Number of online LAN devices"),
		devInfo:      lbl("device_info", "LAN device info (always 1)", "mac", "hostname", "ip_addr", "interface", "comment"),
		devUpTotal:   lbl("device_upload_bytes_total", "Total bytes uploaded by device", "mac", "ip_addr"),
		devDlTotal:   lbl("device_download_bytes_total", "Total bytes downloaded by device", "mac", "ip_addr"),
		devUpSpeed:   lbl("device_upload_speed_bytes", "Current upload speed in bytes/s for device", "mac", "ip_addr"),
		devDlSpeed:   lbl("device_download_speed_bytes", "Current download speed in bytes/s for device", "mac", "ip_addr"),
		devConns:     lbl("device_connections", "Active connections for device", "mac", "ip_addr"),

		laneCounts: map[string]uint64{},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.up
	ch <- c.uptime
	ch <- c.version
	ch <- c.cpuUsage
	ch <- c.cpuTemp
	ch <- c.memTotal
	ch <- c.memUsed
	ch <- c.memCached
	ch <- c.memBuffers
	ch <- c.onlineUsers
	ch <- c.connections
	ch <- c.connectionsProto
	ch <- c.ifaceUp
	ch <- c.ifaceUploadTotal
	ch <- c.ifaceDlTotal
	ch <- c.ifaceUploadSpeed
	ch <- c.ifaceDlSpeed
	ch <- c.ifaceConns
	ch <- c.ifaceLinkUp
	ch <- c.ifaceSpeed
	ch <- c.ifaceDuplex
	ch <- c.ifaceLinkState
	ch <- c.ifacePorts
	ch <- c.ifacePortsUp
	ch <- c.laneSuccess
	ch <- c.laneDuration
	ch <- c.laneTotal
	ch <- c.wanRTT
	ch <- c.wanJitter
	ch <- c.wanDropRate
	ch <- c.wanAge
	ch <- c.devicesTotal
	ch <- c.devInfo
	ch <- c.devUpTotal
	ch <- c.devDlTotal
	ch <- c.devUpSpeed
	ch <- c.devDlSpeed
	ch <- c.devConns
}

// r appends the router label value to a label-value slice.
func (c *Collector) r(labels ...string) []string {
	return append(labels, c.router)
}

// emitter 收一路采集产出的指标。
//
// 各路先各自攒进 slice，再由主协程按固定顺序发出——并发写 prometheus 的
// channel 虽然安全，但固定顺序让抓取面稳定可测。
type emitter func(prometheus.Metric)

// laneResult 一条采集支路的产出。
type laneResult struct {
	metrics []prometheus.Metric
	// duration 是这条 lane 本次采集耗时；success 表示本次是否成功。
	duration time.Duration
	success  bool
}

// laneNames 是采集路的名字，顺序与 collectLanes 的下标一一对应。
//
// 它们出现在 ikuai_collect_* 的 lane 标签上，是使用者唯一需要认识的
// 字符串——写清楚比用下标（"lane 3"）有意义得多。
var laneNames = [5]string{"system", "interfaces", "clients", "wan_quality", "physical"}

// Collect gathers one scrape.
//
// The five lanes run in parallel: the router answers /monitoring/system,
// /monitoring/interfaces-status, the paged /monitoring/clients-online walk,
// /monitoring/interfaces-traffic and /monitoring/interfaces-physical
// independently, so a scrape costs the slowest lane instead of the sum of
// all five. Each lane collects into its own slice and the main goroutine
// emits them in a fixed order (system → interfaces → clients → wan quality →
// physical links), so the scrape surface stays deterministic.
//
// up keeps its meaning: it is decided by the system lane alone. The other
// four lanes log their failures and emit nothing, exactly as before — but
// every lane also reports its own success/failure and duration, so a failed
// lane is visible in the metric surface instead of just disappearing.
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), c.collectTimeout)
	defer cancel()

	slots := c.collectLanes(ctx)
	for i, slot := range slots {
		for _, m := range slot.Val.metrics {
			ch <- m
		}
		c.emitLaneMetrics(ch, i, slot)
	}
}

// emitLaneMetrics publishes the self-monitoring view of one lane.
//
// A lane that fails emits no business metrics, so its series simply vanish
// from the scrape surface — which is indistinguishable from "the router
// stopped reporting them". These three metrics make the difference visible:
// collect_success is 0 for the failed lane while the others stay 1.
func (c *Collector) emitLaneMetrics(ch chan<- prometheus.Metric, i int, slot syncx.Slot[laneResult]) {
	if i < 0 || i >= len(laneNames) {
		return
	}
	name := laneNames[i]
	success := 0.0
	if slot.Err == nil && slot.Val.success {
		success = 1
	}
	ch <- gauge(c.laneSuccess, success, c.r(name)...)
	ch <- gauge(c.laneDuration, slot.Val.duration.Seconds(), c.r(name)...)
	c.laneCounts[name]++
	ch <- counter(c.laneTotal, float64(c.laneCounts[name]), c.r(name)...)
}

// collectLanes fans the five collection lanes out concurrently.
//
// syncx.FanInLimitCtx is ctx-aware: once the collection deadline passes, no
// further lane is started. Slots come back in index order, so the emitted
// order stays system → interfaces → clients → wan quality → physical links.
func (c *Collector) collectLanes(ctx context.Context) []syncx.Slot[laneResult] {
	return syncx.FanInLimitCtx(ctx, 5, 5, func(ctx context.Context, i int) (laneResult, error) {
		start := time.Now()
		var (
			res laneResult
			err error
		)
		switch i {
		case 0:
			res, err = c.collectSystemLane(ctx)
		case 1:
			res, err = c.collectInterfacesLane(ctx)
		case 2:
			res, err = c.collectClientsLane(ctx)
		case 3:
			res, err = c.collectWANQualityLane(ctx)
		default:
			res, err = c.collectPhysicalLane(ctx)
		}
		res.duration = time.Since(start)
		res.success = err == nil
		return res, err
	})
}

// collectSystemLane is the system lane: up plus the whole-device metrics.
//
// A failure here is what makes up=0; the other lanes are unaffected.
func (c *Collector) collectSystemLane(ctx context.Context) (laneResult, error) {
	var out []prometheus.Metric
	emit := func(m prometheus.Metric) { out = append(out, m) }

	raw, err := c.monitoring.GetMonitoringSystem(ctx)
	if err != nil {
		logAPIError(ctx, "v4 /monitoring/system failed", err)
		emit(gauge(c.up, 0, c.router))
		return laneResult{metrics: out}, err
	}
	emit(gauge(c.up, 1, c.router))

	var sys v4SystemData
	if err := json.Unmarshal(raw, &sys); err != nil {
		log.CtxError(ctx, "decode /monitoring/system", "err", err)
		return laneResult{metrics: out}, err
	}
	if sys.SysInfo != nil && sys.Uptime == 0 && sys.SysInfo.Uptime != 0 {
		sys = *sys.SysInfo
	}
	c.collectSystem(emit, &sys)
	return laneResult{metrics: out}, nil
}

// collectInterfacesLane is the interfaces lane.
func (c *Collector) collectInterfacesLane(ctx context.Context) (laneResult, error) {
	var out []prometheus.Metric
	emit := func(m prometheus.Metric) { out = append(out, m) }

	raw, err := c.monitoring.GetMonitoringInterfacesStatus(ctx)
	if err != nil {
		logAPIError(ctx, "v4 /monitoring/interfaces-status failed", err)
		return laneResult{metrics: out}, err
	}
	var ifaces v4InterfacesData
	if err := json.Unmarshal(raw, &ifaces); err != nil {
		log.CtxError(ctx, "decode /monitoring/interfaces-status", "err", err)
		return laneResult{metrics: out}, err
	}
	c.collectIfaces(emit, ifaces.IFaceCheck, ifaces.IFaceStream)
	return laneResult{metrics: out}, nil
}

// collectClientsLane is the clients lane — the paged walk counts as one lane,
// not one lane per page.
func (c *Collector) collectClientsLane(ctx context.Context) (laneResult, error) {
	var out []prometheus.Metric
	emit := func(m prometheus.Metric) { out = append(out, m) }

	devices, err := c.fetchAllOnlineClients(ctx)
	if err != nil {
		logAPIError(ctx, "v4 /monitoring/clients-online failed", err)
		return laneResult{metrics: out}, err
	}
	c.collectClients(emit, devices)
	return laneResult{metrics: out}, nil
}

// collectWANQualityLane is the WAN quality lane: rtt/jitter/drop_rate from
// /monitoring/interfaces-traffic's one-minute history.
//
// A failure here logs and emits nothing — up stays owned by the system lane.
func (c *Collector) collectWANQualityLane(ctx context.Context) (laneResult, error) {
	var out []prometheus.Metric
	emit := func(m prometheus.Metric) { out = append(out, m) }

	raw, err := c.monitoring.GetMonitoringInterfacesTraffic(ctx)
	if err != nil {
		logAPIError(ctx, "v4 /monitoring/interfaces-traffic failed", err)
		return laneResult{metrics: out}, err
	}
	var traffic v4InterfacesTrafficData
	if err := json.Unmarshal(raw, &traffic); err != nil {
		log.CtxError(ctx, "decode /monitoring/interfaces-traffic", "err", err)
		return laneResult{metrics: out}, err
	}
	c.collectWANQuality(emit, traffic.WansStatHistory)
	return laneResult{metrics: out}, nil
}

// collectPhysicalLane is the physical link lane: link/speed/duplex from
// /monitoring/interfaces-physical's ether_info map.
//
// A failure here logs and emits nothing — up stays owned by the system lane.
func (c *Collector) collectPhysicalLane(ctx context.Context) (laneResult, error) {
	var out []prometheus.Metric
	emit := func(m prometheus.Metric) { out = append(out, m) }

	raw, err := c.monitoring.GetMonitoringInterfacesPhysical(ctx)
	if err != nil {
		logAPIError(ctx, "v4 /monitoring/interfaces-physical failed", err)
		return laneResult{metrics: out}, err
	}
	var phys v4InterfacesPhysicalData
	if err := json.Unmarshal(raw, &phys); err != nil {
		log.CtxError(ctx, "decode /monitoring/interfaces-physical", "err", err)
		return laneResult{metrics: out}, err
	}
	c.collectPhysical(emit, phys.EtherInfo)
	return laneResult{metrics: out}, nil
}

// fetchAllOnlineClients walks every page of /monitoring/clients-online.
//
// The catalog marks this endpoint "paged", and the unpaged
// GetMonitoringClientsOnline sends no limit at all — so it returns whatever
// single page the router considers default. Since ikuai-api v1.2.0 fixed the
// paging key to `limit` (the SDK used to send the ignored `page_size`), an
// explicit limit+page walk is what makes devices_online_total mean "all
// online clients" rather than "the first N".
//
// The walk stops on the first of these signals:
//
//   - the router's own row count is reached — the authoritative one, and the
//     only one that survives a router which caps the page size below the
//     limit we ask for (it then answers with a short page that is NOT the
//     end of the collection). The count is compared against the ROWS the
//     router sent, not against the number of distinct devices: the two
//     differ as soon as a router lists one MAC twice;
//   - a page comes back empty;
//   - a full page adds nothing new — the router is answering with the same
//     collection no matter which page is asked for, and walking to the page
//     cap would mean a hundred requests per scrape;
//   - no row count is reported and a page comes back short — the historical
//     rule, and the only one left when the router tells us nothing.
//
// Every device is counted once (see clientKey): the same MAC showing up on
// two pages is one device, and emitting it twice would put the same label
// set on the scrape surface twice — which the Prometheus registry rejects,
// failing the whole gather instead of one series.
func (c *Collector) fetchAllOnlineClients(ctx context.Context) ([]v4Client, error) {
	var out []v4Client
	// index maps a device key to its position in out, so a repeated device
	// keeps its place and its freshest row.
	index := make(map[string]int)
	// total is the router's own row count, when it reports one.
	total := 0
	// rows counts the rows the router sent, folded ones included. The
	// router counts its list by rows, so that is what its total is
	// compared against.
	rows := 0
	// prevPage holds the devices of the previous page, to recognise a
	// router that keeps answering with the same one.
	var prevPage map[string]bool

	for page := 1; page <= maxClientPages; page++ {
		raw, err := c.monitoring.QueryMonitoringClientsOnline(ctx, &service.MonitoringClientsOnlineQueryOptions{
			Page:     page,
			PageSize: clientPageSize,
		})
		if err != nil {
			// A failure past the first page still leaves usable data; only a
			// first-page failure means we have nothing.
			if page > 1 && len(out) > 0 {
				logAPIError(ctx, "clients-online paging stopped early",
					oekerrors.Wrap(err, "paging clients-online", "page", page, "collected", len(out)))
				return out, nil
			}
			return nil, err
		}

		batch, pageTotal, err := decodeClientPage(raw)
		if err != nil {
			if len(out) > 0 {
				log.CtxError(ctx, "decode clients-online page stopped early",
					"page", page, "collected", len(out), "err", err)
				return out, nil
			}
			return nil, err
		}
		if total == 0 && pageTotal > 0 {
			total = pageTotal
		}

		rows += len(batch)
		pageKeys := make(map[string]bool, len(batch))
		for _, d := range batch {
			key := clientKey(d)
			pageKeys[key] = true
			if i, ok := index[key]; ok {
				// The same device again: keep the newer row (a later page
				// is the fresher one) and count it once.
				out[i] = d
				continue
			}
			index[key] = len(out)
			out = append(out, d)
		}

		// An empty page ends the collection.
		if len(batch) == 0 {
			return out, nil
		}
		// A page that carries the same devices as the previous one means
		// the router answers with the same collection no matter which page
		// is asked for — the page parameter is being ignored.
		//
		// The comparison is on the DEVICES, not on the page length: a
		// router that caps the page size below the limit we ask for
		// answers with short pages, and a short page says nothing by
		// itself (the row count decides that). Requiring a FULL page here
		// let such a router walk all the way to the page cap — a hundred
		// requests per scrape.
		if prevPage != nil && sameKeySet(prevPage, pageKeys) {
			log.CtxWarn(ctx, "clients-online paging made no progress; the router appears to ignore the page parameter",
				"page", page, "collected", len(out))
			return out, nil
		}
		prevPage = pageKeys
		if total > 0 {
			// The router's own count is authoritative — keep walking until
			// it is reached, even when the page came back short.
			//
			// The count is about ROWS, so it is compared against the rows
			// the router sent. Comparing it against the number of
			// distinct devices instead never reaches the count when a
			// router lists one MAC twice: the walk then asked for a
			// second page the router had already answered in full, and
			// logged a false "the router ignores the page parameter".
			if rows >= total {
				return out, nil
			}
			continue
		}
		// No row count: a short page means the collection is exhausted.
		if len(batch) < clientPageSize {
			return out, nil
		}
	}
	log.CtxWarn(ctx, "clients-online paging hit the page cap; client list may be truncated",
		"pages", maxClientPages, "page_size", clientPageSize, "collected", len(out))
	return out, nil
}

// sameKeySet reports whether two pages carry the same devices.
func sameKeySet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// clientKey identifies a device across pages.
//
// The key is the pair the device series are labelled with: the MAC and the
// address.
//
// A router can list the same MAC twice, once per address — observed on a
// real router, one client holding two leases. Those are two entries with
// two different label sets, so folding them into one dropped a row of
// traffic from the scrape surface and pulled the device count below the
// number of entries the router lists.
//
// The pair is also the smallest key that keeps the scrape surface free of
// duplicates: the traffic series carry (mac, ip_addr), so two rows sharing
// that pair are the same series and have to be folded. The old key (the
// MAC alone) was stricter than that — and left two rows with an empty MAC
// and the same address unfolded, which is exactly the duplicate that
// breaks the whole gather.
func clientKey(d v4Client) string {
	return strings.ToLower(d.Mac) + "|" + d.IPAddr
}

// decodeClientPage peels whichever wrapping shape the router used. The v4 API
// answers lists three ways — a bare array, {"data": [...]}, and
// {"<group>_data": [...], "<group>_total": n} (the object-group / DHCP list
// style) — and the firmware is not consistent about which, so all three are
// accepted rather than betting on one.
//
// The second return value is the router's own row count, or 0 when the
// payload carries none. The count sits beside the member array, which the
// SDK's envelope keeps for the group shape ("<group>_total") and for a
// "data" array answered inside "results".
func decodeClientPage(raw json.RawMessage) ([]v4Client, int, error) {
	var bare []v4Client
	if err := json.Unmarshal(raw, &bare); err == nil {
		return bare, 0, nil
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, 0, oekerrors.Wrap(err, "clients-online payload is neither an array nor an object")
	}
	if inner, ok := obj["data"]; ok {
		var out []v4Client
		if err := json.Unmarshal(inner, &out); err != nil {
			return nil, 0, oekerrors.Wrap(err, "clients-online data key is not an array")
		}
		return out, pageTotalIn(obj), nil
	}
	// The collection key is picked in sorted order: map iteration order is
	// random, and a payload carrying two "<group>_data" keys would decode
	// differently from one call to the next.
	for _, key := range sortedKeys(obj) {
		if !strings.HasSuffix(key, "_data") {
			continue
		}
		var out []v4Client
		if err := json.Unmarshal(obj[key], &out); err != nil {
			return nil, 0, oekerrors.Wrap(err, "clients-online collection key is not an array", "key", key)
		}
		return out, pageTotalIn(obj), nil
	}
	return nil, 0, oekerrors.New("clients-online response had no recognisable collection key")
}

// pageTotalIn reads the router's own row count out of a decoded page object.
//
// The count sits beside the member array: "total" next to a "data" array,
// "<group>_total" next to a "<group>_data" array. It is 0 when the endpoint
// reports none — then the walk falls back to the page-length rule.
//
// The count is read from the payload the exporter already decoded, not from
// the SDK's client-wide "last page info" slot: that slot is shared by every
// request the client makes, and the five collection lanes run concurrently
// against one client, so the number read there could belong to another lane's
// response.
func pageTotalIn(obj map[string]json.RawMessage) int {
	if n, ok := decodeInt(obj["total"]); ok {
		return n
	}
	// The group endpoints report their count under "<group>_total" and
	// never under "total". The first group key in sorted order wins, so
	// the result never depends on map iteration order.
	for _, key := range sortedKeys(obj) {
		if !strings.HasSuffix(key, "_total") {
			continue
		}
		if n, ok := decodeInt(obj[key]); ok {
			return n
		}
	}
	return 0
}

// decodeInt reads an integer out of a raw JSON value. A value that is not a
// number — or not a number in string form — reads as "no count".
func decodeInt(raw json.RawMessage) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n, true
		}
	}
	return 0, false
}

func (c *Collector) collectSystem(emit emitter, s *v4SystemData) {
	emit(gauge(c.uptime, float64(s.Uptime), c.router))

	if s.VerInfo.verString() != "" {
		emit(gauge(c.version, 1, c.r(s.VerInfo.Version, s.VerInfo.Arch, s.VerInfo.verString(), s.VerInfo.modelName())...))
	}

	for i, cpu := range s.CPU {
		if v, err := parsePct(cpu); err == nil {
			emit(gauge(c.cpuUsage, v, c.r(fmt.Sprintf("core%d", i))...))
		}
	}
	if len(s.CPUTemp) > 0 {
		emit(gauge(c.cpuTemp, s.CPUTemp[0], c.router))
	}

	if s.Memory.Total > 0 {
		// Derive used memory rather than reading the router's "used" field,
		// which is a percentage string rather than a byte count.
		used := s.Memory.Total - s.Memory.available()
		if used < 0 {
			used = 0
		}
		emit(gauge(c.memTotal, float64(s.Memory.Total), c.router))
		emit(gauge(c.memUsed, float64(used), c.router))
		emit(gauge(c.memCached, float64(s.Memory.Cached), c.router))
		emit(gauge(c.memBuffers, float64(s.Memory.Buffers), c.router))
	}

	emit(gauge(c.onlineUsers, float64(s.OnlineUser.Count), c.router))

	// Connection counters from sysinfo.stream (point value, not the timeseries
	// /monitoring/connections endpoint).
	if s.Stream.ConnectNum.ok && s.Stream.ConnectNum.value > 0 {
		emit(gauge(c.connections, float64(s.Stream.ConnectNum.value), c.router))
		if s.Stream.TCP > 0 {
			emit(gauge(c.connectionsProto, float64(s.Stream.TCP), c.r("tcp")...))
		}
		if s.Stream.UDP > 0 {
			emit(gauge(c.connectionsProto, float64(s.Stream.UDP), c.r("udp")...))
		}
		if s.Stream.ICMP > 0 {
			emit(gauge(c.connectionsProto, float64(s.Stream.ICMP), c.r("icmp")...))
		}
	}
}

// collectWANQuality exports the newest sample per WAN interface.
//
// The endpoint answers a rolling ~61-point (one minute apart) history, but
// Prometheus stores history itself — only the latest point per interface is
// emitted. A sample whose rtt/jitter/drop_rate field the firmware omitted
// (observed on real hardware) skips that metric rather than reporting a
// fabricated 0.
//
// Interfaces are emitted in sorted order so the scrape surface stays
// deterministic; map iteration order is not.
func (c *Collector) collectWANQuality(emit emitter, history []v4WanStatPoint) {
	now := time.Now().Unix()
	latest := make(map[string]v4WanStatPoint, len(history))
	for _, p := range history {
		if p.Interface == "" {
			continue
		}
		cur, ok := latest[p.Interface]
		if !ok {
			latest[p.Interface] = p
			continue
		}
		switch {
		case p.Timestamp <= 0 && cur.Timestamp <= 0:
			// Neither timestamp is usable. The history is a rolling buffer
			// the router appends to, so the later entry is the newer
			// sample — comparing timestamps alone kept the OLDEST entry
			// forever, and the freshness metric cannot catch it either:
			// a missing timestamp yields age 0, which reads as "brand new".
			latest[p.Interface] = p
		case p.Timestamp > 0 && (cur.Timestamp <= 0 || p.Timestamp > cur.Timestamp):
			// The new sample carries a usable timestamp and the current
			// one either carries none or is older.
			latest[p.Interface] = p
		}
	}
	for _, iface := range sortedKeys(latest) {
		p := latest[iface]
		if p.RTT != nil {
			emit(gauge(c.wanRTT, *p.RTT, c.r(iface)...))
		}
		if p.Jitter != nil {
			emit(gauge(c.wanJitter, *p.Jitter, c.r(iface)...))
		}
		if p.DropRate != nil {
			emit(gauge(c.wanDropRate, *p.DropRate, c.r(iface)...))
		}
		// Freshness of the sample behind those values. Without it a router
		// that stopped refreshing this history would keep reporting the same
		// old point forever — the values look perfectly healthy while the
		// numbers are minutes old, and value-based alerts (packet loss,
		// latency) never fire because the stale values are the good ones.
		//
		// The router refreshes about once a minute, so a healthy age sits
		// between 0 and ~60s. A router timestamp that is missing or
		// implausible yields 0 ("unknown") rather than a fabricated age.
		emit(gauge(c.wanAge, sampleAge(p.Timestamp, now), c.r(iface)...))
	}
}

// sampleAge is how many seconds ago the router took the sample.
//
// now is passed in rather than read from the clock so the caller can take a
// single reading for the whole scrape.
//
// Timestamps in the low range (0, or anything before the Unix epoch) carry no
// usable age and yield 0 — "unknown" beats a fabricated number, because 0
// reads as "brand new" and would hide exactly the staleness this metric
// exists to expose. The unit is taken from the magnitude of the
// timestamp: firmware builds differ on whether they count seconds,
// milliseconds, microseconds or nanoseconds, and a microsecond timestamp
// read as milliseconds lands so far in the future that the age clamps to 0
// — which reads as "brand new" and hides the very staleness this metric
// exists to expose.
func sampleAge(ts int64, now int64) float64 {
	if ts <= 0 {
		return 0
	}
	sec := ts
	switch {
	case ts >= 1e17: // nanoseconds
		sec = ts / 1e9
	case ts >= 1e14: // microseconds
		sec = ts / 1e6
	case ts >= 1e11: // milliseconds
		sec = ts / 1e3
	}
	age := now - sec
	if age < 0 {
		// The router clock is ahead of ours. A negative age is meaningless;
		// report 0 rather than a number that would trip every threshold.
		return 0
	}
	return float64(age)
}

// collectPhysical exports link/speed/duplex for every port the firmware
// reports in ether_info.
//
// The map is keyed by kernel device name (eth0…eth3, vnet) while the value
// carries the port name (lan1/wan1/…); both go into labels so the series
// join with ikuai_interface_* on "interface" while "eth" still identifies
// the physical device. Entries are emitted in sorted key order — again for a
// deterministic scrape surface. The virtual bridge (vnet) reports its
// interface as the literal string "Null" and is exported as-is: what the
// router reports is what the exporter shows.
func (c *Collector) collectPhysical(emit emitter, ether map[string]v4EtherInfo) {
	// Group the kernel ports by the logical interface they are bound to, so
	// the interface-level view can be emitted alongside the per-port one.
	ports := map[string][]v4EtherInfo{}
	for _, eth := range sortedKeys(ether) {
		info := ether[eth]
		iface := info.Interface
		if iface == "" {
			iface = eth
		}
		emit(gauge(c.ifaceLinkUp, info.Link, c.r(iface, eth)...))
		emit(gauge(c.ifaceSpeed, info.Speed, c.r(iface, eth)...))
		emit(gauge(c.ifaceDuplex, info.Duplex, c.r(iface, eth)...))
		ports[iface] = append(ports[iface], info)
	}

	// Interface-level view: a logical interface is usable when at least one of
	// its ports has carrier. An aggregate interface routinely keeps a spare
	// member port unplugged — reading that port's link=0 as "the interface is
	// down" is the mistake this metric exists to prevent.
	for _, iface := range sortedKeys(ports) {
		bound := ports[iface]
		up := 0
		for _, p := range bound {
			if p.Link != 0 {
				up++
			}
		}
		state := 0.0
		if up > 0 {
			state = 1
		}
		emit(gauge(c.ifaceLinkState, state, c.r(iface)...))
		emit(gauge(c.ifacePorts, float64(len(bound)), c.r(iface)...))
		emit(gauge(c.ifacePortsUp, float64(up), c.r(iface)...))
	}
}

// sortedKeys returns m's keys in sorted order (map iteration is random).
func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (c *Collector) collectIfaces(emit emitter, checks []v4IFaceCheck, streams []v4IFaceStream) {
	checkMap := make(map[string]v4IFaceCheck, len(checks))
	for _, ck := range checks {
		checkMap[ck.Interface] = ck
	}
	// The same interface can show up twice in one response. Emitting it
	// twice puts the same label set on the scrape surface twice, and the
	// Prometheus registry rejects that — which fails the whole gather
	// instead of one series.
	type ifaceKey struct {
		iface, ipAddr, comment string
	}
	seen := make(map[ifaceKey]bool, len(streams))
	for _, s := range streams {
		iface := s.Interface
		ipAddr := s.IPAddr
		comment := s.Comment
		if comment == "" {
			comment = iface
		}
		key := ifaceKey{iface, ipAddr, comment}
		if seen[key] {
			continue
		}
		seen[key] = true

		// upVal mirrors iKuai's line check (iface_check), not the physical
		// link state. A real router only runs line checks on WAN lines: its
		// iface_check array holds wan1 alone while iface_stream lists the
		// LAN interfaces too — so every LAN interface is exported with 0
		// even while it is carrying traffic. That 0 means "no successful
		// line check", and the two cases behind it (never checked / check
		// failed) are not distinguishable from this response.
		upVal := 0.0
		if chk, ok := checkMap[iface]; ok && chk.Result == "success" {
			upVal = 1.0
		}
		emit(gauge(c.ifaceUp, upVal, c.r(iface, ipAddr, comment)...))
		emit(counter(c.ifaceUploadTotal, float64(s.TotalUp), c.r(iface, ipAddr, comment)...))
		emit(counter(c.ifaceDlTotal, float64(s.TotalDown), c.r(iface, ipAddr, comment)...))
		emit(gauge(c.ifaceUploadSpeed, float64(s.Upload), c.r(iface, ipAddr, comment)...))
		emit(gauge(c.ifaceDlSpeed, float64(s.Download), c.r(iface, ipAddr, comment)...))
		// A connect_num the firmware did not report is not "zero
		// connections" — the metric is left out rather than reporting a
		// value that was never measured.
		if s.ConnectNum.ok {
			emit(gauge(c.ifaceConns, float64(s.ConnectNum.value), c.r(iface, ipAddr, comment)...))
		}
	}
}

func (c *Collector) collectClients(emit emitter, devices []v4Client) {
	emit(gauge(c.devicesTotal, float64(len(devices)), c.router))
	for _, d := range devices {
		mac, ip := d.Mac, d.IPAddr
		emit(gauge(c.devInfo, 1, c.r(mac, d.Hostname, ip, d.Interface, d.Comment)...))
		emit(counter(c.devUpTotal, float64(d.TotalUp), c.r(mac, ip)...))
		emit(counter(c.devDlTotal, float64(d.TotalDown), c.r(mac, ip)...))
		emit(gauge(c.devUpSpeed, float64(d.Upload), c.r(mac, ip)...))
		emit(gauge(c.devDlSpeed, float64(d.Download), c.r(mac, ip)...))
		if d.ConnectNum.ok {
			emit(gauge(c.devConns, float64(d.ConnectNum.value), c.r(mac, ip)...))
		}
	}
}

// HealthCheck performs a single probe against the router to verify the token
// and connectivity. Used by the /ready endpoint.
func (c *Collector) HealthCheck(ctx context.Context) error {
	_, err := c.monitoring.GetMonitoringSystem(ctx)
	return err
}

// ToHTTPS ensures the address uses https:// (v4 REST API requires HTTPS).
//
// The scheme is compared case-insensitively: it is case-insensitive per
// RFC 3986, and comparing it as-is turned a pasted "HTTPS://host" into
// "https://HTTPS://host" — an address nothing can connect to.
func ToHTTPS(addr string) string {
	addr = strings.TrimRight(addr, "/")
	if len(addr) >= len("https://") && strings.EqualFold(addr[:len("https://")], "https://") {
		return "https://" + addr[len("https://"):]
	}
	if len(addr) >= len("http://") && strings.EqualFold(addr[:len("http://")], "http://") {
		return "https://" + addr[len("http://"):]
	}
	return "https://" + addr
}

func gauge(desc *prometheus.Desc, val float64, labels ...string) prometheus.Metric {
	return prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, val, labels...)
}

func counter(desc *prometheus.Desc, val float64, labels ...string) prometheus.Metric {
	return prometheus.MustNewConstMetric(desc, prometheus.CounterValue, val, labels...)
}

func parsePct(s string) (float64, error) {
	s = strings.TrimSuffix(strings.TrimSpace(s), "%")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	return v / 100, nil
}
