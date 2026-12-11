package exporter

import (
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ServeMetrics with a snapshot dir exposes GET /snapshot and
// GET /snapshot/{component} as read-only passthroughs of the daemon-written
// files, with 404 for missing snapshots and 400 for invalid components.
func TestServeSnapshotRoutes(t *testing.T) {
	dir := t.TempDir()
	// A global + a cpu snapshot as the daemon's writers would produce them.
	global := `{"session_id":"123","timestamp":"2026-12-11T10:00:00+08:00","health":{"score":92,"grade":"Excellent"}}`
	if err := os.WriteFile(filepath.Join(dir, "snapshot.json"), []byte(global), 0o644); err != nil {
		t.Fatal(err)
	}
	comp := `{"component":"cpu","timestamp":"2026-12-11T10:00:00+08:00","metrics":[{"component":"cpu","name":"usage","value":42.5,"unit":"%","labels":{"core":"total"}}]}`
	if err := os.WriteFile(filepath.Join(dir, "snapshot_cpu.json"), []byte(comp), 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewCachingStorage(&serveMemStorage{})
	addr := freePort(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	go ServeMetrics(addr, store, dir, logger)

	base := "http://" + addr
	client := &http.Client{Timeout: 2 * time.Second}
	waitHealthy(t, client, base)

	cases := []struct {
		name       string
		path       string
		wantStatus int
		wantBody   string
	}{
		{"global snapshot", "/snapshot", http.StatusOK, `"score":92`},
		{"component snapshot", "/snapshot/cpu", http.StatusOK, `"name":"usage"`},
		{"missing component", "/snapshot/gpu", http.StatusNotFound, "snapshot not ready"},
		{"invalid component uppercase", "/snapshot/CPU", http.StatusBadRequest, "invalid component"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := client.Get(base + tc.path)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Errorf("GET %s status = %d, want %d", tc.path, resp.StatusCode, tc.wantStatus)
			}
			if tc.wantStatus == http.StatusOK {
				if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
					t.Errorf("Content-Type = %q, want application/json", ct)
				}
			}
			if tc.wantBody != "" {
				if body := readAll(t, resp); !strings.Contains(body, tc.wantBody) {
					t.Errorf("GET %s body missing %q:\n%s", tc.path, tc.wantBody, body)
				}
			}
		})
	}

	// A traversal attempt is rejected by the component whitelist before any
	// filesystem access: %2F decodes to "/" inside the segment.
	resp, err := client.Get(base + "/snapshot/" + url.PathEscape("../secret"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("GET traversal status = %d, want 400", resp.StatusCode)
	}

	// The routes are GET/HEAD only.
	resp, err = client.Post(base+"/snapshot", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /snapshot status = %d, want 405", resp.StatusCode)
	}
}

// An empty snapshotDir registers no snapshot routes at all: /snapshot is an
// unrouted 404, leaving daemon behavior identical when snapshots are off.
func TestServeSnapshotRoutesDisabled(t *testing.T) {
	store := NewCachingStorage(&serveMemStorage{})
	addr := freePort(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	go ServeMetrics(addr, store, "", logger)

	base := "http://" + addr
	client := &http.Client{Timeout: 2 * time.Second}
	waitHealthy(t, client, base)

	resp, err := client.Get(base + "/snapshot")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /snapshot with no dir = %d, want 404", resp.StatusCode)
	}
}

func waitHealthy(t *testing.T, client *http.Client, base string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(base + "/-/healthy")
		if err == nil {
			resp.Body.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("exporter did not come up on %s", base)
}
