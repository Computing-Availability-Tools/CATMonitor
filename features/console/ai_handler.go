package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
)

// AIHandler wires the LLM client into the console's REST API and event
// pipeline. It provides: ① NL query (POST /api/v1/ai/chat), ② event
// summarization (async, attached to events as they fire).
type AIHandler struct {
	llm    *LLMClient
	store  *FleetStore
	logger *slog.Logger
	// summaryMu serializes event summary generation.
	summaryMu sync.Mutex
}

// NewAIHandler builds the handler; all endpoints return 503 when the
// LLM is not configured.
func NewAIHandler(llm *LLMClient, store *FleetStore, logger *slog.Logger) *AIHandler {
	return &AIHandler{llm: llm, store: store, logger: logger}
}

// ---- ① NL Query (POST /api/v1/ai/chat) -------------------------------------

// handleAIChat takes the user's natural-language question, gathers fleet
// context, and asks the LLM to answer.
func (h *AIHandler) HandleChat(w http.ResponseWriter, r *http.Request) {
	if h.llm == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "AI 未启用(console.yaml ai 段)"})
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Message == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "message is required"})
		return
	}

	// Build fleet context for the LLM.
	context := h.buildFleetContext()
	system := "你是服务器监控助手。根据提供的服务器数据回答用户问题。" +
		"回答要简洁、准确、使用中文。如果数据中没有答案,直接说明。"

	messages := []ChatMessage{
		{Role: "system", Content: system},
		{Role: "user", Content: "服务器数据:\n" + context + "\n\n用户问题: " + req.Message},
	}
	reply, err := h.llm.Chat(messages)
	if err != nil {
		h.logger.Warn("AI chat failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("AI 调用失败: %v", err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"reply": reply})
}

// buildFleetContext assembles a text summary of the fleet state for the LLM.
func (h *AIHandler) buildFleetContext() string {
	var sb strings.Builder
	ov := h.store.Overview()

	// Fleet overview
	sb.WriteString(fmt.Sprintf("== 服务器总览 ==\n节点总数: %d, 在线: %d, 离线: %d\n",
		ov.Fleet.NodesTotal, ov.Fleet.NodesOnline, ov.Fleet.NodesOffline))
	if ov.Fleet.AvgScore != nil {
		sb.WriteString(fmt.Sprintf("平均健康分: %.0f\n", *ov.Fleet.AvgScore))
	}
	sb.WriteString(fmt.Sprintf("健康分布: Excellent=%d, Good=%d, Warning=%d, Critical=%d\n\n",
		ov.Fleet.GradeCounts["excellent"], ov.Fleet.GradeCounts["good"],
		ov.Fleet.GradeCounts["warning"], ov.Fleet.GradeCounts["critical"]))

	// Per-node summary
	sb.WriteString("== 节点详情 ==\n")
	for _, n := range ov.Nodes {
		score := "无数据"
		if n.Score != nil {
			score = fmt.Sprintf("%d", *n.Score)
		}
		sb.WriteString(fmt.Sprintf("%s: %s, 健康分=%s, 等级=%s, 类型=%s\n",
			n.Name, n.Status, score, n.Grade, n.ServerType))
		// Pull component scores from the node detail (small map, worth it).
		if d, ok := h.store.NodeDetail(n.Name); ok && d.Snapshot != nil {
			var comps []string
			for comp, cs := range d.Snapshot.Health.Components {
				comps = append(comps, fmt.Sprintf("%s=%d/%d", comp, cs.Score, cs.Max))
			}
			if len(comps) > 0 {
				sb.WriteString("  部件: " + strings.Join(comps, ", ") + "\n")
			}
		}
	}

	// Recent events
	events := h.store.Events(10)
	if len(events) > 0 {
		sb.WriteString("\n== 最近事件 ==\n")
		for _, ev := range events {
			sb.WriteString(fmt.Sprintf("%s: %s %s→%s (分数=%d)\n",
				ev.Time.Format("15:04:05"), ev.Type, ev.From, ev.To, ev.Score))
		}
	}

	// Groups
	groups := h.store.Groups()
	if len(groups) > 0 {
		sb.WriteString("\n== 业务分组 ==\n")
		for _, g := range groups {
			sb.WriteString(fmt.Sprintf("%s: %d/%d 在线", g.Name, g.NodesOnline, g.NodesTotal))
			if g.AvgScore != nil {
				sb.WriteString(fmt.Sprintf(", 平均分=%.0f", *g.AvgScore))
			}
			sb.WriteString("\n")
		}
	}

	return sb.String()
}

// ---- ② Event Summarizer (async, attached to events) --------------------------

// SummarizeEvent generates an AI summary for a fired event and appends it
// to the event's AISummary field. Called asynchronously (goroutine) from
// the event pipeline so it never blocks alert delivery.
func (h *AIHandler) SummarizeEvent(ev Event, nodeContext string) {
	if h.llm == nil {
		return
	}
	go func() {
		h.summaryMu.Lock()
		defer h.summaryMu.Unlock()

		system := "你是服务器运维专家。根据事件和指标上下文,分析事件的可能原因并给出建议操作。" +
			"回答控制在 3 句话以内,使用中文,直接给结论。"
		user := fmt.Sprintf("事件: %s (%s→%s)\n节点: %s\n时间: %s\n\n指标上下文:\n%s",
			ev.Type, ev.From, ev.To, ev.Node, ev.Time.Format("2006-01-02 15:04:05"), nodeContext)

		summary, err := h.llm.Summarize(system, user)
		if err != nil {
			h.logger.Warn("AI event summary failed", "event", ev.Type, "node", ev.Node, "error", err)
			return
		}
		h.logger.Info("AI event summary generated", "event", ev.Type, "node", ev.Node, "summary", summary)
		// TODO: attach to the event in the ring buffer for UI display.
		// For now the summary goes to the log; UI integration follows.
	}()
}

// ---- ③ MCP Server (JSON-RPC over HTTP POST) ---------------------------------

// MCPTool describes one tool exposed via the MCP endpoint.
type MCPTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// mcpTools lists the console's queryable surfaces as MCP tools.
var mcpTools = []MCPTool{
	{Name: "get_fleet_overview", Description: "获取服务器总览:节点数/在线数/平均健康分/等级分布"},
	{Name: "get_node_health", Description: "获取指定节点的健康分和部件得分,参数: node(节点名)"},
	{Name: "get_events", Description: "获取最近的告警事件列表"},
	{Name: "get_groups", Description: "获取业务分组状态"},
}

// HandleMCP handles JSON-RPC 2.0 requests (tools/list, tools/call).
func (h *AIHandler) HandleMCP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON-RPC"})
		return
	}

	switch req.Method {
	case "initialize":
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]string{"name": "catmonitor-console", "version": "1.0"},
			},
		})

	case "tools/list":
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{
				"tools": mcpTools,
			},
		})

	case "tools/call":
		result := h.callMCPTool(req.Params.Name, req.Params.Arguments)
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{
				"content": []map[string]string{
					{"type": "text", "text": result},
				},
			},
		})

	default:
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"error": map[string]any{"code": -32601, "message": "method not found: " + req.Method},
		})
	}
}

// callMCPTool executes one tool by querying FleetStore.
func (h *AIHandler) callMCPTool(name string, args json.RawMessage) string {
	switch name {
	case "get_fleet_overview":
		ov := h.store.Overview()
		data, _ := json.MarshalIndent(ov, "", "  ")
		return string(data)

	case "get_node_health":
		var a struct {
			Node string `json:"node"`
		}
		json.Unmarshal(args, &a)
		if a.Node == "" {
			return "error: node parameter is required"
		}
		d, ok := h.store.NodeDetail(a.Node)
		if !ok {
			return fmt.Sprintf("error: unknown node %q", a.Node)
		}
		data, _ := json.MarshalIndent(d, "", "  ")
		return string(data)

	case "get_events":
		events := h.store.Events(50)
		data, _ := json.MarshalIndent(events, "", "  ")
		return string(data)

	case "get_groups":
		groups := h.store.Groups()
		data, _ := json.MarshalIndent(groups, "", "  ")
		return string(data)

	default:
		return fmt.Sprintf("error: unknown tool %q", name)
	}
}
