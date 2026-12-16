# CATMonitor 使用手册 (User Manual)

> 本文档说明 CATMonitor 的构建、安装、配置、命令行、Web 仪表盘、能效监控、Prometheus 导出与运维用法。
> 功能规格见 [SPEC.md](../SPEC.md)，架构设计见 [DESIGN.md](../DESIGN.md)，指标清单见 [CATMonitor_indi_list.md](CATMonitor_indi_list.md)。

---

## 0. 快速上手（60 秒）

```bash
make all                                       # 编译 catmonitor + web + dfee 三二进制
./bin/catmonitor daemon &                      # 启动守护进程（采集 + Prometheus :19320 + snapshot 生产）
curl -s http://localhost:19320/metrics | head   # 抓取 Prometheus 指标（catmonitor_* 命名）
./bin/catmonitor-dfee -exporter=enabled -snapshot-dir /var/lib/catmonitor/snapshot &  # dfee + :9333 exporter（node_*/dsmi_*）
curl -s http://localhost:9333/metrics | head   # 抓取 node_exporter 风格指标
./bin/catmonitor health                        # 一次性健康检查
./bin/catmonitor collect -o table | head       # 一次性指标采集
```

> Web 仪表盘（可选）：`./bin/catmonitor-web -snapshot-dir /var/lib/catmonitor/snapshot`，浏览器打开 http://localhost:19322。
> 容器化部署（可选）：`docker/build.sh && docker compose -f docker/docker-compose.yml up -d`，详见 [§12](#12-容器化部署) 与 [docker/README.md](../docker/README.md)。

## 目录

- [1. 构建与安装](#1-构建与安装)
- [2. 配置](#2-配置)
- [3. 命令行](#3-命令行)（含 [常用场景速查](#常用场景速查)）
- [4. Web 仪表盘](#4-web-仪表盘catmonitor-web)
- [5. Prometheus 导出](#5-prometheus-导出exporter)（含 [§5.5 dfee 独立 exporter :9333](#55-dfee-独立-prometheus-exporter9333)）
- [6. 能效监控（dfee）](#6-能效监控dfee)
- [7. 健康度评分](#7-健康度评分)
- [8. 数据格式](#8-数据格式)
- [9. 无硬件环境的优雅降级](#9-无硬件环境的优雅降级)
- [10. 扩展](#10-扩展)
- [11. 排错与常见问题](#11-排错与常见问题)
- [12. 容器化部署](#12-容器化部署)

---

## 1. 构建与安装

### 1.1 依赖

- Go 1.23.4+（以 `go.mod` 为准；系统同时安装多个版本时必须明确选择满足要求的工具链）
- （可选）NPU 服务器：CANN SDK（`libdcmi.so`），用 `-tags dcmi` 启用 DCMI CGo 采集
- （可选）NPU 可靠性压测：仓库已包含 Mulan PSL v2 的固定 Ascend NPU Burn 源码；节点管理员另行准备匹配的 CANN、PyTorch/torch_npu 和驱动环境或基础镜像
- （可选）`nvidia-smi` / `npu-smi` / `hccn_tool` / `ipmitool` / `smartctl`：对应采集器无该命令时优雅降级（返回空，不崩溃）

### 1.2 编译

```bash
# 先确认实际使用的工具链；不能只确认系统中“安装过”新 Go
GO_BIN=${GO_BIN:-/opt/catmonitor/toolchains/go1.25.1/bin/go}
test -x "$GO_BIN"
"$GO_BIN" version
mkdir -p bin

# 一键构建 daemon + web + dfee 三个二进制
make all GO="$GO_BIN"

# 分别构建
make build GO="$GO_BIN"  # daemon: bin/catmonitor（CANN DCMI 头存在时自动加 -tags dcmi）
make web GO="$GO_BIN"    # catmonitor-web: bin/catmonitor-web
make dfee GO="$GO_BIN"   # catmonitor-dfee: bin/catmonitor-dfee

# 或直接 go build
GOTOOLCHAIN=local "$GO_BIN" build -o bin/catmonitor ./cmd/catmonitor
GOTOOLCHAIN=local "$GO_BIN" build -o bin/catmonitor-web ./features/web
GOTOOLCHAIN=local "$GO_BIN" build -o bin/catmonitor-dfee ./features/dfee

# NPU 服务器强制启用 DCMI CGo 采集（make build 已自动探测，手动时需加 tag）
GOTOOLCHAIN=local "$GO_BIN" build -tags dcmi -o bin/catmonitor ./cmd/catmonitor

# Windows 交叉编译
GOOS=windows GOTOOLCHAIN=local "$GO_BIN" build -o bin/catmonitor.exe ./cmd/catmonitor
GOOS=windows GOTOOLCHAIN=local "$GO_BIN" build -o bin/catmonitor-web.exe ./features/web
GOOS=windows GOTOOLCHAIN=local "$GO_BIN" build -o bin/catmonitor-dfee.exe ./features/dfee
```

`GOTOOLCHAIN=local` 不会下载或升级 Go，它只要求使用当前被调用的 `go` 二进制。
因此系统默认 `go` 为 1.21.9 时，`GOTOOLCHAIN=local go build` 仍会失败；必须显式
调用满足 `go.mod` 要求的 `GO_BIN`，或先把对应 `bin` 目录放到 `PATH` 最前面。

> 默认构建排除 CGo（`dcmi_cgo.go` 在 `//go:build cgo && linux && dcmi` 后），无 CANN SDK 也能编译；NPU 的 DCMI 指标在无 `-tags dcmi` 时优雅降级。`make build` 自动探测 `/usr/local/Ascend/driver/include/dcmi_interface_api.h`，存在则加 `-tags dcmi`（可用 `DCMITAG=` 强制关闭、`DCMITAG=-tags dcmi` 强制开启）。
> 三个二进制产物均在 `bin/`（Makefile：`make all` = build + web + dfee）。

### 1.3 安装（Linux systemd）

```bash
sudo scripts/install.sh            # 部署二进制 + 配置 + metrics.yaml + service unit
sudo systemctl start catmonitor
sudo systemctl enable catmonitor
sudo systemctl status catmonitor
sudo journalctl -u catmonitor -f   # 查看日志
```

---

## 2. 配置

默认配置见 `configs/catmonitor.yaml`：

```yaml
server:
  type: auto              # auto | cpu_only | accelerated

collectors:
  chassis:  { enabled: true, interval: 3s }
  cpu:      { enabled: true, interval: 3s }
  memory:   { enabled: true, interval: 3s }
  disk:     { enabled: true, interval: 5s }
  gpu:      { enabled: true, interval: 3s }
  npu:      { enabled: true, interval: 3s }
  network:  { enabled: true, interval: 3s }

storage:
  data_dir: /var/lib/catmonitor/data
  max_file_age: 3d         # 数据保留时长（仅支持天单位，如 3d；0d=永久；默认 3 天）
  rotation: daily           # 按天轮转

health:
  enabled: true             # v0.3.3 起 daemon 不再周期评估（保留字段）
  weight_scheme: auto      # 仅 `catmonitor health` CLI 使用：auto | cpu_only | accelerated_2card | accelerated_4card | accelerated_8card

stress:
  enabled: false
  web_enabled: false
  control_socket: /run/catmonitor/control.sock
  report_path: /var/lib/catmonitor/stress/stress-latest.json
  default_benchmarks: [stream]
  executor:
    type: docker_exec
    docker_binary: /usr/bin/docker
    docker_socket: /var/run/docker.sock
  benchmarks:
    stream: { enabled: false, plugin: stream, container: catmonitor-stress-cpu, user: "65532:65532", timeout: 1m }
    hpl: { enabled: false, plugin: hpl, container: catmonitor-stress-cpu, user: "65532:65532", timeout: 2h }
    hpcg: { enabled: false, plugin: hpcg, container: catmonitor-stress-cpu, user: "65532:65532", timeout: 3m }
    npu_burn: { enabled: false, plugin: npu_burn, container: catmonitor-stress-npu, timeout: 2h }
collection:
  min_priority: medium     # low (全采) | medium (跳过 Low) | high (仅 High)——按优先级阈值预过滤采集

features: [web, dfee, health] # feature-scope 白名单（各 feature metrics.yaml 并集；空 = 默认全集）；派生 per-comp cadence

snapshot:                 # daemon 统一生产 snapshot 供 web/dfee 只读消费（随仓 configs/catmonitor.yaml 默认开启；未配置该段时代码默认 off）
  enabled: true           # off 时 daemon 不写 snapshot；on 时 web/dfee 须以只读消费者运行
  dir: /var/lib/catmonitor/snapshot

faultsub:                 # 故障订阅推送（默认 off）；详见 features/faultsub/faultsub_SPEC.md
  enabled: false
  rest_addr: ":19321"      # 订阅 REST API 监听地址
  webhook_timeout: 5s     # webhook 推送超时
  webhook_retry: 1        # 失败重试次数
  event_buffer: 1024     # 近期事件环形缓冲（GET /faultsub/events 回补）
  defaults: { debounce_ms: 0, min_severity: "warning" }
  rules:                  # 故障判定规则开关（unset = enabled）；含 NPU 掉卡检测 card_drop（基于 card_drop 指标 / DCMI DeviceNotReady -8012）
    card_drop: true
    npu_health: true
    npu_error_code: true
    hbm_uce: true
    ddr_uce: true
    roce_link_down: true
    driver_unhealthy: false

straggler_output:         # 落后节点 KPI 文件输出（默认 off）；详见 features/stragglerout/stragglerout_SPEC.md
  enabled: false
  data_dir: /var/lib/catmonitor/straggler
  retention: 360h         # 15 天
  flush_interval: 60s    # 内存缓冲 flush 周期
```

**字段用途**：

| 字段 | 用于 | 说明 |
|------|------|------|
| `server.type` | daemon / health | 服务器类型提示，`auto` 由实际采集指标自动判定 |
| `collectors.*.enabled` / `.interval` | daemon | 各采集器开关与采集周期 |
| `storage.*` | daemon | JSONL 数据目录、保留时长、轮转策略 |
| `health.weight_scheme` | `health` CLI | 健康度权重方案；`enabled` v0.3.3 起 daemon 不再周期评估 |
| `stress.*` | `stress` CLI / Web | 可靠性压测授权、共享报告、项目和最大运行窗口；节点执行参数由部署脚本维护 |
| `collection.min_priority` | daemon / collect | 按优先级阈值预过滤采集粒度 |
| `features` | daemon | feature-scope 白名单：各 feature `metrics.yaml` 并集；派生 per-component cadence `C_comp = min(feature interval)` |
| `snapshot.enabled` / `.dir` | daemon | snapshot 生产开关与目录（on 时 web/dfee 只读消费） |
| `faultsub.*` | daemon | 故障订阅推送 opt-in：`enabled`/`rest_addr`(:19321)/`webhook_*`/`event_buffer`/`defaults`/`rules`（含 `card_drop` 掉卡检测开关）；off 时 daemon 行为不变 |
| `straggler_output.*` | daemon | 落后节点 KPI 输出 opt-in：`enabled`/`data_dir`/`retention`/`flush_interval`；off 时无 KPI 文件 |

### 配置路径

| 平台 | 默认配置路径 | 默认数据目录 |
|------|-------------|-------------|
| Linux | `/etc/catmonitor/catmonitor.yaml` | `/var/lib/catmonitor/data` |
| Windows | `C:\ProgramData\catmonitor\catmonitor.yaml` | `C:\ProgramData\catmonitor\data` |

普通 CLI（daemon/collect/health）与 stress CLI 均可用 `-c/--config` 覆盖配置路径，也可用环境变量 `CATMONITOR_CONFIG`。Web 为只读 snapshot 消费者，不读取 CATMonitor 配置文件（`-config` 仅为旧命令兼容参数）。指标采集目录 `metrics.yaml` 加载顺序：环境变量 `CATMONITOR_METRICS` → 配置目录下 `metrics.yaml` → 开发回退 `configs/metrics.yaml`。

---

## 3. 命令行

```
catmonitor [command] [flags]

Commands:
  daemon       启动守护进程（持续采集 + Prometheus 导出）— 默认；健康度评估由 health 子命令按需执行
  collect      单次采集所有指标快照
  health       执行一次健康检查
  stress       显式运行 Linux 可靠性压测
  list         列出所有已注册采集器
  version      显示版本信息

Flags:
  -c, --config      配置文件路径
  -o, --output      输出格式: json|table
  -h, --help        帮助信息（解析后即退出）
```

> 仅上述 flag 实际生效。`-d/--data-dir`、`-v/--verbose`、`--component`、`--interval` 未实现（历史文档/二进制 help 曾误列），数据目录与采集周期请通过配置文件调整。

### 常用场景速查

| 场景 | 命令 |
|------|------|
| 常驻采集 + Prometheus | `catmonitor daemon` |
| 一次性巡检（指标） | `catmonitor collect -o table` |
| 一次性健康体检 | `catmonitor health` |
| Linux 可靠性压测 | `catmonitor stress -o table` |
| 查看采集器清单 | `catmonitor list` |
| 查看版本 | `catmonitor version` |
| Web 仪表盘 | `catmonitor-web`（独立二进制，见 §4） |

### 3.1 version

```bash
$ catmonitor version
CATMonitor v0.3.6 (Go 1.23+)
```

### 3.2 list — 采集器注册表

```bash
$ catmonitor list
Name     Component  Priority  Interval  Enabled
chassis  chassis    High      3s        true
cpu      cpu        High      3s        true
disk     disk       High      5s        true
gpu      gpu        High      3s        true
memory   memory     High      3s        true
network  network    High      3s        true
npu      npu        High      3s        true
```

### 3.3 collect — 单次采集

```bash
catmonitor collect                 # JSON 输出
catmonitor collect -o table         # 表格输出
catmonitor collect -o json > /tmp/snapshot.json
```

表格输出示例（节选）：

```
Component  Metric        Value    Unit  Labels
cpu        usage         0.00     %     core=total
cpu        load_average  1.62           interval=1m
memory     usage         72.69    %
disk       space_usage   29.14    %     device=drivers,mount_point=/usr/lib/wsl/drivers
network    error_count   0.00     次    interface=eth0,type=rx_err
npu        npu_num       0.00     个
```

> 无 NPU/GPU/BMC 环境下，gpu/chassis 返回空、npu 返回 `npu_num=0`，均不报错（优雅降级）。
> `collect` 输出受配置 `collection.min_priority` 影响：`low`（默认）全采、`medium` 跳过 Low 指标、`high` 仅采 High；改配置后 `collect` 行数会相应变化。

### 3.4 health — 健康检查

```bash
catmonitor health            # 默认表格
catmonitor health -o json    # JSON
```

输出示例（8 卡 NPU 服务器，auto 检测为 accelerated_8card）：

```

CATMonitor Health Report
======================================================================

  Overall Score:  [████████████████████████████░░]  94 / 100   [ Good ]
  Server Type:    accelerated
  Check Time:     2026-09-08 14:30:00

  ----------------------------------------------------------------------
  Component        Score / Max    Status       Deductions
  ----------------------------------------------------------------------
  CPU                12 / 15       Good         temp>75C (-2)
  MEMORY             15 / 15       Excellent    -
  DISK               15 / 15       Excellent    -
  NPU                32 / 35       Excellent    temp>80C (-3)
  ----------------------------------------------------------------------
  TOTAL              94 / 100      Good
  ----------------------------------------------------------------------

  [OK]    System is operating with minor issues.

```

> 表格仅列出 cpu/memory/disk/gpu/npu 五个部件；network/chassis 同样参与评估并计入 TOTAL（各方案下均占 10 分），但不在表中单独列出。扣分明细格式为 `规则名 (-扣分)`，多条以 `;` 分隔；部件状态按 得分/满额 比例映射 Excellent(≥90%)/Good(≥75%)/Warning(≥60%)/Critical，与总评等级（gradeForScore）和 Web 部件徽章（statusOf）同一套四级制。

### 3.5 stress — 可靠性压测

```bash
catmonitor stress --help
catmonitor stress doctor -o table
catmonitor stress run --bench stream -o table
catmonitor stress run --bench npu_burn -o table
catmonitor stress status -o json
catmonitor stress cancel --job JOB_ID
```

stress 只在用户显式请求时运行。daemon 是唯一 Stress Controller；CLI 与 Web 通过
`/run/catmonitor/control.sock` 查看和控制同一作业，daemon 再用固定 Docker Executor
调用 CPU/NPU workload 容器中的 `catmonitor-stress-exec` typed plugin。配置声明启用
项目、容器和最大运行窗口；部署默认值（MPI、线程、问题规模、NPU logical ID）固化在
workload profile 中。Web 的"高级参数"面板（默认折叠）可对**本次作业**做类型化覆盖——
STREAM 线程、HPL 规模/网格/MPI、HPCG 规模/运行时间、NPU 设备/算子/参数；参数经校验后
冻结为本次执行回执，报告与历史保存实际生效值，不以随后变化的部署默认值冒充本次参数。
脚本、命令、路径、容器绑定和权限始终不可编辑。日常部署与使用见
[STRESS_USER_GUIDE.md](../features/stress/STRESS_USER_GUIDE.md)，自动化与实机验收见
[STRESS_TEST_GUIDE.md](../features/stress/STRESS_TEST_GUIDE.md)。

### 3.6 daemon — 守护进程

```bash
catmonitor daemon                       # 默认配置前台运行
catmonitor daemon -c /etc/catmonitor/my.yaml
# 无 -v/--verbose 选项；如需更详细日志，改 slog Handler 级别（见源码 setupLogger）
```

daemon 启动后：
- Scheduler 按各采集器 `interval` 周期采集 → 写 JSONL（`{data_dir}/{component}_{date}.jsonl`）
- 采集粒度由 `collection.min_priority` 控制：`low` 全采（默认），`medium` 跳过 Low 指标组，`high` 仅采 High；采集器经 `AnyWanted` DI 在执行前跳过无需采集的指标组
- `exporter.CachingStorage` 包装存储层，一次采集同时落盘 + 缓存到内存
- HTTP `/metrics` 端点监听 `:19320`（见 §5）
- v0.3.3 起 daemon 不再周期评估健康度；健康度评估改由 `catmonitor health` 子命令按需执行

捕获 `SIGINT`/`SIGTERM` 优雅退出。

---

## 4. Web 仪表盘（catmonitor-web）

独立二进制，**只读消费** daemon 产出的 snapshot（global `snapshot.json` + per-comp `snapshot_<comp>.json`），可视化单机健康度与各部件指标，不再自行采集。启用 Stress 时，Web 还可通过 daemon 的只读挂载 control socket 查询和控制作业；Web 自身不加载 CATMonitor YAML、不执行 workload，也不挂 Docker Socket。

### 4.1 启动

```bash
# 先启动 daemon 并在 catmonitor.yaml 中开启 snapshot 生产：
#   snapshot:
#     enabled: true
#     dir: /var/lib/catmonitor/snapshot
catmonitor daemon

# 再启动 web 只读消费者（-snapshot-dir 须与 daemon snapshot.dir 一致）
catmonitor-web -addr :19322 -snapshot-dir /var/lib/catmonitor/snapshot
# -control-socket 默认 /run/catmonitor/control.sock（与 daemon 配置 stress.control_socket 一致，总是创建客户端），仅当 daemon 使用非默认 socket 路径时才需显式指定
# -config 仅为旧启动命令兼容参数，V2 Web 不读取该文件
# 浏览器打开 http://<server-address>:19322（实际端口见启动日志 "web server starting"）
```

> 端口 `:19322` 被占用时自动 +1 回退。能效监控改为独立二进制 `catmonitor-dfee`（见 §6），不再作为 web 子路由。

### 4.2 页面

- **概览页**（`/`）：整体健康度（总分 + 进度条 + 等级）+ 设备规格面板（点击展开完整规格）+ 各部件状态 + 部件概览卡片（含趋势 sparkline）
- **部件详情页**（`#/<component>`，如 `#/cpu`）：部件得分/扣分项 + 趋势面板（该部件全部历史序列 sparkline，数据来自 daemon 产出的 per-comp history）+ 全部指标表
- **可靠性压测**（`/stress/`）：同一 `:19322` listener 下的独立页面；daemon control socket 可达，且 `stress.enabled/web_enabled` 与项目预检均通过时可提交作业

### 4.3 REST API（只读）

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/api/snapshot` | 组装 global+per-comp 快照（健康度 + 指标 + 历史 + 静态规格） |
| GET | `/api/collectors` | 采集器注册表元数据（取自 daemon snapshot） |
| GET | `/api/config` | 当前配置（cadence + history_points，只读） |

> 重构删除 `POST /api/config`（间隔热改）与 `POST /api/refresh`（立即采集）——刷新间隔由 daemon cadence 决定。详细设计与扩展机制见 [features/web/Web_SPEC.md](../features/web/Web_SPEC.md)。
>
> `/api/stress/*` 由独立 stress feature 提供，不属于 snapshot API；契约见 [STRESS_SPEC.md](../features/stress/STRESS_SPEC.md)。

---

## 5. Prometheus 导出（exporter）

daemon 内置 Prometheus 兼容导出，无需额外进程。

### 5.1 接入

启动 `catmonitor daemon` 后，`/metrics` 端点监听 `:19320`：

```bash
$ curl http://localhost:19320/metrics
# HELP catmonitor_cpu_usage cpu/usage
# TYPE catmonitor_cpu_usage gauge
catmonitor_cpu_usage{core="total"} 0
# HELP catmonitor_network_rx_bytes_total network/rx_bytes_total
# TYPE catmonitor_network_rx_bytes_total counter
catmonitor_network_rx_bytes_total{interface="eth0"} 123456
...
```

### 5.2 指标命名与类型

- 统一前缀 `catmonitor_{component}_{name}`，`-` `/` `.` 替换为 `_`
- 每组指标含 `# HELP` + `# TYPE` 头
- `counter`：名称以 `_total` 或 `_time` 结尾的累计型指标（如 `rx_bytes_total`、CPU 时间类），可用于 PromQL `rate()`/`increase()`
- 其余为 `gauge`
- 标签按字典序排序，格式 `{key="value",...}`

### 5.3 健康端点

| 路径 | 说明 |
|------|------|
| `GET /metrics` | Prometheus 文本格式全部指标 |
| `GET /-/healthy` | `200 OK`（存活） |
| `GET /-/ready` | 缓存非空返回 200，否则 503 |

### 5.4 Prometheus 抓取配置

```yaml
scrape_configs:
  - job_name: catmonitor
    static_configs:
      - targets: ['localhost:19320']
    metrics_path: /metrics
    scrape_interval: 15s
```

> 原理：`exporter.CachingStorage` 实现 `collector.Storage` 接口，包装在 JSONLStorage 外——一次采集同时落盘 JSONL + 更新内存缓存（原子替换），HTTP 层从缓存读取转 Prometheus 文本。详见 [features/exporter/exporter_SPEC.md](../features/exporter/exporter_SPEC.md)。

### 5.5 dfee 独立 Prometheus exporter（:9333）

除 daemon 的 `:19320/metrics`（`catmonitor_*` 命名）外，dfee 二进制另内置独立 exporter，输出对齐 node_exporter/dsmi 风格的命名，与 daemon 导出互不冲突。由 `-exporter=enabled` 开启：

```bash
$ catmonitor-dfee -addr :19323 -exporter=enabled -exporter-port=9333 -snapshot-dir /var/lib/catmonitor/snapshot
$ curl http://localhost:9333/metrics
node_cpu_seconds_total{mode="user"} 948021
node_memory_MemTotal_bytes 2163847168
node_network_receive_bytes_total{interface="eth0"} 32629770
node_disk_read_sectors_total{device="sda"} 9472
dsmi_power_w{npu_id="0"} 89.5
ipmi_power_w 1848
static_hardware_info{cpu_info="1*Intel(R) Core(TM) i5-7200U",disk_info="sda 356.9M",...} 1
static_software_info{os_version="Ubuntu 26.04 LTS",python_version="3.14.4",...} 1
```

| 前缀 | 来源 | 说明 |
|------|------|------|
| `node_*` | snapshot CPU/内存/网络/磁盘 | 对齐 node_exporter 命名（`node_cpu_seconds_total`/`node_memory_*_bytes`/`node_network_*_bytes_total`/`node_disk_*`/`node_load*`/`node_cpu_cores_online`） |
| `dsmi_*` | snapshot NPU | 对齐 dsmi 命名（`dsmi_power_w`/`dsmi_voltage_mv`/`dsmi_aicore_utilization_percent` 等） |
| `ipmi_*` | snapshot chassis | 机箱环境（`ipmi_power_w`/`ipmi_inlet_temp_celsius`/`ipmi_fan_speed_rpm`） |
| `static_*` | 启动时采集 | 一次性硬件/软件身份（`static_hardware_info`/`static_software_info`，value=1，信息在 labels） |

> 磁盘指标由 `supplementDiskStats` 直接读 `/proc/diskstats` 补 snapshot 未覆盖设备。静态信息经 `ipmitool`/`lscpu`/`dmidecode`/`npu-smi`/`nvidia-smi`/`pip`/`nvcc` 等命令采集，无对应工具时对应 label 为空（优雅降级）。可选 `-device 0,1` 过滤 NPU 设备，`-docker-container <name>` 在容器内采集软件版本。

---

## 6. 能效监控（dfee）

能效监控独立二进制 `catmonitor-dfee`（`features/dfee` package main），**只读消费** daemon 产出的 snapshot，渲染能效相关指标的实时图表 SPA。

### 6.1 启动

```bash
# 先启动 daemon 并开启 snapshot 生产（同 §4.1）
catmonitor daemon

# 启动 dfee 独立二进制（-snapshot-dir 须与 daemon snapshot.dir 一致）
catmonitor-dfee -addr :19323 -snapshot-dir /var/lib/catmonitor/snapshot
# 浏览器打开 http://localhost:19323/dfee/（实际端口见启动日志 "dfee server starting"）

# 启动 dfee 并开启 Prometheus exporter（:9333/metrics，详见 §5.5）
catmonitor-dfee -addr :19323 -exporter=enabled -exporter-port=9333 -snapshot-dir /var/lib/catmonitor/snapshot
```

> 端口 `:19323` 被占用时自动 +1 回退。dfee 不再注册到 web 路由，独立进程运行。

**启动参数**：

| 参数 | 默认 | 说明 |
|------|------|------|
| `-addr` | `:19323` | SPA 监听地址 |
| `-snapshot-dir` | `/var/lib/catmonitor/snapshot` | daemon snapshot 目录（须一致） |
| `-exporter` | `disabled` | Prometheus exporter 开关：`enabled`/`disabled` |
| `-exporter-port` | `9333` | exporter 监听端口（输出 `node_*`/`dsmi_*`/`ipmi_*`/`static_*`，见 §5.5） |
| `-device` | 空（全部） | NPU 设备过滤（逗号分隔，如 `0,1`） |
| `-docker-container` | 空 | docker 容器名，用于在容器内采集软件版本 |
| `-csv` | `disabled` | CSV 落盘开关：`enabled`/`disabled` |
| `-csv-dir` | `/var/lib/catmonitor/csv` | CSV 输出目录 |
| `-csv-interval` | `10s` | CSV 写入周期（非法值回退 10s） |
| `-max-runtime` | `0` | 最大运行时长（如 `10m`、`1h`），到时自动退出；`0` = 常驻 |

### 6.2 功能

- **能效指标过滤**：从 snapshot 指标中过滤能效相关指标，共 34 张图表（NPU 13 + GPU 5 + CPU 3 + 内存 2 + 磁盘 6 + 网络 2 + 机箱 3），按部件分组展示
- **GPU 图表**：功耗/利用率/温度/显存利用率/频率 5 张图表（按 `gpu_id` 分系列）
- **HCCS/PCIe 带宽**：发送/接收各 2 张共 4 张 NPU 互联带宽图表
- **整机功耗图**：仅含 `power`，不含风扇功耗（`fan_power` 单独指标）
- **自动隐藏**：无 NPU/GPU/机箱硬件（对应指标为空）时相关 section 自动隐藏
- **CPU 利用率推导**：8 个原始 jiffies 累计值在后端推导为 7 项利用率百分比（有状态 delta）
- **网络字节差值**：`rx/tx_bytes_total` 累计值转换为采集间增量
- **交互**：图表卡片拖拽重排 + 右下角手柄缩放、虚线对齐辅助（3px 吸附）、多选下拉筛选（NPU/磁盘/网络）、模块折叠
- **Prometheus exporter**：`-exporter=enabled` 时启动 `:9333/metrics`，将 snapshot 映射为 `node_*`/`dsmi_*`/`ipmi_*`/`static_*`（详见 §5.5），零外部库依赖
- **CSV 落盘**：`-csv=enabled` 时按 `-csv-interval` 周期将 exporter 指标写入 `-csv-dir`
- **Grafana dashboard**：`features/dfee/grafana-dashboard.json` 可直接导入 Grafana，配合 `:9333` exporter 使用
- **静态信息采集**：启动时一次性采集硬件/软件身份（OS/NPU 驱动/CANN/Python/PyTorch/vLLM 等），无工具时优雅降级
- **独立二进制**：`features/dfee` package main，只读 snapshot，不依赖 web 进程

> API：`GET /api/dfee` 返回过滤+推导后的图表数据。详见 [features/dfee/dfee_SPEC.md](../features/dfee/dfee_SPEC.md)。

---

## 7. 健康度评分

### 7.1 权重方案

| 方案（`weight_scheme`） | CPU | Memory | Disk | GPU/NPU | Network | Chassis | 合计 |
|------|:---:|:---:|:---:|:---:|:---:|:---:|:---:|
| `cpu_only` | 25 | 25 | 30 | 0 | 10 | 10 | 100 |
| `accelerated_2card` | 20 | 20 | 20 | 20 | 10 | 10 | 100 |
| `accelerated_4card` | 15 | 15 | 20 | 30 | 10 | 10 | 100 |
| `accelerated_8card` | 15 | 15 | 15 | 35 | 10 | 10 | 100 |

自动检测（`weight_scheme: auto`）：按实际采集到的指标（非命令是否存在）选择方案——有 GPU 指标 → `accelerated_8card`；有 NPU 指标时按卡数（唯一 `npu_id` 标签数，chip0+chip1 算一张卡）选择：1-2 卡 → `accelerated_2card`、3-4 卡 → `accelerated_4card`、5-8 卡 → `accelerated_8card`；无 GPU/NPU → `cpu_only`。

> 无 BMC（采集不到机箱指标）时，Chassis 权重自动并入 CPU，Chassis 记 0——`cpu_only`/`accelerated_2card`/`accelerated_4card`/`accelerated_8card` 下 CPU 有效权重分别为 35/30/25/25。

### 7.2 等级

| 得分 | 等级 |
|------|------|
| 90-100 | Excellent |
| 75-89 | Good |
| 60-74 | Warning |
| 0-59 | Critical |

### 7.3 扣分

各部件按 High/Medium 指标设定扣分阈值（CPU 使用率/温度/Load/MCE、内存 CE/UCE/Swap/饱和度/碎片化、硬盘空间/I/O/SMART、GPU 利用率/温度/显存/ECC、NPU 利用率/温度/显存/ECC/掉卡/健康状态/错误码、网络错误包/TIME_WAIT/ESTABLISHED、机箱进/出风口温度），触发即按满额分百分比扣分；多卡场景取最差卡。规则与阈值见 [features/health/HEALTH_SPEC.md](../features/health/HEALTH_SPEC.md)。

---

## 8. 数据格式

### 8.1 采集指标（JSONL，每行一条）

```jsonl
{"component":"cpu","name":"usage","value":45.2,"unit":"%","labels":{"core":"total"},"timestamp":"2026-07-25T10:30:00Z"}
```

文件路径：`{data_dir}/{component}_{date}.jsonl`，按天轮转，超 `max_file_age` 清理（仅支持天单位，如 `3d`；`0d` 永久保留；清理以天为粒度——按文件名日期起算，在新日历日首次写入或 daemon 启动时执行）。

> **存档聚合策略**：CPU 部件的 per-core 样本（`core` 标签为数字，如 `{"core":"0"}`）**不写入** JSONL 存档，存档只保留聚合值——`core=total` 系列（usage、8 项 time、4 项 util）与无标签的 `avg_freq`。per-core 实时值仍可通过 `:19320` `/metrics` 端点与 Web「全部指标」面板查看。此策略将多核主机的 CPU 存档量缩减约 core 数倍（128 核 @1s 采集从每秒 ~1800 行降至 14 行）。

### 8.2 健康度（CLI 输出，不落盘）

`catmonitor health` 输出到 stdout（表格或 `-o json`），v0.3.3 起 daemon 不再周期评估/落盘健康度，故无 `health_*.jsonl` 文件产生：

```json
{"score":95,"grade":"Excellent","server_type":"accelerated","components":{"cpu":{"score":10,"max":10,"deductions":null},...},"timestamp":"..."}
```

> 如需持久化健康度，重定向 CLI 输出：`catmonitor health -o json >> health.jsonl`。

---

## 9. 无硬件环境的优雅降级

| 缺失项 | 行为 |
|--------|------|
| `nvidia-smi` | gpu 采集器返回空，collect 跳过，health 不列入 GPU |
| `npu-smi` / CANN | npu 返回 `npu_num=0`（无 `-tags dcmi` 时 DCMI 降级）；`error_code`/`card_drop` 不产生，faultsub 无事件 |
| `ipmitool` / BMC | chassis 采集器返回空，dfee 机箱图表 series 为空 |
| `smartctl` | disk 的 `smart_status` 缺失，health 扣分但不中断 |

> 无 NPU/GPU 环境的系统测试结果见 [docs/test_report.md](test_report.md)。

---

## 10. 扩展

- **新增部件采集器**：实现 `Collector` 接口并在 `init()` 注册 + `main.go` 加 `import _`，核心代码零修改。详见 [DESIGN.md §1.3](../DESIGN.md)。
- **Web 展示新部件**：在 daemon 侧注册新采集器（见上），snapshot 即包含其指标，web 仪表盘自动展示（web 是只读消费者，不再 blank import 采集器、不改 web 代码）。
- **新增能效图表**：`features/dfee/filter.go` 加分组条目 + `dfee.js` 加图表。

---

## 11. 排错与常见问题

| 现象 | 原因 / 解决 |
|------|-------------|
| `catmonitor daemon -v` 直接退出 | `-v/--verbose` 未实现；移除该参数，日志级别见源码 `setupLogger` |
| `catmonitor daemon --data-dir X` 退出 | `--data-dir` 未实现；数据目录改配置 `storage.data_dir` |
| `:19320` 被占用 | exporter 地址在 `cmd/catmonitor/main.go`（`runDaemon` 中 `exporter.ServeMetrics(":19320", ...)`）硬编码——`features/exporter.ServeMetrics` 本身接收地址参数；释放占用进程或修改该调用处 |
| `:19322` 被占用 | web 自动 +1 回退到 `:19323` 等，看启动日志 `web server starting addr=...` |
| `catmonitor-web` 页面无数据 | web 是纯 snapshot 消费者，不初始化指标目录（无 `metrics catalog init failed` 场景）；检查 `-snapshot-dir` 是否指向 daemon 的 `snapshot.dir`，且 daemon 配置已开启 `snapshot.enabled: true` |
| collect / :19320 指标数量变少 | 检查 `collection.min_priority`：`medium` 跳过 Low、`high` 仅 High |
| GPU/NPU/Chassis 无数据 | 对应命令（`nvidia-smi`/`npu-smi`/`ipmitool`）缺失即优雅降级返回空，非错误；`npu` 仍输出 `npu_num=0` |
| health 评分与 web 不一致 | v0.3.5 已修复：CLI 与 snapshot 同 scope 下判定一致（无 NPU 硬件均判 `cpu_only`）；若仍不一致，检查 CLI 与 daemon 是否用同一 `features` 配置 |
| DCMI/NPU CGo 编译失败 | `dcmi_cgo.go` 在 `-tags dcmi` 后，需真机 CANN SDK；默认构建排除即可 |
| 健康度无 `health_*.jsonl` 文件 | v0.3.3 起 daemon 不再落盘健康度；用 `catmonitor health -o json >> health.jsonl` 自行持久化 |
| dfee exporter `:9333` 无 dsmi/ipmi 数据 | 无 NPU/IPMI 硬件时优雅降级为空，符合预期；`static_*` 仍采集（命令可用字段有值，否则空） |
| dfee `static_software_info` 字段全空 | 软件采集依赖 `python3`/`pip`/`nvcc`/`npu-smi` 等命令；容器内可用 `-docker-container <name>` 经 `docker exec` 采集 |

> 无 NPU/GPU 环境的系统测试结果见 [docs/test_report.md](test_report.md)。

---

## 12. 容器化部署

CATMonitor 提供 Generic、NVIDIA GPU、Ascend NPU 三类 Control 镜像，以及按需启用的 CPU/NPU Stress workload 镜像。完整文档见 [docker/README.md](../docker/README.md)。

### 12.1 镜像类型

| 镜像 | 适用环境 | 说明 |
|------|---------|------|
| `catmonitor-npu` | 有 Ascend NPU | Debian/glibc 两步构建（golang 容器挂载 driver 编译 + debian 运行时打包），链接 `libdcmi.so`，采集 123 项 NPU 指标 |
| `catmonitor-gpu` | 有 NVIDIA GPU | NVIDIA Control 镜像；监控 GPU，CPU Stress 仍由独立 workload 镜像提供 |
| `catmonitor-generic` | 无 GPU/NPU 的通用节点 | Alpine 多阶段构建，纯 Go 编译，不依赖硬件驱动 |
| `catmonitor-stress-cpu` | 可选 CPU Stress | 包含 STREAM/HPL/HPCG、MPI/OpenBLAS 与 `catmonitor-stress-exec`，不包含 Control/Web |
| `catmonitor-stress-npu` | 可选 Ascend NPU Stress | 包含 CANN/torch_npu/NPU Burn 与 `catmonitor-stress-exec`，仅在匹配的 Ascend 节点启用 |

### 12.2 构建与启动

```bash
cd CATMonitor
docker/build.sh            # 自动检测 NPU driver（有则 npu，无则 generic）
docker/build.sh npu         # 强制 NPU Control 镜像
docker/build.sh gpu         # 强制 NVIDIA GPU Control 镜像
docker/build.sh generic     # 强制 Generic Control 镜像

# Docker Compose 一键启动 daemon + web + dfee 三服务
docker compose -f docker/docker-compose.yml up -d
```

### 12.3 端口

| 容器端口 | 服务 | 端点 |
|---------|------|------|
| 19320 | daemon Prometheus exporter | `/metrics`、`/-/healthy`、`/-/ready` |
| 19321 | faultsub REST API（配置开启） | `/faultsub/*` |
| 19322 | web 仪表盘 | `/`、`/api/snapshot`、`/api/collectors`、`/stress/` |
| 19323 | dfee SPA | `/`、`/api/dfee` |
| 9333 | dfee Prometheus exporter | `/metrics`（`node_*`/`dsmi_*`/`ipmi_*`/`static_*`） |

### 12.4 NPU 环境注意事项

- NPU 镜像**必须用 Debian（glibc）**，alpine（musl libc）与 `libdcmi.so` 不兼容
- 需挂载 `/usr/local/Ascend/driver` + `/usr/local/Ascend/nnae` 并设置 `LD_LIBRARY_PATH`
- `--device /dev/davinci*` 挂载 NPU 设备，`--privileged` 访问 ipmitool/dmidecode/smartctl

> 构建细节、docker run 手动启动、故障排查等完整内容见 [docker/README.md](../docker/README.md)。
