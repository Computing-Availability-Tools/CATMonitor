/* CATMonitor Console — DOM components.
   Pure (data) → DOM render helpers. All user text goes through
   textContent (never innerHTML string concat), so node names and labels
   from config files are treated as untrusted input (console_UI.md §8). */

"use strict";

const ui = (() => {
  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text != null) node.textContent = text;
    return node;
  }

  function clear(container) {
    while (container.firstChild) container.removeChild(container.firstChild);
  }

  function append(parent, ...children) {
    for (const c of children) if (c) parent.appendChild(c);
    return parent;
  }

  /* Status / grade → CSS class maps --------------------------------- */

  function statusBadge(status) {
    const map = { online: ["ok", "在线"], offline: ["off", "离线"], unknown: ["off", "未知"] };
    const [cls, label] = map[status] || ["off", status];
    return el("span", `badge ${cls}`, label);
  }

  function gradeClass(grade) {
    switch (grade) {
      case "Excellent": case "Good": return "ok";
      case "Warning": return "warn";
      case "Critical": return "crit";
      default: return "";
    }
  }

  /* KPI row ----------------------------------------------------------- */

  function kpiRow(kpis) {
    const row = el("div", "kpi-row");
    for (const k of kpis) {
      const card = el("div", "kpi-card" + (k.crit && k.value > 0 ? " crit" : ""));
      append(card, el("div", "kpi-label", k.label));
      const value = el("div", "kpi-value" + (k.zeroMute && !k.value ? " zero" : ""), String(k.value));
      if (k.unit) append(value, el("span", "unit", " " + k.unit));
      append(card, value);
      append(card, el("div", "kpi-sub", k.sub || ""));
      append(row, card);
    }
    return row;
  }

  /* Fleet distribution bar --------------------------------------------- */

  function distBar(counts) {
    const wrap = el("div");
    const total = Object.values(counts).reduce((a, b) => a + b, 0) || 1;
    const bar = el("div", "dist-bar");
    const order = ["excellent", "good", "warning", "critical", "offline"];
    for (const key of order) {
      if (!counts[key]) continue;
      const seg = el("div", `seg ${key}`);
      seg.style.flex = String(counts[key]);
      seg.title = `${labelFor(key)} ${counts[key]}`;
      append(bar, seg);
    }
    const legend = el("div", "dist-legend");
    for (const key of order) {
      const item = el("span");
      const dot = el("span", `dot`);
      dot.style.background = colorFor(key);
      append(item, dot, el("span", null, `${labelFor(key)} ${counts[key]}`));
      append(legend, item);
    }
    return append(wrap, bar, legend);

    function labelFor(key) {
      return { excellent: "Excellent", good: "Good", warning: "Warning", critical: "Critical", offline: "离线/无数据" }[key];
    }
    function colorFor(key) {
      return {
        excellent: "var(--ok)", good: "#5BC08F", warning: "var(--warn)",
        critical: "var(--crit)", offline: "var(--offline)",
      }[key];
    }
  }

  /* Node card wall ------------------------------------------------------ */

  function nodeGrid(nodes) {
    const grid = el("div", "node-grid");
    for (const n of nodes) {
      // div[role=link] (not <a>) so the per-node Web link can nest legally.
      const card = el("div", "node-card");
      card.dataset.status = n.status;
      card.setAttribute("role", "link");
      card.tabIndex = 0;
      const openDetail = () => { location.hash = `#/node/${encodeURIComponent(n.name)}`; };
      card.addEventListener("click", openDetail);
      card.addEventListener("keydown", (e) => {
        if (e.key === "Enter" || e.key === " ") { e.preventDefault(); openDetail(); }
      });

      const row1 = el("div", "row1");
      append(row1, el("span", "node-name", n.name), statusBadge(n.status));
      if (n.web_url) {
        const web = el("a", "web-link", "Web ↗");
        web.href = n.web_url;
        web.target = "_blank";
        web.rel = "noopener";
        web.title = "打开该节点的 catmonitor-web 仪表盘(新窗口)";
        web.addEventListener("click", (e) => e.stopPropagation());
        web.addEventListener("keydown", (e) => e.stopPropagation());
        append(row1, web);
      }

      const row2 = el("div", "row2");
      const score = el("span", "score", n.score != null ? String(n.score) : "—");
      score.dataset.grade = n.grade || "";
      const grade = el("span", "grade", n.grade || "无数据");
      grade.dataset.grade = n.grade || "";
      append(row2, score, grade);
      if (n.status !== "online" && n.score != null) {
        append(row2, el("span", "unit", "最后已知"));
      }

      const row3 = el("div", "row3");
      const labels = Object.values(n.labels || {});
      for (const tag of labels.slice(0, 3)) append(row3, el("span", "tag", tag));
      const fresh = el("span", "freshness" + (n.staleness_ms > 45000 ? " stale" : ""), fmt.ago(n.staleness_ms));
      fresh.title = "数据新鲜度(console 时钟)";
      append(row3, fresh);

      append(card, row1, row2, row3);
      append(grid, card);
    }
    return grid;
  }

  /* Sortable data table ---------------------------------------------------- */

  function dataTable({ columns, rows, sortBy, sortDesc, onSort, onRowClick }) {
    const table = el("table", "data");
    const thead = el("thead");
    const trh = el("tr");
    for (const col of columns) {
      const th = el("th", col.sortable ? "sortable" : null, col.label);
      if (col.align === "right") th.style.textAlign = "right";
      if (col.sortable) {
        if (sortBy === col.key) {
          append(th, el("span", "arrow", sortDesc ? "▾" : "▴"));
        }
        th.addEventListener("click", () => onSort && onSort(col.key));
      }
      append(trh, th);
    }
    append(thead, trh);
    const tbody = el("tbody");
    for (const row of rows) {
      const tr = el("tr");
      for (const col of columns) {
        const td = el("td", col.align === "right" ? "num" : (col.clickable ? "clickable" : null));
        const value = row[col.key];
        if (col.render) {
          const rendered = col.render(value, row);
          if (rendered) append(td, rendered);
        } else {
          td.textContent = value == null ? "—" : String(value);
        }
        if (col.clickable && onRowClick) {
          td.addEventListener("click", () => onRowClick(row));
        }
        append(tr, td);
      }
      append(tbody, tr);
    }
    return append(table, thead, tbody);
  }

  /* Node detail: health panel + deduction list + score scale --------------- */

  function healthPanel(score, grade, serverType, threshold) {
    const panel = el("div", "health-panel");
    const big = el("div", "big-score", score != null ? String(score) : "—");
    big.dataset.grade = grade || "";
    const meta = el("div", "meta");
    append(meta,
      el("span", null, grade || "无数据"),
      el("span", null, " · "),
      el("span", null, serverType || "—"),
      el("span", null, ` · 告警阈值 ${threshold}`));

    const scale = el("div", "score-scale");
    const fill = el("div", "fill");
    fill.style.width = (score == null ? 0 : Math.max(0, Math.min(100, score))) + "%";
    fill.style.background = gradeCss(grade);
    const cursor = el("div", "cursor");
    cursor.style.left = `calc(${score == null ? 0 : Math.max(0, Math.min(100, score))}% - 1px)`;
    append(scale, fill, cursor);
    const ticks = el("div", "ticks");
    append(ticks, el("span", null, "0"), el("span", null, "60"), el("span", null, "75"), el("span", null, "90"), el("span", null, "100"));
    append(scale, ticks);

    return append(panel, big, meta, scale);

    function gradeCss(g) {
      switch (g) {
        case "Excellent": case "Good": return "var(--ok)";
        case "Warning": return "var(--warn)";
        case "Critical": return "var(--crit)";
        default: return "var(--offline)";
      }
    }
  }

  function deductionList(items) {
    const ul = el("ul", "deduction-list");
    if (!items || !items.length) {
      append(ul, el("li", null, "无扣分记录"));
      return ul;
    }
    for (const d of items) {
      const li = el("li");
      append(li,
        el("span", "comp", d.component),
        el("span", "rule", d.rule),
        el("span", "penalty", "−" + fmt.num(d.penalty, 1)));
      append(ul, li);
    }
    return ul;
  }

  /* System / hardware specs ------------------------------------------------
     Identity specs carry their display value in a specific LABEL (value is a
     placeholder 1 or an id), mirroring the single-machine web SPA's SPEC_DEFS;
     numeric statics use value + unit. */

  const SPEC_DEFS = {
    device_model: { type: "设备型号", primary: "product_name" },
    os_info: { type: "OS 信息", primary: "pretty_name" },
    model_info: { type: "CPU 型号", primary: "model_name" },
    gpu_info: { type: "GPU", primary: "name" },
    npu_info: { type: "NPU", primary: "name" },
    disk_info: { type: "磁盘", primary: "model" },
    net_info: { type: "网卡", primary: "interface" },
    module_info: { type: "内存条", primary: "locator" },
  };

  const SPEC_LABEL_NAMES = {
    manufacturer: "厂商", product_name: "型号", version: "版本", serial_number: "序列号",
    name: "名称", driver_version: "驱动", bus_id: "总线", model: "型号", serial: "序列号",
    interface: "接口", firmware: "固件", mac: "MAC", mtu: "MTU", speed: "速率",
    driver: "驱动", locator: "插槽", model_name: "型号", pretty_name: "OS",
    version_id: "版本号", kernel: "内核", npu_id: "NPU ID", device: "设备",
  };

  const SPEC_METRIC_NAMES = {
    cpu_num: "CPU 路数", core_num: "物理核数", numa_node_num: "NUMA 节点数", numa_core_num: "NUMA 核数",
    min_freq: "最低频率", max_freq: "最高频率",
    l1d_cache_size: "L1d 缓存", l1i_cache_size: "L1i 缓存", l2_cache_size: "L2 缓存", l3_cache_size: "L3 缓存",
    module_num: "内存条数", module_size: "单条容量", process_count: "进程数",
  };

  function specValue(m) {
    const L = m.labels || {};
    const def = SPEC_DEFS[m.name];
    if (def) {
      const main = L[def.primary] || "(未知)";
      const extras = Object.entries(L)
        .filter(([k, v]) => k !== def.primary && v && v !== "0" && !(k === "speed" && (v === "-1" || v === "")))
        .map(([k, v]) => `${SPEC_LABEL_NAMES[k] || k}: ${k === "speed" ? v + " Mb/s" : v}`)
        .join(" · ");
      return { main, extras };
    }
    const unit = m.unit ? " " + m.unit : "";
    return { main: fmt.num(m.value, 1) + unit, extras: "" };
  }

  function specsList(metrics) {
    if (!metrics || !metrics.length) {
      const wrap = el("div");
      append(wrap, el("div", "empty-state", "暂无系统规格数据"));
      return wrap;
    }
    const dl = el("dl", "specs-grid");
    for (const m of metrics) {
      const def = SPEC_DEFS[m.name];
      const key = def ? def.type : (SPEC_METRIC_NAMES[m.name] || m.name);
      const value = specValue(m);
      const dd = el("dd", "mono", value.main);
      if (value.extras) append(dd, el("div", "spec-extra", value.extras));
      append(dl, el("dt", null, key), dd);
    }
    return dl;
  }

  /* Event timeline ------------------------------------------------------------ */

  function timeline(events) {
    if (!events || !events.length) {
      return el("div", "empty-state", "暂无事件");
    }
    const list = el("div", "timeline");
    for (const ev of events) {
      const item = el("div", "timeline-item");
      item.dataset.type = ev.type;

      const line1 = el("div", "line1");
      append(line1,
        el("span", "time", fmt.timeHM(ev.time)),
        el("span", `badge ${fmt.eventBadge(ev.type)}`, fmt.eventLabel(ev.type)),
        nodeLink(ev.node),
        el("span", "transition", `${ev.from} → ${ev.to}`));
      if (ev.score) append(line1, el("span", "transition", `分数 ${ev.score}`));

      if (ev.detail && ev.detail.length) {
        const detail = el("div", "detail");
        const parts = ev.detail.map((d) => `${d.component}/${d.rule} −${fmt.num(d.penalty, 1)}`).join(" · ");
        detail.textContent = parts;
        append(item, detail);
      }
      append(item, line1);

      // AI root-cause analysis (async, may appear a few seconds after the event).
      if (ev.ai_summary) {
        const ai = el("div", "ai-summary");
        append(ai, el("span", "ai-summary-icon", "🤖"), el("span", "ai-summary-text", ev.ai_summary));
        append(item, ai);
      }

      append(list, item);
    }
    return list;
  }

  function nodeLink(name) {
    const a = el("a", "node-link", name);
    a.href = `#/node/${encodeURIComponent(name)}`;
    return a;
  }

  /* Three states ---------------------------------------------------------------- */

  function skeleton(kind) {
    const wrap = el("div");
    if (kind === "cards") {
      const grid = el("div", "node-grid");
      for (let i = 0; i < 8; i++) {
        const sk = el("div", "skeleton");
        sk.style.height = "96px";
        append(grid, sk);
      }
      append(wrap, grid);
    } else if (kind === "chart") {
      const sk = el("div", "skeleton");
      sk.style.height = "220px";
      append(wrap, sk);
    } else {
      const sk = el("div", "skeleton");
      sk.style.height = "120px";
      append(wrap, sk);
    }
    return wrap;
  }

  function empty(message) {
    return el("div", "empty-state", message || "暂无数据");
  }

  function banner(message, crit) {
    return el("div", "banner" + (crit ? " crit" : ""), message);
  }

  /* Filter chips ------------------------------------------------------------------ */

  function filterGroup(options, active, onSelect) {
    const group = el("div", "filter-group");
    for (const opt of options) {
      const chip = el("button", "filter-chip" + (opt.value === active ? " active" : ""), opt.label);
      chip.addEventListener("click", () => onSelect(opt.value));
      append(group, chip);
    }
    return group;
  }

  /* Tabs -------------------------------------------------------------------------- */

  function tabs(items, activeKey, onSelect) {
    const wrap = el("div", "tabs");
    for (const item of items) {
      const tab = el("button", "tab" + (item.key === activeKey ? " active" : ""), item.label);
      tab.addEventListener("click", () => onSelect(item.key));
      append(wrap, tab);
    }
    return wrap;
  }

  /* Group card (overview page) ------------------------------------------------ */

  function groupCard(g) {
    const card = el("div", "group-card");
    const head = el("div", "group-card-head");
    append(head, el("span", "group-name", g.name));
    if (g.description) append(head, el("span", "group-desc", g.description));
    append(card, head);

    const stats = el("div", "group-stats");
    const online = el("span", "group-stat");
    online.dataset.online = g.nodes_online === g.nodes_total;
    append(online, el("strong", null, `${g.nodes_online}/${g.nodes_total}`), el("span", null, " 在线"));
    append(stats, online);

    if (g.avg_score != null) {
      const score = el("span", "group-stat");
      score.dataset.grade = g.avg_score >= 90 ? "Excellent" : g.avg_score >= 75 ? "Good" : g.avg_score >= 60 ? "Warning" : "Critical";
      append(score, el("strong", null, String(Math.round(g.avg_score))), el("span", null, " 分"));
      append(stats, score);
    }

    if (g.critical_count > 0) {
      const crit = el("span", "group-stat crit");
      append(crit, el("strong", null, String(g.critical_count)), el("span", null, " 告警"));
      append(stats, crit);
    }

    append(card, stats);
    return card;
  }

  /* Group cards grid ----------------------------------------------------------- */

  function groupGrid(groups) {
    if (!groups || !groups.length) return null;
    const grid = el("div", "group-grid");
    for (const g of groups) {
      const card = groupCard(g);
      card.style.cursor = "pointer";
      card.addEventListener("click", () => {
        location.hash = `#/group/${encodeURIComponent(g.name)}`;
      });
      append(grid, card);
    }
    return grid;
  }

  return {
    el, clear, append, statusBadge, gradeClass, kpiRow, distBar, nodeGrid,
    dataTable, healthPanel, deductionList, specsList, timeline, nodeLink,
    skeleton, empty, banner, filterGroup, tabs, groupCard, groupGrid,
  };
})();
