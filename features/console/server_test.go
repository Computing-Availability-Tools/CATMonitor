package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The console HTTP API contract: overview, node detail, component
// passthrough, events, health endpoints and the embedded index.
func TestServerAPI(t *testing.T) {
	nodeTS := newSnapshotServer(t) // stands in for the node daemon's exporter
	cfg := DefaultConfig()
	cfg.Nodes = []NodeConfig{
		{Name: "node-a", Addr: tsAddr(nodeTS), Labels: map[string]string{"cluster": "train"}, WebURL: "http://example:19322"},
		{Name: "node-b", Addr: "127.0.0.1:1"},
	}
	events := NewEventLog("", 100, discardLogger())
	store := NewFleetStore(&cfg, events, func(ev Event) { events.Append(ev) }, discardLogger())
	store.UpdateNode("node-a", fixtureSnapshot(92, nil))
	store.UpdateNode("node-b", fixtureSnapshot(54, nil))
	for i := 0; i < failLimit; i++ {
		store.RecordFailure("node-b")
	}

	srv := httptest.NewServer(NewServer(store, NewHTTPSnapshotProbe(2*time.Second), nil, nil, nil, nil, nil, nil, discardLogger()).Routes())
	t.Cleanup(srv.Close)
	client := &http.Client{Timeout: 2 * time.Second}

	// Index serves the embedded UI.
	resp, err := client.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("index Content-Type = %q", ct)
	}

	// Overview: fleet KPIs + both node cards.
	var ov struct {
		Fleet struct {
			NodesTotal   int            `json:"nodes_total"`
			NodesOnline  int            `json:"nodes_online"`
			NodesOffline int            `json:"nodes_offline"`
			RecentEvents int            `json:"recent_events"`
			GradeCounts  map[string]int `json:"grade_counts"`
		} `json:"fleet"`
		Nodes []struct {
			Name, Status, Grade string
			WebURL              string `json:"web_url"`
			Score               *int
		} `json:"nodes"`
	}
	fetchJSON(t, client, srv.URL+"/api/v1/overview", &ov)
	if ov.Fleet.NodesTotal != 2 || ov.Fleet.NodesOnline != 1 || ov.Fleet.NodesOffline != 1 {
		t.Errorf("overview fleet = %+v", ov.Fleet)
	}
	if ov.Fleet.GradeCounts["excellent"] != 1 {
		t.Errorf("grade counts = %v", ov.Fleet.GradeCounts)
	}
	if len(ov.Nodes) != 2 || ov.Nodes[0].Name != "node-a" || ov.Nodes[0].Status != "online" {
		t.Errorf("overview nodes = %+v", ov.Nodes)
	}
	if ov.Nodes[0].Score == nil || *ov.Nodes[0].Score != 92 {
		t.Errorf("node-a score = %v", ov.Nodes[0].Score)
	}
	if ov.Nodes[0].WebURL != "http://example:19322" {
		t.Errorf("node-a web_url = %q, want passthrough", ov.Nodes[0].WebURL)
	}
	if ov.Nodes[1].WebURL != "" {
		t.Errorf("node-b web_url = %q, want empty omitted", ov.Nodes[1].WebURL)
	}

	// Node detail: state + last known snapshot.
	var detail struct {
		Node     struct{ Name, Status, Addr string }
		Snapshot struct {
			Health struct {
				Score int
				Grade string
			}
		}
	}
	fetchJSON(t, client, srv.URL+"/api/v1/nodes/node-a", &detail)
	if detail.Node.Status != "online" || detail.Node.Addr != tsAddr(nodeTS) {
		t.Errorf("node detail = %+v", detail.Node)
	}
	if detail.Snapshot.Health.Score != 92 {
		t.Errorf("snapshot score = %d", detail.Snapshot.Health.Score)
	}

	// Component passthrough: online node proxied live from its exporter.
	var comp struct{ Component string }
	fetchJSON(t, client, srv.URL+"/api/v1/nodes/node-a/components/cpu", &comp)
	if comp.Component != "cpu" {
		t.Errorf("component = %+v", comp)
	}

	// Offline node: passthrough refuses with 503.
	resp, err = client.Get(srv.URL + "/api/v1/nodes/node-b/components/cpu")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("offline passthrough = %d, want 503", resp.StatusCode)
	}

	// A component with no snapshot file on the node (e.g. no GPU hardware)
	// maps the node's 404 to a console 404 with a clear message, not a
	// generic fetch failure.
	resp, err = client.Get(srv.URL + "/api/v1/nodes/node-a/components/gpu")
	if err != nil {
		t.Fatal(err)
	}
	body := readAllBody(t, resp)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing component = %d, want 404", resp.StatusCode)
	}
	if !strings.Contains(body, "no component data") {
		t.Errorf("missing component body = %q, want 'no component data'", body)
	}

	// Unknown node: 404; invalid name: 400.
	resp, err = client.Get(srv.URL + "/api/v1/nodes/missing")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown node = %d, want 404", resp.StatusCode)
	}
	resp, err = client.Get(srv.URL + "/api/v1/nodes/BAD%20NAME") // space = invalid path char
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid name = %d, want 400", resp.StatusCode)
	}

	// Events: node-b's critical (initial observation) + offline transitions.
	var evs struct{ Events []Event }
	fetchJSON(t, client, srv.URL+"/api/v1/events?n=50", &evs)
	if len(evs.Events) != 2 {
		t.Fatalf("events = %d, want 2 (node-b critical + offline; node-a stayed healthy and online)", len(evs.Events))
	}
	for _, ev := range evs.Events {
		if ev.Node != "node-b" {
			t.Errorf("unexpected event for %s", ev.Node)
		}
	}
	// Newest first.
	if evs.Events[0].Type != eventNodeOffline {
		t.Errorf("newest event = %s, want node_offline", evs.Events[0].Type)
	}

	// Readiness: at least one node pulled once.
	resp, err = client.Get(srv.URL + "/-/ready")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/-/ready = %d, want 200", resp.StatusCode)
	}

	// Empty events list marshals as [] not null.
	empty := httptest.NewServer(NewServer(newEmptyStore(t), nil, nil, nil, nil, nil, nil, nil, discardLogger()).Routes())
	t.Cleanup(empty.Close)
	var none struct{ Events []Event }
	fetchJSON(t, client, empty.URL+"/api/v1/events", &none)
	if none.Events == nil {
		t.Error("events must marshal as [] not null")
	}
}

func newEmptyStore(t *testing.T) *FleetStore {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Nodes = []NodeConfig{{Name: "solo", Addr: "127.0.0.1:19320"}}
	return NewFleetStore(&cfg, NewEventLog("", 10, discardLogger()), func(Event) {}, discardLogger())
}

func readAllBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func fetchJSON(t *testing.T, client *http.Client, url string, out any) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", url, resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("GET %s Content-Type = %q", url, ct)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
}
