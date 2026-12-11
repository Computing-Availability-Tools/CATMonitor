# CATMonitor 功能规格说明书 (SPEC)

> **CATMonitor** — Computing Availability Tools Monitor
> 服务器运行指标采集、健康度评估与 Prometheus 导出守护进程
>
> 本文档描述 CATMonitor 的功能需求，不含技术实现细节。架构与模块设计见 [DESIGN.md](DESIGN.md)，使用方法见 [使用手册](docs/User_Manual.md)，指标清单见 [docs/CATMonitor_indi_list.md](docs/CATMonitor_indi_list.md)。各特性的详细规格见对应 `features/<feature>/*_SPEC.md`。

---

## 1. 概述

### 1.1 软件定位

CATMonitor 是 CAT (Computing Availability Tools) 系列软件之一，用于采集服务器各部件（CPU、内存、硬盘、GPU、NPU、网卡、机箱等）的运行指标，基于采集结果评估服务器整体健康度，并以 Prometheus 兼容格式导出供长期存储与告警。

### 1.2 核心需求

1. **多部件指标采集**：覆盖 CPU、内存、硬盘、GPU、NPU、网卡、机箱共 7 个部件，**216 个指标**。
2. **健康度评估**：基于采集指标自动计算 0-100 健康分，自动检测 GPU/NPU 切换权重方案，输出等级与扣分明细。
3. **Prometheus 导出**：daemon 内置 `/metrics` 端点，以 Prometheus 文本格式导出全部采集指标，零额外进程。
4. **Web 可视化**：独立 Web 仪表盘二进制，可视化单机健康度与各部件指标。
5. **能效监控**：能效指标实时图表 SPA，支持交互式筛选与卡片拖拽缩放。
6. **易扩展**：新增部件采集器只需实现统一接口并注册，核心代码零修改。
7. **可配置**：每个指标的采集周期、是否启用、采集优先级均可通过配置调整；支持 `collection.min_priority` 按优先级阈值控制采集粒度（low 全采 / medium 跳过 Low / high 仅 High）。
8. **跨平台**：Linux 与 Windows 双平台支持。
9. **优雅降级**：无 GPU/NPU/BMC 等硬件或工具缺失时，对应采集器返回空、不崩溃、不影响其它采集器。

### 1.3 技术约束（概要）

| 项目 | 约束 |
|------|------|
| 开发语言 | Go 1.23.4+（以 `go.mod` 为准） |
| 目标平台 | Linux / Windows |
| 运行模式 | 常驻守护进程 |
| 配置文件 | YAML |
| 外部依赖 | 仅 `gopkg.in/yaml.v3`；GPU 经 `nvidia-smi`、NPU 经 `dcmi`(CGo)/`npu-smi`/`hccn_tool`、机箱经 `ipmitool`，默认构建无 CGo |
| 输出 | 本地 JSONL 文件 + Prometheus 文本（`/metrics`） |

> 技术实现、目录结构、数据流见 [DESIGN.md](DESIGN.md)。

---

## 2. 功能模块

CATMonitor 由采集核心与特性层组成。特性层各模块独立成包，均有自己的规格文档：

| 模块 | 功能 | 规格 |
|------|------|------|
| 采集核心 | Collector 接口 + Registry 注册表 + Scheduler 调度，7 个部件采集器 + 来源层（14 包） + 指标采集目录（含 feature-scope 白名单） | [DESIGN.md](DESIGN.md) §1-2 |
| `features/health` | 健康度评估：消费采集指标，按部件评估器 + 权重自适应，输出总分/等级/扣分明细 | [HEALTH_SPEC.md](features/health/HEALTH_SPEC.md) |
| `features/snapshot` | Snapshot 统一生产：daemon 唯一生产 per-component `snapshot_<comp>.json` + 全局 `snapshot.json`（health/collectors/intervals/system_specs），只读特性消费快照 | [DESIGN.md](DESIGN.md) §6 |
| `features/web` | Web 仪表盘二进制：**只读消费** snapshot，概览页 + 部件详情页 + 趋势 + 设备规格；同一 `:19322` listener 的 `/stress/` 页面通过 daemon control socket 查询/控制可靠性压测 | [Web_SPEC.md](features/web/Web_SPEC.md) |
| `features/dfee` | 能效监控独立二进制：**只读消费** snapshot，能效指标过滤 + CPU 利用率推导 + 网络差值 + CSV 落盘，交互式实时图表 + **内置 Prometheus exporter（`:9333/metrics`）** 将 snapshot 映射为 `node_*`/`dsmi_*`/`ipmi_*`/`static_*` 格式 | [dfee_SPEC.md](features/dfee/dfee_SPEC.md) |
| `features/exporter` | Prometheus 导出：CachingStorage 包装存储 + `/metrics` 端点 + 健康端点；`/snapshot` 只读快照端点 | [exporter_SPEC.md](features/exporter/exporter_SPEC.md) |
| `features/console` | 机队控制台：`catmonitor-console` 二进制汇总多节点（静态节点表拉取快照），机队总览/节点详情/离线检测/转变式告警 + 事件 API（`:19324`） | [console_SPEC.md](features/console/console_SPEC.md) |
| `features/faultsub` | 故障订阅推送：NPU 故障判定（卡掉线/健康状态/错误码/HBM UCE/RoCE 链路） + HTTP Webhook 推送 + 订阅/快照/事件 REST API | [faultsub_SPEC.md](features/faultsub/faultsub_SPEC.md) |
| `features/stragglerout` | 落后节点 KPI 输出：NPU KPI 时序按"每时刻×每卡"聚合追加写日级 JSONL，供 straggler 慢节点检测器消费 | [stragglerout_SPEC.md](features/stragglerout/stragglerout_SPEC.md) |
| `features/stress` | 可靠性压测：daemon 唯一作业 Controller（`/run/catmonitor/control.sock`），经 Docker Executor 调用 workload 容器内 STREAM/HPL/HPCG/NPU Burn 插件；CLI/Web 查询、启动与取消；结果不计入健康总分 | [STRESS_SPEC.md](features/stress/STRESS_SPEC.md) |

---

## 3. 健康度评估

### 3.1 权重方案

| 场景 | CPU | Memory | Disk | GPU/NPU | Network | Chassis | 合计 |
|------|-----|--------|------|---------|---------|---------|------|
| 无 GPU/NPU（cpu_only） | 25 | 25 | 30 | — | 10 | 10 | 100 |
| 加速卡 1-2 卡（accelerated_2card） | 20 | 20 | 20 | 20 | 10 | 10 | 100 |
| 加速卡 3-4 卡（accelerated_4card） | 15 | 15 | 20 | 30 | 10 | 10 | 100 |
| 加速卡 5-8 卡（accelerated_8card） | 15 | 15 | 15 | 35 | 10 | 10 | 100 |

> 自动检测：根据实际采集到的指标是否含 GPU/NPU 指标自动选择方案（非命令是否存在），无硬件或采集失败时均能正确选择。有 GPU 指标时按 5-8 卡方案；NPU 按唯一 `npu_id` 计数选卡数档（5-8 卡→8 卡、3-4 卡→4 卡、1-2 卡→2 卡，无 per-device 指标时回退 `npu_num/2`）。无 BMC（无 chassis 指标）时 Chassis 权重并入 CPU。

### 3.2 等级

| 得分范围 | 等级 | 含义 |
|----------|------|------|
| 90-100 | Excellent | 服务器运行良好 |
| 75-89 | Good | 轻微问题，建议关注 |
| 60-74 | Warning | 存在风险，需检查 |
| 0-59 | Critical | 严重问题，需立即处理 |

### 3.3 扣分规则

各部件按 High/Medium 指标设定扣分阈值，触发即按满额分百分比扣分，多卡场景取最差卡。覆盖：
- **CPU**：使用率、温度、Load Average、MCE
- **内存**：使用率、CE/UCE 错误、Swap、饱和度、碎片化
- **硬盘**：使用率、SMART、I/O Error、I/O Wait
- **GPU/NPU**：使用率、温度、显存、ECC、功耗、错误码
- **网络**：error_count（错误/丢包累计）、TIME_WAIT / ESTABLISHED 连接数
- **机箱**：进风口 / 出风口温度

> 规则与阈值详见 [features/health/HEALTH_SPEC.md](features/health/HEALTH_SPEC.md)。

---

## 4. 指标采集

> 完整清单见 [docs/CATMonitor_indi_list.md](docs/CATMonitor_indi_list.md)。

### 4.1 采集优先级

- **High**：核心运行指标，直接影响健康度判断，默认采集，周期 3-5s
- **Medium**：重要辅助指标，对健康度有参考价值，默认采集，周期 10-60s
- **Low**：诊断性指标，按需采集，默认不采集

> **采集粒度控制**：`collection.min_priority` 配置项按优先级阈值预过滤——`low`（默认，全采）、`medium`（跳过 Low）、`high`（仅 High）。采集器经 `AnyWanted` DI 在执行采集前判断是否有目标指标通过阈值，无则整组跳过，降低无谓开销。

### 4.2 各部件指标概要

| 部件 | 指标数 | High | Medium | Low | Linux | Windows |
|------|--------|------|--------|-----|:-----:|:-------:|
| CPU | 39 | 4 | 21 | 14 | ✅ | ✅（基础指标，扩展指标 Linux 专有） |
| Memory | 20 | 4 | 11 | 5 | ✅ | ✅（同上） |
| Disk | 14 | 1 | 9 | 4 | ✅ | ✅（2/9） |
| GPU | 8 | 3 | 4 | 1 | ✅ | ✅（7/7） |
| NPU | 123 | 11 | 91 | 21 | ✅ | ✗（Linux 专有；DCMI 走 CGo `-tags dcmi`，Windows no-op 降级） |
| Network | 7 | 1 | 5 | 1 | ✅ | ✅（5/5） |
| Chassis | 5 | 2 | 2 | 1 | ✅ | ✅（无平台构建标签、跨平台编译；运行时无 ipmitool/BMC 时空采集优雅降级） |
| **合计** | **216** | **26** | **143** | **47** | | |

> v0.3.2 NPU 指标 74→119（新增 45 项 `hccn_tool` 网络统计指标，Medium），指标总数 159→204。v0.3.3 新增 NPU `card_drop`（掉卡检测，High）并将 `error_code` 升级为 High，指标总数 204→205。v0.3.3 后续合并 `feature/wyx/add-metrics`：Disk 新增 4 项累计 raw counters + GPU 新增 `memory_detail`，指标总数 205→210。v0.3.5 合并 `origin/develop`：CPU 删 `die_core_num`（40→39）、Memory 新增 `swap_detail`（19→20）、Disk 新增 `space_detail`（13→14）、NPU 新增 `process_info`/`process_total`/`npu_util`（120→123）、Network 新增 `rx_bytes_total`/`tx_bytes_total`（5→7），指标总数 210→216。

### 4.3 指标采集目录

为统一管控"采哪些指标、按什么优先级、默认是否采集"，提供指标采集目录（`configs/metrics.yaml` 为默认目录，模块可用自有 `metrics.yaml` 按 name 覆盖合并）。默认策略：High/Medium + 静态身份指标默认采集，Low 诊断指标默认不采集。目录中缺失的指标默认放行，避免静默丢数据。

**Feature-scoped 采集**：`catmonitor.yaml` 的 `features` 列表声明各特性所需指标（每个 feature 的 `metrics.yaml` 列出其需要的指标 name）。daemon 启动时经 `metrics.LoadFeatureOverrides` 一次性加载全部 feature 覆盖，按 **higher-priority-wins** 规则合并（同名指标取高优先级，其余字段后写覆盖）；再以 `SetFeatureScope` 取各 feature 列出指标的**并集**建立白名单；`features` 非空时，`metrics.Filter` 只保留白名单内且 `priority ≥ collection.min_priority` 的指标，`AnyWanted` 跳过产出全 out-of-scope 的子方法（不空跑硬件）；`features` 为空则退回默认目录全集 + min_priority 预过滤。例如 `features: [dfee]` 只采 dfee `metrics.yaml` 列出的指标并集，`features: [web, dfee]` 采 web∪dfee 并集。同时 `ComponentIntervals` 取各 feature `metrics.yaml` 声明 interval 的最小值派生每组件采集 cadence（C_comp），覆盖 `collectors.<name>.interval`——使 feature 所需刷新节奏成为采集节奏（采集即快照刷新）。

---

## 5. 命令行功能

| 子命令 | 功能 |
|--------|------|
| `daemon` | 启动守护进程：持续采集 + Prometheus 导出（默认）。`snapshot.enabled` 时经 snapshot GlobalWriter 按全局 cadence 周期评估健康度并写入 `snapshot.json`；`health` 子命令另可按需评估 |
| `collect` | 单次采集所有指标，输出 JSON 或表格 |
| `health` | 基于当前指标执行一次健康检查，输出评估报告 |
| `stress` | 显式运行 Linux 可靠性压测（STREAM/HPL/HPCG/NPU Burn，结果不计入健康总分） |
| `list` | 列出所有已注册采集器 |
| `version` | 显示版本信息 |

| 参数 | 说明 |
|------|------|
| `-c, --config` | 配置文件路径（平台自适应默认值） |
| `-o, --output` | 输出格式：`json` / `table` |
| `-h, --help` | 帮助信息（解析后即退出） |

> 完整用法与示例见 [使用手册](docs/User_Manual.md)。

---

## 6. Web 仪表盘与能效监控

### 6.1 Web 仪表盘

独立二进制 `catmonitor-web`，**只读消费** daemon 产出的 snapshot（全局 `snapshot.json` + per-component `snapshot_<comp>.json`），可视化单台服务器的健康度与各部件采集指标。不再自行采集——采集与 snapshot 生产统一由 daemon 完成。

- **概览页**：整体健康度 + 设备规格面板 + 各部件状态 + 部件概览卡片（趋势 sparkline）
- **部件详情页**：部件得分/扣分项 + 趋势面板 + 全部指标表
- **REST API**（只读）：`GET /api/snapshot`（组装 global+per-comp）、`GET /api/collectors`、`GET /api/config`
- **启动参数**：`-addr`（默认 `:19322`）、`-snapshot-dir`（须与 daemon `snapshot.dir` 一致）、`-control-socket`（daemon Stress control plane，默认 `/run/catmonitor/control.sock`；控制客户端始终构造、`/stress/` 页面始终挂载）；`-config` 仅为旧命令兼容的 deprecated no-op
- **端口回退**：`:19322` 被占用时自动 +1 递增

> 详见 [features/web/Web_SPEC.md](features/web/Web_SPEC.md)。

### 6.2 能效监控（dfee）

独立二进制 `catmonitor-dfee`（默认端口 `:19323`），**只读消费** daemon 产出的 snapshot，渲染 `/dfee/` SPA 展示能效相关指标的实时图表。

- **能效指标过滤**：从 snapshot 指标过滤能效项（78 个 efficiency spec），按部件分组
- **图表**：34 张实时图表——NPU 13（含 HCCS/PCIe 带宽收发 4 项）+ GPU 5（功耗/利用率/温度/显存利用率/频率）+ CPU 3 + 内存 2 + 磁盘 6 + 网络 2 + 机箱 3；无对应硬件的部件分组（NPU/GPU 等）自动隐藏；整机功耗图仅含整机 `power`（不含 `fan_power`）
- **CPU 利用率推导**：8 个原始 jiffies → 7 项利用率百分比（后端有状态 delta）
- **网络字节差值**：累计值 → 采集间增量
- **交互**：卡片拖拽重排 + 手柄缩放 + 虚线对齐辅助、多选下拉筛选、模块折叠
- **CSV 落盘**：`-csv=enabled` 时按 `-csv-interval` 周期写标准 CSV 到 `-csv-dir`，并附 Grafana Dashboard 模板（`grafana-dashboard.json`）
- **Prometheus exporter**：`-exporter=enabled` 时启动独立 `/metrics` 端点（`:9333`），将 snapshot 映射为 `node_*`（CPU/内存/网络/磁盘 raw counters）/ `dsmi_*`（NPU）/ `ipmi_*`（机箱）/ `static_hardware_info`+`static_software_info`（启动时一次性采集的硬件/软件身份）格式；`supplementDiskStats` 直接读 `/proc/diskstats` 补 snapshot 未覆盖的设备。零外部 prometheus 库依赖（自实现文本 exposition）
- **静态信息采集**：启动时通过 `ipmitool`/`lscpu`/`dmidecode`/`lsblk`/`npu-smi`/`nvidia-smi`/`nvcc`/`pip` 等命令采集硬件与软件版本（OS/NPU 驱动/CANN/Python/PyTorch/vLLM 等），无对应工具或权限时优雅降级为空
- **解耦**：独立二进制（`features/dfee` package main），只读 snapshot，不修改 web 业务代码
- **启动参数**：`-addr`（默认 `:19323`）、`-snapshot-dir`（须与 daemon `snapshot.dir` 一致）、`-exporter`（`enabled`|`disabled`，默认 disabled）、`-exporter-port`（默认 `9333`）、`-device`（NPU 设备过滤，逗号分隔，空=全部）、`-docker-container`（容器名，用于软件版本采集）、`-csv`（`enabled`|`disabled`，默认 disabled）、`-csv-dir`（默认 `/var/lib/catmonitor/csv`）、`-csv-interval`（默认 `10s`）、`-max-runtime`（最长运行时长如 `10m`/`1h`，`0` = 常驻）

> 详见 [features/dfee/dfee_SPEC.md](features/dfee/dfee_SPEC.md)。

---

## 7. Prometheus 导出

daemon 内置 Prometheus 兼容导出，无需额外进程。

- **端点**：`GET /metrics`（`:19320`）输出 Prometheus 文本格式全部采集指标
- **命名**：`catmonitor_{component}_{name}`，特殊字符替换为 `_`
- **类型**：累计型（`_total`/`_time` 后缀）为 counter，其余为 gauge，含 `# HELP`/`# TYPE` 头
- **健康端点**：`GET /-/healthy`（存活）、`GET /-/ready`（缓存就绪）
- **零侵入**：CachingStorage 包装在 JSONLStorage 外，一次采集同时落盘 + 缓存导出

> dfee 二进制另内置独立 Prometheus exporter（`:9333/metrics`），输出 `node_*`/`dsmi_*`/`ipmi_*`/`static_*` 命名（对齐 node_exporter/dsmi 风格），与 daemon 的 `catmonitor_*` 导出互不冲突，由 `-exporter=enabled` 开启。

> 详见 [features/exporter/exporter_SPEC.md](features/exporter/exporter_SPEC.md)。

---

## 8. 配置规格

`configs/catmonitor.yaml`：

```yaml
server:
  type: auto              # auto | cpu_only | accelerated

collectors:               # 每个采集器可独立配置 enabled + interval
  chassis:  { enabled: true, interval: 3s }
  cpu:      { enabled: true, interval: 3s }
  memory:   { enabled: true, interval: 3s }
  disk:     { enabled: true, interval: 5s }
  gpu:      { enabled: true, interval: 3s }
  npu:      { enabled: true, interval: 3s }
  network:  { enabled: true, interval: 3s }

storage:
  data_dir: /var/lib/catmonitor/data
  max_file_age: 168h
  rotation: daily

health:
  enabled: true
  weight_scheme: auto     # auto | cpu_only | accelerated_2card | accelerated_4card | accelerated_8card

collection:
  min_priority: medium   # low (全采) | medium (跳过 Low) | high (仅 High)

features: [web, dfee, health] # feature-scope 白名单：各 feature metrics.yaml 并集；空 = 默认目录全集
                           # 派生 per-component 采集 cadence C_comp = min(声明该 comp 的 feature interval)

stress:                    # 可靠性压测（默认 off，显式启用）；详见 features/stress/STRESS_SPEC.md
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
snapshot:                 # daemon 统一生产 snapshot 供 web/dfee 只读消费
  enabled: true           # 代码默认 off（config.Default()），随仓 configs/catmonitor.yaml 设为 true；off 时 daemon 不写 snapshot 文件，行为同前
  dir: /var/lib/catmonitor/snapshot   # snapshot_<comp>.json + snapshot.json 目录

faultsub:                 # 故障订阅推送（默认 off）；详见 features/faultsub/faultsub_SPEC.md
  enabled: false
  rest_addr: ":19321"      # 订阅 REST API 监听地址
  webhook_timeout: 5s
  webhook_retry: 1
  event_buffer: 1024
  defaults: { debounce_ms: 0, min_severity: "warning" }
  rules: { card_drop: true, npu_health: true, npu_error_code: true, hbm_uce: true, ddr_uce: true, roce_link_down: true, driver_unhealthy: false }

straggler_output:         # 落后节点 KPI 文件输出（默认 off）；详见 features/stragglerout/stragglerout_SPEC.md
  enabled: false
  data_dir: /var/lib/catmonitor/straggler
  retention: 360h         # 15 天
  flush_interval: 60s
```

---

## 9. 非功能性需求

| 项目 | 要求 |
|------|------|
| 优雅退出 | 捕获 SIGINT/SIGTERM，等待当前采集周期完成 |
| 日志 | Go 标准库 `log/slog` |
| 错误隔离 | 单个采集器失败不影响其他采集器 |
| 资源占用 | 目标内存 < 50MB，CPU < 2% |
| 数据轮转 | 按天生成文件，超期自动清理 |
| 跨平台 | Linux 和 Windows 双平台编译通过 |
| 优雅降级 | 无 GPU/NPU/BMC/工具时对应采集器返回空、不崩溃 |

---

## 10. 测试要求

1. **每增加一个指标采集，必须验证采集是否正确**，不通过则修改重新测试。
2. **每完成一个阶段，做一次完整测试**，输出测试报告 `docs/test_report.md`。
3. **无硬件由 mock 驱动**：GPU/NPU/Chassis 在无硬件环境用 mock + 优雅降级路径验证。

| 层级 | 范围 |
|------|------|
| 单元测试 | 每个采集器/来源包/特性模块独立 |
| 集成测试 | 多采集器协同 + 调度引擎 |
| 健康度测试 | 评分计算正确性 |
| Mock 测试 | GPU/NPU 无硬件场景 |
| 端到端测试 | 守护进程启动→采集→存储→评分→导出 |

> [docs/test_report.md](docs/test_report.md) 保留 v0.3.5/V1 历史测试记录；当前 Unified Stress V2 的自动化范围、硬件矩阵和实机证据边界见 [features/stress/STRESS_TEST_GUIDE.md](features/stress/STRESS_TEST_GUIDE.md)。

---

## 11. 版本演进

| 版本 | 主要内容 |
|------|----------|
| v0.3.6 | Unified Stress V2：daemon 成为唯一 Controller；CLI/Web 通过 `/run/catmonitor/control.sock` 访问同一作业；daemon 用 Docker Executor 调用 CPU/NPU workload 容器中的 typed plugin；统一 Web listener `:19322`；Monitoring-only 仍保持三容器且不要求 Docker Socket/control socket；旧 Monitoring YAML 兼容，旧 Stress V1 YAML 不兼容 |
| v0.3.5 | 合并 `origin/develop`：新增第一版 `features/stress` 可靠性压测模块及 STREAM/HPL/HPCG/NPU Burn、历史 V1 Web/adapter/安装工具链；dfee CSV 落盘 + Grafana Dashboard；健康评估新增 chassis/network 部件 + 4 套权重方案 + server_type 判定一致性修复；collectors 改进；新增 `internal/source/lspci`；stragglerout KPI 扩展；端口统一 19320-19323；指标总数 210→216。该行是历史记录，当前部署以 v0.3.6 文档为准 |
| v0.3.3 后续 | 合并 `feature/wyx/add-metrics`：dfee 新增 Prometheus exporter（`:9333/metrics`，`node_*`/`dsmi_*`/`ipmi_*`/`static_*`）+ 静态软硬件信息采集；Disk 新增 4 项累计 raw counters；GPU 新增 `memory_detail`；`LoadFeatureOverrides` higher-priority-wins 合并替代逐个 `LoadModuleOverride`；NPU `power_draw` 单位修正（DCMI 返回 0.1W → W）；faultsub `/-/ready` 改用 `written` 标志（健康 NPU 不再误报 503）；IPMI `cacheDir` 改绝对路径；新增 `docker/` 容器化方案（NPU/generic 镜像 + compose 编排） |
| v0.3.3 | 采集粒度控制（`collection.min_priority` + `AnyWanted` DI 预过滤）；daemon 移除周期健康检查（改由 `health` 子命令）；web 退出清 snapshot；修复 npu 非 linux 桩签名致 Windows 交叉编译失败 |
| v0.3.2 | 新增 Prometheus exporter（`:9100/metrics`）；NPU 新增 45 项 `hccn_tool` 网络统计（74→119）；IPMI 来源层重构（`sdr→sensor`、定向采集、两级缓存、降级回退）；dfee 能效监控增强（卡片拖拽缩放、多选下拉筛选、模块折叠）；`--help` 解析后退出 |
| v0.3.1 | 新增 Chassis 机箱环境采集器（5 指标）、Disk 读/写耗时、`features/dfee` 能效监控模块 |
| v0.3.0 | 引入指标采集目录 + `features/` 特性层（health/web），健康度抽取为按部件评估器 |
| v0.2.x | 来源层引入与扩展（14 包）、NPU 指标 5→74 device 并行、Web 仪表盘 |
