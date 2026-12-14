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

// Server is the console HTTP layer: embedded UI + read-only JSON API. It
// reads FleetStore only; the single writer is the poller.
type Server struct {
	store  *FleetStore
	probe  Probe
	logger *slog.Logger
}

// NewServer builds the console server.
func NewServer(store *FleetStore, probe Probe, logger *slog.Logger) *Server {
	return &Server{store: store, probe: probe, logger: logger}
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

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
