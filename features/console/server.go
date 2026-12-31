package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// pathPattern bounds {name}/{component} path segments the same way the node
// exporter does: plain lowercase identifiers, no traversal.
var pathPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// componentProxyTimeout bounds the on-demand passthrough of per-component
// snapshots for the node detail page.
const componentProxyTimeout = 5 * time.Second

// Server is the console HTTP layer: embedded UI + JSON API. It reads
// FleetStore only; writes go through ConfigManager which coordinates
// persistence + hot-reload of Registry/Poller.
type Server struct {
	store   *FleetStore
	probe   Probe
	config  *ConfigManager
	poller  *Poller
	auth    *AuthManager
	history *HistoryConfig
	ai      *AIHandler
	trend   *TrendTracker
	logger  *slog.Logger
}

// NewServer builds the console server.
func NewServer(store *FleetStore, probe Probe, cm *ConfigManager, poller *Poller, auth *AuthManager, histCfg *HistoryConfig, ai *AIHandler, trend *TrendTracker, logger *slog.Logger) *Server {
	return &Server{store: store, probe: probe, config: cm, poller: poller, auth: auth, history: histCfg, ai: ai, trend: trend, logger: logger}
}

// Routes wires the embedded static UI and the JSON API.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		s.logger.Error("static fs sub failed", "error", err)
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(sub))))
	mux.HandleFunc("GET /{$}", s.handleIndex)

	mux.HandleFunc("GET /api/v1/overview", s.handleOverview)
	mux.HandleFunc("GET /api/v1/nodes/{name}", s.handleNode)
	mux.HandleFunc("GET /api/v1/nodes/{name}/components/{component}", s.handleComponent)
	mux.HandleFunc("GET /api/v1/events", s.handleEvents)
	mux.HandleFunc("GET /api/v1/groups", s.handleGroups)
	mux.HandleFunc("GET /api/v1/groups/{name}", s.handleGroupDetail)

	// Config management (write APIs — auth required when enabled)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/v1/auth/status", s.handleAuthStatus)
	mux.HandleFunc("GET /api/v1/config", s.handleGetConfig)
	s.wrapWrite(mux, "POST /api/v1/nodes", s.handleAddNode)
	s.wrapWrite(mux, "DELETE /api/v1/nodes/{name}", s.handleRemoveNode)
	s.wrapWrite(mux, "PATCH /api/v1/nodes/{name}/labels", s.handleUpdateNodeLabels)
	s.wrapWrite(mux, "POST /api/v1/groups", s.handleAddGroup)
	s.wrapWrite(mux, "DELETE /api/v1/groups/{name}", s.handleRemoveGroup)

	// History (read-only)
	mux.HandleFunc("GET /api/v1/nodes/{name}/history", s.handleNodeHistory)
	mux.HandleFunc("GET /api/v1/history/stats", s.handleHistoryStats)
	mux.HandleFunc("GET /api/v1/groups/{name}/compare", s.handleGroupCompare)

	// AI (chat, MCP)
	mux.HandleFunc("POST /api/v1/ai/chat", s.ai.HandleChat)
	mux.HandleFunc("POST /mcp", s.ai.HandleMCP)

	mux.HandleFunc("GET /-/healthy", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /-/ready", func(w http.ResponseWriter, r *http.Request) {
		if s.store.Ready() {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	return mux
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	data, err := staticFiles.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "index not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.store.Overview())
}

func (s *Server) handleNode(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !pathPattern.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid node name"})
		return
	}
	detail, ok := s.store.NodeDetail(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown node"})
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// handleComponent proxies a node's per-component snapshot on demand (the
// node detail page fetches it when its tab is selected). Offline nodes
// answer 503; unreachable nodes 502 — the UI keeps showing the last known
// global snapshot either way.
func (s *Server) handleComponent(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	component := r.PathValue("component")
	if !pathPattern.MatchString(name) || !pathPattern.MatchString(component) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid path segment"})
		return
	}
	detail, ok := s.store.NodeDetail(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown node"})
		return
	}
	if detail.Node.Status != string(StatusOnline) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node offline"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), componentProxyTimeout)
	defer cancel()
	comp, err := s.probe.FetchComp(ctx, detail.Node.Addr, component)
	if err != nil {
		// A 404 from the node means no snapshot file exists for this
		// component: typically no such hardware, the collector is disabled,
		// or every metric was filtered out — an expected empty state, not a
		// fetch failure.
		var se *httpStatusError
		if errors.As(err, &se) && se.status == http.StatusNotFound {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no component data"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "node fetch failed"})
		return
	}
	// Replace the daemon's history (ring buffers from TrackedSeries) with
	// console's own TrendTracker data. This makes console completely
	// independent of the daemon's tracked-series definitions — web's
	// series are never modified. The response includes trend_interval_ms
	// (the history recorder's cadence) so the frontend can compute correct
	// timestamps (the daemon's intervals_ms reflects its own collection
	// cycle, not the trend data's actual granularity).
	if s.trend != nil {
		newHistory := buildHistoryFromTrends(component, s.trend.Query(name, component))
		trendIntervalMs := 30000
		if s.history != nil && s.history.Interval > 0 {
			trendIntervalMs = int(s.history.Interval / time.Millisecond)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"component":         comp.Component,
			"timestamp":         comp.Timestamp,
			"metrics":           comp.Metrics,
			"history":           newHistory,
			"trend_interval_ms": trendIntervalMs,
		})
		return
	}
	writeJSON(w, http.StatusOK, comp)
}

// knownSeries is the set of series keys the frontend's SERIES_META defines.
// buildHistoryFromTrends only produces history entries for these keys —
// raw per-core / auxiliary metrics are skipped (the daemon's original
// TrackedSeries was equally selective).
var knownSeries = map[string]bool{
	"cpu_usage": true, "cpu_load_average": true, "cpu_temperature": true, "cpu_avg_freq": true,
	"memory_usage": true, "memory_swap_usage": true, "memory_swap_in": true, "memory_fragmentation": true,
	"disk_iops": true, "disk_throughput": true, "disk_read_latency": true, "disk_write_latency": true,
	"gpu_utilization": true, "gpu_memory_usage": true, "gpu_temperature": true,
	"npu_utilization": true, "npu_temperature": true, "npu_memory_usage": true, "npu_power_draw": true,
	"network_throughput": true, "network_packet_count": true, "network_error_packets": true, "network_dropped_packets": true,
	"chassis_inlet_temp": true, "chassis_outlet_temp": true, "chassis_power": true, "chassis_fan_speed": true,
}

// buildHistoryFromTrends converts TrendTracker series (key: "metric:device")
// into CompSnapshot's history format (key: "prefix_metric@card.chip" → []float64),
// so the frontend's existing historyToSeries pipeline works unchanged.
// Only known series are produced; per-core numeric suffixes are skipped
// (CPU per-core data would produce 128 lines in the "all" view).
func buildHistoryFromTrends(component string, trends []TrendSeries) map[string][]float64 {
	history := make(map[string][]float64)
	for _, ts := range trends {
		parts := strings.SplitN(ts.Key, ":", 2)
		metricName := parts[0]
		var device string
		if len(parts) > 1 {
			device = parts[1]
		}

		seriesKey := component + "_" + metricName

		// Special mapping for network error/dropped packets.
		if component == "network" && metricName == "error_count" {
			if strings.Contains(device, "err") {
				seriesKey = "network_error_packets"
			} else if strings.Contains(device, "drop") {
				seriesKey = "network_dropped_packets"
			}
		}

		// Skip unknown series (not in the frontend's SERIES_META).
		if !knownSeries[seriesKey] {
			continue
		}

		// Skip per-core CPU entries ("usage:0" → "usage:127"): they would
		// produce 128 lines. Keep only the aggregate (device="total" or "").
		// NPU card/chip ("2/0") and disk/network device names are kept.
		var suffix string
		if device != "" && device != "total" {
			// Pure numeric suffixes without "/" are per-core CPU — skip.
			if component == "cpu" && !strings.Contains(device, "/") {
				continue
			}
			suffix = strings.ReplaceAll(device, "/", ".")
		}

		key := seriesKey
		if suffix != "" {
			key = seriesKey + "@" + suffix
		}

		if len(ts.Points) == 0 {
			continue
		}
		values := make([]float64, len(ts.Points))
		for i, p := range ts.Points {
			values[i] = p.V
		}
		history[key] = values
	}
	return history
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	n := 100
	if raw := r.URL.Query().Get("n"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			n = parsed
		}
	}
	if n < 1 {
		n = 1
	}
	if n > eventRingCap {
		n = eventRingCap
	}
	events := s.store.Events(n)
	if events == nil {
		events = []Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleGroups(w http.ResponseWriter, r *http.Request) {
	groups := s.store.Groups()
	if groups == nil {
		groups = []GroupSummary{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

func (s *Server) handleGroupDetail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !pathPattern.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid group name"})
		return
	}
	g, ok := s.store.GroupDetail(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown group"})
		return
	}
	writeJSON(w, http.StatusOK, g)
}

// wrapWrite registers a write API handler behind auth (when enabled).
// A nil AuthManager or empty password = auth disabled.
func (s *Server) wrapWrite(mux *http.ServeMux, pattern string, handler http.HandlerFunc) {
	if s.auth != nil && s.auth.Enabled() {
		mux.HandleFunc(pattern, s.auth.RequireAuth(handler))
	} else {
		mux.HandleFunc(pattern, handler)
	}
}

// ---- Auth handlers -----------------------------------------------------------

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if !s.auth.Login(w, req.Username, req.Password) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "用户名或密码错误"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "username": req.Username})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.auth.Logout(w)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       s.auth.Enabled(),
		"authenticated": s.auth.Authenticated(r),
		"username":      s.auth.username,
	})
}

// ---- History handlers ---------------------------------------------------------

func (s *Server) handleNodeHistory(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !pathPattern.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid node name"})
		return
	}
	q := HistoryQuery{
		Node:      name,
		Component: r.URL.Query().Get("component"),
		Metric:    r.URL.Query().Get("metric"),
	}
	if dur := r.URL.Query().Get("duration"); dur != "" {
		if d, err := time.ParseDuration(dur); err == nil {
			q.Duration = d
		}
	} else {
		q.Duration = time.Hour // default: last 1h
	}
	dir := ""
	if s.history != nil {
		dir = s.history.Dir
	}
	series := QueryHistory(dir, q)
	if series == nil {
		series = []HistorySeries{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"series": series})
}

func (s *Server) handleHistoryStats(w http.ResponseWriter, r *http.Request) {
	dir := ""
	if s.history != nil {
		dir = s.history.Dir
	}
	writeJSON(w, http.StatusOK, HistoryStats(dir))
}

// handleGroupCompare returns overlay time series for all member nodes'
// cards, filtered by the group's card config. Uses history data.
func (s *Server) handleGroupCompare(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !pathPattern.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid group name"})
		return
	}
	g, ok := s.store.GroupDetail(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown group"})
		return
	}
	// Find the group config for card filter
	var groupCfg GroupConfig
	for _, gc := range s.config.Config().Groups {
		if gc.Name == name {
			groupCfg = gc
			break
		}
	}

	component := r.URL.Query().Get("component")
	metric := r.URL.Query().Get("metric")
	duration := time.Hour
	if d := r.URL.Query().Get("duration"); d != "" {
		if parsed, err := time.ParseDuration(d); err == nil {
			duration = parsed
		}
	}
	if component == "" || metric == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "component and metric are required"})
		return
	}

	dir := ""
	if s.history != nil {
		dir = s.history.Dir
	}

	// Card filter: per-node card assignment (NodeCards) or all cards.
	// nodeCards maps node name → set of allowed card identifiers ("2/0" etc).
	nodeCards := map[string]map[string]bool{}
	for nodeName, cardIDs := range groupCfg.NodeCards {
		set := map[string]bool{}
		for _, cid := range cardIDs {
			set[cid] = true
		}
		nodeCards[nodeName] = set
	}

	// Query history for each member node
	var series []map[string]any
	for _, member := range g.MemberNodes {
		q := HistoryQuery{
			Node:      member.Name,
			Component: component,
			Metric:    metric,
			Duration:  duration,
		}
		result := QueryHistory(dir, q)
		for _, s := range result {
			// Parse card ID from the metric key: "temperature:2/0" → "2/0",
			// "temperature:2" → "2", no card → "".
			cardID := ""
			if idx := findSub(s.Key, ":"); idx >= 0 {
				cardID = s.Key[idx+1:]
			}
			// Apply per-node card filter if configured
			if len(nodeCards) > 0 {
				if allowed, ok := nodeCards[member.Name]; ok && cardID != "" && !allowed[cardID] {
					continue
				}
			}
			label := member.Name
			if cardID != "" {
				label = member.Name + ":" + cardID
			}
			// Convert points to [ts, val] pairs
			points := make([][]float64, len(s.Points))
			for i, p := range s.Points {
				points[i] = []float64{float64(p.Timestamp), p.Value}
			}
			series = append(series, map[string]any{
				"label":  label,
				"points": points,
			})
		}
	}

	// Build summary (per-node current values)
	type nodeSummary struct {
		Node       string  `json:"node"`
		CardsShown int     `json:"cards_shown"`
		Median     float64 `json:"median"`
		Score      int     `json:"score"`
	}
	var summary []nodeSummary
	for _, member := range g.MemberNodes {
		ns := nodeSummary{Node: member.Name, Score: 0}
		if member.Score != nil {
			ns.Score = *member.Score
		}
		// Count series for this node and compute median
		var values []float64
		for _, s := range series {
			if len(s["label"].(string)) > len(member.Name) && s["label"].(string)[:len(member.Name)] == member.Name {
				ns.CardsShown++
				if pts, ok := s["points"].([][]float64); ok && len(pts) > 0 {
					values = append(values, pts[len(pts)-1][1])
				}
			}
		}
		if len(values) > 0 {
			sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
			ns.Median = values[len(values)/2]
		}
		summary = append(summary, ns)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"metric":  metric,
		"series":  series,
		"summary": summary,
	})
}

// indexOf returns the first occurrence of sub in s, or -1.
// (Renamed from server.go's original to avoid conflict with store_test.go.)
func findSub(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.config.Config()
	writeJSON(w, http.StatusOK, map[string]any{
		"nodes":  cfg.Nodes,
		"groups": cfg.Groups,
		"poll":   cfg.Poll,
		"alert":  cfg.Alert,
	})
}

func (s *Server) handleAddNode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string            `json:"name"`
		Addr   string            `json:"addr"`
		Labels map[string]string `json:"labels"`
		WebURL string            `json:"web_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	nc := NodeConfig{Name: req.Name, Addr: req.Addr, Labels: req.Labels, WebURL: req.WebURL}
	if err := s.config.AddNode(nc); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// Hot-reload: register in FleetStore + start polling.
	s.store.AddNode(nc)
	s.poller.AddNode(nc.Name, nc.Addr, nc.Interval)
	s.logger.Info("node added via web", "name", nc.Name, "addr", nc.Addr)
	writeJSON(w, http.StatusCreated, map[string]string{"status": "created", "name": nc.Name})
}

func (s *Server) handleRemoveNode(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !pathPattern.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid node name"})
		return
	}
	if err := s.config.RemoveNode(name); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	s.poller.RemoveNode(name)
	s.store.RemoveNode(name)
	s.logger.Info("node removed via web", "name", name)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "name": name})
}

func (s *Server) handleUpdateNodeLabels(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !pathPattern.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid node name"})
		return
	}
	var req struct {
		Labels map[string]string `json:"labels"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := s.config.UpdateNodeLabels(name, req.Labels); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	s.store.UpdateNodeLabels(name, req.Labels)
	s.logger.Info("node labels updated via web", "name", name, "labels", req.Labels)
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated", "name": name})
}

func (s *Server) handleAddGroup(w http.ResponseWriter, r *http.Request) {
	var gc GroupConfig
	if err := json.NewDecoder(r.Body).Decode(&gc); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	cfg := s.config.Config()
	for _, g := range cfg.Groups {
		if g.Name == gc.Name {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "group already exists"})
			return
		}
	}
	groups := append(append([]GroupConfig(nil), cfg.Groups...), gc)
	if err := s.config.UpdateGroups(groups); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.store.UpdateGroups(groups)
	s.logger.Info("group added via web", "name", gc.Name)
	writeJSON(w, http.StatusCreated, map[string]string{"status": "created", "name": gc.Name})
}

func (s *Server) handleRemoveGroup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !pathPattern.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid group name"})
		return
	}
	cfg := s.config.Config()
	var groups []GroupConfig
	for _, g := range cfg.Groups {
		if g.Name != name {
			groups = append(groups, g)
		}
	}
	if len(groups) == len(cfg.Groups) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "group not found"})
		return
	}
	if err := s.config.UpdateGroups(groups); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.store.UpdateGroups(groups)
	s.logger.Info("group removed via web", "name", name)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "name": name})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
