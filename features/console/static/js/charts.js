/* CATMonitor Console — chart layer.
   The single place that touches uPlot. Page code calls renderChart with
   series data; the look (colors, axes, grid, hover tooltip, legend chips)
   is fixed here per console_UI.md §6. */

"use strict";

const charts = (() => {
  const SERIES_COLORS = [
    "var(--series-1)", "var(--series-2)", "var(--series-3)",
    "var(--series-4)", "var(--series-5)", "var(--series-6)",
  ];

  // getComputedStyle values are resolved once per theme load.
  let palette = null;
  function colors() {
    if (!palette) {
      const css = getComputedStyle(document.documentElement);
      palette = SERIES_COLORS.map((v) => css.getPropertyValue(v.slice(4, -1)).trim() || "#4C8DFF");
    }
    return palette;
  }

  /**
   * renderChart(shell, { title, sub, range, unit, series, filter })
   * series: [{ label, points: [[t, v], ...] (sorted, same x grid), unit }]
   * filter (optional): { options: [{label, value}], value, onChange } —
   * rendered as a dropdown in the shell's top-right corner (device filter).
   * Returns a controller { setData(series), destroy() }.
   */
  function renderChart(shell, opts) {
    // shell = .chart-shell element built by the caller.
    const head = ui.el("div", "chart-head");
    ui.append(head,
      ui.el("span", "chart-title", opts.title || ""),
      ui.el("span", "chart-sub", opts.sub || ""));
    if (opts.range) ui.append(head, ui.el("span", "chart-range", opts.range));
    if (opts.filter && opts.filter.options && opts.filter.options.length > 1) {
      const select = document.createElement("select");
      select.className = "chart-select";
      for (const o of opts.filter.options) {
        const option = document.createElement("option");
        option.value = o.value;
        option.textContent = o.label;
        if (o.value === opts.filter.value) option.selected = true;
        ui.append(select, option);
      }
      select.addEventListener("change", () => opts.filter.onChange(select.value));
      ui.append(head, select);
    }

    const body = ui.el("div", "chart-body");
    const legend = ui.el("div", "chart-legend");
    ui.append(shell, head, body, legend);

    const pal = colors();
    const series = normalize(opts.series);

    const state = { hidden: new Set() };

    const xValues = series.length ? series[0].points.map((p) => p[0]) : [];
    const config = {
      width: body.clientWidth || 600,
      height: body.clientHeight || 220,
      pxSnap: 1,
      cursor: {
        show: true,
        points: { show: true, size: 4 },
      },
      focus: { alpha: 0.7 },
      legend: { show: false }, // custom chips below
      scales: { x: { time: true }, y: {} },
      axes: [
        {
          stroke: "#667085",
          grid: { show: true, stroke: "#1F2A44", width: 1 / devicePixelRatio, dash: [2, 3] },
          ticks: { stroke: "#1F2A44", width: 1 / devicePixelRatio },
          values: formatXAxis,
          font: "12px " + monoFont(),
          size: 26,
          space: 60,
        },
        {
          stroke: "#667085",
          grid: { show: true, stroke: "#1F2A44", width: 1 / devicePixelRatio, dash: [2, 3] },
          ticks: { stroke: "#1F2A44", width: 1 / devicePixelRatio },
          font: "12px " + monoFont(),
          // Dynamic width: measure the widest y tick label so values like
          // "28.75" or "385.2" don't get clipped by a fixed 42px.
          size: (self, values) => {
            if (!values || !values.length) return 42;
            let maxW = 0;
            for (const v of values) {
              if (v == null) continue;
              const w = self.ctx.measureText(String(v)).width;
              if (w > maxW) maxW = w;
            }
            return Math.ceil(maxW + 15);
          },
        },
      ],
      series: [
        { label: "t" },
        ...series.map((s, i) => ({
          label: s.label,
          stroke: pal[i % pal.length],
          width: 1.5,
          fill: i === 0 ? fillFor(i) : false,
          points: { show: false },
          spanGaps: true,
        })),
      ],
    };

    function fillFor(i) {
      return (u, sIdx, i0, i1) => {
        const ctx = u.ctx;
        const gradient = ctx.createLinearGradient(0, u.bbox.top, 0, u.bbox.top + u.bbox.height);
        const rgb = hexToRgba(pal[i % pal.length], 0.14);
        gradient.addColorStop(0, rgb);
        gradient.addColorStop(1, "rgba(0,0,0,0)");
        return gradient;
      };
    }

    let chart = null;
    if (series.length) {
      try {
        chart = new uPlot(config, [xValues, ...series.map((s) => s.points.map((p) => p[1]))], body);
        // Double-click resets the x scale (bound after construction: the
        // cursor.bind API expects binder functions, and an empty-string
        // class/id in the config used to abort the constructor).
        chart.over.addEventListener("dblclick", () => chart.setScale("x", null));
        attachTooltip(chart, series, opts.unit);
      } catch (err) {
        // Surface chart failures in the UI instead of a silent empty box.
        const fail = ui.el("div", "empty-state", `图表渲染失败:${err && err.message ? err.message : err}`);
        body.appendChild(fail);
      }
    }

    buildLegend();

    const ro = new ResizeObserver(() => {
      if (chart) chart.setSize({ width: body.clientWidth, height: body.clientHeight });
    });
    ro.observe(body);

    function buildLegend() {
      // Legend chips double as series toggles — pointless noise when the
      // shell holds a single series (title already names it).
      if (series.length < 2) return;
      ui.clear(legend);
      series.forEach((s, i) => {
        const chip = ui.el("span", "chip" + (state.hidden.has(i) ? " hidden" : ""));
        const swatch = ui.el("span", "swatch");
        swatch.style.background = pal[i % pal.length];
        ui.append(chip, swatch, ui.el("span", null, s.label));
        chip.addEventListener("click", () => {
          if (state.hidden.has(i)) state.hidden.delete(i); else state.hidden.add(i);
          if (chart) chart.setSeries(i + 1, { show: !state.hidden.has(i) });
          chip.classList.toggle("hidden", state.hidden.has(i));
        });
        ui.append(legend, chip);
      });
    }

    return {
      setData(nextSeries) {
        const next = normalize(nextSeries);
        if (!chart || !next.length) return;
        const x = next[0].points.map((p) => p[0]);
        chart.setData([x, ...next.map((s) => s.points.map((p) => p[1]))]);
      },
      destroy() {
        ro.disconnect();
        if (chart) chart.destroy();
      },
    };
  }

  /* Crosshair tooltip: values with units, monospace numbers. */
  function attachTooltip(chart, series, unit) {
    const tip = document.createElement("div");
    tip.style.cssText = [
      "position:absolute", "pointer-events:none", "z-index:10",
      "background:#0C1322", "border:1px solid #2A3854", "border-radius:4px",
      "padding:6px 10px", "font:12px " + monoFont(), "color:#E8EDF7",
      "display:none", "white-space:nowrap",
    ].join(";");
    chart.over.appendChild(tip);

    chart.over.addEventListener("mousemove", (e) => {
      const { left } = chart.over.getBoundingClientRect();
      const px = e.clientX - left;
      if (px < chart.bbox.left || px > chart.bbox.left + chart.bbox.width) {
        tip.style.display = "none";
        return;
      }
      const idx = chart.posToIdx(px, { clamp: true });
      const parts = [];
      const t = series[0].points[Math.min(idx, series[0].points.length - 1)];
      if (t) parts.push(fmt.timeHM(new Date(t[0] * 1000).toISOString()));
      series.forEach((s) => {
        const p = s.points[Math.min(idx, s.points.length - 1)];
        if (p) parts.push(`${s.label}: ${fmt.num(p[1], 2)}${s.unit || unit || ""}`);
      });
      tip.textContent = parts.join("  ");
      tip.style.display = "block";
      const tipW = tip.offsetWidth;
      const leftPx = Math.min(Math.max(px - tipW / 2, 0), chart.over.clientWidth - tipW - 4);
      tip.style.left = leftPx + "px";
      tip.style.top = "6px";
    });
    chart.over.addEventListener("mouseleave", () => { tip.style.display = "none"; });
  }

  /* Helpers ------------------------------------------------------------- */

  function normalize(series) {
    return (series || []).filter((s) => s.points && s.points.length);
  }

  function monoFont() {
    return getComputedStyle(document.documentElement).getPropertyValue("--font-mono").trim() + ", monospace";
  }

  function formatXAxis(self, splits) {
    return splits.map((ts) => fmt.timeHM(new Date(ts * 1000).toISOString()));
  }

  function hexToRgba(color, alpha) {
    let hex = color;
    if (hex.startsWith("rgb")) return hex; // already rgb form
    if (hex.length === 4) hex = "#" + hex[1] + hex[1] + hex[2] + hex[2] + hex[3] + hex[3];
    const r = parseInt(hex.slice(1, 3), 16);
    const g = parseInt(hex.slice(3, 5), 16);
    const b = parseInt(hex.slice(5, 7), 16);
    return `rgba(${r},${g},${b},${alpha})`;
  }

  return { renderChart };
})();
