package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTempFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "console.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// An empty config keeps every documented default.
func TestLoadConfigDefaults(t *testing.T) {
	path := writeTempFile(t, "nodes: []\n")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != defaultListen {
		t.Errorf("Listen = %q, want %q", cfg.Listen, defaultListen)
	}
	if cfg.Poll.Interval != 15*time.Second {
		t.Errorf("Interval = %s, want 15s", cfg.Poll.Interval)
	}
	if cfg.Poll.OfflineAfter != 45*time.Second {
		t.Errorf("OfflineAfter = %s, want 45s", cfg.Poll.OfflineAfter)
	}
	if cfg.Poll.MaxConcurrency != 16 {
		t.Errorf("MaxConcurrency = %d, want 16", cfg.Poll.MaxConcurrency)
	}
	if cfg.DataDir != defaultDataDir {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, defaultDataDir)
	}
	if cfg.Alert.HealthThreshold != 60 {
		t.Errorf("HealthThreshold = %d, want 60", cfg.Alert.HealthThreshold)
	}
	// History stays opt-in; its interval/retention defaults are preset so a
	// minimal section only needs enabled: true.
	if cfg.History.Enabled {
		t.Error("History must default to disabled")
	}
	if cfg.History.Interval != 15*time.Second {
		t.Errorf("History.Interval = %s, want 15s", cfg.History.Interval)
	}
	if cfg.History.Retention != 3 || cfg.History.Retention.Duration() != 72*time.Hour {
		t.Errorf("History.Retention = %v, want 3 days", cfg.History.Retention)
	}
}

// history.retention is day-unit only ("3d" style), mirroring the daemon's
// max_file_age contract: sub-day precision never applied anyway (cleanup
// compares the date embedded in file names), and legacy hour-style values
// are rejected with a migration hint.
func TestHistoryRetentionDayUnitOnly(t *testing.T) {
	cfg, err := LoadConfig(writeTempFile(t, "history:\n  enabled: true\n  retention: 7d\n"))
	if err != nil {
		t.Fatalf("retention 7d must be accepted: %v", err)
	}
	if cfg.History.Retention != 7 || cfg.History.Retention.Duration() != 168*time.Hour {
		t.Errorf("retention 7d = %v, want 7 days", cfg.History.Retention)
	}

	if _, err := LoadConfig(writeTempFile(t, "history:\n  enabled: true\n  retention: 72h\n")); err == nil {
		t.Error("retention 72h must be rejected")
	} else if !strings.Contains(err.Error(), "3d") || !strings.Contains(err.Error(), "72h") {
		t.Errorf("error must hint the day-unit form and the legacy value, got: %v", err)
	}

	if _, err := LoadConfig(writeTempFile(t, "history:\n  enabled: true\n  retention: 0d\n")); err != nil {
		t.Fatalf("retention 0d (keep forever) must be accepted: %v", err)
	}
}

// Node addresses without a port get the exporter port appended; per-node
// interval 0 falls back to the global interval; labels default to {}.
func TestLoadConfigNormalization(t *testing.T) {
	path := writeTempFile(t, `
nodes:
  - name: node-a
    addr: "10.0.0.11"
  - name: node-b
    addr: "10.0.0.12:19320"
    interval: 30s
    labels:
      cluster: train-a
`)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Nodes[0].Addr != "10.0.0.11:19320" {
		t.Errorf("node-a Addr = %q, want port appended", cfg.Nodes[0].Addr)
	}
	if cfg.Nodes[0].Interval != cfg.Poll.Interval {
		t.Errorf("node-a Interval = %s, want global %s", cfg.Nodes[0].Interval, cfg.Poll.Interval)
	}
	if cfg.Nodes[0].Labels == nil {
		t.Error("node-a Labels must not be nil")
	}
	if cfg.Nodes[1].Addr != "10.0.0.12:19320" {
		t.Errorf("node-b Addr = %q, must stay untouched", cfg.Nodes[1].Addr)
	}
	if cfg.Nodes[1].Interval != 30*time.Second {
		t.Errorf("node-b Interval = %s, want 30s", cfg.Nodes[1].Interval)
	}
}

func TestConfigValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"duplicate node names", `
nodes:
  - {name: a, addr: "10.0.0.1"}
  - {name: a, addr: "10.0.0.2"}
`, "duplicate node name"},
		{"invalid node name", `
nodes:
  - {name: "Bad/Name", addr: "10.0.0.1"}
`, "must match"},
		{"empty addr", `
nodes:
  - {name: a, addr: ""}
`, "no addr"},
		{"timeout >= interval", `
poll: {interval: 5s, timeout: 5s}
nodes: []
`, "timeout"},
		{"offline_after < interval", `
poll: {interval: 15s, offline_after: 10s}
nodes: []
`, "offline_after"},
		{"invalid web_url scheme", `
nodes:
  - {name: a, addr: "10.0.0.1", web_url: "ftp://x:1"}
`, "web_url must start with http"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadConfig(writeTempFile(t, tc.yaml))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// The event log appends to the JSONL file and serves the newest-first ring.
func TestEventLogAppendAndRecent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	log := NewEventLog(path, 3, discardLogger())

	base := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	for i, typ := range []string{"node_offline", "node_back_online", "node_critical", "node_recovered"} {
		log.Append(Event{Time: base.Add(time.Duration(i) * time.Minute), Node: "n1", Type: typ})
	}

	// Ring capped at 3: the oldest event rotated out.
	if got := log.Count(); got != 3 {
		t.Errorf("Count = %d, want 3", got)
	}
	recent := log.Recent(2)
	if len(recent) != 2 {
		t.Fatalf("Recent(2) = %d events, want 2", len(recent))
	}
	if recent[0].Type != "node_recovered" || recent[1].Type != "node_critical" {
		t.Errorf("Recent order = [%s, %s], want newest first", recent[0].Type, recent[1].Type)
	}

	// The JSONL audit trail keeps all four, one per line.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(data), "\n"); lines != 4 {
		t.Errorf("JSONL lines = %d, want 4 (file is not ring-capped)", lines)
	}
}

// The alerter is edge-triggered in both dimensions and stays silent on
// initial discovery.
func TestAlerterConnectivityTransitions(t *testing.T) {
	var got []Event
	a := NewAlerter(60, func(ev Event) { got = append(got, ev) })
	v := NodeView{Name: "n1", Labels: map[string]string{"cluster": "a"}}
	now := time.Now()

	a.OnConnectivity(v, StatusUnknown, StatusOnline, now) // initial discovery: silent
	if len(got) != 0 {
		t.Errorf("unknown→online fired %d events, want 0", len(got))
	}
	a.OnConnectivity(v, StatusOnline, StatusOffline, now)  // → node_offline
	a.OnConnectivity(v, StatusOffline, StatusOffline, now) // persistent: silent
	a.OnConnectivity(v, StatusOffline, StatusOnline, now)  // → node_back_online

	if len(got) != 2 {
		t.Fatalf("got %d events, want 2", len(got))
	}
	if got[0].Type != eventNodeOffline || got[0].From != "online" {
		t.Errorf("event[0] = %s %s→%s, want node_offline online→offline", got[0].Type, got[0].From, got[0].To)
	}
	if got[1].Type != eventNodeBackOnline || got[1].From != "offline" {
		t.Errorf("event[1] = %s %s→%s, want node_back_online offline→online", got[1].Type, got[1].From, got[1].To)
	}
}

// A never-seen node that fails 3 times transitions unknown → offline and
// fires node_offline.
func TestAlerterUnknownToOffline(t *testing.T) {
	var got []Event
	a := NewAlerter(60, func(ev Event) { got = append(got, ev) })
	a.OnConnectivity(NodeView{Name: "n1"}, StatusUnknown, StatusOffline, time.Now())
	if len(got) != 1 || got[0].Type != eventNodeOffline || got[0].From != "unknown" {
		t.Fatalf("got %+v, want one node_offline from unknown", got)
	}
}

// Health dimension: crossing the threshold fires once each way; persistent
// states stay silent; critical events carry the top deductions.
func TestAlerterHealthTransitions(t *testing.T) {
	var got []Event
	a := NewAlerter(60, func(ev Event) { got = append(got, ev) })
	v := NodeView{Name: "n1"}
	now := time.Now()

	low := fixtureSnapshot(55, map[string][][2]any{
		"npu": {{"temperature", 8.0}, {"power_draw", 2.0}},
		"cpu": {{"usage", 4.0}},
	})
	high := fixtureSnapshot(88, nil)

	if down := a.OnSample(v, false, low, now); !down {
		t.Fatal("OnSample(low, prevDown=false) must report down")
	}
	if down := a.OnSample(v, true, low, now); !down {
		t.Fatal("still low must stay down")
	}
	if down := a.OnSample(v, true, high, now); down {
		t.Fatal("recovered must report up")
	}
	if down := a.OnSample(v, false, high, now); down {
		t.Fatal("still healthy must stay up")
	}

	if len(got) != 2 {
		t.Fatalf("got %d events, want 2 (critical + recovered)", len(got))
	}
	crit, rec := got[0], got[1]
	if crit.Type != eventNodeCritical || crit.From != "ok" || crit.To != "critical" || crit.Score != 55 {
		t.Errorf("critical event = %+v", crit)
	}
	if len(crit.Detail) != 3 {
		t.Fatalf("critical detail = %d entries, want top 3", len(crit.Detail))
	}
	// Sorted by penalty desc: npu temperature 8 > cpu usage 4 > npu power 2.
	if crit.Detail[0].Component != "npu" || crit.Detail[0].Rule != "temperature" {
		t.Errorf("top deduction = %+v, want npu/temperature", crit.Detail[0])
	}
	if crit.Detail[2].Component != "npu" || crit.Detail[2].Rule != "power_draw" {
		t.Errorf("third deduction = %+v, want npu/power_draw", crit.Detail[2])
	}
	if rec.Type != eventNodeRecovered || rec.From != "critical" || rec.To != "ok" || rec.Score != 88 {
		t.Errorf("recovered event = %+v", rec)
	}
}
