package main

import (
	"log/slog"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/features/health"
	"github.com/Computing-Availability-Tools/CATMonitor/features/snapshot"
)

// FleetStore owns the node registry, group state, and both alert state
// machines. It is the only writer surface (called by the poller) and the
// only read surface (used by the HTTP layer): poller → UpdateNode/RecordFailure
// → alerter → events; CheckGroups → group alerter → events.
type FleetStore struct {
	cfg     *ConsoleConfig
	reg     *Registry
	events  *EventLog
	alerter *Alerter
	logger  *slog.Logger
	// nowFn lets tests inject a deterministic clock; nil = time.Now.
	nowFn func() time.Time
	// groupStates tracks the last alert state per group (edge-triggered).
	groupStates map[string]*groupAlertState
}

type groupAlertState struct {
	offline  bool // online count/ratio below threshold
	degraded bool // avg score below threshold
}

// NewFleetStore wires the registry, event log and alerter for the configured
// node set. emit receives every alert event (event log + webhook are wired
// by main).
func NewFleetStore(cfg *ConsoleConfig, events *EventLog, emit func(Event), logger *slog.Logger) *FleetStore {
	return &FleetStore{
		cfg:         cfg,
		reg:         NewRegistry(cfg.Nodes),
		events:      events,
		alerter:     NewAlerter(cfg.Alert.HealthThreshold, emit),
		logger:      logger,
		groupStates: map[string]*groupAlertState{},
	}
}

func (s *FleetStore) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// UpdateNode records a successful pull and evaluates both alert dimensions:
// connectivity (offline → online fires node_back_online) and health
// (crossing the threshold fires node_critical / node_recovered).
func (s *FleetStore) UpdateNode(name string, snap *snapshot.GlobalSnapshot) {
	now := s.now()
	s.reg.RecordSuccess(name, snap, now)
	v, ok := s.reg.Get(name)
	if !ok {
		return
	}
	if v.Status != StatusOnline {
		s.reg.SetStatus(name, StatusOnline)
		s.alerter.OnConnectivity(v, v.Status, StatusOnline, now)
	}
	// Health is evaluated on every successful sample; during offline periods
	// no samples arrive, and the recovery sample re-evaluates with fresh data.
	down := s.alerter.OnSample(v, v.HealthDown, snap, now)
	if down != v.HealthDown {
		s.reg.SetHealthDown(name, down)
	}
}

// RecordFailure records a failed pull and transitions the node offline once
// the fail limit or the offline_after window is exceeded — whichever comes
// first. The time-based condition only applies to nodes that succeeded once;
// never-seen nodes go offline via the fail limit.
func (s *FleetStore) RecordFailure(name string) {
	now := s.now()
	s.reg.RecordFailure(name, now)
	v, ok := s.reg.Get(name)
	if !ok || v.Status == StatusOffline {
		return
	}
	offline := v.FailCount >= failLimit ||
		(!v.LastSuccess.IsZero() && now.Sub(v.LastSuccess) > s.cfg.Poll.OfflineAfter)
	if offline {
		s.reg.SetStatus(name, StatusOffline)
		s.alerter.OnConnectivity(v, v.Status, StatusOffline, now)
	}
}

// NodeSummary is one card in GET /api/v1/overview.
type NodeSummary struct {
	Name        string            `json:"name"`
	Labels      map[string]string `json:"labels"`
	Status      string            `json:"status"`
	Score       *int              `json:"score"`
	Grade       string            `json:"grade"`
	ServerType  string            `json:"server_type"`
	LastSuccess *time.Time        `json:"last_success"`
	StalenessMS int64             `json:"staleness_ms"`
	// WebURL optionally links to the node's catmonitor-web dashboard.
	WebURL string `json:"web_url,omitempty"`
}

// FleetSummary aggregates the fleet KPIs for the overview header.
type FleetSummary struct {
	NodesTotal   int            `json:"nodes_total"`
	NodesOnline  int            `json:"nodes_online"`
	NodesOffline int            `json:"nodes_offline"`
	AvgScore     *float64       `json:"avg_score"`
	GradeCounts  map[string]int `json:"grade_counts"`
	RecentEvents int            `json:"recent_events"`
}

// ConsoleSummary echoes the effective configuration for the settings page.
type ConsoleSummary struct {
	PollIntervalMS  int    `json:"poll_interval_ms"`
	PollTimeoutMS   int    `json:"poll_timeout_ms"`
	OfflineAfterMS  int    `json:"offline_after_ms"`
	MaxConcurrency  int    `json:"max_concurrency"`
	HealthThreshold int    `json:"health_threshold"`
	DataDir         string `json:"data_dir"`
	NodeCount       int    `json:"node_count"`
}

// Overview is the GET /api/v1/overview payload.
type Overview struct {
	GeneratedAt time.Time      `json:"generated_at"`
	Config      ConsoleSummary `json:"config"`
	Fleet       FleetSummary   `json:"fleet"`
	Nodes       []NodeSummary  `json:"nodes"`
}

// Overview builds the fleet view. Staleness and freshness use the console
// clock exclusively (node clock skew only affects display timestamps).
func (s *FleetStore) Overview() Overview {
	now := s.now()
	views := s.reg.Views()

	sum := FleetSummary{
		NodesTotal:   len(views),
		GradeCounts:  map[string]int{"excellent": 0, "good": 0, "warning": 0, "critical": 0, "offline": 0},
		RecentEvents: s.events.Count(),
	}
	nodes := make([]NodeSummary, 0, len(views))
	var scoreSum int
	var scoreCount int
	for _, v := range views {
		if v.Status == StatusOnline {
			sum.NodesOnline++
		} else {
			// offline + unknown both count as not-online in the fleet KPI
			sum.NodesOffline++
			sum.GradeCounts["offline"]++
		}
		ns := NodeSummary{
			Name:   v.Name,
			Labels: v.Labels,
			Status: string(v.Status),
			WebURL: v.WebURL,
		}
		if v.Latest != nil {
			score := v.Latest.Health.Score
			ns.Score = &score
			ns.Grade = v.Latest.Health.Grade
			ns.ServerType = refineServerType(v.Latest.Health.ServerType, v.Latest.Health.Components)
			if v.Status == StatusOnline {
				sum.GradeCounts[gradeKey(v.Latest.Health.Grade)]++
			}
			scoreSum += score
			scoreCount++
		}
		if !v.LastSuccess.IsZero() {
			t := v.LastSuccess
			ns.LastSuccess = &t
			ns.StalenessMS = now.Sub(v.LastSuccess).Milliseconds()
		}
		nodes = append(nodes, ns)
	}
	if scoreCount > 0 {
		avg := float64(scoreSum) / float64(scoreCount)
		sum.AvgScore = &avg
	}

	return Overview{
		GeneratedAt: now,
		Config: ConsoleSummary{
			PollIntervalMS:  int(s.cfg.Poll.Interval / time.Millisecond),
			PollTimeoutMS:   int(s.cfg.Poll.Timeout / time.Millisecond),
			OfflineAfterMS:  int(s.cfg.Poll.OfflineAfter / time.Millisecond),
			MaxConcurrency:  s.cfg.Poll.MaxConcurrency,
			HealthThreshold: s.cfg.Alert.HealthThreshold,
			DataDir:         s.cfg.DataDir,
			NodeCount:       len(s.cfg.Nodes),
		},
		Fleet: sum,
		Nodes: nodes,
	}
}

// NodeDetailInfo is the state part of GET /api/v1/nodes/{name}.
type NodeDetailInfo struct {
	Name        string            `json:"name"`
	Addr        string            `json:"addr"`
	Labels      map[string]string `json:"labels"`
	Status      string            `json:"status"`
	LastSuccess *time.Time        `json:"last_success"`
	LastAttempt *time.Time        `json:"last_attempt"`
	FailCount   int               `json:"fail_count"`
	StalenessMS int64             `json:"staleness_ms"`
	// WebURL optionally links to the node's catmonitor-web dashboard.
	WebURL string `json:"web_url,omitempty"`
}

// NodeDetail is the GET /api/v1/nodes/{name} payload: node state plus the
// last known global snapshot (health/collectors/system specs).
type NodeDetail struct {
	Node     NodeDetailInfo           `json:"node"`
	Snapshot *snapshot.GlobalSnapshot `json:"snapshot"`
}

// NodeDetail builds the detail view; ok=false when the node is unknown.
func (s *FleetStore) NodeDetail(name string) (*NodeDetail, bool) {
	v, ok := s.reg.Get(name)
	if !ok {
		return nil, false
	}
	d := &NodeDetail{Node: NodeDetailInfo{
		Name:      v.Name,
		Addr:      v.Addr,
		Labels:    v.Labels,
		Status:    string(v.Status),
		FailCount: v.FailCount,
		WebURL:    v.WebURL,
	}, Snapshot: v.Latest}
	if !v.LastSuccess.IsZero() {
		t := v.LastSuccess
		d.Node.LastSuccess = &t
		d.Node.StalenessMS = s.now().Sub(v.LastSuccess).Milliseconds()
	}
	if !v.LastAttempt.IsZero() {
		t := v.LastAttempt
		d.Node.LastAttempt = &t
	}
	return d, true
}

// NodeStatus returns the live connectivity status of a node.
func (s *FleetStore) NodeStatus(name string) (NodeStatus, bool) {
	v, ok := s.reg.Get(name)
	return v.Status, ok
}

// Events returns the n most recent events, newest first.
func (s *FleetStore) Events(n int) []Event {
	return s.events.Recent(n)
}

// Ready reports whether at least one node has been pulled once.
func (s *FleetStore) Ready() bool {
	return s.reg.AnySuccess()
}

// gradeKey lowercases a health grade for the overview's grade_counts.
func gradeKey(grade string) string {
	switch grade {
	case "Excellent":
		return "excellent"
	case "Good":
		return "good"
	case "Warning":
		return "warning"
	case "Critical":
		return "critical"
	default:
		return "warning"
	}
}

// refineServerType maps the daemon's coarse "accelerated" classification to
// "npu"/"gpu" by checking which accelerator component the node actually has.
func refineServerType(serverType string, components map[string]health.ComponentScore) string {
	if serverType != "accelerated" || components == nil {
		return serverType
	}
	if _, ok := components["npu"]; ok {
		return "npu"
	}
	if _, ok := components["gpu"]; ok {
		return "gpu"
	}
	return serverType
}

// ---- Group aggregation -------------------------------------------------------

// GroupSummary is the aggregated KPI view of one business group.
type GroupSummary struct {
	Name          string        `json:"name"`
	Description   string        `json:"description,omitempty"`
	NodesTotal    int           `json:"nodes_total"`
	NodesOnline   int           `json:"nodes_online"`
	NodesOffline  int           `json:"nodes_offline"`
	AvgScore      *float64      `json:"avg_score"`
	CriticalCount int           `json:"critical_count"`
	MemberNodes   []NodeSummary `json:"member_nodes"`
}

// resolveGroupMembers returns the NodeViews belonging to one group, matching
// both the explicit node list and the label selector.
func (s *FleetStore) resolveGroupMembers(g GroupConfig) []NodeView {
	views := s.reg.Views()
	explicit := map[string]bool{}
	for _, n := range g.Nodes {
		explicit[n] = true
	}
	var out []NodeView
	for _, v := range views {
		if explicit[v.Name] {
			out = append(out, v)
			continue
		}
		matched := true
		for k, want := range g.Selector {
			if v.Labels[k] != want {
				matched = false
				break
			}
		}
		if matched && len(g.Selector) > 0 {
			out = append(out, v)
		}
	}
	return out
}

// buildGroupSummary computes aggregate KPIs for one group from member views.
func buildGroupSummary(g GroupConfig, views []NodeView, now time.Time) GroupSummary {
	sum := GroupSummary{
		Name:        g.Name,
		Description: g.Description,
		NodesTotal:  len(views),
	}
	var scoreSum int
	var scoreCount int
	for _, v := range views {
		if v.Status == StatusOnline {
			sum.NodesOnline++
		} else {
			sum.NodesOffline++
		}
		if v.Latest != nil {
			score := v.Latest.Health.Score
			scoreSum += score
			scoreCount++
			if score < 60 && v.Status == StatusOnline {
				sum.CriticalCount++
			}
		}
	}
	if scoreCount > 0 {
		avg := float64(scoreSum) / float64(scoreCount)
		sum.AvgScore = &avg
	}
	return sum
}

// Groups returns all configured groups with their aggregate KPIs.
func (s *FleetStore) Groups() []GroupSummary {
	if len(s.cfg.Groups) == 0 {
		return nil
	}
	now := s.now()
	out := make([]GroupSummary, 0, len(s.cfg.Groups))
	for _, g := range s.cfg.Groups {
		views := s.resolveGroupMembers(g)
		gs := buildGroupSummary(g, views, now)
		gs.MemberNodes = s.nodeSummaries(views, now)
		out = append(out, gs)
	}
	return out
}

// GroupDetail returns one group's aggregate + members; ok=false if unknown.
func (s *FleetStore) GroupDetail(name string) (*GroupSummary, bool) {
	for _, g := range s.cfg.Groups {
		if g.Name != name {
			continue
		}
		views := s.resolveGroupMembers(g)
		now := s.now()
		gs := buildGroupSummary(g, views, now)
		gs.MemberNodes = s.nodeSummaries(views, now)
		return &gs, true
	}
	return nil, false
}

// nodeSummaries converts NodeViews to the API NodeSummary shape.
func (s *FleetStore) nodeSummaries(views []NodeView, now time.Time) []NodeSummary {
	out := make([]NodeSummary, 0, len(views))
	for _, v := range views {
		ns := NodeSummary{
			Name:   v.Name,
			Labels: v.Labels,
			Status: string(v.Status),
			WebURL: v.WebURL,
		}
		if v.Latest != nil {
			score := v.Latest.Health.Score
			ns.Score = &score
			ns.Grade = v.Latest.Health.Grade
			ns.ServerType = refineServerType(v.Latest.Health.ServerType, v.Latest.Health.Components)
		}
		if !v.LastSuccess.IsZero() {
			t := v.LastSuccess
			ns.LastSuccess = &t
			ns.StalenessMS = now.Sub(v.LastSuccess).Milliseconds()
		}
		out = append(out, ns)
	}
	return out
}

// ---- Group alerting -----------------------------------------------------------

const (
	eventGroupOffline   = "group_offline"
	eventGroupDegraded  = "group_degraded"
	eventGroupRecovered = "group_recovered"
)

// CheckGroups evaluates group-level thresholds on a timer (called from main's
// group-check goroutine), firing edge-triggered events on state transitions.
func (s *FleetStore) CheckGroups() {
	now := s.now()
	for _, g := range s.cfg.Groups {
		views := s.resolveGroupMembers(g)
		gs := buildGroupSummary(g, views, now)
		prev := s.groupStates[g.Name]
		if prev == nil {
			prev = &groupAlertState{}
			s.groupStates[g.Name] = prev
		}

		// Evaluate offline condition (min_online or min_online_ratio).
		offline := false
		if g.Alert.MinOnline > 0 && gs.NodesOnline < g.Alert.MinOnline {
			offline = true
		}
		if g.Alert.MinOnlineRatio > 0 && gs.NodesTotal > 0 {
			if float64(gs.NodesOnline)/float64(gs.NodesTotal) < g.Alert.MinOnlineRatio {
				offline = true
			}
		}

		// Evaluate degraded condition (avg score below threshold).
		degraded := false
		if g.Alert.MinAvgScore > 0 && gs.AvgScore != nil && *gs.AvgScore < float64(g.Alert.MinAvgScore) {
			degraded = true
		}

		// Fire edge-triggered events.
		if offline != prev.offline {
			ev := Event{Node: g.Name, Labels: map[string]string{"type": "group"}, Time: now}
			if offline {
				ev.Type = eventGroupOffline
				ev.From, ev.To = "ok", "offline"
				ev.Score = gs.NodesOnline
			} else {
				ev.Type = eventGroupRecovered
				ev.From, ev.To = "offline", "ok"
				ev.Score = gs.NodesOnline
			}
			s.alerter.emit(ev)
			prev.offline = offline
		}
		if degraded != prev.degraded {
			ev := Event{Node: g.Name, Labels: map[string]string{"type": "group"}, Time: now}
			if degraded {
				ev.Type = eventGroupDegraded
				ev.From, ev.To = "ok", "degraded"
				if gs.AvgScore != nil {
					ev.Score = int(*gs.AvgScore)
				}
			} else {
				ev.Type = eventGroupRecovered
				ev.From, ev.To = "degraded", "ok"
				if gs.AvgScore != nil {
					ev.Score = int(*gs.AvgScore)
				}
			}
			s.alerter.emit(ev)
			prev.degraded = degraded
		}
	}
}

// AddNode registers a new node for monitoring (hot-reload from web config).
func (s *FleetStore) AddNode(nc NodeConfig) {
	s.reg.AddNode(nc)
}

// RemoveNode stops monitoring a node (hot-reload from web config).
func (s *FleetStore) RemoveNode(name string) {
	s.reg.RemoveNode(name)
}

// UpdateGroups replaces the group configuration (hot-reload from web config).
func (s *FleetStore) UpdateGroups(groups []GroupConfig) {
	s.cfg.Groups = groups
}

// UpdateNodeLabels replaces a node's labels (hot-reload from web config).
func (s *FleetStore) UpdateNodeLabels(name string, labels map[string]string) {
	s.reg.UpdateNodeLabels(name, labels)
}
