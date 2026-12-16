# console 机队控制台技术规格说明书 (console_SPEC)

> **文档定位**:本文档是 console 机队控制台的**功能规格**,描述 MVP(最小可行闭环)做什么、不做什么;架构与实现设计见 [console_DESIGN.md](console_DESIGN.md)。
>
> **界面设计**:Web UI 视觉与交互规范见 [console_UI.md](console_UI.md)——深色企业级监控风格,原生 JS + vendored uPlot,无前端构建步骤。
>
> **对应代码**:`features/console/`(Go package main,独立二进制 `catmonitor-console`,与主项目同一 Go module,形态对齐 `features/web` / `features/dfee`)。
>
> **只读消费**:console 是 daemon snapshot 的**远端只读消费者**——web/dfee 读本机快照文件,console 经 HTTP 拉取多台节点的快照。console 不采集、不评估、不向节点写入任何数据。
>
> **零新依赖**:仅 Go 标准库 + `gopkg.in/yaml.v3`,CATMonitor 保持"仅 yaml.v3"外部依赖。

---

## 1. 概述

### 1.1 目标

在一台通算服务器上部署 `catmonitor-console`,汇总多台部署了 CATMonitor daemon 的服务器的健康状态,提供机队级的监控与可视化:

1. **节点总览** —— 一屏看清全部节点的健康分、等级与在线状态;
2. **节点详情** —— 下钻查看单节点健康扣分明细、采集器状态与系统规格;
3. **离线检测** —— 节点失联/数据过期时明确标记,保留最后一份快照;
4. **基础告警** —— 节点离线/健康分跌入 Critical 时产生事件(转变触发,不重复),留痕并可选推送;
5. **事件查询** —— 近期告警事件可经 API 查询。

### 1.2 核心原则

1. **拉模式** —— console 周期性 GET 各节点快照;节点侧仅新增只读端点,不主动外连。
2. **只读** —— console 对节点只有 GET;对节点的任何写操作(未来 faultsub 订阅注册)均为后续阶段且 opt-in。
3. **优雅降级** —— 节点不可达时标记 offline 并展示最后已知状态;单节点故障不影响其他节点的轮询与展示。
4. **零新依赖** —— 标准库 `net/http` + `yaml.v3`;前端 `//go:embed` 内嵌,无构建步骤。
5. **静态节点表** —— MVP 节点清单来自配置文件,不做自动发现/注册。

### 1.3 术语

| 术语 | 含义 |
|------|------|
| 机队 (fleet) | console 汇总的全部受管节点集合 |
| 节点 (node) | 一台运行 catmonitor daemon 的服务器 |
| 快照 (snapshot) | daemon 生产的 `snapshot.json`(全局)/ `snapshot_<comp>.json`(部件) |
| 新鲜度 (staleness) | console 最近一次成功拉取某节点数据距今的时长 |

---

## 2. MVP 功能范围与验收标准

### 2.1 节点总览

**功能**:卡片墙/表格展示全部配置节点,每节点显示:名称、标签(cluster/room/rack 等自由键值)、健康分(0-100)、等级(Excellent/Good/Warning/Critical)、server_type、在线状态(online/offline/unknown)、数据新鲜度。支持按健康分/名称排序。页面周期自动刷新。

**验收**:
- 配置 N 个节点(含 1 个不可达地址)启动 console,总览页展示 N 张卡片,不可达节点在 `offline_after` 后标记 offline 并保留最后已知健康分(带"数据过期"标记);
- 拉取成功的节点在数秒内(一个轮询周期内)展示真实健康分与等级。

### 2.2 节点详情

**功能**:点击节点进入详情页,展示:
- 最新健康评估:总分、等级、server_type、**逐部件扣分明细**(规则名+扣分值)——数据直接来自节点 `snapshot.json` 的 `health` 字段,console 不二次计算;
- 采集器列表(名称/部件/优先级/interval/enabled);
- 系统规格 system_specs(设备型号、OS 等);
- 部件指标按需加载(详情页向 console 请求,console 透传拉取节点 `snapshot_<comp>.json`)。

**验收**:
- 节点在线时,详情页各区块数据与该节点 `catmonitor-web` 本地展示一致(同一数据源);
- 节点 offline 时,详情页展示最后已知全局快照,部件指标按需加载区显示"节点离线"。

### 2.3 离线与新鲜度

**功能**:
- 轮询失败(连接拒绝/超时/非 2xx)累计达阈值,或距最近成功拉取超过 `offline_after` → 节点状态转为 offline;
- 恢复成功拉取 → 转回 online;
- 状态判定一律使用 **console 本地时钟**(最近成功拉取时刻),节点快照时间戳仅作展示(避免节点与 console 时钟偏差影响判定)。

**验收**:人为停掉某节点 daemon,console 在 `offline_after` 内将其标记 offline 并产生一次 `node_offline` 事件;重启 daemon 后转回 online 并产生一次 `node_back_online` 事件。

### 2.4 基础告警(转变触发)

**功能**:两类告警,均只在**状态转变**时触发一次,持续状态不重复:
- `node_offline` / `node_back_online`(在线状态转变);
- `node_critical` / `node_recovered`(总分跌破/回升越过 `health_threshold`,默认 60,即 Grade Critical 边界;`node_critical` 附扣分最重的部件 top 明细)。

**事件留痕**:全部事件追加写入 `<data_dir>/events.jsonl`(每行一个 JSON 事件);内存保留近 500 条环形缓冲供 API 查询。
**可选推送**:配置 `notify.webhook_url` 时,事件异步 POST(超时 5s、失败重试 1 次,姿态对齐 faultsub webhook)。

**验收**:健康分从 80 跌到 55 再回升到 80,依次产生 `node_critical`、`node_recovered` 各一次,events.jsonl 可查到两条记录。

### 2.5 事件查询 API

`GET /api/v1/events?n=100` 返回近期事件(倒序);`n` 上限 500。

---

## 3. 数据来源与协议

### 3.1 节点侧新增(唯一改动)

daemon exporter(`:19320`)新增两个**只读**路由,直接回传 snapshot 文件内容:

| 路由 | 返回 | 语义 |
|------|------|------|
| `GET /snapshot` | `snapshot.json`(GlobalSnapshot) | 健康分/等级/扣分明细、collectors、intervals、system_specs |
| `GET /snapshot/{component}` | `snapshot_<comp>.json`(CompSnapshot) | 该部件最新指标、历史环、specs |

- 快照由 daemon 经 `WriteJSONAtomic` 原子写入,console 读到的永远是完整文件;
- `snapshot.enabled=false` 时路由不注册(404),daemon 其余行为不变;
- 修改范围:exporter 挂载函数 + daemon main.go 传参,**不触碰采集管道**。

### 3.2 console 侧拉取

- 轮询周期默认 15s(可 per-node 覆盖),HTTP 超时 5s,worker pool 并发上限 16;
- 线格式即 snapshot JSON 本体:console 用 `features/snapshot` 的既有类型反序列化,**宽容未知字段**(节点与 console 可独立升级,前向兼容)。

### 3.3 端口规划

| 组件 | 端口 |
|------|------|
| catmonitor-console | `:19324`(占用自动 +1,同 web 的 listenWithFallback) |

沿用 1932x 序列(19320 exporter / 19321 faultsub / 19322 web / 19323 dfee / **19324 console**)。

---

## 4. 非目标(明确不做)

| 不做 | 理由/归属 |
|------|----------|
| 时序库/长期历史存储 | 交给 Prometheus 生态(Phase 1 提供 fleet 级 `/metrics` 出口) |
| 自建 OTel/OTLP 采集链路 | OTel 生态兼容经部署层获得(部署 otelcol 抓 `/metrics` 转 OTLP 即可对接 OTel 原生后端);CATMonitor 保持"仅 yaml.v3"零依赖 |
| 节点自动注册/发现 | Phase 2(token 自注册 + 心跳,与拉模式共存) |
| 认证/RBAC | 内网部署假设,同 web/dfee 现状;文档警告不得暴露公网 |
| 故障事件接入 | Phase 1(console 注册为节点 faultsub webhook 订阅者) |
| 跨节点智能分析(同侪对比/事件关联) | Phase 3(依赖数据积累) |
| 向节点的任何写操作 | console 保持只读姿态;动作留给人与外部系统 |
| console 高可用/多实例 | 单进程 + 配置文件,重启无损(状态可由节点重建) |

---

## 5. 配置示例(configs/console.yaml)

```yaml
# catmonitor-console 配置
listen: ":19324"                        # 监听地址(端口占用自动 +1)

poll:
  interval: 15s                         # 每节点默认轮询周期
  timeout: 5s                           # 单次拉取 HTTP 超时
  offline_after: 45s                    # 超此时长未成功拉取 → offline
  max_concurrency: 16                   # worker pool 上限

data_dir: /var/lib/catmonitor-console   # 事件 JSONL 目录

alert:
  health_threshold: 60                  # 低于此分触发 node_critical

notify:
  webhook_url: ""                       # 可选:告警事件 POST 到此 URL

nodes:                                  # 静态节点表
  - name: train-node-01
    addr: "10.0.0.11:19320"             # 节点 daemon exporter 地址
    interval: 15s                       # 可选:覆盖默认轮询周期
    labels:
      cluster: train-a
      room: "A1-03"
  - name: infer-node-07
    addr: "10.0.0.12:19320"
    labels:
      cluster: infer-b
```

**命令行**:`catmonitor-console -config <path>`(默认搜索 `./console.yaml`,再退 `/etc/catmonitor/console.yaml`)。其余 flag 对齐 web:`-addr` 覆盖配置中的 listen。

---

## 6. 演进路线(MVP 之外)

| 阶段 | 主题 | 内容 |
|------|------|------|
| Phase 1 | 实时性与趋势 | faultsub 事件订阅(实时故障时间线)、fleet 级 `/metrics` 出口(供外部 Prometheus/Grafana)、健康分趋势图(score 历史环已就位)、labels 分组视图、CSV 导出 |
| Phase 2 | 注册与历史 | 节点自注册 + 心跳(token,`mode: pull\|push` 共存)、console 认证、历史持久化(可选 SQLite)、可用性报表(离线率/uptime)、OTLP/JSON 上行(可选:push 模式线格式标准化候选,OTLP/HTTP JSON 编码标准库可实现、零 SDK,落地前单独评估) |
| Phase 3 | 智能 | MCP server(Agent 自然语言查询机队健康)、跨节点同侪对比(机队级"灰色故障")、事件关联 incident |

> 每阶段独立成期,不阻塞 MVP 交付;接口接缝(Probe/Registry/Notifier)见 [console_DESIGN.md](console_DESIGN.md) §9。

> **Phase 3 采样对齐前提**(外部评审输入,2026-12):跨节点同侪对比依赖采样对齐策略——
> ① **同频**:全网下发统一 feature/interval 配置(每组件 cadence 本就从 metrics.yaml 集中推导,统一配置即全网同频);
> ② **时间戳可信**:节点须运行 NTP(严苛故障时刻还原场景再评估 PTP);
> ③ **同相不硬追**:不做广播式同步采样(需 push 控制通道,重且仍为近似),分析时按容差窗口对齐(如 2s 内取最近值)。
