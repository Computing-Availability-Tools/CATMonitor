package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

// pathPattern bounds {name}/{component} path segments the same way the node
// exporter does: plain lowercase identifiers, no traversal.
var pathPattern = regexp.MustCompile(`^[a-z0-9_-]+$`)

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
	logger  *slog.Logger
}

// NewServer builds the console server.
func NewServer(store *FleetStore, probe Probe, cm *ConfigManager, poller *Poller, auth *AuthManager, histCfg *HistoryConfig, logger *slog.Logger) *Server {
	return &Server{store: store, probe: probe, config: cm, poller: poller, auth: auth, history: histCfg, logger: logger}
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
	s.wrapWrite(mux, "POST /api/v1/groups", s.handleAddGroup)
	s.wrapWrite(mux, "DELETE /api/v1/groups/{name}", s.handleRemoveGroup)

	// History (read-only)
	mux.HandleFunc("GET /api/v1/nodes/{name}/history", s.handleNodeHistory)
	mux.HandleFunc("GET /api/v1/history/stats", s.handleHistoryStats)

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
	writeJSON(w, http.StatusOK, comp)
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
