/* CATMonitor Console — API layer.
   Thin fetch wrapper with timeout + unified error objects, and the page
   tick used for auto refresh. Rendering lives in components.js; the router
   lives in app.js. */

"use strict";

const API = (() => {
  const DEFAULT_TIMEOUT_MS = 8000;

  async function getJSON(path, timeoutMs = DEFAULT_TIMEOUT_MS) {
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), timeoutMs);
    let resp;
    try {
      resp = await fetch(path, { signal: ctrl.signal, cache: "no-store" });
    } catch (err) {
      throw apiError(err.name === "AbortError" ? "请求超时" : "网络错误", path, err);
    } finally {
      clearTimeout(timer);
    }
    let body = null;
    try {
      body = await resp.json();
    } catch {
      body = null;
    }
    if (!resp.ok) {
      const msg = (body && body.error) ? body.error : `HTTP ${resp.status}`;
      throw apiError(msg, path, null, resp.status);
    }
    return body;
  }

  function apiError(message, path, cause, status) {
    const err = new Error(message);
    err.isApiError = true;
    err.path = path;
    err.status = status || 0;
    if (cause) err.cause = cause;
    return err;
  }

  return { getJSON };
})();

/* Shared formatting helpers ------------------------------------------ */

const fmt = (() => {
  function ago(ms) {
    if (ms == null) return "—";
    if (ms < 0) ms = 0;
    if (ms < 1000) return ms + "ms 前";
    const s = Math.floor(ms / 1000);
    if (s < 60) return s + "s 前";
    const m = Math.floor(s / 60);
    if (m < 60) return m + "m 前";
    const h = Math.floor(m / 60);
    if (h < 24) return h + "h 前";
    return Math.floor(h / 24) + "d 前";
  }

  function timeHM(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (isNaN(d)) return "—";
    const p = (n) => String(n).padStart(2, "0");
    return p(d.getHours()) + ":" + p(d.getMinutes()) + ":" + p(d.getSeconds());
  }

  function clockNow() {
    const d = new Date();
    const p = (n) => String(n).padStart(2, "0");
    return p(d.getHours()) + ":" + p(d.getMinutes()) + ":" + p(d.getSeconds());
  }

  function num(v, digits = 0) {
    if (v == null) return "—";
    return Number(v).toFixed(digits);
  }

  function eventLabel(type) {
    switch (type) {
      case "node_offline": return "离线";
      case "node_back_online": return "恢复上线";
      case "node_critical": return "进入告警";
      case "node_recovered": return "健康恢复";
      default: return type;
    }
  }

  function eventBadge(type) {
    switch (type) {
      case "node_offline": return "off";
      case "node_back_online": return "ok";
      case "node_critical": return "crit";
      case "node_recovered": return "info";
      default: return "info";
    }
  }

  return { ago, timeHM, clockNow, num, eventLabel, eventBadge };
})();
