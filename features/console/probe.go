package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/features/snapshot"
)

// maxBodyBytes caps snapshot downloads (global snapshots are small; per-comp
// snapshots carry metric batches and stay well below this).
const maxBodyBytes = 64 << 20

// httpStatusError carries a non-200 upstream status so callers can
// distinguish "no snapshot file for this component" (404 — typically no such
// hardware, collector disabled, or all metrics filtered out) from real
// transport failures.
type httpStatusError struct {
	url    string
	status int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("request %s: status %d", e.url, e.status)
}

// Probe is the data-source seam: today an HTTP GET against the node
// exporter's read-only snapshot routes; Phase 1/2 add the faultsub-event
// probe and the push receiver behind the same interface.
type Probe interface {
	FetchGlobal(ctx context.Context, addr string) (*snapshot.GlobalSnapshot, error)
	FetchComp(ctx context.Context, addr, component string) (*snapshot.CompSnapshot, error)
}

// HTTPSnapshotProbe pulls snapshots from a node daemon's exporter
// (:19320 GET /snapshot, GET /snapshot/<component>). Decoding reuses the
// snapshot package types, so the wire format is exactly the daemon's disk
// schema and unknown fields are ignored (forward compatibility).
type HTTPSnapshotProbe struct {
	client *http.Client
}

// NewHTTPSnapshotProbe builds a probe with the poll timeout.
func NewHTTPSnapshotProbe(timeout time.Duration) *HTTPSnapshotProbe {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &HTTPSnapshotProbe{client: &http.Client{Timeout: timeout}}
}

// FetchGlobal pulls the node's snapshot.json.
func (p *HTTPSnapshotProbe) FetchGlobal(ctx context.Context, addr string) (*snapshot.GlobalSnapshot, error) {
	out := &snapshot.GlobalSnapshot{}
	if err := p.fetch(ctx, fmt.Sprintf("http://%s/snapshot", addr), out); err != nil {
		return nil, err
	}
	return out, nil
}

// FetchComp pulls one snapshot_<component>.json.
func (p *HTTPSnapshotProbe) FetchComp(ctx context.Context, addr, component string) (*snapshot.CompSnapshot, error) {
	out := &snapshot.CompSnapshot{}
	if err := p.fetch(ctx, fmt.Sprintf("http://%s/snapshot/%s", addr, component), out); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *HTTPSnapshotProbe) fetch(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("request %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return &httpStatusError{url: url, status: resp.StatusCode}
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("decode %s: %w", url, err)
	}
	return nil
}
