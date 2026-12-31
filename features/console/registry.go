package main

import (
	"sort"
	"sync"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/features/snapshot"
)

// NodeStatus is the connectivity dimension of a node's alert state machine.
type NodeStatus string

const (
	StatusUnknown NodeStatus = "unknown"
	StatusOnline  NodeStatus = "online"
	StatusOffline NodeStatus = "offline"
)

// NodeState is the mutable per-node state; every field below Config is
// guarded by Registry.mu. Latest is replaced (never mutated) by the poller,
// so sharing the pointer with readers is safe.
type NodeState struct {
	Config NodeConfig

	Status      NodeStatus
	LastSuccess time.Time
	LastAttempt time.Time
	FailCount   int
	Latest      *snapshot.GlobalSnapshot
	Score       []float64
	HealthDown  bool
}

// NodeView is a read-only copy of a node's state for the poller, alerter and
// HTTP layer.
type NodeView struct {
	Name        string
	Addr        string
	Labels      map[string]string
	Interval    time.Duration
	WebURL      string
	Status      NodeStatus
	LastSuccess time.Time
	LastAttempt time.Time
	FailCount   int
	Latest      *snapshot.GlobalSnapshot
	Score       []float64
	HealthDown  bool
}

// Registry holds the managed-node states. The node set is fixed by config in
// the MVP; dynamic registration is a Phase 2 seam on this type.
type Registry struct {
	mu    sync.RWMutex
	nodes map[string]*NodeState
}

// NewRegistry builds the initial state (status unknown) for every configured
// node.
func NewRegistry(nodes []NodeConfig) *Registry {
	r := &Registry{nodes: make(map[string]*NodeState, len(nodes))}
	for _, n := range nodes {
		if n.Labels == nil {
			n.Labels = map[string]string{}
		}
		r.nodes[n.Name] = &NodeState{Config: n, Status: StatusUnknown}
	}
	return r
}

// Get returns a copy of one node's state.
func (r *Registry) Get(name string) (NodeView, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	st, ok := r.nodes[name]
	if !ok {
		return NodeView{}, false
	}
	return st.view(), true
}

// Views returns copies of all node states sorted by name (stable API output).
func (r *Registry) Views() []NodeView {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]NodeView, 0, len(r.nodes))
	for _, st := range r.nodes {
		out = append(out, st.view())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// RecordSuccess stores a freshly pulled snapshot and resets the failure
// counter; it does not change Status (the caller evaluates transitions).
func (r *Registry) RecordSuccess(name string, snap *snapshot.GlobalSnapshot, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.nodes[name]
	if !ok {
		return
	}
	st.LastSuccess = now
	st.LastAttempt = now
	st.FailCount = 0
	st.Latest = snap
	if snap != nil {
		st.Score = append(st.Score, float64(snap.Health.Score))
		if len(st.Score) > scoreHistoryCap {
			st.Score = st.Score[len(st.Score)-scoreHistoryCap:]
		}
	}
}

// RecordFailure bumps the failure counter of the last attempt.
func (r *Registry) RecordFailure(name string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st, ok := r.nodes[name]; ok {
		st.LastAttempt = now
		st.FailCount++
	}
}

// SetStatus transitions the connectivity dimension.
func (r *Registry) SetStatus(name string, status NodeStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st, ok := r.nodes[name]; ok {
		st.Status = status
	}
}

// SetHealthDown persists the health dimension of the alert state machine.
func (r *Registry) SetHealthDown(name string, down bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st, ok := r.nodes[name]; ok {
		st.HealthDown = down
	}
}

// AddNode registers a new node state (for dynamic node management).
func (r *Registry) AddNode(cfg NodeConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.nodes[cfg.Name]; exists {
		return // already registered
	}
	if cfg.Labels == nil {
		cfg.Labels = map[string]string{}
	}
	r.nodes[cfg.Name] = &NodeState{Config: cfg, Status: StatusUnknown}
}

// RemoveNode deletes a node state.
func (r *Registry) RemoveNode(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.nodes, name)
}

// UpdateNodeLabels replaces a node's labels in memory (hot update from web).
func (r *Registry) UpdateNodeLabels(name string, labels map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n, ok := r.nodes[name]; ok {
		if labels == nil {
			labels = map[string]string{}
		}
		n.Config.Labels = labels
	}
}

// AnySuccess reports whether at least one node has been pulled successfully
// once (console readiness).
func (r *Registry) AnySuccess() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, st := range r.nodes {
		if st.Latest != nil {
			return true
		}
	}
	return false
}

func (st *NodeState) view() NodeView {
	score := make([]float64, len(st.Score))
	copy(score, st.Score)
	labels := make(map[string]string, len(st.Config.Labels))
	for k, v := range st.Config.Labels {
		labels[k] = v
	}
	return NodeView{
		Name:        st.Config.Name,
		Addr:        st.Config.Addr,
		Labels:      labels,
		Interval:    st.Config.Interval,
		WebURL:      st.Config.WebURL,
		Status:      st.Status,
		LastSuccess: st.LastSuccess,
		LastAttempt: st.LastAttempt,
		FailCount:   st.FailCount,
		Latest:      st.Latest,
		Score:       score,
		HealthDown:  st.HealthDown,
	}
}
