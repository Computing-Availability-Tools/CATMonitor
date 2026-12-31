/* CATMonitor Console — router + page assembly.
app.start();
  function buildAddGroupForm(onSave, onCancel, config) {
    const form = ui.el("div", "config-form");
    const fields = [
      { id: "groupName", label: "分组名称", placeholder: "LLM-Train", required: true },
      { id: "groupDesc", label: "描述", placeholder: "大模型训练集群", required: false },
    ];
    for (const f of fields) {
      const wrap = ui.el("div", "form-field");
      ui.append(wrap, ui.el("label", "form-label", f.label));
      const input = ui.el("input", "form-input");
      input.type = "text"; input.placeholder = f.placeholder; input.id = f.id;
      if (f.required) input.required = true;
      ui.append(wrap, input);
      ui.append(form, wrap);
    }
    const selectedNodes = new Set();
    const nodeCardSelections = {};
    const nodesWrap = ui.el("div", "form-field");
    const nodesLabel = ui.el("label", "form-label", `成员节点(已选 0 台)`);
    ui.append(nodesWrap, nodesLabel);
    const chipsWrap = ui.el("div", "form-field-chips");
    const nodes = (config && config.nodes) || [];
    if (nodes.length === 0) {
      ui.append(chipsWrap, ui.el("span", "muted", "暂无可用节点,请先在节点页添加"));
    } else {
      for (const node of nodes) {
        const chip = ui.el("button", "chip-toggle");
        chip.type = "button";
        chip.textContent = node.name;
        chip.addEventListener("click", () => {
          if (selectedNodes.has(node.name)) {
            selectedNodes.delete(node.name);
            delete nodeCardSelections[node.name];
            chip.classList.remove("active");
          } else {
            selectedNodes.add(node.name);
            nodeCardSelections[node.name] = new Set();
            chip.classList.add("active");
          }
          nodesLabel.textContent = `成员节点(已选 ${selectedNodes.size} 台)`;
          renderNodeCardRows();
        });
        ui.append(chipsWrap, chip);
      }
    }
    ui.append(nodesWrap, chipsWrap);
    ui.append(form, nodesWrap);
    const cardRowsWrap = ui.el("div", "form-field");
    ui.append(form, cardRowsWrap);
    let cardRenderToken = 0;
    const nodeCardCache = {};
    async function fetchNodeCards(nodeName) {
      if (nodeCardCache[nodeName]) return nodeCardCache[nodeName];
      try {
        const comp = await API.getJSON(`/api/v1/nodes/${encodeURIComponent(nodeName)}/components/npu`);
        const ids = new Set();
        for (const m of comp.metrics || []) {
          const nid = (m.labels || {}).npu_id;
          if (nid == null || nid === "") continue;
          const cid = (m.labels || {}).chip_id;
          ids.add(cid != null && cid !== "" ? `${nid}/${cid}` : String(nid));
        }
        const sorted = [...ids].sort((a, b) => {
          const [na, ca] = a.split("/").map(Number);
          const [nb, cb] = b.split("/").map(Number);
          if (na !== nb) return na - nb;
          return (ca || 0) - (cb || 0);
        });
        nodeCardCache[nodeName] = sorted;
        return sorted;
      } catch { nodeCardCache[nodeName] = null; return null; }
    }
    async function renderNodeCardRows() {
      const token = ++cardRenderToken;
      ui.clear(cardRowsWrap);
      if (selectedNodes.size === 0) return;
      const hint = ui.el("label", "form-label", "每台节点的卡(留空 = 该节点全部卡)");
      ui.append(cardRowsWrap, hint);
      for (const nodeName of selectedNodes) {
        if (token !== cardRenderToken) return;
        const row = ui.el("div", "node-card-row");
        ui.append(row, ui.el("span", "node-card-label", nodeName + ":"));
        const chips = ui.el("div", "form-field-chips");
        ui.append(chips, ui.el("span", "muted", "获取卡信息..."));
        ui.append(row, chips);
        ui.append(cardRowsWrap, row);
        const cards = await fetchNodeCards(nodeName);
        if (token !== cardRenderToken) return;
        ui.clear(chips);
        if (!cards || cards.length === 0) {
          ui.append(chips, ui.el("span", "muted", "无 NPU 数据"));
        } else {
          for (const cid of cards) {
            const chip = ui.el("button", "chip-toggle");
            chip.type = "button"; chip.textContent = cid;
            chip.dataset.nodeName = nodeName; chip.dataset.cardId = cid;
            if (nodeCardSelections[nodeName] && nodeCardSelections[nodeName].has(cid)) {
              chip.classList.add("active");
            }
            chip.addEventListener("click", () => {
              const sel = nodeCardSelections[nodeName] || (nodeCardSelections[nodeName] = new Set());
              if (sel.has(cid)) { sel.delete(cid); chip.classList.remove("active"); }
              else { sel.add(cid); chip.classList.add("active"); }
            });
            ui.append(chips, chip);
          }
        }
      }
    }
    const actions = ui.el("div", "form-actions");
    const submit = ui.el("button", "btn-primary", "确认添加");
    submit.addEventListener("click", async () => {
      const name = document.getElementById("groupName").value.trim();
      const description = document.getElementById("groupDesc").value.trim();
      const nodesList = [...selectedNodes];
      const nodeCards = {};
      for (const [nodeName, cards] of Object.entries(nodeCardSelections)) {
        if (cards.size > 0) nodeCards[nodeName] = [...cards];
      }
      try {
        const resp = await fetch("/api/v1/groups", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ name, description, nodes: nodesList, node_cards: Object.keys(nodeCards).length > 0 ? nodeCards : undefined }),
        });
        if (resp.ok) { onSave(); }
        else { const b = await resp.json(); alert(`添加失败:${b.error || resp.statusText}`); }
      } catch (e) { alert(`添加失败:${e.message}`); }
    });
    const cancel = ui.el("button", "btn-secondary", "取消");
    cancel.addEventListener("click", onCancel);
    ui.append(actions, submit, cancel);
    ui.append(form, actions);
    return form;
  }
   Hash routes: #/ (overview), #/nodes (table), #/node/<name> (detail),
   #/events, #/settings. One shared 10s tick re-pulls the current page's
   data; charts update in place (uPlot setData). */

"use strict";

const app = (() => {
  const REFRESH_MS = 10000;
  const content = () => document.getElementById("content");
  const clockEl = () => document.getElementById("clock");
  const refreshEl = () => document.getElementById("refresh-label");
  // Auth state: null = not checked, {enabled, authenticated, username}
  let authState = null;

  let route = { page: "overview", arg: null };
  let pageCtrl = null; // { refresh: async () => void, destroy?: () => void }
  let tickTimer = null;
  let firstLoad = true;

  /* Auth gate: check session before routing; show login if needed. */

  async function checkAuth() {
    try {
      authState = await API.getJSON("/api/v1/auth/status");
    } catch {
      authState = { enabled: false, authenticated: true, username: "" };
    }
    return authState;
  }

  function renderLogin(root) {
    ui.clear(root);
    const wrap = ui.el("div", "login-wrap");
    const card = ui.el("div", "login-card");
    ui.append(card, ui.el("div", "login-title", "CATMonitor Console"));
    ui.append(card, ui.el("div", "login-sub", "请登录以继续"));

    const userInput = ui.el("input", "form-input");
    userInput.type = "text";
    userInput.placeholder = "用户名";
    userInput.id = "loginUser";
    ui.append(card, userInput);

    const passInput = ui.el("input", "form-input");
    passInput.type = "password";
    passInput.placeholder = "密码";
    passInput.id = "loginPass";
    ui.append(card, passInput);

    const err = ui.el("div", "login-error", "");
    ui.append(card, err);

    const submit = ui.el("button", "btn-primary login-btn", "登录");
    submit.addEventListener("click", async () => {
      err.textContent = "";
      try {
        const resp = await fetch("/api/v1/auth/login", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ username: userInput.value, password: passInput.value }),
        });
        if (resp.ok) {
          authState = await API.getJSON("/api/v1/auth/status");
          updateAuthBadge();
          start();
        } else {
          const body = await resp.json();
          err.textContent = body.error || "登录失败";
        }
      } catch (e) {
        err.textContent = `网络错误:${e.message}`;
      }
    });
    passInput.addEventListener("keydown", (e) => { if (e.key === "Enter") submit.click(); });
    ui.append(card, submit);
    ui.append(wrap, card);
    ui.append(root, wrap);
    userInput.focus();
  }

  function updateAuthBadge() {
    const el = document.getElementById("authBadge");
    if (!el) return;
    if (!authState || !authState.enabled) {
      el.textContent = "";
      el.style.display = "none";
      return;
    }
    el.style.display = "";
    el.textContent = authState.authenticated
      ? `${authState.username} | 退出`
      : "登录";
  }

  function bindAuthBadge() {
    const el = document.getElementById("authBadge");
    if (!el) return;
    el.addEventListener("click", async () => {
      if (authState && authState.authenticated) {
        // Logout
        try {
          await fetch("/api/v1/auth/logout", { method: "POST" });
        } catch {}
        authState = { enabled: true, authenticated: false, username: authState.username };
      } else {
        // Show login overlay
        renderLoginOverlay();
        return;
      }
      updateAuthBadge();
      // If on settings page, re-render to show login prompt
      if (route.page === "settings") navigate();
    });
  }

  // Login overlay: a modal dialog on top of the current page, not a
  // full-page takeover. Dismisses on success or cancel.
  function renderLoginOverlay() {
    // Remove any existing overlay
    const existing = document.getElementById("loginOverlay");
    if (existing) existing.remove();

    const overlay = ui.el("div", "login-overlay");
    overlay.id = "loginOverlay";
    const card = ui.el("div", "login-card");
    ui.append(card, ui.el("div", "login-title", "CATMonitor Console"));
    ui.append(card, ui.el("div", "login-sub", "登录后可管理配置"));

    const userInput = ui.el("input", "form-input");
    userInput.type = "text";
    userInput.placeholder = "用户名";
    ui.append(card, userInput);

    const passInput = ui.el("input", "form-input");
    passInput.type = "password";
    passInput.placeholder = "密码";
    ui.append(card, passInput);

    const err = ui.el("div", "login-error", "");
    ui.append(card, err);

    const actions = ui.el("div", "form-actions");
    const submit = ui.el("button", "btn-primary login-btn", "登录");
    const cancel = ui.el("button", "btn-secondary", "取消");
    ui.append(actions, submit, cancel);
    ui.append(card, actions);

    submit.addEventListener("click", async () => {
      err.textContent = "";
      try {
        const resp = await fetch("/api/v1/auth/login", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ username: userInput.value, password: passInput.value }),
        });
        if (resp.ok) {
          overlay.remove();
          authState = await API.getJSON("/api/v1/auth/status");
          updateAuthBadge();
          // Re-render current page if on settings (to show forms)
          if (route.page === "settings") navigate();
        } else {
          const body = await resp.json();
          err.textContent = body.error || "登录失败";
        }
      } catch (e) {
        err.textContent = `网络错误:${e.message}`;
      }
    });
    passInput.addEventListener("keydown", (e) => { if (e.key === "Enter") submit.click(); });
    cancel.addEventListener("click", () => overlay.remove());
    overlay.addEventListener("click", (e) => { if (e.target === overlay) overlay.remove(); });

    ui.append(overlay, card);
    document.body.appendChild(overlay);
    userInput.focus();
  }

  /* AI chat: floating dialog, opened from the sidebar. ------------------------ */

  function bindAIChat() {
    const toggle = document.getElementById("aiChatToggle");
    if (!toggle) return;
    toggle.addEventListener("click", (e) => {
      e.preventDefault();
      const existing = document.getElementById("aiChatPanel");
      if (existing) { existing.remove(); return; }
      renderAIChatPanel();
    });
  }

  function renderAIChatPanel() {
    const panel = ui.el("div", "ai-chat-panel");
    panel.id = "aiChatPanel";

    // Header
    const head = ui.el("div", "ai-chat-head");
    ui.append(head, ui.el("span", "ai-chat-title", "🤖 AI 助手"));
    const close = ui.el("button", "ai-chat-close", "×");
    close.addEventListener("click", () => panel.remove());
    ui.append(head, close);
    ui.append(panel, head);

    // Messages area
    const msgArea = ui.el("div", "ai-chat-messages");
    ui.append(msgArea, ui.el("div", "ai-msg system",
      "你好!我是服务器监控助手,可以问我任何关于节点健康、指标趋势、告警事件的问题。"));
    ui.append(panel, msgArea);

    // Input area
    const inputArea = ui.el("div", "ai-chat-input-area");
    const input = ui.el("input", "ai-chat-input");
    input.type = "text";
    input.placeholder = "问我任何关于服务器的问题...";
    const send = ui.el("button", "btn-primary ai-chat-send", "发送");
    ui.append(inputArea, input, send);
    ui.append(panel, inputArea);

    document.body.appendChild(panel);
    input.focus();

    async function sendMessage() {
      const text = input.value.trim();
      if (!text) return;
      input.value = "";

      // Show user message
      ui.append(msgArea, ui.el("div", "ai-msg user", text));
      msgArea.scrollTop = msgArea.scrollHeight;

      // Show loading indicator
      const loading = ui.el("div", "ai-msg assistant ai-loading", "思考中...");
      ui.append(msgArea, loading);
      msgArea.scrollTop = msgArea.scrollHeight;

      try {
        const resp = await fetch("/api/v1/ai/chat", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ message: text }),
        });
        const body = await resp.json();
        loading.remove();
        if (resp.ok && body.reply) {
          ui.append(msgArea, ui.el("div", "ai-msg assistant", body.reply));
        } else {
          ui.append(msgArea, ui.el("div", "ai-msg assistant ai-error",
            body.error || `请求失败(${resp.status})`));
        }
      } catch (e) {
        loading.remove();
        ui.append(msgArea, ui.el("div", "ai-msg assistant ai-error", `网络错误:${e.message}`));
      }
      msgArea.scrollTop = msgArea.scrollHeight;
    }

    send.addEventListener("click", sendMessage);
    input.addEventListener("keydown", (e) => { if (e.key === "Enter") sendMessage(); });
  }

  /* Routing -------------------------------------------------------------- */

  function parseHash() {
    const hash = (location.hash || "#/").slice(1);
    const parts = hash.split("/").filter(Boolean).map(decodeURIComponent);
    if (parts.length === 0) return { page: "overview", arg: null };
    if (parts[0] === "node" && parts.length >= 2) return { page: "node", arg: parts[1] };
    if (parts[0] === "group" && parts.length >= 2) return { page: "group", arg: parts[1] };
    if (["nodes", "groups", "events", "settings"].includes(parts[0])) return { page: parts[0], arg: null };
    return { page: "overview", arg: null };
  }

  function navigate() {
    const next = parseHash();
    if (next.page === route.page && next.arg === route.arg && !firstLoad) return;
    route = next;
    firstLoad = false;
    if (pageCtrl && pageCtrl.destroy) pageCtrl.destroy();
    pageCtrl = null;
    ui.clear(content());
    // A new page starts at the top; within-page re-renders preserve position.
    const main = document.getElementById("main");
    if (main) main.scrollTop = 0;
    document.querySelectorAll(".sidebar a").forEach((a) => {
      if (!a.dataset.route) return; // skip non-route links (e.g. AI chat toggle)
      const target = a.dataset.route.replace(/^\//, "") || "overview";
      a.classList.toggle("active",
        target === route.page ||
        (route.page === "node" && (target === "overview" || target === "nodes")) ||
        (route.page === "group" && target === "groups"));
    });
    pageCtrl = PAGES[route.page](route.arg);
    tick();
  }

  function tick() {
    if (clockEl()) clockEl().textContent = fmt.clockNow();
    if (pageCtrl && pageCtrl.refresh) pageCtrl.refresh();
  }

  async function start() {
    await checkAuth();
    bindAuthBadge();
    bindAIChat();
    updateAuthBadge();
    // Read open: the app is always viewable (dashboards, wall displays).
    // Only write APIs (settings page CRUD) require login; the topbar shows
    // a "登录" button when not authenticated.
    window.addEventListener("hashchange", navigate);
    navigate();
    if (!tickTimer) {
      tickTimer = setInterval(tick, REFRESH_MS);
    }
    if (refreshEl()) refreshEl().textContent = `自动刷新 ${REFRESH_MS / 1000}s`;
  }

  /* Pages -------------------------------------------------------------------- */

  const PAGES = { overview: pageOverview, nodes: pageNodes, node: pageNodeDetail, group: pageGroupDetail, groups: pageGroups, events: pageEvents, settings: pageSettings };

  /* Overview: KPI row → distribution → node card wall. ----------------------- */

  function pageOverview() {
    const root = content();
    const state = { sort: "score", filter: "all" };
    let lastData = null;
    let lastGroups = null;

    function render() {
      ui.clear(root);
      const f = lastData.fleet;
      const kpis = [
        { label: "节点", value: `${f.nodes_online}/${f.nodes_total}`, sub: "在线/总数" },
        { label: "平均健康分", value: f.avg_score == null ? "—" : Math.round(f.avg_score), crit: false },
        { label: "Critical", value: f.grade_counts.critical || 0, sub: "健康分低于阈值", crit: true, zeroMute: true },
        { label: "离线/无数据", value: f.nodes_offline, crit: true, zeroMute: true },
        { label: "近期事件", value: f.recent_events, sub: "内存环形缓冲" },
      ];
      ui.append(root, ui.el("div", "section", "")).appendChild(ui.kpiRow(kpis));

      const distSection = ui.el("div", "section");
      ui.append(distSection, sectionTitle("服务器健康分布", `${f.nodes_total} 台节点`));
      ui.append(distSection, ui.distBar(f.grade_counts));
      root.appendChild(distSection);

      const nodesSection = ui.el("div", "section");
      ui.append(nodesSection, sectionTitle("节点", `${lastData.nodes.length} 台`));
      const toolbar = ui.el("div", "toolbar");
      ui.append(toolbar,
        ui.filterGroup(
          [
            { label: "全部", value: "all" }, { label: "告警", value: "warning" },
            { label: "严重", value: "critical" }, { label: "离线", value: "offline" },
          ],
          state.filter,
          (v) => { state.filter = v; render(); },
        ),
        ui.el("span", "spacer"),
        ui.filterGroup(
          [
            { label: "按健康分", value: "score" }, { label: "按名称", value: "name" },
            { label: "按新鲜度", value: "freshness" },
          ],
          state.sort,
          (v) => { state.sort = v; render(); },
        ));
      ui.append(nodesSection, toolbar);

      const filtered = lastData.nodes.filter((n) => {
        switch (state.filter) {
          case "warning": return n.grade === "Warning" && n.status === "online";
          case "critical": return (n.grade === "Critical" || n.score != null && n.score < lastData.config.health_threshold) && n.status === "online";
          case "offline": return n.status !== "online";
          default: return true;
        }
      });
      const sorted = filtered.slice().sort((a, b) => {
        switch (state.sort) {
          case "name": return a.name.localeCompare(b.name);
          case "freshness": return (b.staleness_ms || 0) - (a.staleness_ms || 0);
          default: return (a.score == null ? 999 : a.score) - (b.score == null ? 999 : b.score);
        }
      });
      if (!sorted.length) {
        ui.append(nodesSection, ui.empty("没有符合条件的节点"));
      } else {
        ui.append(nodesSection, ui.nodeGrid(sorted));
      }
      root.appendChild(nodesSection);

      // Business group cards: navigation entry, placed last (primary
      // content — health + nodes — comes first).
      if (lastGroups && lastGroups.length > 0) {
        const groupSection = ui.el("div", "section");
        ui.append(groupSection, sectionTitle("业务分组", `${lastGroups.length} 个`));
        ui.append(groupSection, ui.groupGrid(lastGroups));
        root.appendChild(groupSection);
      }
    }

    async function refresh() {
      try {
        const [ov, gr] = await Promise.all([
          API.getJSON("/api/v1/overview"),
          API.getJSON("/api/v1/groups"),
        ]);
        lastData = ov;
        lastGroups = gr.groups || [];
        render();
      } catch (err) {
        renderError(err);
      }
    }

    root.appendChild(ui.skeleton("cards"));
    return { refresh };
  }

  /* Shared form builders (used by pageNodes / pageGroups). --------------------- */

  function buildEditLabelsForm(node, onSave) {
    const form = ui.el("div", "config-form");
    ui.append(form, ui.el("label", "form-label", `编辑 ${node.name} 的标签`));
    const labelRows = ui.el("div");
    const entries = Object.entries(node.labels || {});
    const addLabelRow = (key = "", value = "") => {
      const row = ui.el("div", "label-edit-row");
      const keyInput = ui.el("input", "form-input label-key");
      keyInput.type = "text"; keyInput.placeholder = "键名"; keyInput.value = key;
      const valInput = ui.el("input", "form-input label-value");
      valInput.type = "text"; valInput.placeholder = "值"; valInput.value = value;
      const rmBtn = ui.el("button", "btn-danger btn-sm", "×");
      rmBtn.addEventListener("click", () => row.remove());
      ui.append(row, keyInput, valInput, rmBtn);
      ui.append(labelRows, row);
    };
    if (entries.length === 0) addLabelRow();
    else for (const [k, v] of entries) addLabelRow(k, v);
    ui.append(form, labelRows);
    const addLabelBtn = ui.el("button", "btn-secondary btn-sm", "+ 添加标签");
    addLabelBtn.addEventListener("click", () => addLabelRow());
    ui.append(form, addLabelBtn);
    const actions = ui.el("div", "form-actions");
    const submit = ui.el("button", "btn-primary", "保存");
    submit.addEventListener("click", async () => {
      const labels = {};
      for (const row of labelRows.querySelectorAll(".label-edit-row")) {
        const key = row.querySelector(".label-key").value.trim();
        const value = row.querySelector(".label-value").value.trim();
        if (key) labels[key] = value;
      }
      try {
        const resp = await fetch(`/api/v1/nodes/${encodeURIComponent(node.name)}/labels`, {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ labels }),
        });
        if (resp.ok) { onSave(); }
        else { const b = await resp.json(); alert(`保存失败:${b.error || resp.statusText}`); }
      } catch (e) { alert(`保存失败:${e.message}`); }
    });
    const cancel = ui.el("button", "btn-secondary", "取消");
    cancel.addEventListener("click", () => onSave());
    ui.append(actions, submit, cancel);
    ui.append(form, actions);
    return form;
  }

  function buildAddNodeForm(onSave, onCancel) {
    const form = ui.el("div", "config-form");
    const fields = [
      { id: "nodeName", label: "节点名称", placeholder: "node-01", required: true },
      { id: "nodeAddr", label: "节点地址", placeholder: "10.0.0.1:19325", required: true },
      { id: "nodeLabels", label: "标签(JSON)", placeholder: '{"cluster":"train-a"}', required: false },
    ];
    for (const f of fields) {
      const wrap = ui.el("div", "form-field");
      ui.append(wrap, ui.el("label", "form-label", f.label));
      const input = ui.el("input", "form-input");
      input.type = "text"; input.placeholder = f.placeholder; input.id = f.id;
      if (f.required) input.required = true;
      ui.append(wrap, input);
      ui.append(form, wrap);
    }
    const actions = ui.el("div", "form-actions");
    const submit = ui.el("button", "btn-primary", "确认添加");
    submit.addEventListener("click", async () => {
      const name = document.getElementById("nodeName").value.trim();
      const addr = document.getElementById("nodeAddr").value.trim();
      const labelsRaw = document.getElementById("nodeLabels").value.trim();
      let labels = {};
      if (labelsRaw) { try { labels = JSON.parse(labelsRaw); } catch { labels = {}; } }
      try {
        const resp = await fetch("/api/v1/nodes", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ name, addr, labels }),
        });
        if (resp.ok) { onSave(); }
        else { const b = await resp.json(); alert(`添加失败:${b.error || resp.statusText}`); }
      } catch (e) { alert(`添加失败:${e.message}`); }
    });
    const cancel = ui.el("button", "btn-secondary", "取消");
    cancel.addEventListener("click", onCancel);
    ui.append(actions, submit, cancel);
    ui.append(form, actions);
    return form;
  }

  function buildAddGroupForm(onSave, onCancel, config) {
    const form = ui.el("div", "config-form");
    const fields = [
      { id: "groupName", label: "分组名称", placeholder: "LLM-Train", required: true },
      { id: "groupDesc", label: "描述", placeholder: "大模型训练集群", required: false },
    ];
    for (const f of fields) {
      const wrap = ui.el("div", "form-field");
      ui.append(wrap, ui.el("label", "form-label", f.label));
      const input = ui.el("input", "form-input");
      input.type = "text"; input.placeholder = f.placeholder; input.id = f.id;
      if (f.required) input.required = true;
      ui.append(wrap, input);
      ui.append(form, wrap);
    }
    // Member nodes: chip multi-select
    const selectedNodes = new Set();
    const nodeCardSelections = {};
    const nodesWrap = ui.el("div", "form-field");
    ui.append(nodesWrap, ui.el("label", "form-label", `成员节点(已选 0 台)`));
    const chipsWrap = ui.el("div", "form-field-chips");
    const nodes = (config && config.nodes) || [];
    if (nodes.length === 0) {
      ui.append(chipsWrap, ui.el("span", "muted", "暂无可用节点,请先在节点页添加"));
    } else {
      const label = nodesWrap.querySelector(".form-label");
      for (const node of nodes) {
        const chip = ui.el("button", "chip-toggle");
        chip.type = "button";
        chip.textContent = node.name;
        chip.addEventListener("click", () => {
          if (selectedNodes.has(node.name)) { selectedNodes.delete(node.name); chip.classList.remove("active"); }
          else { selectedNodes.add(node.name); chip.classList.add("active"); }
          label.textContent = `成员节点(已选 ${selectedNodes.size} 台)`;
        });
        ui.append(chipsWrap, chip);
      }
    }
    ui.append(nodesWrap, chipsWrap);
    ui.append(form, nodesWrap);
    // Per-node card assignment
    const cardRowsWrap = ui.el("div", "form-field");
    ui.append(form, cardRowsWrap);
    let cardRenderToken = 0;
    const nodeCardCache = {};
    async function fetchNodeCards(nodeName) {
      if (nodeCardCache[nodeName]) return nodeCardCache[nodeName];
      try {
        const comp = await API.getJSON(`/api/v1/nodes/${encodeURIComponent(nodeName)}/components/npu`);
        const ids = new Set();
        for (const m of comp.metrics || []) {
          const nid = (m.labels || {}).npu_id;
          if (nid == null || nid === "") continue;
          const cid = (m.labels || {}).chip_id;
          ids.add(cid != null && cid !== "" ? `${nid}/${cid}` : String(nid));
        }
        const sorted = [...ids].sort((a, b) => {
          const [na, ca] = a.split("/").map(Number);
          const [nb, cb] = b.split("/").map(Number);
          if (na !== nb) return na - nb;
          return (ca || 0) - (cb || 0);
        });
        nodeCardCache[nodeName] = sorted;
        return sorted;
      } catch { nodeCardCache[nodeName] = null; return null; }
    }
    async function renderNodeCardRows() {
      const token = ++cardRenderToken;
      ui.clear(cardRowsWrap);
      if (selectedNodes.size === 0) return;
      const hint = ui.el("label", "form-label", "每台节点的卡(留空 = 该节点全部卡)");
      ui.append(cardRowsWrap, hint);
      for (const nodeName of selectedNodes) {
        if (token !== cardRenderToken) return;
        const row = ui.el("div", "node-card-row");
        ui.append(row, ui.el("span", "node-card-label", nodeName + ":"));
        const chips = ui.el("div", "form-field-chips");
        ui.append(chips, ui.el("span", "muted", "获取卡信息..."));
        ui.append(row, chips);
        ui.append(cardRowsWrap, row);
        const cards = await fetchNodeCards(nodeName);
        if (token !== cardRenderToken) return;
        ui.clear(chips);
        if (!cards || cards.length === 0) {
          ui.append(chips, ui.el("span", "muted", "无 NPU 数据"));
        } else {
          for (const cid of cards) {
            const chip = ui.el("button", "chip-toggle");
            chip.type = "button"; chip.textContent = cid;
            chip.dataset.nodeName = nodeName; chip.dataset.cardId = cid;
            chip.addEventListener("click", () => {
              const sel = nodeCardSelections[nodeName];
              if (sel.has(cid)) { sel.delete(cid); chip.classList.remove("active"); }
              else { sel.add(cid); chip.classList.add("active"); }
            });
            ui.append(chips, chip);
          }
        }
      }
    }
    // Re-render card rows when node selection changes
    const origClickHandler = chipsWrap;
    // Watch for chip toggle changes to re-render card rows
    const observer = new MutationObserver(() => {
      for (const chip of chipsWrap.querySelectorAll(".chip-toggle")) {
        if (!chip._cardRowHooked) {
          chip._cardRowHooked = true;
          const origHandler = chip.onclick;
          chip.addEventListener("click", () => setTimeout(renderNodeCardRows, 0));
        }
      }
    });
    observer.observe(chipsWrap, { childList: false, subtree: false, attributes: true, attributeFilter: ["class"] });
    // Simpler: just re-render on every chip click
    for (const chip of chipsWrap.querySelectorAll(".chip-toggle")) {
      chip.addEventListener("click", () => setTimeout(renderNodeCardRows, 50));
    }

    const actions = ui.el("div", "form-actions");
    const submit = ui.el("button", "btn-primary", "确认添加");
    submit.addEventListener("click", async () => {
      const name = document.getElementById("groupName").value.trim();
      const description = document.getElementById("groupDesc").value.trim();
      const nodesList = [...selectedNodes];
      const nodeCards = {};
      for (const [nodeName, cards] of Object.entries(nodeCardSelections)) {
        if (cards.size > 0) nodeCards[nodeName] = [...cards];
      }
      try {
        const resp = await fetch("/api/v1/groups", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ name, description, nodes: nodesList, node_cards: Object.keys(nodeCards).length > 0 ? nodeCards : undefined }),
        });
        if (resp.ok) { onSave(); }
        else { const b = await resp.json(); alert(`添加失败:${b.error || resp.statusText}`); }
      } catch (e) { alert(`添加失败:${e.message}`); }
    });
    const cancel = ui.el("button", "btn-secondary", "取消");
    cancel.addEventListener("click", onCancel);
    ui.append(actions, submit, cancel);
    ui.append(form, actions);
    return form;
  }

  /* Nodes: dense sortable table view. ------------------------------------------- */

  function pageNodes() {
    const root = content();
    const state = { sortBy: "score", sortDesc: true, addingNode: false, editingLabelsNode: null, config: null };
    let lastData = null;
    const canManage = () => authState && authState.enabled && authState.authenticated;

    async function fetchConfig() {
      try {
        const data = await API.getJSON("/api/v1/config");
        state.config = data;
      } catch { state.config = null; }
    }

    function render() {
      ui.clear(root);
      ui.append(root, sectionTitle("节点列表", `${lastData.nodes.length} 台`));
      const rows = lastData.nodes.slice().sort((a, b) => {
        const key = state.sortBy;
        let va = a[key], vb = b[key];
        if (key === "score") { va = a.score == null ? Infinity : a.score; vb = b.score == null ? Infinity : b.score; }
        if (typeof va === "string") return state.sortDesc ? vb.localeCompare(va) : va.localeCompare(vb);
        return state.sortDesc ? vb - va : va - vb;
      });
      const columns = [
        { key: "name", label: "节点", clickable: true },
        { key: "status", label: "状态", render: (v) => ui.statusBadge(v) },
        { key: "score", label: "健康分", align: "right" },
        { key: "grade", label: "等级", render: (v) => gradeBadge(v) },
        { key: "server_type", label: "类型", render: (v) => ui.el("span", "muted", serverTypeLabel(v)) },
        { key: "labels", label: "标签", render: (v) => labelsChips(v) },
        { key: "staleness_ms", label: "新鲜度", align: "right", render: (v) => ui.el("span", "muted", fmt.ago(v)) },
        { key: "web_url", label: "Web", render: (v) => v ? webLink(v) : ui.el("span", "muted", "—") },
      ];
      // Management column (only for authenticated users).
      if (canManage()) {
        columns.push({ key: "_actions", label: "操作", render: (v, row) => {
          const wrap = ui.el("span", "table-actions");
          const editBtn = ui.el("button", "btn-secondary btn-sm", "编辑标签");
          editBtn.addEventListener("click", (e) => {
            e.stopPropagation();
            state.editingLabelsNode = row.name;
            fetchConfig().then(render);
          });
          const delBtn = ui.el("button", "btn-danger btn-sm", "删除");
          delBtn.addEventListener("click", (e) => {
            e.stopPropagation();
            removeNode(row.name);
          });
          ui.append(wrap, editBtn, delBtn);
          return wrap;
        }});
      }
      const table = ui.dataTable({
        columns,
        rows,
        sortBy: state.sortBy,
        sortDesc: state.sortDesc,
        onSort: (key) => {
          if (state.sortBy === key) state.sortDesc = !state.sortDesc;
          else { state.sortBy = key; state.sortDesc = true; }
          render();
        },
        onRowClick: (row) => { location.hash = `#/node/${encodeURIComponent(row.name)}`; },
      });
      root.appendChild(table);

      // Label edit form (below table, when editing).
      if (state.editingLabelsNode && state.config) {
        const node = (state.config.nodes || []).find((n) => n.name === state.editingLabelsNode);
        if (node) {
          const formSection = ui.el("div", "section");
          ui.append(formSection, sectionTitle("编辑标签", node.name));
          ui.append(formSection, buildEditLabelsForm(node, () => {
            state.editingLabelsNode = null;
            refresh();
          }));
          root.appendChild(formSection);
        }
      }

      // Add node form (below table, when adding).
      if (state.addingNode) {
        const formSection = ui.el("div", "section");
        ui.append(formSection, sectionTitle("添加节点"));
        ui.append(formSection, buildAddNodeForm(() => {
          state.addingNode = false;
          refresh();
        }, () => {
          state.addingNode = false;
          render();
        }));
        root.appendChild(formSection);
      } else if (canManage()) {
        const addBtn = ui.el("button", "btn-primary", "+ 添加节点");
        addBtn.addEventListener("click", () => { state.addingNode = true; render(); });
        const wrap = ui.el("div", "form-actions");
        wrap.appendChild(addBtn);
        root.appendChild(wrap);
      }
    }

    async function removeNode(name) {
      if (!confirm(`确定删除节点 ${name}?`)) return;
      try {
        const resp = await fetch(`/api/v1/nodes/${encodeURIComponent(name)}`, { method: "DELETE" });
        if (resp.ok) { await refresh(); }
        else { const b = await resp.json(); alert(`删除失败:${b.error || resp.statusText}`); }
      } catch (e) { alert(`删除失败:${e.message}`); }
    }

    async function refresh() {
      // Skip re-render when forms are open (prevent wiping user input).
      if (state.addingNode || state.editingLabelsNode) return;
      try {
        lastData = await API.getJSON("/api/v1/overview");
        render();
      } catch (err) {
        renderError(err);
      }
    }

    root.appendChild(ui.skeleton());
    return { refresh };
  }

  /* Node detail: health panel, deductions, collectors, specs, charts. --------- */

  function pageNodeDetail(name) {
    const root = content();
    // compCache: component -> last fetched CompSnapshot (kills the refresh
    // flicker: charts re-render synchronously from cache, then update in
    // place). chartCtrls: live chart controllers for the current component.
    // filters: per-chart device filter value (baseKey -> "all" | "c:<card>"
    // | "s:<card>.<chip>") — each chart filters independently.
    const state = { component: null, compCache: {}, historyCache: {}, chartCtrls: [], filters: {}, timeRange: "realtime", chartAreaEl: null, chartAreaFor: null };
    const COMPONENTS = ["cpu", "memory", "disk", "gpu", "npu", "network", "chassis"];

    async function refresh() {
      let detail;
      try {
        detail = await API.getJSON(`/api/v1/nodes/${encodeURIComponent(name)}`);
      } catch (err) {
        if (err.status === 404) {
          ui.clear(root);
          ui.append(root, ui.empty(`未知节点:${name}`));
        } else {
          renderError(err);
        }
        return;
      }
      render(detail);
    }

    function prefetchComponents(nodeName, detail) {
      const snap = detail.snapshot;
      if (!snap) return;
      const available = COMPONENTS.filter((c) =>
        (snap.intervals_ms || {})[c] != null ||
        Object.keys(snap.health.components || {}).includes(c));
      for (const comp of available) {
        if (state.compCache[comp]) continue;
        API.getJSON(`/api/v1/nodes/${encodeURIComponent(nodeName)}/components/${comp}`)
          .then((data) => {
            if (state.component) { // page still active
              state.compCache[comp] = data;
            }
          })
          .catch(() => {}); // silent: tab stays on skeleton if truly unreachable
      }
    }

    function render(detail) {
      const offline = detail.node.status !== "online";
      const snap = detail.snapshot;
      // Preserve the scroll position across the full re-render (tab switch,
      // 10s refresh): clearing the page collapses the content height and the
      // browser clamps scrollTop back to 0 otherwise.
      const main = document.getElementById("main");
      const scrollTop = main ? main.scrollTop : 0;
      // Also save for async renderers (loadHistoryChart's first load): the
      // skeleton collapses the content height, clamping scrollTop; restore
      // AFTER charts render with the correct height.
      state.pendingScrollRestore = scrollTop;
      // Record the TOTAL content height: during a time-range switch the
      // skeleton is much shorter than the real charts, collapsing the page
      // and clamping scrollTop (visible "jump to top"). We'll pin the
      // content root to the previous height until charts render.
      const prevContentHeight = root.offsetHeight;

      // Chart area preservation: detach BEFORE the full-page clear, re-attach
      // after. Canvases survive detach; zero destroy/recreate, zero flash.
      // Works for both real-time (background fetch updates via setData) and
      // history mode (data is static between explicit range switches).
      let preservedArea = null;
      let preservedCtrls = null;
      if (state.chartAreaEl && state.chartAreaEl.isConnected &&
          state.chartAreaFor === `${state.component}:${state.timeRange}`) {
        preservedArea = state.chartAreaEl;
        preservedArea.remove(); // detach from DOM (canvases stay alive)
        preservedCtrls = state.chartCtrls;
        state.chartCtrls = []; // empty the list so destroyCharts() is a no-op
        state.chartAreaEl = null;
      }

      ui.clear(root);
      if (!preservedArea) destroyCharts();

      const header = ui.el("div", "detail-header");
      ui.append(header, ui.el("h2", null, name), ui.statusBadge(detail.node.status));
      for (const [k, v] of Object.entries(detail.node.labels || {})) {
        ui.append(header, ui.el("span", "tag", `${k}: ${v}`));
      }
      if (detail.node.web_url) {
        const web = ui.el("a", "web-link", "打开 Web 仪表盘 ↗");
        web.href = detail.node.web_url;
        web.target = "_blank";
        web.rel = "noopener";
        ui.append(header, web);
      }
      ui.append(header, ui.el("span", "muted", `数据新鲜度 ${fmt.ago(detail.node.staleness_ms)}`));
      // System specs: header action button (right-aligned, opens modal).
      if (snap && snap.system_specs && snap.system_specs.length) {
        ui.append(header, ui.el("span", "spacer"));
        const specsBtn = ui.el("button", "header-action-btn", "服务器信息");
        specsBtn.title = "查看服务器信息";
        specsBtn.addEventListener("click", () => {
          renderSpecsModal(snap.system_specs, name);
        });
        ui.append(header, specsBtn);
      }
      root.appendChild(header);

      if (offline) {
        ui.append(root, ui.banner(`节点离线(连续拉取失败或数据过期),以下为最后已知数据;部件指标不可按需加载`, false));
      }

      if (!snap) {
        ui.append(root, ui.empty("该节点尚无任何快照数据"));
        return;
      }

      // Health panel + top deductions.
      const deductions = [];
      for (const [comp, cs] of Object.entries(snap.health.components || {})) {
        for (const d of cs.deductions || []) {
          deductions.push({ component: comp, rule: d.rule, penalty: d.penalty });
        }
      }
      deductions.sort((a, b) => b.penalty - a.penalty);
      const panel = ui.healthPanel(snap.health.score, snap.health.grade, serverTypeLabel(snap.health.server_type), "60");
      const dedCard = ui.el("div", "chart-shell");
      const dedHead = ui.el("div", "chart-head");
      ui.append(dedHead,
        ui.el("span", "chart-title", "扣分明细"),
        ui.el("span", "chart-sub", `共 ${deductions.length} 条 · Top 10`));
      ui.append(dedCard, dedHead, ui.deductionList(deductions.slice(0, 10)));
      const grid = ui.el("div", "detail-grid");
      ui.append(grid, panel, dedCard);
      root.appendChild(grid);

      // Per-component scores.
      const compRows = Object.entries(snap.health.components || {}).map(([comp, cs]) => ({
        component: comp, score: cs.score, max: cs.max, deductions: (cs.deductions || []).length,
      }));
      if (compRows.length) {
        const compSection = ui.el("div", "section");
        ui.append(compSection, sectionTitle("部件得分", "满分为各部件权重"));
        ui.append(compSection, ui.dataTable({
          columns: [
            { key: "component", label: "部件" },
            { key: "score", label: "得分", align: "right" },
            { key: "max", label: "满分", align: "right" },
            { key: "deductions", label: "扣分规则数", align: "right" },
          ],
          rows: compRows,
        }));
        root.appendChild(compSection);
      }

      // Collectors (with live run status: ok / empty / error / disabled).
      const collSection = ui.el("div", "section");
      const failingCollectors = (snap.collectors || []).filter((c) => c.status === "error");
      ui.append(collSection, sectionTitle("采集器", `${snap.collectors.length} 个` + (failingCollectors.length ? ` · ${failingCollectors.length} 个失败` : "")));
      ui.append(collSection, ui.dataTable({
        columns: [
          { key: "name", label: "名称" },
          { key: "component", label: "部件" },
          { key: "status", label: "状态", render: (v, row) => collectorStatusBadge(row) },
          { key: "priority", label: "优先级" },
          { key: "interval", label: "周期" },
          { key: "enabled", label: "启用", render: (v) => ui.el("span", v ? "badge ok" : "badge off", v ? "是" : "否") },
        ],
        rows: snap.collectors,
      }));
      root.appendChild(collSection);

      // Component metrics with on-demand charts (one chart per metric).
      const chartSection = ui.el("div", "section");
      ui.append(chartSection, sectionTitle("部件指标", "每个指标一张图 · 切换部件按需加载"));
      // Tab rule (the 应然/实然 split): a component gets a tab when it has
      // data (health components) OR when its collector is FAILING — a
      // failing collector must stay visible, not silently disappear. Empty
      // (no hardware / not collected) stays hidden.
      const compColl = {};
      for (const c of snap.collectors || []) {
        (compColl[c.component] = compColl[c.component] || []).push(c);
      }
      const available = COMPONENTS.filter((c) =>
        compRows.some((r) => r.component === c) ||
        (compColl[c] || []).some((x) => x.status === "error"));
      const tabItems = available.map((c) => ({ key: c, label: c.toUpperCase() }));
      if (tabItems.length) {
        if (!state.component || !available.includes(state.component)) state.component = tabItems[0].key;
        ui.append(chartSection, ui.tabs(tabItems, state.component, (key) => {
          state.component = key;
          state.filters = {}; // device ids belong to the previous component
          render(detail); // re-render is cheap and keeps state consistent
        }));

        // Time range selector: 实时(ring buffer) / 1h / 24h / 3d (history files).
        const rangeBar = ui.el("div", "toolbar range-bar");
        const RANGE_OPTS = [
          { value: "realtime", label: "实时" },
          { value: "1h", label: "最近 1h" },
          { value: "24h", label: "最近 24h" },
          { value: "72h", label: "最近 3d" },
        ];
        ui.append(rangeBar, ui.filterGroup(
          RANGE_OPTS,
          state.timeRange,
          (v) => {
            state.timeRange = v;
            // Don't destroy here — render() records the chart area height
            // (for the skeleton min-height) before handling the mismatch.
            render(detail);
          },
        ));
        ui.append(chartSection, rangeBar);

        // Preserved chart area: re-attach it (canvases alive, zero flash).
        if (preservedArea) {
          ui.append(chartSection, preservedArea);
          state.chartAreaEl = preservedArea;
          state.chartAreaFor = `${state.component}:${state.timeRange}`;
          state.chartCtrls = preservedCtrls; // restore live controllers
          if (state.timeRange === "realtime") {
            // loadComponentChart detects live controllers and skips the
            // initial recreation; the background fetch updates via setData.
            loadComponentChart(preservedArea, snap, offline);
          }
          // History mode: data is cached and static — nothing to do.
        } else {
          const chartArea = ui.el("div");
          ui.append(chartArea, ui.skeleton("chart"));
          // Keep the page height stable during the transition: the skeleton
          // is much shorter than the real charts, which would collapse the
          // content and clamp scrollTop (visible "jump to top").
          if (state.prevChartHeight > 0) {
            chartArea.style.minHeight = state.prevChartHeight + "px";
          }
          ui.append(chartSection, chartArea);
          if (state.timeRange === "realtime") {
            loadComponentChart(chartArea, snap, offline);
          } else {
            state.chartAreaEl = chartArea;
            state.chartAreaFor = `${state.component}:${state.timeRange}`;
            loadHistoryChart(chartArea, name, state.component, state.timeRange);
          }
        }
        root.appendChild(chartSection);
      }
      // Pin the content height: if the rebuilt content is shorter (skeleton
      // replacing real charts during a time-range switch), min-height keeps
      // the page from collapsing and clamping scrollTop. Self-correcting:
      // each render updates it to the current height; async renderers
      // (loadHistoryChart) release it when real charts occupy the space.
      if (prevContentHeight > 0) {
        root.style.minHeight = prevContentHeight + "px";
      }
      // Restore the pre-render scroll position (the browser clamps it
      // naturally if the new content is shorter).
      if (main) main.scrollTop = scrollTop;

      // On the first render, pre-fetch ALL component snapshots in the
      // background so any tab click afterwards renders synchronously from
      // cache (zero skeleton flash). Runs AFTER render() set
      // state.component, not in refresh() where it fires one tick late.
      if (Object.keys(state.compCache).length < 2) {
        prefetchComponents(name, detail);
      }
    }

    async function loadComponentChart(area, snap, offline) {
      const component = state.component;
      const intervalMs = (snap.intervals_ms || {})[component] || 3000;
      if (offline) {
        ui.clear(area);
        ui.append(area, ui.banner("节点离线,部件指标不可按需加载", false));
        return;
      }

      // 1) Render synchronously from the cached fetch — UNLESS the charts
      //    were preserved across the 10s re-render (they're already alive
      //    with the same data; the background fetch below updates them
      //    via setData, no destroy/recreate, no flash).
      const cached = state.compCache[component];
      if (state.chartCtrls.length === 0) {
        if (cached) {
          renderCharts(area, cached, intervalMs);
        } else {
          ui.clear(area);
          ui.append(area, ui.skeleton("chart"));
        }
      }

      // 2) Fetch fresh data in the background; when the series set is
      //    unchanged, update the live charts in place (no teardown, no
      //    flicker). A changed set rebuilds the grid.
      let comp;
      try {
        comp = await API.getJSON(`/api/v1/nodes/${encodeURIComponent(name)}/components/${component}`);
      } catch (err) {
        if (!cached) {
          ui.clear(area);
          if (err.status === 404) {
            const failing = (snap.collectors || []).find((c) => c.component === component && c.status === "error");
            if (failing) {
              ui.append(area, ui.banner(`部件采集失败:${failing.last_error || "最近一次采集返回错误"} · 详见采集器状态`, true));
            } else {
              ui.append(area, ui.empty("该部件无数据(无此硬件或未采集)"));
            }
          } else if (err.status === 503) {
            ui.append(area, ui.empty("节点离线,无法拉取部件指标"));
          } else {
            ui.append(area, ui.empty(`拉取失败:${err.message}`));
          }
        }
        return;
      }
      if (state.component !== component) return; // user switched tabs mid-fetch
      state.compCache[component] = comp;
      const prevKeys = cached ? Object.keys(cached.history || {}) : [];
      const newKeys = Object.keys(comp.history || {});
      const sameSet = prevKeys.length === newKeys.length && newKeys.every((k) => prevKeys.includes(k));
      // Interface up/down from the fresh metric batch (network only).
      const ifaceStatus = {};
      if (component === "network") {
        for (const m of comp.metrics || []) {
          if (m.name === "interface_status" && m.labels && m.labels.interface) {
            ifaceStatus[m.labels.interface] = m.labels.status || "";
          }
        }
      }
      if (sameSet && state.chartCtrls.length) {
        // In-place update; uPlot fixes the series count at construction, so a
        // changed level selection (card dropped / reappeared) falls back to
        // a rebuild below.
        let fits = true;
        const fresh = historyToSeries(comp, intervalMs);
        const nextByChart = state.chartCtrls.map((entry) => {
          const entries = fresh.filter((s) => s.baseKey === entry.key);
          const chartSeries = selectChartSeries(entries, state.filters[entry.key] || "all", ifaceStatus, component);
          if (chartSeries.length !== entry.count) fits = false;
          const meta = seriesMeta(entry.key);
          return { entry, chartSeries, meta };
        });
        if (fits) {
          nextByChart.forEach(({ entry, chartSeries, meta }) => {
            entry.ctrl.setData(chartSeries.map((s) => ({
              label: chartSeriesLabel(s, meta, comp.component),
              points: s.points,
            })));
          });
          return;
        }
      }
      renderCharts(area, comp, intervalMs);
    }

    // Load history data (1h/24h/3d) from the history files and render
    // charts. Results are cached per component+timeRange: the 10s page
    // refresh re-renders from cache synchronously (no skeleton flash, no
    // re-fetch). Fresh data loads on component/timeRange switch.
    async function loadHistoryChart(area, nodeName, component, timeRange) {
      const cacheKey = `${component}:${timeRange}`;
      const cached = state.historyCache[cacheKey];
      if (cached) {
        // Synchronous render from cache — kills the 10s refresh flash.
        renderHistoryCharts(area, cached, component, timeRange);
        return;
      }
      ui.clear(area);
      ui.append(area, ui.skeleton("chart"));
      try {
        const data = await API.getJSON(
          `/api/v1/nodes/${encodeURIComponent(nodeName)}/history?component=${component}&duration=${timeRange}`);
        const series = historyAPIToSeries(data, component);
        state.historyCache[cacheKey] = series;
        if (!series.length) {
          ui.clear(area);
          ui.append(area, ui.empty(`该时间范围内暂无${component.toUpperCase()}历史数据`));
          return;
        }
        if (state.component !== component) return; // user switched tabs mid-fetch
        renderHistoryCharts(area, series, component, timeRange);
        // Release the height pin: real charts now occupy the space.
        const contentEl = document.getElementById("content");
        if (contentEl) contentEl.style.minHeight = "";
        // Restore scroll AFTER the charts render (correct content height).
        if (state.pendingScrollRestore != null) {
          const main = document.getElementById("main");
          if (main) main.scrollTop = state.pendingScrollRestore;
          state.pendingScrollRestore = null;
        }
      } catch (err) {
        ui.clear(area);
        ui.append(area, ui.empty(`历史数据拉取失败:${err.message}`));
      }
    }

    // Convert history API data (flat keys like "temperature:2/0") to the
    // chart series format ({baseKey, card, chip, points}), matching the
    // real-time path's tracked series (SERIES_META keys like "npu_temperature").
    function historyAPIToSeries(data, component) {
      const series = [];
      for (const s of data.series || []) {
        // Parse: "temperature:2/0" → metric="temperature", dev="2/0"
        //         "usage:total"    → metric="usage", dev="total"
        //         "load_average"   → metric="load_average", dev=null
        const colon = s.key.indexOf(":");
        let metricName = s.key;
        let dev = null;
        if (colon >= 0) {
          metricName = s.key.slice(0, colon);
          dev = s.key.slice(colon + 1);
        }
        // Map to tracked series key: component + "_" + metricName
        const baseKey = `${component}_${metricName}`;
        if (!SERIES_META[baseKey]) continue; // not a tracked series, skip

        // Parse device suffix
        let card = null;
        let chip = null;
        if (dev != null) {
          const slash = dev.indexOf("/");
          if (slash >= 0) {
            // NPU card/chip format: "2/0"
            card = dev.slice(0, slash);
            chip = dev.slice(slash + 1);
          } else if (dev === "total") {
            // Aggregate with "total" label: same as no device
            card = null;
          } else if (component === "cpu" && /^\d+$/.test(dev)) {
            // Per-core CPU entry, not tracked: skip
            continue;
          } else {
            card = dev;
          }
        }
        const points = s.points.map((p) => [p.ts, p.v]);
        series.push({ key: s.key, baseKey, card, chip, points });
      }
      return series;
    }

    // Render charts from history data (same visual pipeline as real-time,
    // but points carry real timestamps instead of ring-buffer offsets).
    function renderHistoryCharts(container, series, component, timeRange) {
      ui.clear(container);
      destroyCharts();

      const groups = new Map();
      for (const s of series) {
        if (!SERIES_META[s.baseKey]) continue; // skip unknown series (raw metrics noise)
        if (!groups.has(s.baseKey)) groups.set(s.baseKey, []);
        groups.get(s.baseKey).push(s);
      }
      const order = SERIES_ORDER[component] || [];
      const orderedKeys = [...groups.keys()].sort((a, b) => {
        const ia = order.indexOf(a);
        const ib = order.indexOf(b);
        if (ia >= 0 && ib >= 0) return ia - ib;
        if (ia >= 0) return -1;
        if (ib >= 0) return 1;
        return a.localeCompare(b);
      });

      const rangeLabel = timeRange === "1h" ? "最近 1 小时" : timeRange === "24h" ? "最近 24 小时" : "最近 3 天";
      const grid = ui.el("div", "chart-grid");
      for (const baseKey of orderedKeys) {
        const entries = groups.get(baseKey);
        const filterValue = state.filters[baseKey] || "all";
        const chartSeries = selectChartSeries(entries, filterValue, null, component);
        if (!chartSeries.length) continue;
        const meta = seriesMeta(baseKey);
        const shell = ui.el("div", "chart-shell");
        ui.append(grid, shell);
        const pointCount = chartSeries[0].points.length;
        const ctrl = charts.renderChart(shell, {
          title: meta.label,
          sub: `${component} · ${rangeLabel}`,
          range: `${pointCount} 点 · ${rangeLabel}`,
          unit: meta.unit,
          series: chartSeries.map((s) => ({ label: chartSeriesLabel(s, meta, component), points: s.points })),
          filter: {
            options: filterOptions(entries, component, null),
            value: filterValue,
            onChange: (v) => {
              state.filters[baseKey] = v;
              renderHistoryCharts(container, series, component, timeRange);
            },
          },
        });
        state.chartCtrls.push({ key: baseKey, count: chartSeries.length, ctrl });
      }
      ui.append(container, grid);
    }

    // Level selection for one metric group by the chart's filter value:
    // "all" draws one line per card (card-level series; metrics without
    // splits fall back to the aggregate), "c:<card>" the card line, and
    // "s:<card>.<chip>" a single chip line (dual-chip cards). For
    // components with an interface status map, "all" skips down interfaces.
    function selectChartSeries(entries, filterValue, ifaceStatus, component) {
      const isNpu = component === "npu" || component === "gpu";
      if (!filterValue || filterValue === "all") {
        if (isNpu) {
          // NPU "全部": show chip-level entries (one line per chip across
          // all cards, e.g. "2/0","5/0"); fall back to card-level, then aggregate.
          const chipLevel = entries.filter((s) => s.chip != null);
          if (chipLevel.length) return chipLevel;
          const cardLevel = entries.filter((s) => s.card != null && s.chip == null);
          return cardLevel.length ? cardLevel : entries.filter((s) => s.card == null);
        }
        const cardLevel = entries.filter((s) => s.card != null && s.chip == null);
        return cardLevel.length ? cardLevel : entries.filter((s) => s.card == null);
      }
      if (filterValue.startsWith("c:")) {
        const card = filterValue.slice(2);
        return entries.filter((s) => s.card === card && s.chip == null);
      }
      if (filterValue.startsWith("s:")) {
        const dev = filterValue.slice(2);
        const dot = dev.indexOf(".");
        const card = dot >= 0 ? dev.slice(0, dot) : dev;
        const chip = dot >= 0 ? dev.slice(dot + 1) : null;
        return entries.filter((s) => s.card === card && s.chip === chip);
      }
      return [];
    }

    // Device filter label prefix per component; NPU/GPU use the unified
    // compact "card/chip" format (e.g. "2/0"), other components show a
    // Chinese prefix + raw id.
    function deviceLabelPrefix(component) {
      switch (component) {
        case "disk": return "盘";
        case "network": return "网口";
        case "chassis": return "风扇";
        default: return "";
      }
    }

    // For NPU/GPU: unified compact "card/chip" identifier (e.g. "2/0").
    // Card-level entries (chip == null) show just the card number.
    function npuLabel(card, chip) {
      if (chip != null) return `${card}/${chip}`;
      return String(card);
    }

    function deviceLabel(component, id, chip) {
      if (component === "npu" || component === "gpu") return npuLabel(id, chip);
      const prefix = deviceLabelPrefix(component);
      return prefix ? `${prefix} ${id}` : id;
    }

    // Dropdown options for one metric group: 全部 + one entry per card, with
    // chip sub-options only when the card actually has several chips.
    // For components whose interfaces carry an up/down status (network),
    // down interfaces are excluded from the "全部" view but stay selectable.
    function filterOptions(entries, component, ifaceStatus) {
      const options = [{ label: "全部", value: "all" }];
      const isNpu = component === "npu" || component === "gpu";
      const cards = [...new Set(entries.filter((s) => s.card != null).map((s) => s.card))]
        .sort((a, b) => (parseInt(a, 10) - parseInt(b, 10)) || a.localeCompare(b));
      for (const card of cards) {
        const chips = [...new Set(entries.filter((s) => s.card === card && s.chip != null).map((s) => s.chip))]
          .sort((a, b) => (parseInt(a, 10) - parseInt(b, 10)) || a.localeCompare(b));
        const down = ifaceStatus && ifaceStatus[card] === "down";
        if (isNpu) {
          // NPU/GPU: unified "card/chip" options (e.g. "2/0"), one per chip.
          // Single-chip cards show one "N/0" entry; dual-chip show "N/0","N/1".
          if (chips.length > 0) {
            for (const chip of chips) {
              options.push({ label: npuLabel(card, chip), value: "s:" + card + "." + chip, down });
            }
          } else {
            // No chip data: card-level only
            options.push({ label: String(card), value: "c:" + card, down });
          }
        } else {
          options.push({ label: deviceLabel(component, card) + (down ? " (down)" : ""), value: "c:" + card, down });
          if (chips.length > 1) {
            for (const chip of chips) {
              options.push({ label: `${deviceLabel(component, card)} · 芯片 ${chip}`, value: "s:" + card + "." + chip });
            }
          }
        }
      }
      return options;
    }

    function chartSeriesLabel(s, meta, component) {
      if (component === "npu" || component === "gpu") {
        if (s.chip != null) return npuLabel(s.card, s.chip);
        if (s.card != null) return String(s.card);
        return meta.label;
      }
      if (s.chip != null) return `芯片 ${s.chip}`;
      if (s.card != null) return deviceLabel(component, s.card);
      return meta.label;
    }

    // renderCharts builds one full-width chart per metric into container.
    // Each chart carries its own device-filter dropdown in its top-right
    // corner (全部 = one line per card; a device = that device's line; chip
    // entries appear for dual-chip cards). Metrics without split series
    // render a single aggregate line and no dropdown. For network, down
    // interfaces are skipped in the "全部" view but remain selectable.
    function renderCharts(container, comp, intervalMs) {
      ui.clear(container);
      destroyCharts();
      const series = historyToSeries(comp, intervalMs);
      if (!series.length) {
        ui.append(container, ui.empty("该部件暂无趋势序列(tracked series 见 snapshot/series.go)"));
        return;
      }

      // Interface up/down from the latest metric batch (network only).
      const ifaceStatus = {};
      if (comp.component === "network") {
        for (const m of comp.metrics || []) {
          if (m.name === "interface_status" && m.labels && m.labels.interface) {
            ifaceStatus[m.labels.interface] = m.labels.status || "";
          }
        }
      }
      // Group series by metric key, then order the groups by the intended
      // per-component chart order (history keys arrive alphabetically).
      const groups = new Map();
      for (const s of series) {
        if (!SERIES_META[s.baseKey]) continue; // skip unknown series (raw metrics noise)
        if (!groups.has(s.baseKey)) groups.set(s.baseKey, []);
        groups.get(s.baseKey).push(s);
      }
      const order = SERIES_ORDER[comp.component] || [];
      const orderedKeys = [...groups.keys()].sort((a, b) => {
        const ia = order.indexOf(a);
        const ib = order.indexOf(b);
        if (ia >= 0 && ib >= 0) return ia - ib;
        if (ia >= 0) return -1;
        if (ib >= 0) return 1;
        return a.localeCompare(b);
      });

      const grid = ui.el("div", "chart-grid");
      for (const baseKey of orderedKeys) {
        const entries = groups.get(baseKey);
        const filterValue = state.filters[baseKey] || "all";
        const chartSeries = selectChartSeries(entries, filterValue, ifaceStatus, comp.component);
        if (!chartSeries.length) continue;
        const meta = seriesMeta(baseKey);
        const shell = ui.el("div", "chart-shell");
        ui.append(grid, shell);
        const spanSec = Math.round(chartSeries[0].points.length * intervalMs / 1000);
        const spanLabel = spanSec >= 60 ? `约 ${Math.round(spanSec / 60)} 分钟` : `约 ${spanSec} 秒`;
        const ctrl = charts.renderChart(shell, {
          title: meta.label,
          sub: `${comp.component} · 最新快照 ${fmt.timeHM(comp.timestamp)}`,
          range: `${chartSeries[0].points.length} 点 · ${spanLabel}`,
          unit: meta.unit,
          series: chartSeries.map((s) => ({ label: chartSeriesLabel(s, meta, comp.component), points: s.points })),
          filter: {
            options: filterOptions(entries, comp.component, ifaceStatus),
            value: filterValue,
            onChange: (v) => {
              state.filters[baseKey] = v;
              renderCharts(container, comp, intervalMs);
            },
          },
        });
        state.chartCtrls.push({ key: baseKey, count: chartSeries.length, ctrl });
      }
      ui.append(container, grid);
    }

    function destroyCharts() {
      state.chartCtrls.forEach((entry) => entry.ctrl.destroy());
      state.chartCtrls = [];
    }

    root.appendChild(ui.skeleton());
    return {
      refresh,
      destroy() { destroyCharts(); },
    };
  }

  // Chart order per component (top → bottom). Principle: business state
  // (utilization/load) → resource consumption → hardware state
  // (temp/power) → quality signals (latency/errors). History keys arrive
  // alphabetically (JSON map order), so the intended order is explicit.
  // Unknown keys sort after, alphabetically.
  const SERIES_ORDER = {
    cpu: ["cpu_usage", "cpu_load_average", "cpu_temperature", "cpu_avg_freq"],
    memory: ["memory_usage", "memory_swap_usage", "memory_swap_in", "memory_fragmentation"],
    disk: ["disk_iops", "disk_throughput", "disk_read_latency", "disk_write_latency"],
    gpu: ["gpu_utilization", "gpu_memory_usage", "gpu_temperature"],
    npu: ["npu_utilization", "npu_temperature", "npu_memory_usage", "npu_power_draw"],
    network: ["network_throughput", "network_packet_count", "network_error_packets", "network_dropped_packets"],
    chassis: ["chassis_inlet_temp", "chassis_outlet_temp", "chassis_power", "chassis_fan_speed"],
  };

  // Series display names + units for the per-metric charts (keys follow
  // snapshot/series.go TrackedSeries; unknown keys fall back to the raw key).
  const SERIES_META = {
    cpu_usage: { label: "CPU 使用率", unit: "%" },
    cpu_load_average: { label: "CPU 负载 (1m)" },
    cpu_temperature: { label: "CPU 温度", unit: "°C" },
    cpu_avg_freq: { label: "CPU 平均频率", unit: "MHz" },
    memory_usage: { label: "内存使用率", unit: "%" },
    memory_swap_usage: { label: "Swap 使用率", unit: "%" },
    memory_swap_in: { label: "Swap 换入" },
    memory_fragmentation: { label: "内存碎片化", unit: "%" },
    disk_iops: { label: "磁盘 IOPS" },
    disk_throughput: { label: "磁盘吞吐" },
    disk_read_latency: { label: "磁盘读延迟", unit: "ms" },
    disk_write_latency: { label: "磁盘写延迟", unit: "ms" },
    gpu_utilization: { label: "GPU 利用率", unit: "%" },
    gpu_memory_usage: { label: "GPU 显存使用率", unit: "%" },
    gpu_temperature: { label: "GPU 温度", unit: "°C" },
    npu_utilization: { label: "NPU 利用率", unit: "%" },
    npu_memory_usage: { label: "NPU 显存使用率", unit: "%" },
    npu_temperature: { label: "NPU 温度", unit: "°C" },
    npu_power_draw: { label: "NPU 功耗", unit: "W" },
    network_throughput: { label: "网络吞吐" },
    network_packet_count: { label: "网络包速率" },
    network_error_packets: { label: "网络错误包" },
    network_dropped_packets: { label: "网络丢包" },
    chassis_inlet_temp: { label: "进风口温度", unit: "°C" },
    chassis_outlet_temp: { label: "出风口温度", unit: "°C" },
    chassis_power: { label: "整机功耗", unit: "W" },
    chassis_fan_speed: { label: "风扇转速", unit: "RPM" },
  };

  function seriesMeta(key) {
    return SERIES_META[key] || { label: key, unit: "" };
  }

  // History keys are "<key>" (aggregate), "<key>@<card>" (per device) or
  // "<key>@<card>.<chip>" (per sub-device, e.g. chip within an NPU card).
  // historyToSeries parses all three apart.
  function historyToSeries(comp, intervalMs) {
    const nowSec = Date.now() / 1000;
    const intervalSec = intervalMs / 1000;
    const series = [];
    for (const [key, values] of Object.entries(comp.history || {})) {
      if (!values || !values.length) continue;
      const at = key.indexOf("@");
      const baseKey = at >= 0 ? key.slice(0, at) : key;
      let card = null;
      let chip = null;
      if (at >= 0) {
        const dev = key.slice(at + 1);
        const dot = dev.indexOf(".");
        if (dot >= 0) {
          card = dev.slice(0, dot);
          chip = dev.slice(dot + 1);
        } else {
          card = dev;
        }
      }
      const points = values.map((v, i) => [nowSec - (values.length - 1 - i) * intervalSec, v]);
      series.push({ key, baseKey, card, chip, points });
    }
    return series;
  }

  /* Events page ------------------------------------------------------------------- */

  function pageEvents() {
    const root = content();
    const state = { filter: "all" };

    function render(events) {
      ui.clear(root);
      ui.append(root, sectionTitle("事件", `最近 ${events.length} 条 · 转变触发`));
      const toolbar = ui.el("div", "toolbar");
      ui.append(toolbar, ui.filterGroup(
        [
          { label: "全部", value: "all" }, { label: "离线", value: "node_offline" },
          { label: "恢复上线", value: "node_back_online" }, { label: "进入告警", value: "node_critical" },
          { label: "健康恢复", value: "node_recovered" },
        ],
        state.filter,
        (v) => { state.filter = v; render(lastEvents); },
      ));
      root.appendChild(toolbar);
      const filtered = state.filter === "all" ? events : events.filter((e) => e.type === state.filter);
      root.appendChild(ui.timeline(filtered));
    }

    let lastEvents = [];

    async function refresh() {
      try {
        const data = await API.getJSON("/api/v1/events?n=200");
        lastEvents = data.events || [];
        render(lastEvents);
      } catch (err) {
        renderError(err);
      }
    }

    root.appendChild(ui.skeleton());
    return { refresh };
  }

  /* Settings page ------------------------------------------------------------------- */

  /* Groups: list page + detail page. ------------------------------------------- */

  function pageGroups() {
    const root = content();
    const state = { addingGroup: false, config: null, groups: null };
    const canManage = () => authState && authState.enabled && authState.authenticated;

    async function fetchConfig() {
      try {
        const data = await API.getJSON("/api/v1/config");
        state.config = data;
      } catch { state.config = null; }
    }

    async function refresh() {
      if (state.addingGroup) return; // guard: don't wipe form during auto-refresh
      let data;
      try {
        data = await API.getJSON("/api/v1/groups");
      } catch (err) {
        renderError(err);
        return;
      }
      state.groups = data.groups || [];
      render();
    }

    function render() {
      const groups = state.groups || [];
      ui.clear(root);
      if (!groups.length && !canManage()) {
        ui.append(root, ui.empty("尚未配置分组"));
        return;
      }
      ui.append(root, sectionTitle("业务分组", `${groups.length} 个`));

      if (groups.length) {
        const grid = ui.el("div", "group-grid");
        for (const g of groups) {
          const card = ui.el("div", "group-card");
          const head = ui.el("div", "group-card-head");
          ui.append(head, ui.el("span", "group-name", g.name));
          if (g.description) ui.append(head, ui.el("span", "group-desc", g.description));
          ui.append(card, head);
          const stats = ui.el("div", "group-stats");
          const online = ui.el("span", "group-stat");
          online.dataset.online = g.nodes_online === g.nodes_total;
          ui.append(online, ui.el("strong", null, `${g.nodes_online}/${g.nodes_total}`), ui.el("span", null, " 在线"));
          ui.append(stats, online);
          if (g.avg_score != null) {
            const score = ui.el("span", "group-stat");
            score.dataset.grade = g.avg_score >= 90 ? "Excellent" : g.avg_score >= 75 ? "Good" : g.avg_score >= 60 ? "Warning" : "Critical";
            ui.append(score, ui.el("strong", null, String(Math.round(g.avg_score))), ui.el("span", null, " 分"));
            ui.append(stats, score);
          }
          ui.append(card, stats);
          card.style.cursor = "pointer";
          card.addEventListener("click", () => {
            location.hash = `#/group/${encodeURIComponent(g.name)}`;
          });
          // Delete button (authenticated only).
          if (canManage()) {
            const actions = ui.el("div", "form-actions");
            const del = ui.el("button", "btn-danger btn-sm", "删除");
            del.addEventListener("click", (e) => {
              e.stopPropagation();
              if (!confirm(`确定删除分组 ${g.name}?`)) return;
              fetch(`/api/v1/groups/${encodeURIComponent(g.name)}`, { method: "DELETE" })
                .then((r) => { if (r.ok) refresh(); else r.json().then((b) => alert(`删除失败:${b.error}`)); })
                .catch((e) => alert(`删除失败:${e.message}`));
            });
            ui.append(actions, del);
            ui.append(card, actions);
          }
          ui.append(grid, card);
        }
        ui.append(root, grid);
      } else if (canManage()) {
        ui.append(root, ui.empty("尚未配置分组,点击下方添加"));
      }

      // Add group form (when adding).
      if (state.addingGroup && state.config) {
        const formSection = ui.el("div", "section");
        ui.append(formSection, sectionTitle("添加分组"));
        ui.append(formSection, buildAddGroupForm(() => {
          state.addingGroup = false;
          refresh();
        }, () => {
          state.addingGroup = false;
          render();
        }, state.config));
        root.appendChild(formSection);
      } else if (canManage()) {
        const addBtn = ui.el("button", "btn-primary", "+ 添加分组");
        addBtn.addEventListener("click", () => {
          state.addingGroup = true;
          fetchConfig().then(() => render());
        });
        const wrap = ui.el("div", "form-actions");
        wrap.appendChild(addBtn);
        root.appendChild(wrap);
      }
    }

    root.appendChild(ui.skeleton());
    return { refresh };
  }

  /* System specs modal: opened from the node detail's "系统规格" button. */

  function renderSpecsModal(specs, nodeName) {
    // Remove any existing overlay
    const existing = document.getElementById("specsOverlay");
    if (existing) existing.remove();

    const overlay = ui.el("div", "login-overlay");
    overlay.id = "specsOverlay";
    const card = ui.el("div", "specs-card");
    ui.append(card, ui.el("div", "login-title", "服务器信息"));
    ui.append(card, ui.el("div", "login-sub", `${nodeName} · daemon 启动时采集`));
    if (specs && specs.length) {
      ui.append(card, ui.specsList(specs));
    } else {
      ui.append(card, ui.el("span", "muted", "暂无规格数据"));
    }
    const close = ui.el("button", "btn-secondary", "关闭");
    close.addEventListener("click", () => overlay.remove());
    const actions = ui.el("div", "form-actions");
    ui.append(actions, close);
    ui.append(card, actions);
    ui.append(overlay, card);
    document.body.appendChild(overlay);
    overlay.addEventListener("click", (e) => { if (e.target === overlay) overlay.remove(); });
  }

  function pageGroupDetail(name) {
    const root = content();
    const state = {
      compareMetric: "npu_temperature",
      compareDuration: "1h",
      compareCardFilter: null,   // null = all cards, "2"/"5"... = specific card
      compareCache: null,     // last fetched comparison data
      compareChart: null,     // chart controller for in-place update
      compareSectionEl: null, // DOM element for comparison section
    };

    const COMPARE_METRICS = [
      { key: "npu_temperature", label: "NPU 温度", component: "npu", metric: "temperature" },
      { key: "npu_utilization", label: "NPU 利用率", component: "npu", metric: "utilization" },
      { key: "npu_power_draw", label: "NPU 功耗", component: "npu", metric: "power_draw" },
      { key: "npu_memory_usage", label: "NPU 显存", component: "npu", metric: "memory_usage" },
      { key: "cpu_usage", label: "CPU 使用率", component: "cpu", metric: "usage:total" },
      { key: "chassis_power", label: "整机功耗", component: "chassis", metric: "power" },
    ];

    async function refresh() {
      let g;
      try {
        g = await API.getJSON(`/api/v1/groups/${encodeURIComponent(name)}`);
      } catch (err) {
        ui.clear(root);
        ui.append(root, ui.empty(err.status === 404 ? `未知分组:${name}` : `拉取失败:${err.message}`));
        return;
      }
      render(g);
      // Background-fetch comparison data, then update chart in place
      fetchCompareInBackground(g);
    }

    function render(g) {
      // Preserve scroll position across the full re-render.
      const main = document.getElementById("main");
      const scrollTop = main ? main.scrollTop : 0;

      if (state.compareChart) {
        state.compareChart.destroy();
        state.compareChart = null;
      }

      ui.clear(root);

      // Header
      const header = ui.el("div", "detail-header");
      ui.append(header, ui.el("h2", null, g.name));
      if (g.description) ui.append(header, ui.el("span", "muted", g.description));
      root.appendChild(header);

      // Group KPI cards
      const kpis = [
        { label: "在线节点", value: `${g.nodes_online}/${g.nodes_total}`, sub: g.nodes_total > 0 ? `比例 ${Math.round(g.nodes_online / g.nodes_total * 100)}%` : "" },
        { label: "平均健康分", value: g.avg_score == null ? "—" : Math.round(g.avg_score), crit: false },
        { label: "告警节点", value: g.critical_count, crit: true, zeroMute: true },
        { label: "离线节点", value: g.nodes_offline, crit: true, zeroMute: true },
      ];
      ui.append(root, ui.el("div", "section", "")).appendChild(ui.kpiRow(kpis));

      // Member nodes (quick overview before the analysis section)
      const membersSection = ui.el("div", "section");
      ui.append(membersSection, sectionTitle("成员节点", `${g.member_nodes.length} 台`));
      if (g.member_nodes.length) {
        ui.append(membersSection, ui.nodeGrid(g.member_nodes));
      } else {
        ui.append(membersSection, ui.empty("该分组暂无成员节点"));
      }
      root.appendChild(membersSection);

      // Node comparison: analysis section, placed after the overview
      // (KPI → member cards → comparison), same as node detail's
      // (health → tables → charts).
      renderCompareSection(g, state.compareCache);

      // Restore scroll position
      if (main) main.scrollTop = scrollTop;
    }

    function renderCompareSection(g, cachedData) {
      const section = ui.el("div", "section");
      ui.append(section, sectionTitle("节点对比", "同一指标跨节点叠加"));

      // Controls
      const controls = ui.el("div", "toolbar");
      const metricSel = document.createElement("select");
      metricSel.className = "chart-select";
      for (const m of COMPARE_METRICS) {
        const opt = document.createElement("option");
        opt.value = m.key;
        opt.textContent = m.label;
        if (m.key === state.compareMetric) opt.selected = true;
        metricSel.appendChild(opt);
      }
      metricSel.addEventListener("change", () => {
        state.compareMetric = metricSel.value;
        state.compareCache = null; // invalidate: different metric
        state.compareChart = null;
        refresh();
      });

      const durSel = document.createElement("select");
      durSel.className = "chart-select";
      for (const d of [{ v: "1h", l: "最近 1h" }, { v: "24h", l: "最近 24h" }, { v: "72h", l: "最近 3d" }]) {
        const opt = document.createElement("option");
        opt.value = d.v;
        opt.textContent = d.l;
        if (d.v === state.compareDuration) opt.selected = true;
        durSel.appendChild(opt);
      }
      durSel.addEventListener("change", () => {
        state.compareDuration = durSel.value;
        state.compareCache = null; // invalidate: different duration
        state.compareChart = null;
        refresh();
      });

      // Card filter dropdown: "全部" + unique card IDs from comparison data.
      const cardSel = document.createElement("select");
      cardSel.className = "chart-select";
      const allCardsOpt = document.createElement("option");
      allCardsOpt.value = "";
      allCardsOpt.textContent = "全部卡";
      if (!state.compareCardFilter) allCardsOpt.selected = true;
      cardSel.appendChild(allCardsOpt);
      if (cachedData && cachedData.series) {
        const cardIDs = new Set();
        for (const s of cachedData.series) {
          const colon = s.label.lastIndexOf(":");
          if (colon >= 0) cardIDs.add(s.label.slice(colon + 1));
        }
        for (const cid of [...cardIDs].sort((a, b) => parseInt(a) - parseInt(b))) {
          const opt = document.createElement("option");
          opt.value = cid;
          opt.textContent = `卡 ${cid}`;
          if (state.compareCardFilter === cid) opt.selected = true;
          cardSel.appendChild(opt);
        }
      }
      cardSel.addEventListener("change", () => {
        state.compareCardFilter = cardSel.value || null;
        // Remove the old comparison section before re-rendering to avoid
        // a duplicate (old section left in DOM + new one appended).
        if (state.compareSectionEl && state.compareSectionEl.isConnected) {
          state.compareSectionEl.remove();
        }
        renderCompareSection(g, state.compareCache);
        fetchCompareInBackground(g);
      });

      ui.append(controls, metricSel, durSel, cardSel);
      ui.append(section, controls);

      // Render chart from cached data synchronously, or show skeleton
      if (cachedData && cachedData.series && cachedData.series.length > 0) {
        state.compareChart = renderCompareChart(section, cachedData);
      } else if (cachedData) {
        ui.append(section, ui.empty("暂无对比数据"));
      } else {
        ui.append(section, ui.skeleton("chart"));
      }

      state.compareSectionEl = section;
      root.appendChild(section);
    }

    async function fetchCompareInBackground(g) {
      const metricDef = COMPARE_METRICS.find((m) => m.key === state.compareMetric);
      if (!metricDef) return;
      try {
        const data = await API.getJSON(
          `/api/v1/groups/${encodeURIComponent(name)}/compare?component=${metricDef.component}&metric=${metricDef.metric}&duration=${state.compareDuration}`);
        state.compareCache = data;
        // Update the chart in place if the section element is still in DOM
        if (state.compareSectionEl && state.compareSectionEl.isConnected) {
          if (state.compareChart) {
            // Apply the card filter before comparing counts and updating,
            // so the setData path stays consistent with the rendered chart.
            const filtered = state.compareCardFilter
              ? data.series.filter((s) => {
                  const colon = s.label.lastIndexOf(":");
                  return colon >= 0 && s.label.slice(colon + 1) === state.compareCardFilter;
                })
              : data.series;
            const uplotSeries = filtered.map((s) => ({
              label: s.label,
              points: s.points.map((p) => [p[0], p[1]]),
            }));
            if (uplotSeries.length === state.compareChart._seriesCount) {
              state.compareChart.setData(uplotSeries);
              return;
            }
          }
          // Series count changed → full re-render of the section
          render(g);
        }
      } catch (err) {
        // silent: keep cached data, try again on next tick
      }
    }

    function renderCompareChart(section, data) {
      const metricDef = COMPARE_METRICS.find((m) => m.key === state.compareMetric);
      const shell = ui.el("div", "chart-shell");
      ui.append(section, shell);
      // Apply card filter: null/"" = all, "2"/"5"... = that card only
      const filtered = state.compareCardFilter
        ? data.series.filter((s) => {
            const colon = s.label.lastIndexOf(":");
            return colon >= 0 && s.label.slice(colon + 1) === state.compareCardFilter;
          })
        : data.series;
      const uplotSeries = filtered.map((s) => ({
        label: s.label,
        points: s.points.map((p) => [p[0], p[1]]),
      }));
      if (!uplotSeries.length) return null;
      const spanSec = Math.max(...uplotSeries.flatMap((s) => s.points.map((p) => p[0]))) -
                      Math.min(...uplotSeries.flatMap((s) => s.points.map((p) => p[0])));
      const spanLabel = spanSec >= 3600 ? `约 ${Math.round(spanSec / 3600)} 小时` : `约 ${Math.round(spanSec / 60)} 分钟`;
      const ctrl = charts.renderChart(shell, {
        title: `${metricDef ? metricDef.label : ""} — 节点对比`,
        sub: `${uplotSeries.length} 条序列${state.compareCardFilter ? ` · 卡 ${state.compareCardFilter}` : ""}`,
        range: spanLabel,
        series: uplotSeries,
      });
      ctrl._seriesCount = uplotSeries.length;
      return ctrl;
    }

    root.appendChild(ui.skeleton());
    return { refresh };
  }

  function pageSettings() {
    const root = content();

    async function refresh() {
      let ov;
      try {
        ov = await API.getJSON("/api/v1/overview");
      } catch (err) {
        renderError(err);
        return;
      }
      ui.clear(root);
      ui.append(root, sectionTitle("设置", "系统配置"));
      const cfg = ov.config;
      ui.append(root, ui.dataTable({
        columns: [{ key: "k", label: "配置项" }, { key: "v", label: "值", render: (v) => ui.el("span", "mono", v) }],
        rows: [
          { k: "轮询周期", v: `${cfg.poll_interval_ms} ms` },
          { k: "拉取超时", v: `${cfg.poll_timeout_ms} ms` },
          { k: "离线判定窗口", v: `${cfg.offline_after_ms} ms` },
          { k: "并发上限", v: String(cfg.max_concurrency) },
          { k: "健康告警阈值", v: String(cfg.health_threshold) },
          { k: "数据目录", v: cfg.data_dir },
          { k: "节点数", v: String(cfg.node_count) },
        ],
      }));
    }

    root.appendChild(ui.skeleton());
    return { refresh };
  }
  /* Shared helpers ------------------------------------------------------------------ */

  function sectionTitle(title, sub) {
    const h = ui.el("div", "section-title");
    ui.append(h, ui.el("span", null, title));
    if (sub) ui.append(h, ui.el("span", "sub", sub));
    return h;
  }

  function gradeBadge(grade) {
    const cls = ui.gradeClass(grade);
    return ui.el("span", `badge ${cls || "off"}`, grade || "无数据");
  }

  // Friendly server type label for tables and panels.
  function serverTypeLabel(type) {
    switch (String(type || "").toLowerCase()) {
      case "npu": return "NPU 服务器";
      case "gpu": return "GPU 服务器";
      case "general": case "compute": case "cpu": return "通算服务器";
      default: return type ? `${type} 服务器` : "通算服务器";
    }
  }

  // Collector run-status badge; tooltips explain the expected empty state
  // and carry the last error for failures.
  function collectorStatusBadge(c) {
    const map = {
      ok: ["ok", "正常"],
      empty: ["off", "无数据"],
      error: ["crit", "采集失败"],
      disabled: ["off", "已禁用"],
    };
    const [cls, label] = map[c.status] || ["off", "未运行"];
    const badge = ui.el("span", `badge ${cls}`, label);
    if (c.status === "error") {
      badge.title = c.last_error || "最近一次采集返回错误";
    } else if (c.status === "empty") {
      badge.title = "无此硬件或指标被 feature-scope/优先级过滤";
    }
    return badge;
  }

  function labelsChips(labels) {
    const span = ui.el("span");
    const values = Object.values(labels || {});
    if (!values.length) return ui.el("span", "muted", "—");
    for (const v of values.slice(0, 3)) ui.append(span, ui.el("span", "tag", v));
    return span;
  }

  function webLink(url) {
    const a = ui.el("a", "web-link", "Web ↗");
    a.href = url;
    a.target = "_blank";
    a.rel = "noopener";
    return a;
  }

  function renderError(err) {
    const root = content();
    const banner = ui.banner(`数据拉取失败:${err.message}(将自动重试)`, true);
    if (root.firstChild && root.firstChild.classList && root.firstChild.classList.contains("banner")) {
      root.replaceChild(banner, root.firstChild);
    } else {
      root.insertBefore(banner, root.firstChild);
    }
  }

  return { start };
})();

app.start();
