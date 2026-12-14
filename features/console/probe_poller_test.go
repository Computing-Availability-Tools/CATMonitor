package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/features/snapshot"
)

const fixtureGlobalJSON = `{"session_id":"s1","timestamp":"2026-12-11T10:00:00Z","refresh_interval_ms":5000,"health":{"score":92,"grade":"Excellent","server_type":"cpu_only","components":{"cpu":{"score":24,"max":25,"deductions":[{"rule":"usage","penalty":1}]}}},"collectors":[{"name":"cpu","component":"cpu","priority":"High","interval":"3s","enabled":true}]}`

const fixtureCompJSON = `{"component":"cpu","timestamp":"2026-12-11T10:00:00Z","metrics":[{"component":"cpu","name":"usage","value":42.5,"unit":"%","labels":{"core":"total"}}],"history":{"cpu_usage":[41,42.5]},"specs":[]}`

// newSnapshotServer serves the node exporter's snapshot routes over fixtures.
func newSnapshotServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /snapshot", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, fixtureGlobalJSON)
	})
	mux.HandleFunc("GET /snapshot/{component}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("component") != "cpu" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, fixtureCompJSON)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func tsAddr(ts *httptest.Server) string {
	return strings.TrimPrefix(ts.URL, "http://")
}

// The probe parses the wire format with the snapshot package types (unknown
// fields tolerated) and reports non-2xx / unreachable as errors.
func TestProbeFetch(t *testing.T) {
	ts := newSnapshotServer(t)
	probe := NewHTTPSnapshotProbe(2 * time.Second)

	global, err := probe.FetchGlobal(context.Background(), tsAddr(ts))
	if err != nil {
		t.Fatal(err)
	}
	if global.Health.Score != 92 || global.Health.Grade != "Excellent" {
		t.Errorf("global = %+v", global.Health)
	}
	if len(global.Collectors) != 1 || global.Collectors[0].Name != "cpu" {
		t.Errorf("collectors = %+v", global.Collectors)
	}

	comp, err := probe.FetchComp(context.Background(), tsAddr(ts), "cpu")
	if err != nil {
		t.Fatal(err)
	}
	if comp.Component != "cpu" || len(comp.Metrics) != 1 || comp.Metrics[0].Value != 42.5 {
		t.Errorf("comp = %+v", comp)
	}
	if len(comp.History["cpu_usage"]) != 2 {
		t.Errorf("history = %+v", comp.History)
	}

	if _, err := probe.FetchComp(context.Background(), tsAddr(ts), "gpu"); err == nil {
		t.Error("missing component must be an error")
	} else {
		var se *httpStatusError
		if !errors.As(err, &se) || se.status != http.StatusNotFound {
			t.Errorf("missing component error = %v, want httpStatusError 404", err)
		}
	}
}

func TestProbeUnreachable(t *testing.T) {
	probe := NewHTTPSnapshotProbe(500 * time.Millisecond)
	// A closed port on the loopback interface fails fast.
	if _, err := probe.FetchGlobal(context.Background(), "127.0.0.1:1"); err == nil {
		t.Error("unreachable node must be an error")
	}
}

func TestProbeRespectsContextTimeout(t *testing.T) {
	block := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	t.Cleanup(func() { close(block); ts.Close() })

	probe := NewHTTPSnapshotProbe(5 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := probe.FetchGlobal(ctx, tsAddr(ts)); err == nil {
		t.Fatal("context timeout must error")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("probe waited %s, context timeout should fire first", elapsed)
	}
}

// The poller drives the store state machine through the probe seam: with a
// controllable fake we verify the full offline/recovery cycle without
// real sockets or sleeps.
type fakeProbe struct {
	fail bool
}

func (p *fakeProbe) FetchGlobal(ctx context.Context, addr string) (*snapshot.GlobalSnapshot, error) {
	if p.fail {
		return nil, fmt.Errorf("node down")
	}
	return fixtureSnapshot(92, nil), nil
}

func (p *fakeProbe) FetchComp(ctx context.Context, addr, component string) (*snapshot.CompSnapshot, error) {
	if p.fail {
		return nil, fmt.Errorf("node down")
	}
	return &snapshot.CompSnapshot{Component: component}, nil
}

func TestPollerDrivesStateTransitions(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Nodes = []NodeConfig{{Name: "n1", Addr: "127.0.0.1:19320"}}
	cfg.Poll.OfflineAfter = 10 * time.Minute // force the fail-limit path

	events := &[]Event{}
	store := NewFleetStore(&cfg, NewEventLog("", 10, discardLogger()), func(ev Event) {
		*events = append(*events, ev)
	}, discardLogger())
	probe := &fakeProbe{}
	poller := NewPoller(store, store.reg, probe, cfg.Poll, discardLogger())

	ctx := context.Background()
	// Success: node comes online, no event.
	poller.pollNode(ctx, "n1", "127.0.0.1:19320")
	if v, _ := store.reg.Get("n1"); v.Status != StatusOnline {
		t.Fatalf("status = %s, want online", v.Status)
	}
	// Failures: offline after the fail limit, one event.
	probe.fail = true
	for i := 0; i < failLimit; i++ {
		poller.pollNode(ctx, "n1", "127.0.0.1:19320")
	}
	if v, _ := store.reg.Get("n1"); v.Status != StatusOffline {
		t.Fatalf("status = %s, want offline", v.Status)
	}
	// Recovery: back online, second event.
	probe.fail = false
	poller.pollNode(ctx, "n1", "127.0.0.1:19320")
	if v, _ := store.reg.Get("n1"); v.Status != StatusOnline {
		t.Fatalf("status = %s, want online again", v.Status)
	}
	if len(*events) != 2 {
		t.Fatalf("events = %d, want 2", len(*events))
	}
}
