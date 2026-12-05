# ikuai_exporter

iKuai 路由器 Prometheus Exporter，基于 [ikuai-api](https://github.com/zy84338719/ikuai-api) 构建，**仅支持 iKuai v4**（v4 REST API + 个人令牌）。

> v3（`/Action/call` + 账号密码）已被 SDK 移除，本 exporter 不再支持。

## 认证

唯一认证方式：**v4 个人 API 令牌**。在路由器管理界面 → **系统设置 → 个人令牌** 生成后，用 `-token` 传入。

所有指标都带 `router` 标签（值来自 `-router-label`，默认取 `-router` 的 host），便于单实例区分多台路由器。

## 配置

优先级：**显式 flag > 环境变量 > 配置文件 > 内置缺省**。内置缺省只有一处来源（代码里的 `default:` 标签），
flag 的默认值也从它渲染——两处缺省不会各自漂移。

| 层 | 载体 | 说明 |
|----|------|------|
| 1 | 显式 flag | 命令行里**写了**才算（只有被设置过的 flag 才覆盖其它层） |
| 2 | 环境变量 | `IKUAI_` 前缀，见下表 |
| 3 | 配置文件 | `-config /etc/ikuai/config.yaml`，YAML |
| 4 | 内置缺省 | 代码里的 `default:` 标签 |

### 环境变量

| 变量 | 对应 flag | 说明 |
|------|-----------|------|
| `IKUAI_ROUTER` | `-router` | 路由器地址（自动转 HTTPS） |
| `IKUAI_TOKEN` | `-token` | 个人 API 令牌（必填） |
| `IKUAI_USERNAME` | `-username` | 已废弃（v4-only SDK 不支持账号密码登录） |
| `IKUAI_PASSWORD` | `-password` | 已废弃（同上） |
| `IKUAI_ROUTER_LABEL` | `-router-label` | 指标的 `router` 标签值 |
| `IKUAI_LISTEN` | `-listen` | 监听地址 |
| `IKUAI_METRICS_PATH` | `-path` | Metrics 路径 |
| `IKUAI_NAMESPACE` | `-namespace` | 指标前缀 |
| `IKUAI_SHUTDOWN_TIMEOUT` | `-shutdown-timeout` | 优雅关停窗口 |
| `IKUAI_INSECURE` | `-insecure` | 跳过 TLS 证书验证 |
| `IKUAI_BREAKER_FAILURES` | `-breaker-failures` | 连续失败多少次触发熔断 |
| `IKUAI_BREAKER_COOLDOWN` | `-breaker-cooldown` | 熔断冷却时长 |
| `IKUAI_COLLECT_TIMEOUT` | `-collect-timeout` | 单次 scrape 的采集预算（默认 9s，须短于 Prometheus 的 `scrape_timeout`） |

环境变量要**非空**才生效：`IKUAI_INSECURE=false` 这类显式零值有效，空串视同未设置。

### 配置文件

```yaml
# /etc/ikuai/config.yaml
router: https://10.10.30.254
token: <your-api-token>
router_label: office
listen: ":9100"
breaker_failures: 3
breaker_cooldown: 30s
```

```bash
ikuai_exporter -config /etc/ikuai/config.yaml
```

配置文件的键就是上面的 YAML 键；**未知键直接拒载**，并报出该层的合法键清单与近似拼写建议——
拼错的键被静默忽略会让配置「看着生效、其实没生效」。文件里没写的键回落到环境变量 → 内置缺省。

区间校验（如熔断阈值、冷却时长）发生在**最终值**上——即 env 与显式 flag 覆写之后。
所以基线文件里写 `breaker_failures: 0`（占位）再由 env 给 `IKUAI_BREAKER_FAILURES=5`
覆盖是可行的；没有覆盖时它才会作为一条问题被列出来。

`-config` 的路径**只认命令行**（不读环境变量）——「找配置文件」这一步本身不该再依赖环境。

缺配置时（没令牌等）与非法值（越界等）一次列全所有问题，退出码 2。

其中三项有硬性要求，因为它们坏了不会报错、只会让抓取面静默失联：

| 配置 | 要求 | 填错的后果 |
|------|------|-----------|
| `-listen` | 非空 | 留空会让 `net.Listen` 落到**随机端口**——进程跑得好好的，Prometheus 什么也抓不到 |
| `-path` | 非空且以 `/` 开头 | 留空会在注册路由时 **panic**，直接崩在启动阶段 |
| `-namespace` | 非空，且只能是字母 / 数字 / 下划线（不能以数字开头） | 留空会让所有指标名变成 `_up` 这类裸名；**带了非法字符不会报错，而是被静默改写成下划线**——`-namespace ikuai-exporter` 实际暴露的是 `ikuai_exporter_up`，与配置对不上，仓库自带的告警规则因此全部失配 |

---

## 支持的 Metrics

所有指标均含 `router` 标签（下表省略）。

| Metric | 类型 | 说明 |
|--------|------|------|
| `ikuai_up` | Gauge | system 端点（`/monitoring/system`）是否应答（1=正常，0=失败） |
| `ikuai_uptime_seconds` | Gauge | 路由器运行时长（秒） |
| `ikuai_version_info{version,arch,ver_string,model_name}` | Gauge | 固件版本信息 |
| `ikuai_cpu_usage_ratio{core}` | Gauge | 各核 CPU 使用率（0–1） |
| `ikuai_cpu_temperature_celsius` | Gauge | CPU 温度（°C） |
| `ikuai_memory_total_kibibytes` | Gauge | 总内存（KiB） |
| `ikuai_memory_used_kibibytes` | Gauge | 已用内存（KiB） |
| `ikuai_memory_cached_kibibytes` | Gauge | 缓存内存（KiB） |
| `ikuai_memory_buffers_kibibytes` | Gauge | 缓冲内存（KiB） |
| `ikuai_online_users_total` | Gauge | 在线用户总数 |
| `ikuai_connections_total` | Gauge | 活跃连接总数 |
| `ikuai_connections{protocol}` | Gauge | 按协议/状态的连接数（tcp/udp/icmp） |
| `ikuai_interface_up{interface,ip_addr,comment}` | Gauge | iKuai **线路检测**结果（1=检测成功）。只有 WAN 线路参与检测，**LAN 接口恒为 0**——这个 0 表示「没有成功的线路检测」，无法区分「未参与检测」与「检测失败」，**不能用来判断 LAN 链路状态**（判断物理链路请用 `ikuai_interface_link_up`） |
| `ikuai_interface_upload_bytes_total{interface,ip_addr,comment}` | Counter | 接口累计上传字节数 |
| `ikuai_interface_download_bytes_total{interface,ip_addr,comment}` | Counter | 接口累计下载字节数 |
| `ikuai_interface_upload_speed_bytes{interface,ip_addr,comment}` | Gauge | 接口实时上传速率（bytes/s） |
| `ikuai_interface_download_speed_bytes{interface,ip_addr,comment}` | Gauge | 接口实时下载速率（bytes/s） |
| `ikuai_interface_connections{interface,ip_addr,comment}` | Gauge | 接口活跃连接数 |
| `ikuai_interface_link_up{interface,eth}` | Gauge | **物理链路状态**（1=载波在），**按内核设备口导出**。来自 `/monitoring/interfaces-physical`，LAN 口也覆盖——与 `ikuai_interface_up`（线路检测）语义不同。`eth` 为内核设备名（eth0…vnet），vnet 的 `interface` 标签原样透传固件给的 `"Null"`。⚠️ **一个逻辑接口可绑多个物理口**（固件的 `bandeth`），实测 `lan1` 同时绑 `eth0,eth3,eth4`——未插线的成员口会是 0，但该接口照常承载流量。**接口级判断请用 `ikuai_interface_link_state`** |
| `ikuai_interface_speed_mbps{interface,eth}` | Gauge | 物理链路协商速率（Mbit/s；链路 down 时为 0）。同样按物理口导出，聚合口请用 `max by (router, interface)` |
| `ikuai_interface_duplex{interface,eth}` | Gauge | 双工模式（1=全双工，固件原样导出） |
| `ikuai_interface_link_state{interface}` | Gauge | **接口级**链路状态（1=该接口至少有一个物理口有载波）。物理口指标 `ikuai_interface_link_up` 是按 `eth` 逐口导出的，而一个逻辑接口可绑多个物理口（实测 `lan1` 绑 `eth0,eth3,eth4`，未插线的成员口会是 0）——判断接口是否可用**直接用这个指标**，不必在 PromQL 里自己聚合 |
| `ikuai_interface_ports{interface}` | Gauge | 该接口绑定的物理口总数（聚合口的成员口个数） |
| `ikuai_interface_ports_up{interface}` | Gauge | 该接口当前有载波的物理口数。与 `ikuai_interface_ports` 一起看即可判断冗余度 |
| `ikuai_wan_rtt_ms{interface}` | Gauge | WAN 最新 RTT（毫秒）。来自 `/monitoring/interfaces-traffic` 的一分钟历史，只取每个接口**最新一个采样点**（Prometheus 自己存历史） |
| `ikuai_wan_jitter_ms{interface}` | Gauge | WAN 最新抖动（毫秒），同上 |
| `ikuai_wan_drop_rate{interface}` | Gauge | WAN 最新丢包率。**固件未文档化单位**，实测取值 0–100 按百分比理解；采样点缺该字段时**不发指标**（而非发 0） |
| `ikuai_collect_success{lane}` | Gauge | **采集路自监控**：1=该采集路本次成功，0=失败。lane 取值 `system`/`interfaces`/`clients`/`wan_quality`/`physical`。某条路失败时它负责的业务指标会**整体消失**——没有这个指标，「指标不见了」与「路由器真没数据」在监控里长得一模一样 |
| `ikuai_collect_duration_seconds{lane}` | Gauge | 该采集路本次耗时（秒）。五条路并行，所以各自的耗时都接近整个 scrape 的耗时 |
| `ikuai_collect_total{lane}` | Counter | 该采集路自进程启动以来的尝试次数 |
| `ikuai_wan_sample_age_seconds{interface}` | Gauge | **数据新鲜度**：路由器最新那条 WAN 质量采样距今多少秒。路由器约每分钟刷新一次这段历史，健康值 0–60 秒。⚠️ 没有它，固件停止刷新这段历史时 exporter 会**无限期重复上报同一个旧采样点**——rtt/丢包率看起来完全正常，而按值判断的告警永远不会响 |
| `ikuai_devices_online_total` | Gauge | 在线 LAN 设备总数。走的是**分页全量**：按路由器自己报的总行数走完（路由器把每页条数压到比请求的 `limit` 更小时，短页不等于取完），同一台设备（按 MAC 判定）只算一次 |
| `ikuai_device_info{mac,hostname,ip_addr,interface,comment}` | Gauge | 设备信息（值恒为 1） |
| `ikuai_device_upload_bytes_total{mac,ip_addr}` | Counter | 设备累计上传字节数 |
| `ikuai_device_download_bytes_total{mac,ip_addr}` | Counter | 设备累计下载字节数 |
| `ikuai_device_upload_speed_bytes{mac,ip_addr}` | Gauge | 设备实时上传速率（bytes/s） |
| `ikuai_device_download_speed_bytes{mac,ip_addr}` | Gauge | 设备实时下载速率（bytes/s） |
| `ikuai_device_connections{mac,ip_addr}` | Gauge | 设备活跃连接数 |

### 抓取面的健壮性

- **一条坏序列不会掀掉整个抓取面**：Prometheus registry 遇到重复的 label set 会报
  gather 错误，默认处理方式是把**整个** `/metrics` 变成 500——于是一台路由器把同一台
  设备报了两遍，就能让 exporter 的所有指标一起消失、Prometheus 还会认为 exporter 挂了。
  现在 exporter 先去重（设备按设备指标真正用的标签对 `(mac, ip_addr)`、接口按 label
  元组），并且抓取面在 gather 出错时继续输出已经取到的指标（错误进日志，不进响应体）。
  ⇒ 设备按 `(mac, ip_addr)` 而不是按 MAC：路由器把**同一个 MAC 按两个地址各列一行**
    （一个客户端两条租约）时，那是两条不同的序列，都要保留——按 MAC 折叠会少算设备、
    还会丢掉其中一行的流量指标；只有 `(mac, ip_addr)` 完全相同（同一序列被列了两遍）
    才折叠。
- **分页不会打满路由器**：路由器忽略 `page` 参数、每次都回整个集合时，遍历会在
  「这一页没有任何新设备」处停下，而不是一路翻到 100 页的上限（每次 scrape 100 次请求）。

## 熔断与弹性指标

路由器外呼走 `oekit/httpx` 的传输层，熔断挂在传输层上：

- 连续失败 `-breaker-failures` 次（默认 3）后熔断打开，后续请求**立即失败**
  （`ErrCircuitOpen`），不再等路由器的超时——scrape 因此不会被挂死的路由器拖满 9s
  采集超时，`ikuai_up` 快速变 0。
- 熔断打开 `-breaker-cooldown`（默认 30s）后半开，只放一个探测请求；探测成功即回到
  闭态。中间成功一次会清零连续失败计数，不会误跳闸。
- 5xx 计入熔断失败统计（但不外抛），4xx 不算失败。
- 熔断打开后 ikuai-api 自带的重试引擎仍会退避重试（httpx 侧不重复开重试），实测
  一次 scrape 在 0.7s 量级失败——远小于 9s 采集超时。

传输层同时暴露这些指标（`<ns>` 与 `-namespace` 一致）：

| Metric | 类型 | 说明 |
|--------|------|------|
| `<ns>_requests_total{service,target,method,status_code}` | Counter | 外呼请求数 |
| `<ns>_request_duration_seconds{service,target,method}` | Histogram | 外呼时延 |
| `<ns>_requests_in_flight{service,target,method}` | Gauge | 在途请求数 |
| `<ns>_breaker_state{service,kind}` | Gauge | 熔断状态（0=closed / 1=half_open / 2=open） |
| `<ns>_breaker_transitions_total{service,kind,from,to}` | Counter | 熔断状态迁移次数 |
| `<ns>_breaker_rejected_total{service,kind}` | Counter | 熔断拒绝次数 |

`/metrics` 只有一个 registry：exporter 自己的指标、go/process collector、
`app_build_info` / `app_start_time_seconds` 与上表的传输层指标都在同一面。

---
## 参数说明

| 参数 | 默认值 | 说明 |
|------|--------|------|
| `-router` | `https://192.168.1.1` | 路由器地址（自动转 HTTPS） |
| `-token` | `""` | **必填**，个人 API 令牌 |
| `-router-label` | `""` | 指标的 `router` 标签值（默认取 `-router` 的 host） |
| `-listen` | `:9100` | Exporter 监听地址 |
| `-path` | `/metrics` | Metrics 路径 |
| `-namespace` | `ikuai` | Prometheus 指标前缀 |
| `-shutdown-timeout` | `15s` | SIGINT/SIGTERM 时等待在途 scrape 的优雅关停窗口 |
| `-insecure` | `true` | 跳过 TLS 证书验证（由传输层承担，见「熔断与弹性指标」） |
| `-breaker-failures` | `3` | 连续失败多少次触发熔断 |
| `-breaker-cooldown` | `30s` | 熔断冷却时长（到期后半开，放一个探测请求） |
| `-collect-timeout` | `9s` | 单次 scrape 的采集预算。**必须短于 Prometheus 的 `scrape_timeout`**（默认 10s）：路由器挂死时要赶在超时前给出 `ikuai_up=0`，而不是让抓取在客户端侧超时——那会被读成「采集机挂了」，把排查引到错的机器上 |
| `-config` | `""` | YAML 配置文件路径（只认命令行） |

### HTTP 端点

| 路径 | 说明 |
|------|------|
| `/metrics` | Prometheus 指标 |
| `/live`、`/healthz` | 存活探针（进程在跑即 200，不触碰路由器） |
| `/ready` | 就绪探针（**真实探测路由器**，不可达返回 503） |

> 仓库自带的 k8s 清单把 readiness 指向 `/live` 而不是 `/ready`：
> NotReady 的 Pod 会被移出 Service 端点，而 ServiceMonitor 只抓就绪的 Pod——
> 路由器一挂，抓取目标就消失了，「路由器不可达」这条告警反而永远不响。
> 路由器的健康状态由指标 `ikuai_up` 与 `IkuaiRouterUnreachable` 负责；
> `/ready` 仍然保留给人工排查与需要据此摘掉 Pod 的场景。

进程收到 `SIGINT`/`SIGTERM` 时按 `bootstrap` 生命周期编排优雅关停：先停止对外服务并等待在途
scrape 结束，再关闭 ikuai-api 客户端，最后退出。Kubernetes 侧已配置
`terminationGracePeriodSeconds: 30`。

---

## 快速开始

### 二进制

```bash
./ikuai_exporter \
  -router http://10.10.30.254 \
  -token <your-api-token> \
  -router-label office
```

访问 `http://localhost:9100/metrics` 查看指标。

---

### Docker

```bash
docker run -d \
  --name ikuai-exporter \
  -p 9100:9100 \
  ghcr.io/zy84338719/ikuai_exporter:latest \
  -router http://10.10.30.254 \
  -token <your-api-token> \
  -router-label office
```

---

### Docker Compose

`deploy/docker-compose.yml` 提供了模板，按需取消注释：

```bash
vi deploy/docker-compose.yml    # 填写路由器地址和凭证
docker compose -f deploy/docker-compose.yml up -d
```

**监控多台路由器**：每台路由器启动一个实例，监听不同端口，各自用 `-router-label` 区分：

```bash
# 实例 1（端口 9100，router-label=office）
# 实例 2（端口 9101，router-label=home）
docker compose -f deploy/docker-compose.yml up -d
```

---

### Kubernetes

```bash
# 1. 创建 namespace（若已存在可跳过）
kubectl create namespace monitoring

# 2. 选择认证模式并填写凭证
vi deploy/k8s/secret.yaml
kubectl apply -f deploy/k8s/secret.yaml

# 3. 部署 Exporter（默认 v4 令牌模式，可在 deployment.yaml 中切换）
kubectl apply -f deploy/k8s/deployment.yaml

# 4. 若使用 kube-prometheus-stack，接入自动发现（二选一）
kubectl apply -f deploy/k8s/servicemonitor.yaml   # ServiceMonitor
# kubectl apply -f deploy/k8s/scrapeconfig.yaml  # ScrapeConfig CRD
```

`deploy/k8s/deployment.yaml` 中包含两种模式的注释配置，切换方式见文件内说明。

> ⚠️ **两份清单都带 `release: kube-prometheus-stack` 标签，不能删**：Prometheus
> Operator 的 Prometheus CR 默认按 `release` 标签挑选 ServiceMonitor /
> ScrapeConfig。少了这个标签，配置不会被选中——exporter 正常跑着，
> Prometheus 却不知道要抓它（抓取面上一条 `ikuai_*` 都没有，看起来像 exporter 没起来）。
> 你的 release 名不是这个，就改成实际名字。

---

### Prometheus 手动配置

不使用 ServiceMonitor 时，在 `prometheus.yml` 添加：

```yaml
scrape_configs:
  - job_name: ikuai
    static_configs:
      - targets:
          - ikuai-exporter:9100   # office
          - ikuai-exporter:9101   # home
```

### 告警规则

仓库里带了一份可直接用的规则：[`deploy/prometheus/ikuai-alerts.yaml`](deploy/prometheus/ikuai-alerts.yaml)。

```yaml
# /etc/prometheus/prometheus.yml
rule_files:
  - /etc/prometheus/rules/ikuai-alerts.yaml
```

| 告警 | 触发条件 | 级别 | 含义 |
|---|---|---|---|
| `IkuaiExporterDown` | `up{job=~"ikuai.*"} == 0 持续 3m` | critical | **采集机本身挂了**（最该有却常常缺的一条） |
| `IkuaiRouterUnreachable` | `ikuai_up == 0 持续 5m` | critical | 路由器不可达 |
| `IkuaiBreakerOpen` | `ikuai_breaker_state >= 1 持续 5m` | critical | 熔断器打开，指标停在上一份成功数据上。⚠️ 值域是 **0=closed / 1=half_open / 2=open**，跳闸时是 2 —— 写成 `== 1` 只会匹配到半开态，真跳闸反而不告警 |
| `IkuaiRouterRestarted` | `delta(ikuai_uptime_seconds[10m]) < 0` | info | 路由器重启过（固件升级 / 掉电） |
| `IkuaiHighMemory` | `ikuai_memory_used_kibibytes / ikuai_memory_total_kibibytes > 0.9 持续 10m` | warning | 内存吃满 |
| `IkuaiHighCpu` | `max by (router) (ikuai_cpu_usage_ratio) > 0.9 持续 15m` | warning | 转发压力或异常流量 |
| `IkuaiRequestErrors` | `increase(ikuai_requests_total{status_code!="200"}[15m]) > 0` | warning | 采集请求开始出错 |
| `IkuaiExporterMemoryHigh` | `process_resident_memory_bytes > 209715200 持续 15m` | warning | exporter 在漏内存 |
| `IkuaiCollectLaneFailed` | `ikuai_collect_success == 0 持续 5m` | warning | **某条采集路持续失败**——该路负责的指标整体消失，看板上是「面板空了」而不是报错 |
| `IkuaiCollectLaneSlow` | `ikuai_collect_duration_seconds > 10 持续 10m` | info | 采集路变慢（指标仍在更新，但抓取可能被 Prometheus 判超时） |
| `IkuaiWANDataStale` | `ikuai_wan_sample_age_seconds > 300 持续 5m` | warning | **WAN 质量数据陈旧**——固件停止刷新那段历史时，rtt/丢包率仍是旧值且看着正常 |
| `IkuaiInterfaceLinkDown` | `ikuai_interface_link_state == 0 持续 5m` | warning | 接口的**所有**物理口都没载波（接口级判断，不是单口） |
| `IkuaiInterfaceRedundancyLost` | `ikuai_interface_ports > 1 and ikuai_interface_ports_up == 1 持续 15m` | info | 聚合接口只剩一个成员口有载波——业务还没断，但已无冗余 |
| `IkuaiWanPacketLoss` | `ikuai_wan_drop_rate > 5 持续 10m` | warning | WAN 丢包率偏高（固件未文档化单位，实测按百分比理解） |
| `IkuaiWanLatencyHigh` | `ikuai_wan_rtt_ms > 200 持续 10m` | warning | WAN 延迟偏高 |
| `IkuaiBuildInfoUnknown` | `app_build_info{commit="unknown"} == 1 持续 10m` | warning | 构建信息缺失（防 v1.2.1 那类回归） |

> `ikuai_uptime_seconds` 是**路由器**的 uptime，跨 exporter 容器重启不归零，
> 所以它的下跌只可能来自路由器自己重启。

---

## 本地开发

```bash
# 构建
make build

# 本地门禁（gofmt + vet + race 测试，与 CI 一致）
make check

# 运行
./bin/ikuai_exporter -router http://10.10.30.254 -token <token> -router-label office
```

### 本地联调 SDK

`go.mod` 现在锁定 ikuai-api 的**已发布版本**，且不再带 `replace`——本地、CI 和镜像构建看到的依赖因此一致（此前 `replace ../ikuai-api` 会让本地和 CI 构建到未发布的 `main`，而 Docker 构建却从 proxy 取已发布版）。

仓库根目录有一个**不入库**的 `go.work`（见 `.gitignore`），它把同级的 `../ikuai-api` 接进工作区：改 SDK 后 exporter 立即生效，而 `go.mod` 依旧锁定发布版。

```bash
# 确认当前解析到哪个版本
go list -m github.com/zy84338719/ikuai-api   # 有 go.work 时显示本地路径

# 临时验证「纯发布版」行为（等价于 CI / 镜像构建）
GOWORK=off go test ./...
```

若 `go.work` 丢失，重建即可：

```bash
printf 'go 1.26.0\n\nuse (\n\t.\n\t../ikuai-api\n)\n' > go.work
```

### 真机回放夹具

`metrics/testdata/real_*.json` 是从**真机**（iKuai v4 固件）的 `/monitoring/*`
响应里摘出来的离线夹具：字段名、类型、嵌套与条数照抄真机，数值原样保留，只有
标识符（MAC / 主机名 / IP / 设备 ID / 备注）换成合成值。

为什么要有它们：手写夹具只覆盖「我们以为固件长什么样」。真机上同一个
`connect_num` 在两个端点里是**两种形态**——clients 是数字、interfaces 是数字
字符串，还有 5 个接口直接报 `"--"`（没报）；`total` 随页给出；固件**忽略
`limit`**。这些只有真机 payload 才看得出来。

```bash
# 从真机原始响应重新生成（原始响应含真实 MAC / 主机名 / IP，只放在仓库外）
python3 scripts/build_real_fixtures.py --raw-dir /tmp/real --out-dir metrics/testdata
```

合成值与真机一样**保持唯一性**（19 台设备 = 19 个不同 MAC）：设备指标是按
`(mac, ip_addr)` 去重的，标识符一旦塌缩成同一个常量，19 台会被读成 1 台——夹具
反而讲出与真机相反的故事。脚本自带断言（唯一性 + 无残留真实标识符），不过就中止。

原始响应**不要入库**。

### 工程规范

本项目遵循 [oekit](https://oekit.github.io) 的工程契约：

- **日志**统一走 `logx` 门面（kv 结构化风格），`main` 中 `logx.UseSlog()` 选择 slog JSON 后端。
  内嵌的 ikuai-api 通过 `logx.Delegating` 懒解析，会自动跟随同一后端。
- **错误**统一用 `oekit/pkg/errors` 包装，保留错误链以便 `AsBizError` 提取 iKuai 业务码。
- **生命周期**由 `oekit/bootstrap` 编排（信号监听、资源逆序关闭、优雅关停）。
- **配置**由 `oekit/core/config` 装配（`default:`/`env:` tag、严格模式、汇总报错）。
- **传输层**用 `oekit/httpx`（熔断、请求指标、TLS 策略单源）。
- **指标**统一注册到 `oekit/metrics.Registry`，`/metrics` 只 gather 这一个。
- **并发**使用 `oekit/concurrency/async` 的 GoSafe 系列，不写裸 `go func`。

> 依赖版本一律由 `go.mod` 锁定为已发布的 ikuai-api；本地联调用不入库的 `go.work`，
> 不再通过 `replace` 污染模块声明。

## 许可证

MIT
