# console 机队控制台界面设计规范 (console_UI)

> **文档定位**:console Web UI 的视觉设计系统与页面交互规范;功能范围见 [console_SPEC.md](console_SPEC.md),架构与实现见 [console_DESIGN.md](console_DESIGN.md)。
>
> **技术路线(决策记录,2026-12-11)**:原生 JS + vendored **uPlot**。保持仓库"无前端构建步骤 + `//go:embed` 单二进制"传统;时序图表复用 Grafana 同款渲染引擎 uPlot(MIT,单文件 ~40KB,vendor 进 `static/vendor/`)。备选方案 Vite+React+ECharts(需引入 Node 构建,割裂 web/dfee 范式)与纯手写图表(交互上限低)已评估不采纳。
>
> **设计基调**:对齐 Datadog / Grafana / NVIDIA Enterprise Dashboard 的企业级监控产品气质——深色、克制、信息层级清晰;明确避免大面积渐变、光效、玻璃拟态等过度装饰。

---

## 1. 设计原则

1. **一眼分层**:KPI → 分布 → 明细,自上而下信息密度递增;
2. **语义一致**:同一含义永远同一颜色(健康等级/状态/曲线序列),全站不变;
3. **数字可读**:全部数值 `tabular-nums` 等宽对齐,大数字+弱单位;
4. **三态齐备**:任何数据区块必备 加载中 / 空数据 / 离线(或错误)三种状态,不留白屏;
5. **克制高亮**:异常"明显但不刺眼"——soft 底色 + 语义色描边,不闪烁不动画(告警不是圣诞树);
6. **单二进制**:`go build` 产物即全部前端,无 Node 工具链,部署形态不变。

## 2. 色彩系统(tokens.css)

### 2.1 背景与文本

| Token | 值 | 用途 |
|---|---|---|
| `--bg-canvas` | `#0A0F1C` | 页面底色 |
| `--bg-panel` | `#101728` | 顶栏/侧栏/面板 |
| `--bg-card` | `#151F33` | 卡片 |
| `--bg-card-hover` | `#1A2440` | 卡片/表格行悬停 |
| `--bg-inset` | `#0C1322` | 内嵌区(输入框/代码/tooltip 底) |
| `--text-primary` | `#E8EDF7` | 主文本 |
| `--text-secondary` | `#9AA4BC` | 次要文本(标题/说明) |
| `--text-muted` | `#667085` | 辅助文本(单位/表头/时间) |
| `--border-subtle` | `#1F2A44` | 卡片边框/分隔线/图表网格 |
| `--border-default` | `#2A3854` | 输入框/悬停边框 |
| `--border-strong` | `#3A4A6E` | 焦点边框 |

### 2.2 语义色(状态)

| Token | 值 | soft 背景 | 含义 |
|---|---|---|---|
| `--ok` | `#34B37E` | `rgba(52,179,126,.12)` | 正常 / Excellent / Good / online |
| `--warn` | `#E5A93D` | `rgba(229,169,61,.12)` | Warning 级 / 数据过期提示 |
| `--crit` | `#E5484D` | `rgba(229,72,77,.14)` | Critical 级 / node_critical 事件 |
| `--offline` | `#6B7280` | `rgba(107,114,128,.14)` | 离线 / unknown |
| `--accent` | `#4C8DFF` | `rgba(76,141,255,.14)` | 强调/链接/选中/当前导航 |
| `--info` | `#2CC5C0` | `rgba(44,197,192,.12)` | 信息辅助 |

健康等级映射:Excellent/Good → `--ok`;Warning → `--warn`;Critical → `--crit`;Offline → `--offline`。等级除颜色外**必须带文字徽章**(色盲可辨)。

### 2.3 图表数据序列色(多序列循环,最多 6)

`--series-1 #4C8DFF` 蓝 → `--series-2 #2CC5C0` 青 → `--series-3 #9B7EF2` 紫 → `--series-4 #E58A3D` 橙 → `--series-5 #5BC08F` 绿 → `--series-6 #E5484D` 红(预留给异常序列)

## 3. 排版与形状

- **字体栈**:正文 `system-ui, -apple-system, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif`;数字/时间/代码 `ui-monospace, "JetBrains Mono", "Cascadia Mono", Consolas, monospace`
- **字号阶梯**:12(辅助/表头/单位)/ 13(正文/表格)/ 14(卡片标题/按钮)/ 16(区块标题)/ 22(KPI 数值)/ 28(详情页健康分大数字)
- **数值排版**:全局 `font-variant-numeric: tabular-nums`;数值 600 字重,单位用 `--text-muted` 弱层级(如 `92` + `分`)
- **间距**:8px 网格(4 / 8 / 12 / 16 / 24 / 32)
- **圆角**:4px(卡片/按钮/徽章)、6px(图表壳等大容器)
- **边框**:1px;深色主题不用投影分层,用背景三级+边框(可选 `box-shadow: 0 1px 2px rgba(0,0,0,.3)`)

## 4. 布局系统

```
┌──────────────────────────────────────────────────────┐
│ 顶栏 48px:CATMonitor Console | 集群 | 自动刷新 | 时钟 │
├────────┬─────────────────────────────────────────────┤
│ 导航    │ 主内容区 padding 16px, max-width 1600px      │
│ 208px  │  grid gap 12px;区块纵向堆叠                  │
│ 可折叠  │                                             │
└────────┴─────────────────────────────────────────────┘
```

- 顶栏:左侧 logo 标识 + "CATMonitor Console"(与 web 的单机仪表盘可区分);右侧集群标签(MVP 静态)、自动刷新开关+间隔显示、本地时钟(mono)
- 左导航:概览 / 节点 / 事件 / 设置(MVP 四项;Phase 1 增"趋势""分组");当前项左侧 2px `--accent` 条 + soft 背景
- 响应式断点:`≤1280px` 卡片墙 4→3 列;`≤960px` 导航折叠为 56px 图标列、3→2 列;`≤640px` 单列
- 卡片墙网格:`repeat(auto-fill, minmax(264px, 1fr))`

## 5. 组件规范

### 5.1 KPI 卡片(概览页第一层)

- 统一高度 88px;结构:标题(12px `--text-secondary`)→ 数值(22px/600/tabular)→ 副信息(12px `--text-muted`,如 "56/58 在线"、"较昨日 +2")
- Critical 类 KPI(如 Critical 节点数 >0)数值用 `--crit` 并在卡头加 2px 顶边条

### 5.2 节点卡片(卡片墙)

- 尺寸随网格;左侧 3px 等级色条;三行:
  ① 节点名(14px/600,超长截断)+ 状态徽章(右上)
  ② 健康分数值(20px/600)+ 等级词(12px 等级色)
  ③ 标签 chips(12px `--text-muted`,最多 3 个)+ 新鲜度("3s 前";超过 `offline_after` 变 `--warn` 并显示"数据过期")
- hover:边框 `--border-default`→`--border-strong`,背景 `--bg-card-hover`;点击整卡 → `#/node/<name>`
- offline 卡:整卡 60% 不透明度 + 灰色等级条 + 健康分旁注"最后已知 · 5m 前"

### 5.3 数据表格

- 表头:12px `--text-muted`,可排序列带 ▾/▴ 指示;行高 36px;行 hover 背景 `--bg-card-hover`
- 数字列右对齐 + tabular;状态列用徽章;首列节点名可点击

### 5.4 状态徽章

- 高 20px、圆角 3px、内边距 0 8px;`soft 背景 + 语义色文字 + 语义色 40% 边框`
- 例:Critical = `--crit-soft` 底 + `--crit` 字;online = ok 系;offline = 灰系

### 5.5 健康分展示(节点详情页头部)

- 数值 28px/700 + 等级徽章;下方 0-100 微型刻度条(高 6px,60/75/90 三处分界刻度,游标指当前分)

### 5.6 图表壳(所有图表的统一容器)

- 头部:标题(14px/600)+ 副标题(指标含义+单位,12px `--text-muted`)+ 右侧时间范围控件(MVP 固定"最近 1h",Phase 1 扩 15m/1h/6h/24h)
- 主体:图表区高 200–260px;底部序列图例 chips(点击 toggle 显隐,隐藏时 chip 降透明度)

### 5.7 机队等级分布(比例条)

- 横向堆叠条(高 12px,四段语义色)+ 下方图例行 `Excellent 42 · Good 12 · Warning 3 · Critical 1 · Offline 2`
- 不用环形图:比例条在深色主题下更克制、标签更易读

### 5.8 事件时间线(事件页)

- 左侧 6px 状态点 + 竖向连线;条目:时间(mono 12px)+ 类型徽章 + 节点名(链接)+ 转变描述(`online → offline` / `92 → 54`)
- `node_critical` 条目可展开扣分明细(top3 规则+扣分值);倒序排列

### 5.9 三态规范

| 状态 | 呈现 |
|---|---|
| 加载中 | 骨架屏:区块形状的 `--bg-inset` 灰块,克制的 shimmer(1.2s 循环,透明度 5% 摆动) |
| 空数据 | 居中 12px `--text-muted`"暂无数据" |
| 离线/错误 | 区块内顶部黄条幅(`--warn-soft` 底):"节点离线,展示最后已知数据(5m 前)";拉取失败为"请求失败,稍后重试" |

## 6. 图表规范(charts.js,基于 uPlot)

- **统一封装**:`charts.render(el, {series, unit, yMax, ...})`,内部固化本节全部默认值,页面代码不直接碰 uPlot 配置
- **坐标轴**:x 轴时间 `HH:MM:SS`(12px `--text-muted`);y 轴自动量程,健康分固定 0–100;网格 `--border-subtle` 1px 点线
- **曲线**:1.5px;面积图填充对应序列色 12% 透明度;多序列按 §2.3 循环取色
- **交互**:hover 十字准线 + 最近点高亮 + tooltip(`--bg-inset` 底,序列名+值+单位,数值 mono);图例 chips toggle 序列;容器 `ResizeObserver` 触发重绘
- **时间窗**:MVP 固定"最近 1h"(score 历史环 240 点 @15s);Phase 1 增加范围切换与双击复位
- uPlot 文件 vendor 进 `static/vendor/uplot.iife.min.js`(保留文件头 MIT 许可声明,另存 `uplot.LICENSE` 副本);升级 = 替换单文件

## 7. 页面规格(线框 + 数据源)

### 7.1 概览页(`#/`,默认页,10s 自动刷新)

```
┌ KPI: [节点 56/58 在线] [平均健康分 87] [Critical 1] [近期事件 7] ┐
├ 机队健康分布  ▓▓▓▓▓▓▓▓▓░░░  Excellent 42 · Good 12 · W 3 · C 1 · O 2 ┤
├ 节点(58)   排序:健康分▾  筛选:全部|告警|离线|按标签                    ┤
│ [node-a 92 Excellent✓] [node-b 88 Good✓] [node-c 54 Critical✗] [node-x ⌁offline] │
│ …卡片墙(点击卡片 → #/node/<name>)                                       │
└─────────────────────────────────────────────────────────────────┘
```

数据源:`GET /api/v1/overview`。筛选与排序为纯前端行为。

### 7.2 节点详情页(`#/node/<name>`)

```
┌ train-node-01  [online]  cluster: train-a · room A1-03 ──────────┐
│ ┌健康分─────────┐  ┌扣分 Top─────────────────────────┐             │
│ │  92  Excellent │  │ npu  temperature 85°C  −8       │            │
│ │  ▂▄▆█▆▄▂刻度条  │  │ cpu  usage 92%         −4       │            │
│ └───────────────┘  └─────────────────────────────────┘            │
│ 逐部件得分表(cpu 24/25 · memory 18/20 · npu 44/60 …)               │
│ 采集器状态表(7 行:名称/部件/优先级/interval/enabled)                 │
│ 系统规格(描述列表:device_model / os_info …)                        │
│ 部件指标  tabs: CPU│Memory│Disk│GPU│NPU│Network│Chassis            │
│ [图表壳 + uPlot 面积图:如 NPU temperature by npu_id]  ← 切 tab 才拉  │
└────────────────────────────────────────────────────────────────┘
```

数据源:`GET /api/v1/nodes/{name}`(头部+表格);部件指标 `GET /api/v1/nodes/{name}/components/{comp}`(**切 tab 按需加载**;节点离线时该区显示离线条幅)。部件内多设备序列(如每张 NPU 卡一条曲线)按 `npu_id`/`device` 标签拆序列。

### 7.3 事件页(`#/events`)

```
┌ 筛选:[类型▾ 全部|离线|恢复|Critical|回升]  [节点▾]     共 N 条 ──┐
│ ● 14:32:05  [Critical] train-01   92 → 54   ▸ 展开:npu temp −8 …   │
│ ● 14:29:11  [Offline]  infer-07   online → offline                  │
│ ● 14:21:40  [恢复]     infer-07   offline → online                  │
└ 倒序时间线,向下滚动加载(API n=200 起)─────────────────────────┘
```

数据源:`GET /api/v1/events?n=200`;筛选为前端行为。

### 7.4 设置页(`#/settings`)

只读展示:节点配置表(name/addr/interval/labels)、轮询参数(interval/timeout/offline_after/并发)、告警阈值、console 版本。数据源:`GET /api/v1/overview`(含配置摘要;不足字段后续补只读端点)。

## 8. 前端工程组织

```
static/
├── css/
│   ├── tokens.css       # §2–§3 全部设计变量(唯一颜色/字号/间距来源)
│   ├── base.css         # reset、排版、滚动条、焦点态、utility
│   └── components.css   # §5 组件样式
├── js/
│   ├── api.js           # fetch 封装(超时/非 2xx→统一错误对象)、10s 轮询 tick、AbortController
│   ├── components.js    # 纯函数渲染 (data)→DOM;kpiCard/nodeCard/dataTable/badge/timeline/skeleton…
│   ├── charts.js        # §6 uPlot 统一封装(页面代码不直接触 uPlot 配置)
│   └── app.js           # hash 路由 + 页面装配 + 全局刷新 tick + 顶栏时钟
├── vendor/
│   ├── uplot.iife.min.js
│   └── uplot.LICENSE
└── index.html           # 单页入口(hash 路由切视图)
```

- **hash 路由**(`#/`、`#/node/<name>`、`#/events`、`#/settings`):不依赖 history API,与静态 embed 服务天然兼容;
- **刷新**:app.js 全局 10s tick 重拉当前页数据;图表用 `setData` 增量替换;
- **安全**:渲染一律 `textContent` 赋值,不拼 HTML 字符串(节点名/标签来自配置文件,仍按不可信处理);
- **可访问性**:Tab 焦点环(`--border-strong`)可见;等级/状态不单靠颜色(徽章带文字);正文对比度 ≥ AA。

## 9. 验收清单

- [ ] `go build` 单二进制含全部前端;仓库无 Node 工具链、无 package.json 变更
- [ ] 全部颜色/字号/间距取自 tokens.css,组件内无散落魔法值
- [ ] KPI 卡/节点卡/表格/徽章/图表壳/比例条 六类组件跨页复用一致
- [ ] 每个数据区块具备 加载/空/离线 三态
- [ ] 表格可排序、数字右对齐 tabular;节点卡片整卡可点、键盘可达
- [ ] uPlot 图表:hover 十字线+tooltip、图例 toggle、容器 resize 自适应
- [ ] 响应式三档断点(1280/960/640)目检通过
- [ ] 概览页"第一眼"具备商业监控产品的专业感(对照 §1 设计原则逐条自查)
