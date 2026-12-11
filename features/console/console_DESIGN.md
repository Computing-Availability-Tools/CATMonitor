# console 机队控制台设计文档 (console_DESIGN)

> **文档定位**:本文档是 console 模块(MVP 最薄闭环)的架构与实现设计;功能范围与验收标准见 [console_SPEC.md](console_SPEC.md)。
>
> **对应代码**:`features/console/`(package main,二进制 `catmonitor-console`,形态镜像 `features/web`)。
>
> **设计基线**:console = daemon snapshot 的**远端只读消费者**。web/dfee 证明了"只读消费 snapshot"的解耦模式,console 只是把消费端从本机文件换成 HTTP。

---

## 1. 架构

```
节点(catmonitor daemon)                        通算服务器(catmonitor-console)
┌──────────────────────────────┐            ┌────────────────────────────────────┐
│ Scheduler → … → PerCompWriter│            │ main.go     flags/启动/信号(镜像 web)│
│   snapshot dir(已有,原子写)   │            │ config.go   console.yaml 加载        │
│ exporter :19320               │            │ registry.go NodeState 注册表         │
│   /metrics        (已有)       │◄── GET ───│ poller.go   周期轮询 + offline 判定   │
│   /snapshot       (新增)       │  每15s/节点 │ probe.go    Probe 接口+HTTP 实现     │
│   /snapshot/{comp}(新增)       │            │ store.go    FleetStore(latest+环)   │
│   /-/healthy /-/ready(已有)    │            │ alerter.go  转变式告警状态机          │
└──────────────────────────────┘            │ events.go   事件模型 + JSONL 追加     │
                                            │ webhook.go  可选通知(net/http)        │
   事件出口(可选)                            │ server.go   API + UI :19324          │
   events.jsonl ◄─ alerter ─ webhook_url    │ static.go   //go:embed 前端          │
                                            └────────────────────────────────────┘
```

要点:
- **单向数据流**:poller 拉取 → FleetStore 更新 → alerter 评估转变 → 事件(JSONL/webhook);server 只读 FleetStore。
- console 不 import 采集器/健康评估器;健康数据直接消费节点 `snapshot.json` 的 `health` 字段(总分/等级/逐部件扣分是节点算好的)。
- 复用 `features/snapshot` 的 `GlobalSnapshot` / `CompSnapshot` / `History` 类型(线格式与磁盘格式同一份 schema)。

## 2. 目录结构

```
features/console/
├── console_SPEC.md          # 功能规格
├── console_DESIGN.md        # 本设计文档
├── console_UI.md            # Web UI 设计系统与页面交互规范(原生 JS + vendored uPlot)
├── main.go                  # flag 解析/启动/信号处理(镜像 features/web/main.go)
├── config.go                # console.yaml 加载与校验
├── registry.go              # NodeConfig / NodeState / Registry
├── probe.go                 # Probe 接口 + HTTPSnapshotProbe
├── poller.go                # 轮询调度(worker pool)+ 状态转变
├── store.go                 # FleetStore:最新快照 + score 历史环
├── alerter.go               # 告警状态机(offline/critical 转变)
├── events.go                # Event 模型 + JSONL 追加 + 内存环
├── webhook.go               # 可选 webhook 推送(超时 5s、重试 1 次)
├── server.go                # HTTP API + UI 路由
├── static.go                # //go:embed static
├── static/                  # 见 console_UI.md §8:index.html + css/(tokens/base/components)+ js/(api/components/charts/app)+ vendor/(uPlot)
├── config_test.go           # 加载/默认值/校验
├── probe_test.go            # httptest fixture 快照解析/404
├── poller_test.go           # 假节点上线/离线/恢复转变
├── alerter_test.go          # 转变矩阵(每种转变恰好一次)
├── events_test.go           # JSONL 追加/环形缓冲/查询
└── server_test.go           # API 契约(注入假 FleetStore)
configs/console.yaml         # 示例配置(随仓库分发)
```

## 3. 节点侧设计(exporter 新增只读快照路由)

现状:`exporter.ServeMetrics(addr, store, logger)` 内部建 mux,注册 `/metrics`、`/-/healthy`、`/-/ready`,goroutine 中 `http.ListenAndServe`。

**改动**(最小侵入):

```go
// 签名扩展:多传 snapshotDir;空串 = 不注册快照路由,行为与现状完全一致
func ServeMetrics(addr string, store *CachingStorage, snapshotDir string, logger *slog.Logger)
```

新增路由(仅当 snapshotDir != ""):

| 路由 | 实现 |
|------|------|
| `GET /snapshot` | 读 `<snapshotDir>/snapshot.json` 回传;`Content-Type: application/json`、`Cache-Control: no-cache`;读失败 → 404 `{"error":"snapshot not ready"}` |
| `GET /snapshot/{component}` | 读 `<snapshotDir>/snapshot_<component>.json` 回传,同上;component 非法(不匹配 `^[a-z0-9_]+$`)→ 400,文件不存在 → 404 |

- daemon `main.go`:仅当 `cfg.Snapshot.Enabled` 时传 `cfg.Snapshot.Dir`,否则传 `""`(零行为变化);
- 快照文件由 `WriteJSONAtomic` 原子替换,HTTP handler 直接 `os.ReadFile` 即可,无锁、无状态、不触碰采集管道;
- 变更范围:exporter 签名 + 2 个 handler + main.go 一行传参 + prometheus_serve_test 补 404/200 用例。

> 不引入版本字段:console 对 JSON 未知字段天然宽容(前向兼容)。节点版本感知(如 `X-Catmonitor-Version` 响应头)留作 Phase 1 的可选小改。

## 4. 核心设计

### 4.1 配置(config.go)

`ConsoleConfig` 结构对应 console.yaml(字段见 SPEC §5)。加载规则:
- `-config` 显式指定优先;否则按 `./console.yaml` → `/etc/catmonitor/console.yaml` 顺序探测(`internal/platform` 的平台默认路径风格);
- 校验:节点 `name` 唯一且匹配 `^[a-z0-9_-]+$`、`addr` 非空、durations 合法;`labels` 值仅限字符串;
- 默认值集中在一处(`DefaultConfig()`),测试直接断言默认值。

### 4.2 注册表(registry.go)

```go
type NodeConfig struct {
    Name     string            // 唯一标识(亦作 URL 路径段)
    Addr     string            // host:port,节点 exporter 地址
    Interval time.Duration     // 0 = 用全局 poll.interval
    Labels   map[string]string // 自由键值,预留分组
}

type NodeState struct {
    Config      NodeConfig
    Status      NodeStatus      // unknown | online | offline
    LastSuccess time.Time       // 最近一次成功拉取(console 本地时钟)
    LastAttempt time.Time
    FailCount   int
    Latest      *snapshot.GlobalSnapshot // 最后已知的全局快照(offline 后保留)
    ScoreRing   *snapshot.History        // 健康分历史环(cap 240,约 1h@15s,Phase 1 趋势图直接可用)
}
```

`Registry` 持有 `map[string]*NodeState` + `RWMutex`,提供 `All()`(快照式遍历,返回值拷贝)、`Get(name)`。节点清单 MVP 来自配置,Registry 不感知来源(接缝见 §9)。

### 4.3 Probe 接口(probe.go)

```go
type Probe interface {
    FetchGlobal(ctx context.Context, addr string) (*snapshot.GlobalSnapshot, error)
    FetchComp(ctx context.Context, addr, component string) (*snapshot.CompSnapshot, error)
}
```

`HTTPSnapshotProbe`:`http.Client{Timeout: poll.timeout}`;GET `http://<addr>/snapshot`(或 `/snapshot/<comp>`);非 2xx → error。反序列化直接用 `features/snapshot` 类型——**线格式即 snapshot JSON,与磁盘 schema 同源**;未知字段忽略,节点升级不破坏 console。

### 4.4 轮询器(poller.go)

- 每节点一个 goroutine(量级 ≤ 数百,无需 per-node worker pool;全局 `max_concurrency` 用带缓冲信号量限制在途请求数);
- 循环:`ticker(interval)` → `probe.FetchGlobal` → 成功则 `store.UpdateNode(...)`;失败记 `FailCount++`;
- **offline 判定**(二条件,先到先触发):`FailCount ≥ 3` **或** `now-LastSuccess > offline_after`;恢复:任意一次成功 → online(并清零 FailCount);
- 状态转变统一经 `store.Transition(name, newStatus, latest)` → 触发 alerter(见 §4.6),避免 poller 与 alerter 各自维护状态;
- 全部请求带 `ctx`;ctx 取消即退出。

### 4.5 FleetStore(store.go)

- 聚合持有 `Registry`(节点状态)+ 事件环(见 events.go),是 server 的唯一数据源;
- `UpdateNode(name, snap)`:更新 Latest / LastSuccess / ScoreRing.Push(snap.Health.Score);
- `Overview()`:遍历生成轻量摘要(节点名/标签/状态/健康分/等级/server_type/新鲜度),**不拷贝全量快照**;
- 锁粒度:Registry RWMutex 足够(MVP 写频率 = 节点数/interval,远低于读)。

### 4.6 告警状态机(alerter.go)

每节点两个独立状态维度,转变驱动(与 faultsub 的"变迁驱动"同一哲学):

| 维度 | 状态 | 转变 → 事件 |
|------|------|------------|
| 连通性 | unknown/online/offline | →offline:`node_offline`;offline→online:`node_back_online` |
| 健康 | ok/critical | ok→critical(`score < health_threshold`):`node_critical`(附扣分 top3 部件);critical→ok:`node_recovered` |

- 评估点:每次 `UpdateNode`(健康维度)与每次 `Transition`(连通维度)——**持续状态不重复触发**;
- offline 期间不评估健康(数据不新鲜,避免用旧分数抖动告警);恢复后用最新快照重新评估。

### 4.7 事件(events.go / webhook.go)

```go
type Event struct {
    Time    time.Time              `json:"time"`
    Node    string                 `json:"node"`
    Labels  map[string]string      `json:"labels,omitempty"`
    Type    string                 `json:"type"`    // node_offline | node_back_online | node_critical | node_recovered
    From    string                 `json:"from"`    // 转变前状态
    To      string                 `json:"to"`
    Score   int                    `json:"score,omitempty"`
    Detail  []health.Deduction     `json:"detail,omitempty"` // node_critical 附扣分明细
}
```

- 落盘:`<data_dir>/events.jsonl` 追加(O_APPEND,单进程写,无需锁协调);
- 内存环:近 500 条(`snapshot.History` 同款环形结构思想),供 `GET /api/v1/events`;
- webhook:配置了 `notify.webhook_url` 时,goroutine 异步 POST(超时 5s,失败重试 1 次,记日志不阻塞)——与 faultsub webhook 同款姿态。

### 4.8 HTTP 层(server.go,UI 见 static/)

路由(Go 1.22 方法路由,风格对齐 web/server.go):

| 方法/路径 | 语义 |
|-----------|------|
| `GET /` | 总览页(卡片墙) |
| `GET /node/{name}` | 节点详情页 |
| `GET /api/v1/overview` | 机队摘要 + 节点卡片数据 |
| `GET /api/v1/nodes/{name}` | NodeState + 最新 GlobalSnapshot |
| `GET /api/v1/nodes/{name}/components/{comp}` | **按需透传**:节点在线时实时拉 `/snapshot/{comp}`;offline → 503 `{"error":"node offline"}` |
| `GET /api/v1/events?n=` | 近期事件(倒序,n≤500) |
| `GET /-/healthy` | 200(进程活着) |
| `GET /-/ready` | 至少成功拉取过一个节点 → 200,否则 503 |

- `{name}` / `{comp}` 进 handler 前校验 `^[a-z0-9_-]+$`(配置侧已校验 name,此处兜底,杜绝路径注入);
- 透传路由带独立短超时(5s),失败返回 502/503 而非拖死 UI;
- 前端:按 [console_UI.md](console_UI.md) 设计系统实现——单 `index.html` + hash 路由四视图(概览/节点详情/事件/设置),纯 HTML/CSS/JS(fetch 轮询 10s)+ vendored uPlot(MIT,单文件)做时序图表;无框架、无构建步骤,与 web/dfee 范式一致。

### 4.9 启动与生命周期(main.go)

镜像 `features/web/main.go`:`parseOptions` → 加载配置 → 构建 Registry/FleetStore → 启动 poller(ctx) → `listenWithFallback`(端口占用自动 +1) → `http.Server{ReadHeaderTimeout: 5s}` → 信号(`SIGINT/SIGTERM`)优雅退出(poller ctx 取消、server 5s 超时 Shutdown)。

## 5. 数据流与新鲜度

```
节点 snapshot.json(T_n) ──HTTP──> probe ──> FleetStore(Latest=GlobalSnapshot)
                                     │                │
                             LastSuccess=now    ScoreRing.Push(score)
                                     │                │
                                offline 判定      alerter 健康维度
                                     │                │
                              Transition ──────> Event(JSONL / webhook / 内存环)
                                                      │
                                        server 只读 ◄─┘(UI/API)
```

**新鲜度计算**:展示用 `now - LastSuccess`(console 时钟,可靠);节点 `snapshot.Timestamp` 仅作辅助展示(节点与 console 时钟可能偏差,不参与判定)。

## 6. 并发与生命周期

- 写者:各节点 poller goroutine(写 Latest/状态/事件);
- 读者:HTTP handlers(Overview/详情/events);
- 同步:Registry RWMutex + 事件环互斥锁;无 channel 编排,无共享可变结构逃逸;
- 退出:ctx 取消 → poller 全部返回 → server Shutdown(≤5s)→ 进程退出;JSONL 为追加写,重启无损(内存态由下一轮拉取自动重建)。

## 7. 安全边界

| 边界 | 约束 |
|------|------|
| console → 节点 | 仅 GET(`/snapshot*`);节点地址只来自配置文件 |
| 节点 → console | 无任何连接(MVP) |
| console 出口流量 | 仅配置的 webhook_url |
| 认证 | 无——内网部署假设(与 web/dfee 现状一致);文档明示不得暴露到不可信网络 |
| 输入校验 | 节点 name/comp 路径段白名单正则;labels 为纯字符串 |

## 8. 测试设计

| 层 | 内容 |
|----|------|
| config_test | 加载/默认值/非法配置报错(name 重复、addr 缺失) |
| probe_test | `httptest` 伺服 fixture 快照 JSON:解析成功、404、非法 component |
| poller_test | `httptest` 假节点(短 interval):上线 → 杀 server 模拟离线 → 重启恢复;断言状态转变恰各一次 |
| alerter_test | 转变矩阵:offline/critical/recovered 全路径 + 持续状态不重复 |
| events_test | JSONL 追加、内存环、`?n=` 查询 |
| server_test | API 契约:注入假 FleetStore,断言各端点 JSON 形状 |
| 并发 | `go test -race ./features/console` 全绿 |
| e2e(落地时补) | `tests/e2e` 风格(build tag 门控):本机起 daemon+console 冒烟 19324 端点 |

## 9. 可扩展性接缝

| 接缝 | MVP 实现 | 预留扩展 |
|------|---------|---------|
| Probe 接口 | HTTPSnapshotProbe | faultsub 事件 probe(Phase 1)、push 接收器(Phase 2)、`/metrics` probe |
| Registry | 静态配置来源 | 自注册 API(`POST /api/v1/register`,token;`NodeConfig.mode: pull\|push` 字段已预留位) |
| Notifier | JSONL + webhook | Slack/邮件等(faultsub Dispatcher 风格插件化) |
| FleetStore | 内存 latest + score 环 | 历史持久化(可选 SQLite)、fleet 级 `/metrics` 出口(`catmonitor_fleet_node_health{node=...}`) |
| NodeConfig.Labels | 配置静态值 | 分组聚合视图(Phase 1:cluster/room 摘要卡) |
| 线格式 | snapshot JSON(宽容未知字段) | 后续可选:GlobalSnapshot 加 `version` 字段或响应头;Phase 2 push 上行候选 OTLP/HTTP JSON 编码(标准库可收、零 SDK,落地前单独评估) |
| 事件模型 | 4 类转变事件 | faultsub FaultEvent 流(Phase 1 汇入同一事件时间线) |
| OTel 生态 | console 自身不实现 OTLP | 兼容经部署层获得:otelcol(Prometheus receiver)抓 fleet `/metrics` 转 OTLP,对接 OTel 原生后端(见 SPEC §4 非目标表) |
| 采样对齐 | 不涉及(MVP 仅展示各节点最新态) | Phase 3 同侪对比前提:统一 interval 配置(同频)+ 节点 NTP(时间戳可信)+ 分析时容差窗口对齐;不做广播式同步采样(见 SPEC §6) |

## 10. 落地清单(实现 PR 时同步)

1. `Makefile`:新增 `console:` target(`go build -o bin/catmonitor-console ./features/console`),`all: build web dfee console`;
2. `configs/console.yaml` 随仓库分发(对应 SPEC §5);
3. exporter 侧:main.go 传 `cfg.Snapshot.Dir`(仅 enabled 时),`prometheus_serve_test` 补快照路由用例;
4. 登记:README(特性列表/项目结构/端口表)、SPEC.md §2 功能模块表、DESIGN.md §1 特性层补一行;
5. 测试入 CI:`make test` 自动覆盖 `./features/console`;e2e 冒烟进 `tests/e2e`;
6. 用户手册 `docs/User_Manual.md` 增补 console 章节(部署拓扑:console 部署于通算服务器,节点侧需开 `snapshot.enabled`)。
