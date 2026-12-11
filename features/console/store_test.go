package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/features/health"
	"github.com/Computing-Availability-Tools/CATMonitor/features/snapshot"
)

// fixtureSnapshot builds a GlobalSnapshot the way the daemon's GlobalWriter
// would, with a health score and optional per-component deductions given as
// (rule, penalty) pairs.
func fixtureSnapshot(score int, deductions map[string][][2]any) *snapshot.GlobalSnapshot {
	comps := map[string]health.ComponentScore{}
	for comp, ds := range deductions {
		cs := health.ComponentScore{Score: score, Max: 100}
		for _, d := range ds {
			cs.Deductions = append(cs.Deductions, health.Deduction{Rule: d[0].(string), Penalty: d[1].(float64)})
		}
		comps[comp] = cs
	}
	return &snapshot.GlobalSnapshot{
		SessionID: "test-session",
		Timestamp: time.Now(),
		Health: health.HealthScore{
			Score:      score,
			Grade:      fixtureGrade(score),
			ServerType: "cpu_only",
			Components: comps,
		},
		Collectors: []snapshot.CollectorInfo{{Name: "cpu", Component: "cpu", Priority: "High", Interval: "3s", Enabled: true}},
	}
}

func fixtureGrade(score int) string {
	switch {
	case score >= 90:
		return "Excellent"
	case score >= 75:
		return "Good"
	case score >= 60:
		return "Warning"
	default:
		return "Critical"
	}
}

// newTestStore builds a FleetStore with two nodes and a captured event list.
func newTestStore(t *testing.T, threshold int) (*FleetStore, *[]Event) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Alert.HealthThreshold = threshold
	cfg.Nodes = []NodeConfig{
		{Name: "node-a", Addr: "127.0.0.1:19320", Labels: map[string]string{"cluster": "train"}},
		{Name: "node-b", Addr: "127.0.0.1:19321"},
	}
	events := NewEventLog(filepath.Join(t.TempDir(), "events.jsonl"), 100, discardLogger())
	captured := &[]Event{}
	store := NewFleetStore(&cfg, events, func(ev Event) {
		*captured = append(*captured, ev)
		events.Append(ev)
	}, discardLogger())
	return store, captured
}

// Successful pulls bring a node online silently (initial discovery) and fill
// the score history ring.
func TestStoreOnlineAndScoreRing(t *testing.T) {
	store, events := newTestStore(t, 60)
	store.UpdateNode("node-a", fixtureSnapshot(92, nil))
	store.UpdateNode("node-a", fixtureSnapshot(90, nil))

	v, ok := store.reg.Get("node-a")
	if !ok || v.Status != StatusOnline {
		t.Fatalf("status = %v ok=%v, want online", v.Status, ok)
	}
	if len(v.Score) != 2 {
		t.Errorf("score ring = %v, want 2 points", v.Score)
	}
	if v.Latest.Health.Score != 90 {
		t.Errorf("Latest score = %d, want 90", v.Latest.Health.Score)
	}
	if len(*events) != 0 {
		t.Errorf("initial online fired %d events, want 0", len(*events))
	}
	if !store.Ready() {
		t.Error("Ready() must be true after one successful pull")
	}
}

// Three consecutive failures transition a node offline exactly once; a
// later successful pull fires node_back_online.
func TestStoreOfflineFailLimitAndRecovery(t *testing.T) {
	store, events := newTestStore(t, 60)
	store.UpdateNode("node-a", fixtureSnapshot(92, nil))

	for i := 0; i < 5; i++ {
		store.RecordFailure("node-a")
	}
	v, _ := store.reg.Get("node-a")
	if v.Status != StatusOffline {
		t.Fatalf("status = %s, want offline", v.Status)
	}
	// The last known snapshot survives for display.
	if v.Latest == nil || v.Latest.Health.Score != 92 {
		t.Errorf("Latest must keep last known data, got %+v", v.Latest)
	}

	store.UpdateNode("node-a", fixtureSnapshot(93, nil))
	v, _ = store.reg.Get("node-a")
	if v.Status != StatusOnline {
		t.Errorf("status = %s, want online after recovery", v.Status)
	}
	if v.FailCount != 0 {
		t.Errorf("FailCount = %d, want 0 after success", v.FailCount)
	}

	if len(*events) != 2 {
		t.Fatalf("events = %d, want 2 (offline + back_online)", len(*events))
	}
	if (*events)[0].Type != eventNodeOffline {
		t.Errorf("events[0] = %s, want node_offline", (*events)[0].Type)
	}
	if (*events)[1].Type != eventNodeBackOnline {
		t.Errorf("events[1] = %s, want node_back_online", (*events)[1].Type)
	}
}

// A never-seen node goes offline via the fail limit (no LastSuccess).
func TestStoreUnknownNodeOfflineByFailLimit(t *testing.T) {
	store, events := newTestStore(t, 60)
	for i := 0; i < failLimit; i++ {
		store.RecordFailure("node-b")
	}
	v, _ := store.reg.Get("node-b")
	if v.Status != StatusOffline {
		t.Fatalf("status = %s, want offline", v.Status)
	}
	if len(*events) != 1 || (*events)[0].Type != eventNodeOffline || (*events)[0].From != "unknown" {
		t.Fatalf("events = %+v, want one node_offline from unknown", *events)
	}
}

// The time-based offline window fires earlier than the fail limit when the
// last success is older than offline_after (injected clock, no sleeps).
func TestStoreOfflineAfterWindow(t *testing.T) {
	store, _ := newTestStore(t, 60)
	base := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	store.nowFn = func() time.Time { return base }
	store.UpdateNode("node-a", fixtureSnapshot(92, nil))

	// Advance past offline_after with only one failure in between.
	store.nowFn = func() time.Time { return base.Add(46 * time.Second) }
	store.RecordFailure("node-a")

	v, _ := store.reg.Get("node-a")
	if v.Status != StatusOffline {
		t.Fatalf("status = %s, want offline via offline_after window", v.Status)
	}
	if v.FailCount != 1 {
		t.Errorf("FailCount = %d, want 1 (window fired before fail limit)", v.FailCount)
	}
}

// Health transitions fire on threshold crossings; a node that goes offline
// while critical recovers with both events on the first good sample.
func TestStoreHealthTransitions(t *testing.T) {
	store, events := newTestStore(t, 60)

	store.UpdateNode("node-a", fixtureSnapshot(92, nil)) // ok, silent
	store.UpdateNode("node-a", fixtureSnapshot(55, map[string][][2]any{
		"npu": {{"temperature", 8.0}},
	}))
	store.UpdateNode("node-a", fixtureSnapshot(54, nil)) // still critical: silent

	want := []string{eventNodeCritical, eventNodeRecovered, eventNodeBackOnline}
	// Offline while critical, then a healthy sample on recovery.
	for i := 0; i < failLimit; i++ {
		store.RecordFailure("node-a")
	}
	store.UpdateNode("node-a", fixtureSnapshot(88, nil))

	if len(*events) != 4 {
		t.Fatalf("events = %d, want 4 (critical, recovered, offline, back_online)", len(*events))
	}
	gotTypes := []string{}
	for _, ev := range *events {
		gotTypes = append(gotTypes, ev.Type)
	}
	for i, typ := range append(want[:2], want[2:]...) {
		_ = i
		if !contains(gotTypes, typ) {
			t.Errorf("missing event type %s in %v", typ, gotTypes)
		}
	}
	// The recovered event must come after the offline event (health is
	// re-evaluated on the recovery sample, not during the outage).
	if indexOf(gotTypes, eventNodeRecovered) < indexOf(gotTypes, eventNodeOffline) {
		t.Errorf("recovered fired before offline: %v", gotTypes)
	}
}

func contains(list []string, s string) bool { return indexOf(list, s) >= 0 }

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

// The overview aggregates KPIs, grade buckets and per-node summaries.
func TestStoreOverview(t *testing.T) {
	store, _ := newTestStore(t, 60)
	base := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	store.nowFn = func() time.Time { return base }

	store.UpdateNode("node-a", fixtureSnapshot(92, nil))
	store.UpdateNode("node-b", fixtureSnapshot(54, nil))
	for i := 0; i < failLimit; i++ {
		store.RecordFailure("node-b")
	}

	ov := store.Overview()
	if ov.Fleet.NodesTotal != 2 || ov.Fleet.NodesOnline != 1 || ov.Fleet.NodesOffline != 1 {
		t.Errorf("fleet KPIs = %+v", ov.Fleet)
	}
	if ov.Fleet.AvgScore == nil || *ov.Fleet.AvgScore != 73 {
		t.Errorf("AvgScore = %v, want 73", ov.Fleet.AvgScore)
	}
	if ov.Fleet.GradeCounts["excellent"] != 1 || ov.Fleet.GradeCounts["offline"] != 1 {
		t.Errorf("GradeCounts = %v", ov.Fleet.GradeCounts)
	}
	if ov.Fleet.RecentEvents != 2 { // node-b critical (initial) + offline
		t.Errorf("RecentEvents = %d, want 2", ov.Fleet.RecentEvents)
	}
	// node-a is online with score 92; node-b is offline with last-known 54.
	byName := map[string]NodeSummary{}
	for _, n := range ov.Nodes {
		byName[n.Name] = n
	}
	if byName["node-a"].Score == nil || *byName["node-a"].Score != 92 || byName["node-a"].Status != "online" {
		t.Errorf("node-a summary = %+v", byName["node-a"])
	}
	if byName["node-b"].Score == nil || *byName["node-b"].Score != 54 || byName["node-b"].Status != "offline" {
		t.Errorf("node-b summary = %+v", byName["node-b"])
	}
	if byName["node-a"].StalenessMS != 0 {
		t.Errorf("node-a staleness = %d, want 0 at injected now", byName["node-a"].StalenessMS)
	}
	if ov.Config.HealthThreshold != 60 || ov.Config.NodeCount != 2 {
		t.Errorf("config summary = %+v", ov.Config)
	}
}

// NodeDetail returns state plus the last known snapshot; unknown nodes miss.
func TestStoreNodeDetail(t *testing.T) {
	store, _ := newTestStore(t, 60)
	store.UpdateNode("node-a", fixtureSnapshot(92, nil))

	d, ok := store.NodeDetail("node-a")
	if !ok || d.Node.Status != "online" || d.Snapshot.Health.Score != 92 {
		t.Fatalf("detail = %+v ok=%v", d, ok)
	}
	if d.Node.Addr != "127.0.0.1:19320" {
		t.Errorf("addr = %q", d.Node.Addr)
	}
	if _, ok := store.NodeDetail("missing"); ok {
		t.Error("unknown node must not resolve")
	}
}
