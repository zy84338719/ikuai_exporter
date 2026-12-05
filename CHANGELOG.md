# Changelog

## v1.5.4

### Fixed

- **同一 MAC 挂两个地址时，设备数被少算、其中一行的数据被丢掉**（v1.5.1 引入的回归）：
  v1.5.1 为避免「同一 MAC 重复出现」导致 Prometheus registry 拒绝重复标签集
  （进而整个 `/metrics` 返回 500），把客户端行按 **MAC** 去重。
  ⇒ 真机实测（2026-12-06 抓取，路由器 `10.10.10.254`）：路由器会把**同一个 MAC
    按两个地址各列一行**（一个客户端两条租约）——两行的地址不同、计数器也不同
    （`total_up` 相差三个数量级）。路由器自报 `total=18`，其中 17 个不同 MAC。
  ⇒ 按 MAC 折叠 ⇒ 设备数变成 17（路由器的列表是 18），被折叠那一行的流量指标
    整行从抓取面上消失。
  ⇒ 改按**设备指标真正使用的标签对 `(mac, ip_addr)`** 折叠：地址不同本就是两条
    不同的序列，都要保留；标签对相同（同一序列被列了两次）才折叠——那才是 registry
    会拒绝的那种重复。
  ⇒ 顺带补上一个更严重的漏洞：旧键（MAC 单独）比需要的更严，却**漏掉**了
    「无 MAC 且地址相同」的两行——那两行会带出重复的 `(mac="", ip_addr)` 标签集，
    registry 直接拒绝 ⇒ 整个 `/metrics` 500。

- **分页遍历拿「去重后的设备数」比路由器自报的总数**：路由器自报的是**行数**。
  ⇒ 只要有一行被折叠，去重后的设备数就永远小于总数 ⇒ 遍历多走一页（线上 30s
    一次 scrape 多一次请求），还打出一条**误报**日志「路由器似乎忽略了 page 参数」。
  ⇒ 改为拿「已收到的行数」比总数：真机上第一页就带齐 18 行 ⇒ 一次请求收工。

### 测试

- **真机 payload 回放夹具**：新增 `metrics/testdata/real_*.json` 与
  `metrics/collector_real_test.go`（7 条回放测试，全部离线）：字段名、类型、嵌套
  与条数照抄真机，数值原样保留，只有标识符（MAC / 主机名 / IP / 设备 ID / 备注）
  换成合成值。
  ⇒ 夹具由 `scripts/build_real_fixtures.py` 从真机原始响应生成；合成值与真机一样
    **保持唯一性**（19 台设备 = 19 个不同 MAC）——否则按标签去重的 collector 会把
    19 台读成 1 台，夹具反而讲出与真机相反的故事。脚本自带断言（唯一性 + 无残留
    真实标识符），不过就中止。
  ⇒ 真机上的形态就此钉住：`connect_num` 在 clients 端点是数字、在 interfaces 端点
    是数字字符串、5 个接口里 4 个直接报 `"--"`（未上报 ⇒ 不发指标，不是发 0）；
    `total` 随页给出（19 / 18）；固件**忽略 `limit`**（`limit=20` 与 `limit=100`
    返回同样 19 行）——分页遍历靠自报总数收手因此不是空谈。
  ⇒ `real_clients_dup.json` 是同一台路由器的另一份快照：18 行里有 1 个 MAC 出现
    两次（两个地址）——上面那个回归的**真机复现**。

- **真机核对结论（前三轮修复的口径）**：线上两个 exporter
  （`10.10.10.31:9101` 家里、`10.10.30.71:9101` 影棚，跑的都是 v1.5.0）
  ⇒ **分页截断、完全重复的序列、`connect_num` 形态、WAN 时间戳兜底这四条在真机上
    都不显现**（真机形态恰好是良性的）——这四条本身**没有在真机上复现过**，补上的
    是「真机形态确认 + 离线回放防护」；
  ⇒ 但真机也暴露了 v1.5.1 那次修复**自身**引入的回归（上面的 MAC 去重键）：线上
    路由器今天正好把同一个 MAC 列了两次。
  ⇒ 顺带确认：集群里 `scrapeconfig/ikuai-exporter` 的 `scrapeTimeout` 是 10s，
    v1.5.3 把采集预算降到 9s 是对的。

## v1.5.3

### Added

- **采集预算可配**（`-collect-timeout` / `IKUAI_COLLECT_TIMEOUT` / `collect_timeout`）：
  单次 scrape 的采集预算，默认 **9s**，区间 (0, 5m]。
  ⇒ **为什么需要**：exporter 原来的预算是 15s，而 Prometheus 的默认
    `scrape_timeout` 是 10s——路由器挂死时抓取必然在客户端侧超时，Prometheus
    记为「抓取失败」、`up{job="ikuai"}` 变 0，仓库自带的 `IkuaiExporterDown`
    （采集机挂了）被误触发，而真正该响的 `IkuaiRouterUnreachable`（路由器不可达）
    根本没机会响——排查方向被带到错的机器上。
  ⇒ 默认预算降到 9s（短于 10s）：路由器挂死时 exporter 赶在超时前给出
    `ikuai_up=0`，抓取成功、告警指向正确。
  ⇒ 调过 `scrape_timeout` 的场景（路由器本来就慢）用 `-collect-timeout` 跟着调。

### Fixed

- **固件数值形态不一致会整条采集路死掉**：`connect_num` 在
  `/monitoring/interfaces-status` 是字符串（`"42"`），在
  `/monitoring/clients-online` 是数字——固件在两个端点上的形态并不总是一致。
  原来的 `int` / `string` 字段遇到另一种形态时**整页解码失败**，该采集路直接
  死掉：客户端路的全部设备指标消失、接口路的全部接口指标消失。
  复现（mock）：clients 端点回 `"connect_num":"3"` ⇒ 解码报错
  `cannot unmarshal string into Go struct field ... of type int`，整条路没有指标。
  ⇒ 改用容错解码（数字或数字字符串都收）；无法解析的值记为「没有这个读数」，
    而不是让整页失败。

- **没上报的连接数被当成 0 发布**：`connect_num` 缺失时原来发 0——0 的含义是
  「测了，确实没有」，缺失的含义是「不知道」，两者在看板上长得一样。
  ⇒ 缺失就不发这条指标（与 WAN 质量路「字段缺失不发指标」的口径一致）。

### Changed

- **HTTP 服务的写超时与空闲超时**：此前只有 `ReadHeaderTimeout`，一个只连上
  不发请求头的客户端能一直占着连接，响应写不出去时也没有上限。现在加上
  `WriteTimeout`（30s）与 `IdleTimeout`（60s）。

- **k8s 清单的 readiness 指向 `/live` 而不是 `/ready`**：NotReady 的 Pod 会被
  移出 Service 端点，而 ServiceMonitor 只抓就绪的 Pod——路由器一挂，抓取目标
  就消失了，「路由器不可达」这条告警反而永远不响。exporter 的职责就是在路由器
  挂掉时把这件事报出来，所以 Pod 的就绪状态不应依赖路由器；路由器的健康由
  `ikuai_up` 与 `IkuaiRouterUnreachable` 负责。`/ready` 端点保留（人工排查用）。

### 测试

- 新增 6 条回归测试：固件形态容错 3 条、采集预算 1 条、配置 1 条、flexInt 解码 1 条。
- 验证口径：两种 `connect_num` 形态的旧行为已用旧字段探针复现（旧字段遇到另一种形态时整页解码失败 ⇒
  整条采集路没有任何指标）；其余几条是修复后补齐的用例，未逐条取「修前红」。
## v1.5.2

### Fixed

- **分页在「路由器重复回同一页」时打满 100 次请求**（v1.5.1 引入的回归）：v1.5.1 的
  「无进展即停」判定要求这一页是**满页**，而路由器把每页条数压到比请求值更少时
  （每页 20 条）、又忽略 `page` 参数，它永远不满足「满页」——于是遍历一路翻到
  100 页上限，每次 scrape 100 次请求（改前只要 1 次）。
  ⇒ 无进展判定改看「这一页的设备集合是否与上一页相同」，与页长无关；路由器不认
    `page` 时，第 2 页就能收手。
  ⇒ 回归测试：mock 每页回同样 20 条 + 总行数 45 ⇒ 2 次请求、采集到 20 台。

- **namespace 里的非法字符被静默改写**：Prometheus 指标名只允许
  `[a-zA-Z_:][a-zA-Z0-9_:]*`，而 client_golang 默认的 UTF-8 校验 + 下划线转义
  会把非法字符**换成一个下划线**——`-namespace ikuai-exporter` 实际暴露的是
  `ikuai_exporter_up`：与配置对不上，也与仓库自带的告警规则（`ikuai_up` 等）
  对不上，那些规则因此**永远不会响**。
  ⇒ namespace 纳入配置校验：只能是字母 / 数字 / 下划线，且不能以数字开头；
    非法值在启动时给出明确错误（退出码 2）。

- **地址里的 scheme 大小写**：scheme 按 RFC 3986 是大小写不敏感的，而此前按字面
  比较——粘进来的 `HTTPS://host` 被拼成 `https://HTTPS://host`，一个连不上的地址。
  ⇒ 现在大小写不敏感，并统一规范成小写。

### Changed

- **README 的告警表与规则文件对不上**：表里只列了 9 条（实际 16 条），而且
  `IkuaiBreakerOpen` 写的是 `ikuai_breaker_state == 1` —— 那是 v1.3.1 之前的旧
  写法：值域是 0=closed / 1=half_open / 2=open，跳闸时是 2，`== 1` 只会匹配到半开态，
  **熔断真跳闸时反而不告警**。照 README 抄的用户装上的就是这条旧规则。
  ⇒ 告警表按 `deploy/prometheus/ikuai-alerts.yaml` 逐条对齐（16 条，表达式与持续时间
    与文件一致），并标注了 `breaker_state` 的值域。

- **ServiceMonitor 少了 `release` 标签**：Prometheus Operator 的 Prometheus CR
  默认按 `release` 标签挑选 ServiceMonitor，少了这个标签配置不会被选中——
  exporter 正常跑着，Prometheus 却不知道要抓它（抓取面上一条 `ikuai_*` 都没有，
  看起来像 exporter 没起来）。
  ⇒ ServiceMonitor 补上 `release: kube-prometheus-stack`，并新增一份 ScrapeConfig CRD
    样例（同样带该标签）——两条接入路径二选一。
## v1.5.1

### Fixed

- **在线设备总数被分页截断**（`ikuai_devices_online_total` 少算）：exporter 按
  `limit=100` 逐页取 `/monitoring/clients-online`，此前把「本页不足 100 条」
  当作「已经取完」——路由器把每页条数压到比请求值更小时，第一页就结束遍历，
  后面几页的设备全丢在指标面外。
  ⇒ 现在以路由器自己报的**总行数**（`total` / `<group>_total`）为准走完；
    路由器不报总数时才退回「短页即取完」的旧规则（这条路上不多发请求）。
  ⇒ 回归测试用 mock 复现：每页只回 20 条、总行数 45 ⇒ 采集到 45（修复前 20）。

- **重复设备把整个 `/metrics` 打成 500**：同一台设备（按 MAC 判定）被报两遍时，
  两条序列的 label set 完全相同，Prometheus registry 以 gather 错误拒绝它——而
  默认处理方式让**整个** `/metrics` 返回 500，于是 exporter 的所有指标一起消失，
  Prometheus 还会认为 exporter 挂了（「采集机挂了」告警一起炸）。
  ⇒ 设备按 MAC 去重（同一台只算一次，保留后一页更新的那份），接口按 label 元组去重；
    抓取面在 gather 出错时继续输出已经取到的指标，错误进日志。
  ⇒ 回归测试：mock 回重复 MAC ⇒ gather 无错误、`/metrics` 仍是 200。
  ⇒ **该去重口径在 v1.5.4 改为 `(mac, ip_addr)`**——真机上同一个 MAC 会按两个地址
    各列一行（一个客户端两条租约），按 MAC 折叠会少算设备并丢掉其中一行的数据。

- **分页打满路由器**：路由器忽略 `page` 参数、每次都回整个集合时，遍历一路翻到
  100 页上限——每次 scrape 100 次请求、重复收集上万行。现在「这一页没有任何新
  设备」即判定为路由器没在分页，停下并记一条告警。

- **WAN 质量取到了最旧的采样点**：采样点时间戳缺失或为 0 时，按时间戳比较的选取
  逻辑永远保留数组里第一个（最旧）的采样点，于是 rtt / 抖动 / 丢包率报的是过期值；
  而新鲜度指标此时正好是 0（「未知」），看上去一切正常。
  ⇒ 时间戳不可用时按数组顺序取（这段历史是路由器滚动追加的，后一条更新）；
    有时间戳时仍按时间戳取最大。采样点缺 rtt/jitter/drop_rate 字段时仍不发指标。

- **微秒 / 纳秒级时间戳被读成「刚刚采样」**：采样时间戳的单位按量级识别
  （秒 / 毫秒 / 微秒 / 纳秒）。此前只认毫秒：微秒时间戳按毫秒换算后落在未来，
  年龄被截成 0——恰好读成「全新」，把这条指标要暴露的陈旧又藏了起来。

- **配置坏值不再静默失联**：`listen` 留空会让 `net.Listen` 落到随机端口
  （进程正常跑着，Prometheus 什么也抓不到）；`path` 留空会在注册路由时 panic，
  直接崩在启动阶段；`namespace` 留空会让所有指标名变成 `_up` 这类裸名。
  ⇒ 三者现在与其它配置问题一起汇总成一条明确的错误（退出码 2）；非法 `path` 不再 panic。
## v1.5.0

### Added

- **WAN 质量数据的新鲜度指标**：新增 `ikuai_wan_sample_age_seconds{interface}`，
  报告路由器最新那条 WAN 质量采样距今多少秒（路由器约每分钟刷新一次）。
  ⇒ **为什么需要**：`ikuai_wan_rtt_ms` 等指标取的是「最新采样点」的值。
  一旦固件停止刷新这段历史（升级后端点不再更新、WAN 口被移除），exporter 会
  **无限期重复上报同一个旧采样点**——数值看起来完全正常，而丢包率/延迟这两条
  按值判断的告警都不会响，因为陈旧的值恰好是好的。
  真机复现：用 mock 返回 600 秒前的采样点，指标面上 rtt=4.66 / drop_rate=0
  「看起来完全正常」，加了新鲜度后 age=704 秒一眼可见（正常时 43 秒）。
  ⇒ 配套告警 `IkuaiWANDataStale`（采样超过 5 分钟未更新）。
  时间戳为 0/负数（无有效时间）时 age 发 0 表示「未知」，不编造数值；
  毫秒级时间戳自动换算；路由器时钟超前时同样归 0，不产生负值。

### Changed

- **Grafana 看板补 4 个面板**（两个仓各 4 个）：采集路健康、WAN 数据新鲜度、
  采集路状态明细、WAN 数据新鲜度趋势——把 v1.4.0 的采集路自监控指标可视化，
  这样「面板空了」能立刻区分是数据异常还是采集路本身挂了。
## v1.4.0

### Added

- **采集路自监控指标**（补上一个真实盲区）：新增
  `ikuai_collect_success{lane}`、`ikuai_collect_duration_seconds{lane}`、
  `ikuai_collect_total{lane}`。lane 取值 `system`/`interfaces`/`clients`/
  `wan_quality`/`physical`。
  ⇒ **为什么需要**：v1.3.0 起每条采集路失败时只记日志、不发业务指标
  （失败隔离是刻意的设计），但这也意味着**指标面完全看不出哪条路死了**——
  「指标不见了」与「路由器真没数据」在 Prometheus 里长得一模一样。
  真机复现：用 mock 让 `/monitoring/interfaces-physical` 返回 404
  （模拟固件升级后端点下线），指标面上 `up` 仍是 1、其余四条路正常，
  物理链路的指标**全部消失**且没有任何指标说明原因；加了 lane 自监控后，
  `ikuai_collect_success{lane="physical"}=0` 一眼可见。
  ⇒ 配套两条告警：`IkuaiCollectLaneFailed`（某路连续 5 分钟失败）、
  `IkuaiCollectLaneSlow`（某路耗时持续超 10s）。

## v1.3.1

### Added

- **接口级链路指标**（v1.3.0 遗留问题的正解）：新增
  `ikuai_interface_link_state{interface}`、`ikuai_interface_ports{interface}`、
  `ikuai_interface_ports_up{interface}`。
  v1.3.0 的物理链路指标是**按内核设备口**（label `eth`）导出的，而一个逻辑
  接口可绑多个物理口（实测 `.71` 的 `lan1` 绑 `eth0,eth3,eth4`，eth0 是
  没插线的 RJ45 成员口）——于是「这个接口到底通不通」需要用户自己在
  PromQL 里写 `max by (interface)` 才知道，而写错（用 `min`、或按单口判）
  就会误报。
  ⇒ 现在 exporter 直接给出答案：**link_state = 该接口至少有一个成员口有载波**
  （bond MII 语义），**ports / ports_up** 给出成员口总数与当前通的数量，
  冗余度一眼可见。不用额外请求——`ether_info` 里每个口已带 interface 字段，
  在 collector 内聚合即可。
  真机验证：`.71` 的 lan1 = 3 口 2 通、link_state=1（正确判为健康）；
  `.31` 的 lan2 = 2 口 2 通。

- **链路冗余度告警**：`IkuaiInterfaceRedundancyLost`——聚合接口只剩一个成员口
  有载波时报警（业务未断但已无冗余），单口接口不触发。

### Fixed

- **物理链路告警对聚合口误报**：`ikuai_interface_link_up` 是**按内核设备口**
  导出的（label `eth`），而 iKuai 的一个逻辑接口可以绑多个物理口
  （固件 `/interfaces/lan-config` 的 `bandeth`）——真机上 `.71` 的 `lan1`
  同时绑了 `eth0,eth3,eth4`：`eth0` 是没插线的 RJ45 成员口（link=0），
  `eth3/eth4` 是两根 10G 光口，lan1 照常承载全部 16 个在线设备。
  原规则按单口判 `== 0` 会对这种「聚合口里的空闲成员口」持续误报。
  改为 `max by (router, interface) (ikuai_interface_link_up) == 0`——
  **任一成员口通则接口通**（与 Linux bond 的 MII 语义一致），全成员口断才告警。
  Grafana 的「物理链路」面板同步改成同一聚合口径。

- **告警规则里熔断器的值域写错了**（真机部署测试发现）：`ikuai_breaker_state`
  的值域是 **0=closed / 1=half_open / 2=open**（gobreaker 序），原规则写的
  `== 1` 只会匹配到半开态——**熔断真正跳闸时（=2）反而不告警**。
  真机上用不可达路由实测：跳闸后 `breaker_state=2`，旧规则不命中、
  新规则 `>= 1` 命中。已改为 `>= 1`。

### Added

- **告警规则补三条基于新指标的规则**：`IkuaiInterfaceLinkDown`（物理链路断开，
  LAN 口也覆盖）、`IkuaiWanPacketLoss`（丢包率 > 5%）、`IkuaiWanLatencyHigh`
  （RTT > 200ms）。其中链路断开一条已在真机上验证真实命中。

- **Grafana 看板补 6 个面板**：WAN 延迟、WAN 抖动、物理链路状态、物理链路速率，
  以及 WAN 质量历史与链路速率历史两条曲线。复用看板原有 stat/timeseries 骨架，
  21 个面板的全部 25 条 PromQL 表达式都对着线上真实 `/metrics` 校验过可求值。

## v1.3.0

### Changed

- **依赖升级**：oekit 全家桶跟进最新——bootstrap v0.7.11 → v0.7.14、
  concurrency v0.36.1 → v0.40.0、core v0.15.3 → v0.18.0、
  httpx v0.12.0 → v0.14.0、logx v0.11.0 → v0.12.1、
  metrics v0.4.0 → v0.4.3、pkg v0.48.0 → v0.57.0、
  registry v0.6.0 → v0.8.3；ikuai-api 维持 v1.3.4。
  `make check`（gofmt/vet/race）与 `GOWORK=off go build/test` 全绿。

### Added

- **WAN 质量与物理链路指标**：新增两条采集路（共五路并行，scrape 耗时仍等于最慢一路）：
  - `/monitoring/interfaces-traffic` → `ikuai_wan_rtt_ms`、`ikuai_wan_jitter_ms`、
    `ikuai_wan_drop_rate`（按 interface 标签，取一分钟历史里每个接口的最新采样点；
    采样点缺字段时不发指标而非发 0；**drop_rate 单位固件未文档化**，实测 0–100 按百分比理解）。
  - `/monitoring/interfaces-physical` → `ikuai_interface_link_up`、
    `ikuai_interface_speed_mbps`、`ikuai_interface_duplex`（按 interface+eth 标签；
    **LAN 口也覆盖**，补上了 `ikuai_interface_up` 只反映 WAN 线路检测留下的盲区）。
  - 两条新路失败只记日志、不发指标，`up` 仍只由 system 路决定；指标面用真机
    4.0.317 的 payload 做 fixture（字段名照抄），并补了失败隔离与并行回归测试。

- **Prometheus 告警规则**：新增 `deploy/prometheus/ikuai-alerts.yaml`，9 条规则，
  全部基于 exporter 自带的指标，不需要额外的 exporter 或 sidecar。
  覆盖：采集机挂掉（`up == 0`）、路由器不可达、熔断器打开、路由器重启、
  内存/CPU 水位、采集请求出错、exporter 自身内存、以及 `app_build_info`
  的 commit 变回 unknown 的回归防护。
  规则里的每个指标名与 label 名都对着线上真实 `/metrics` 校验过。

  与同项目里另一套 exporter（`miwifi_exporter`）的告警规则保持同一套结构与
  分级口径，两个仓库的规则可以互相参照。

## v1.2.2

### Fixed

- **`ikuai_interface_up` 的语义写清楚了**：这个指标反映的是 iKuai 的**线路检测**
  （`/monitoring/interfaces-status` 的 `iface_check`）结果，不是物理链路状态。
  iKuai 只对 WAN 线路做检测——真机上 `iface_check` 只有 wan1 一条，而 `iface_stream`
  还列着 LAN 接口——所以**所有 LAN 接口的 `interface_up` 恒为 0**，哪怕它正在跑流量。
  原来的指标 help 与 README 表格都写成「接口链路状态（1=正常）」，容易被当成 LAN 链路
  告警而误报。help 与 README 改为如实描述，并补一条测试把这个语义钉住。

## v1.2.1

### Fixed

- **`app_build_info` 的版本标签不再是 unknown**：branch / build_time / commit 三个
  label 此前恒为 `"unknown"`——`github.com/oekit/core/version` 的默认值就是
  unknown，而 Dockerfile 与 CI 的构建命令只带了 `-s -w`，从未用 `-X` 注入。
  后果是线上 exporter 无法从自身指标判断跑的是哪个构建。Dockerfile 新增
  APP_VERSION / GIT_COMMIT / GIT_BRANCH / BUILD_TIME 四个 build-arg，CI 在构建时
  传入真实的 sha、分支、构建时刻与版本号。

## v1.2.0

ikuai-api 跟进到 v1.3.4，oekit 升到 httpx v0.12.0 / metrics v0.4.0 /
core v0.15.3 / concurrency v0.36.1 / bootstrap v0.7.11 / logx v0.11.0 /
pkg v0.48.0，go 指令抬到 1.26.0。四个新能力：配置管线、单一 metrics registry、
传输层熔断、并行采集。

### Added

- **配置管线**（`oekit/core/config`）：新增 `-config <path>`（YAML 配置文件）与
  `IKUAI_` 前缀的环境变量。优先级恒为 **显式 flag > env > 配置文件 > 内置缺省**；
  内置缺省只有一处来源（代码里的 `default:` tag），flag 的默认值也从它渲染。
  配置文件的未知键直接拒载并报出该层合法键清单与近似拼写建议——拼错的键被静默
  忽略会让配置「看着生效、其实没生效」。缺配置时一次列全所有问题（原来只报第一个），
  退出码仍是 2。

- **传输层熔断**（`oekit/httpx`）：路由器外呼改走 httpx 的 net/http 桥接层。
  连续失败 `-breaker-failures` 次（默认 3）后熔断打开，请求立即失败，不再被挂死的
  路由器拖满 15s 采集超时；冷却 `-breaker-cooldown`（默认 30s）后半开，放一个探测
  请求。熔断的状态迁移与拒绝计数出现在 `/metrics`。

### Fixed

- **区间校验改在最终值上做**（原实现会让「基线配置文件 + env/flag 覆盖」当场失效）：
  `core/config` 的 `LoadFile` 内建 tag 接线在解码文件后立刻跑 `ValidateTags`——那一刻
  env 与显式 flag 还没参与覆写，于是文件里一个不合法的旧值（`breaker_failures: 0`
  这种很自然的占位）会让进程在启动阶段直接 exit 2，env 与 flag 都救不回来，且报错
  指向文件、把运维引到错误的方向。两个熔断字段的区间改为在 env/flag 覆写之后
  显式校验，并与其余配置问题一起汇总。

### Changed

- **`ikuai_up` 的 help 文案改为如实描述**：并行采集下 `up` 由 system 端点决定，
  该端点失败时另两路仍会照常输出（此前是整个采集提前返回），所以文案从
  「路由器是否可达」改为「system 端点是否应答」。

- **`/metrics` 改为单一 registry**（`oekit/metrics.Registry`）：exporter 指标、
  go/process collector、`app_build_info` / `app_start_time_seconds` 与传输层的请求/
  弹性指标族在同一面。此前 exporter 自建 registry，go/process 与 build info 永远
  不会出现在抓取面上。

- **三路并行采集**：`/monitoring/system`、`/monitoring/interfaces-status` 与分页的
  `/monitoring/clients-online` 并行发起，一次 scrape 的开销是三路里最慢的一路而不是
  三路之和。`up` 的语义不变（只由 system 路决定）。细节变化：system 路失败时
  其余两路仍会照常采集并输出（此前是整个采集提前返回），`up` 仍为 0；路由器整体
  不可达时三路都失败，抓取面与此前一致（只有 `up=0`）。

- **`-insecure` 的语义落点移到传输层**：`ikuaiapi.WithInsecureSkipVerify` 做的是
  `*http.Transport` 的类型断言，transport 被换掉后它静默失效；skip-verify 改由传输层
  承担，并且**无条件**装 TLS 配置——hertz 的 `WithTLSConfig` 会把拨号器换成 standard，
  缺省拨号器（netpoll）不支持 TLS，不装配置时 HTTPS 目标在 Docker（linux）里会直接
  报 `not support tls`。

### Dependencies

- `oekit/httpx` v0.12.0（新增）、`oekit/metrics` v0.4.0（新增）、
  `oekit/core` v0.15.3、`oekit/concurrency` v0.36.1、`oekit/bootstrap` v0.7.11、
  `oekit/logx` v0.11.0、`oekit/pkg` v0.48.0、`github.com/sony/gobreaker` v1.0.0
  （新增）、`prometheus/client_golang` v1.25.0。
- `ikuai-api` v1.3.3 → v1.3.4。
- go 指令 1.24.0 → 1.26.0；Docker 构建镜像 `golang:1.24-alpine` →
  `golang:1.26-alpine`。CI 走 `go-version-file: go.mod` 自动跟随。

## v1.1.5

oekit 全模块跟进到 2026-11-07 的最新一批发布，ikuai-api 跟进到 v1.3.2。

### Changed

- **oekit 全模块升级**：`bootstrap` v0.6.2 → **v0.6.15**、
  `concurrency` v0.13.0 → **v0.28.1**、`core` v0.8.0 → **v0.13.1**、
  `logx` v0.7.0 → **v0.8.6**、`pkg` v0.13.0 → **v0.37.1**。
  编译、vet 与全部单测零改动通过——本项目走到的 API 路径没有破坏性变更。
- **`ikuai-api` v1.3.0 → v1.3.2**。
  v1.3.1 引入 `pkg/httpjson.SelectRetryDelay`，把 `Retry-After` 提示钳制在
  5 分钟以内或本地指数曲线以内——此前一个 `Retry-After: 86400` 的响应头
  会让重试中的客户端 parked 一整天。这条路径正是 `/ready` 探针在路由器
  不可达时走的。
  v1.3.2 是纯架构重构（client god-object 拆分为 client/dryrun/envelope/retry，
  codegen 改 AST 重写），对外行为不变。

### Notable upstream behaviour change

- **bootstrap v0.6.11 起，关停失败不再被吞**（BREAKING）。此前 `closeAll`
  对 closer 错误只记日志后继续，错误进不了 `lifecycle.Manager` 的
  `shutdownErrs`，`Run` 只返回 `runErr`——资源关闭失败（例如 SDK 客户端
  连接未优雅断开）时**进程退出码仍是 0**，滚动发版门禁会把「带着未落盘
  数据退出」判成成功。现在关停错误会聚合并由 `Run` 上抛。
  本 exporter 的 `main.go` 早已按 `b.Run` 返回值决定退出码，因此自动受益：
  客户端关闭失败现在会让进程以非零码退出。

## v1.1.4

依赖例行跟进。**ikuai-api 无新版本**——v1.3.0 仍是最新。

### Changed

- `oekit/concurrency` v0.12.0 → **v0.13.0**。
  本 exporter 只用到 `async.GoSafeLabeled`；v0.13.0 的全部改动都在熔断器
  （熔断期流量收敛到探测级、状态可观测出口），不触及本项目走的路径。
  已逐符号比对确认 `async` 与顶层包的公开 API 无变化。

## v1.1.3

跟进 ikuai-api v1.3.0。

### Changed

- `github.com/zy84338719/ikuai-api` **v1.2.0 → v1.3.0**。
  对本 exporter 可见的改动是**重试退避抖动方向修正**：原先抖动区间是 `[0, d]`，
  一次计划等待 4 秒的退避可能 3 毫秒后就触发——路由器故障时（正是最需要退避的
  时刻）所有客户端会一起重试，形成风暴。新版改为单边向上 `[d, d×1.25]`，
  不早于指数基线，同时保持分散度。该路径正是 `/ready` 探针和每次 scrape
  在路由器不可达时走的。

- v1.3.0 同时把 oekit 依赖提到 `pkg` v0.13.0 / `logx` v0.7.0，与本项目已对齐，
  并让 SDK 内部也只保留一套 errors 包。本 exporter 无需改动即可编译——
  SDK 唯一对外的破坏性变更 `Close(ctx context.Context) error` 在 v1.1.0 时
  已经按新签名接入了。

## v1.1.2

真机部署验证时发现的两个**字段映射错误**。两者都自 v1.0.1 起就存在且从未被测出——
因为单测 fixture 抄的是代码的假设，而不是设备的真实响应。

### Fixed

- **`ikuai_memory_used_kibibytes` 恒等于 total（100% 内存被报成已用）。**
  固件在 `sysinfo.memory` 里给的是 `available`，代码读的是 `avail`；后者不存在，
  于是拿到 0，`used = total - 0 = total`。现在两种拼写都解码。
  注意固件自己的 `used` 字段是百分比字符串（`"86%"`）而非字节数，不能直接取，
  因此仍由 `total - available` 推导，并对负值做了下界保护。

- **`ikuai_version_info` 从未被输出。** 固件给的是 `verstring` / `modelname`（无下划线），
  代码写的是 `ver_string` / `model_name`，导致 `VerString` 恒为空、该指标被条件跳过，
  Grafana 的版本面板一直是空的。现在两种拼写都解码。

### Tests

- 单测 fixture 换成**真机（iKuai 4.0.313）的真实响应**，而非此前的臆测字段名——
  这正是两个 bug 能长期存活的原因。
- 新增 `TestSystemMetricFieldNames`：断言 `used == total - available`、
  `version_info` 存在，并显式检查 `used != total`。
- 新增 `TestSystemAcceptsUnderscoredAliases`：保证旧的下划线拼写同样可用，
  兼容不同固件版本。

## v1.1.1

跟进 oekit 模块升级，并修掉一个日志流不一致。

### Changed

- **oekit 依赖跟进最新版**：`concurrency` v0.5.4 → **v0.12.0**、
  `logx` v0.6.0 → **v0.7.0**、`pkg` v0.11.0 → **v0.13.0**、
  `core` v0.6.0 → **v0.8.0**（`bootstrap` v0.6.2 已是最新）。
  已验证 `core` v0.8.0 与 `bootstrap` v0.6.2 组合下优雅关停行为不变：
  逆序关闭与全 JSON 日志均正常。
- `metrics/collector.go` 中解码失败改用 `oekerrors.New`。
  `pkg` v0.12.0 起 `errors` 包补齐 `New`/`As`/`Is`/`Unwrap`，与 stdlib 同型，
  此前为绕开缺口而使用的 `fmt.Errorf` 不再必要——「同一进程只允许一套
  errors 包」的红线现在可以完整执行。

### Fixed

- **handler panic 不再污染日志流。** net/http 自行 recover 后把 panic 通过
  `Server.ErrorLog` 输出，默认走 stderr 纯文本，会插进已经统一成 JSON 的日志流里。
  现通过 `slog.NewLogLogger(logx.SlogHandler(...))` 接入 logx，panic 与 TLS
  握手错误都变成结构化事件。

## v1.1.0

升级到 ikuai-api **v1.2.0** 并按 [oekit](https://oekit.github.io) 工程契约重构。

### Fixed

- **`ikuai_devices_online_total` 少计在线设备。** `/monitoring/clients-online`
  在 v4 目录里被标为 `paged`，而 exporter 此前调用的是无分页的
  `GetMonitoringClientsOnline`——它不带任何 `limit`，只会拿到路由器默认的那一页。
  现在改用 `QueryMonitoringClientsOnline` 显式按 `limit`+`page` 逐页拉取，
  `devices_online_total` 才是真正的在线总数。ikuai-api v1.2.0 修好了分页键
  （此前 SDK 发的是路由器会静默忽略的 `page_size`），这次升级正好让分页可用。
- 首屏后不再出现「部分指标」的静默截断：在线设备列表拉取失败时，
  首屏失败不再输出 `devices_online_total`，翻页中途失败则保留已取到的页。

### Changed

- **日志改为 `logx` kv 结构化风格**（原先是 stdlib `log.Printf`）。
  `main` 中 `logx.UseSlog()` 选择 slog JSON 后端；ikuai-api 的包级 logger
  通过 `logx.Delegating` 懒解析，会自动跟随同一后端，不再各自为政。
  路由器返回的错误现在会带上 iKuai 业务码（`APIError` 自 v1.2.0 内嵌 `BizError`）。
  另将 `slog.SetDefault` 指向同一个 logx handler：`oekit/core` 的 lifecycle
  manager 为保持零依赖直接走 `slog.Default()`，而 `bootstrap` 没有暴露注入通道，
  不接管的话优雅关停阶段的日志会以 slog 默认文本格式混进 JSON 流里。
- **错误处理统一到 `oekit/pkg/errors`**，遵守「同一进程只允许一套 errors 包」的
  类型同一性红线；原 stdlib `errors.Is` 换成 `errors.In`。
- **`main.go` 改用 `oekit/bootstrap` 组合根**，信号监听、资源逆序关闭、
  后台任务收尾交给框架；监听改为先 `net.Listen` 再 `app.Ready()`，
  端口占用会在启动时直接失败，而不是进入「已就绪但没在服务」的状态。
- **新增优雅关停**（此前收到 SIGTERM 直接被杀，进行中的 scrape 会被截断）。
  关停顺序：停止对外服务 → 等待在途请求 → `client.Close(ctx)`。
  新增 `-shutdown-timeout`（默认 15s），`deployment.yaml` 配套
  `terminationGracePeriodSeconds: 30`。
- `/live`、`/healthz` 不再触碰路由器（行为不变，但明确了与 `/ready` 的分工）。
- 改用独立 `http.ServeMux`，避免 `/` 兜底路由遮蔽后续新增的探针路径。
- `http.Server` 增加 `ReadHeaderTimeout`，防止慢连接长期占用 goroutine。
- 清理 `metrics/collector.go` 中遗留的 gofmt 未格式化问题。

### Added

- 分页与响应包裹形态的回归测试：多页遍历（断言请求带 `limit` 且不带
  `page_size`）、`data` / 裸数组 / `<group>_data` 三种包裹形态、首屏失败与
  翻页中途失败的降级行为、`/ready` 的 context 超时。
- `make check`（gofmt + vet + `go test -race`），CI 同步补上
  格式检查与 `-race` 测试步骤——此前 CI 只 build + vet，不跑测试。
- CI 增加第二个 job，按镜像的方式（`GOWORK=off` + 纯 proxy 解析）构建静态
  二进制，确保「CI 过的构建」就是「发布镜像的构建」。
- `docker-compose.yml` 增加 `stop_grace_period: 30s`，并移除 Compose v2 已废弃的
  `version: "3.8"`。

### Dependencies

- `github.com/zy84338719/ikuai-api` v1.0.1 → **v1.2.0**（本地 pin 与
  Docker 镜像构建的 proxy 版本同时更新）。此前 go.sum 缺少 v1.2.0 引入的
  `oekit/*` 依赖，实际处于构建不过的状态，本次一并修复。
- 新增 `oekit/bootstrap`、`oekit/logx`、`oekit/pkg`、`oekit/concurrency`。
  bootstrap 是零重依赖编排壳，未引入 hertz——二进制仅从 11.21MB 增至 11.27MB。
- **移除 `replace github.com/zy84338719/ikuai-api => ../ikuai-api`。**
  此前同一条依赖有三条解析路径且互不一致：本地和 CI 经 replace 用工作区里的
  SDK（CI 拉的是 `main` 分支，可能领先于 tag 构建出未发布代码），Docker 构建
  却 drop 掉 replace 从 proxy 取已发布版。现在 `go.mod` 锁定已发布版本，
  本地 / CI / 镜像三者一致。本地联调改用**不入库**的 `go.work`（已加进
  `.gitignore`），既保留「改 SDK 立即生效」，又不再污染模块声明。
- **新增 `.dockerignore`。** `COPY . .` 会把本地 `go.work` 拷进构建上下文，
  而镜像里不存在 `../ikuai-api`，会导致构建失败；Dockerfile 另加
  `ENV GOWORK=off` 兜底。
- **Dockerfile 简化**：移除已无意义的 `go mod edit -dropreplace` + `go get` 步骤
  （依赖版本现在就在 `go.mod` 里）。

## v1.0.1 — 2026-08-01

Field-mapping fixes verified against a live iKuai 4.0.303 router.

### Fixed
- `/monitoring/system`: read memory from the `memory` key (was `mem`); the
  payload nests under `sysinfo`, already unwrapped.
- `/monitoring/clients-online`: peel the inner `{"data":[...]}` wrapper (was
  unmarshalling the wrapper object as a bare array, yielding zero devices).
- `/monitoring/connections` is a timeseries, not a summary — dropped.
  Connection counters (`ikuai_connections_total`, `ikuai_connections{protocol}`)
  now come from `sysinfo.stream` (a real-time point value).

Verified live: CPU (9 cores), memory, connections (tcp/udp/icmp), 11 online
devices, wan/lan interfaces with traffic.

## v1.0.0 — 2026-08-01

### Changed
- **v4-only**: dropped the v3 username/password (`/Action/login`) code path.
  The exporter now speaks a single mode — v4 REST over HTTPS with a personal
  Bearer token (`-token`). `-username`/`-password` are rejected.
- Migrated onto `ikuai-api` v1.0.1+ (v4-only SDK); the heavy `imroc/req` +
  `quic-go` transitive dependencies are gone (the SDK is now stdlib-only).
- `metrics.NewCollector` signature changed to `NewCollector(ns, router,
  client)`; every series carries a `router` label so one Prometheus job can
  distinguish many targets.
- Collapsed the old v3 session collector and v4 collector into a single v4
  collector built on `service.APIClient.Monitoring()`; responses are decoded
  from `json.RawMessage` into local structs (the SDK ships no typed models).

### Added
- `ikuai_connections_total` and `ikuai_connections{protocol}` metrics from
  `/monitoring/connections`.
- `-router-label` flag (defaults to the `-router` host).
- Health probes: `/live` (process up) and `/ready` (real router probe, 503
  when unreachable) for kubelet; `/healthz` kept as a `/live` alias.
- k8s readinessProbe now uses `/ready`.
- `metrics/collector_test.go` — first test coverage (JSON parsing, router-down
  degradation, helpers).

### Removed
- All v3 username/password deployment remnants (k8s secret/deployment,
  docker-compose).
