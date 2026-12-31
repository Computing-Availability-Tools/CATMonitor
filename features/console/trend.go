package main

import (
	"log/slog"
	"strings"
	"sync"
	"time"
)

// TrendTracker maintains console's own in-memory ring buffers for real-time
// charts, completely independent of the daemon's TrackedSeries. The history
// recorder feeds it every poll (15s); the chart renderer reads from it.
// This isolates console from any daemon-side series changes.
type TrendTracker struct {
	mu     sync.RWMutex
	rings  map[string]*trendRing // key: node:component:metricKey
	cap    int
	logger *slog.Logger
}

// trendRing is a fixed-size ring buffer for one series.
type trendRing struct {
	values []float64 // ring values
	stamps []int64   // unix timestamps
	head   int       // next write position
	count  int       // total written (for prefill logic)
}

func newTrendRing(cap int) *trendRing {
	return &trendRing{values: make([]float64, cap), stamps: make([]int64, cap)}
}

func (r *trendRing) push(v float64, ts int64) {
	r.values[r.head] = v
	r.stamps[r.head] = ts
	r.head = (r.head + 1) % len(r.values)
	if r.count < len(r.values) {
		r.count++
	}
}

// snapshot returns (timestamps, values) in chronological order.
func (r *trendRing) snapshot() ([]int64, []float64) {
	n := r.count
	ts := make([]int64, n)
	vs := make([]float64, n)
	start := (r.head - n + len(r.values)) % len(r.values)
	for i := 0; i < n; i++ {
		idx := (start + i) % len(r.values)
		ts[i] = r.stamps[idx]
		vs[i] = r.values[idx]
	}
	return ts, vs
}

// NewTrendTracker builds the tracker. cap = ring size per series (60 = 15min at 15s).
func NewTrendTracker(cap int, logger *slog.Logger) *TrendTracker {
	if cap <= 0 {
		cap = 60
	}
	return &TrendTracker{
		rings:  make(map[string]*trendRing),
		cap:    cap,
		logger: logger,
	}
}

// Record ingests one component snapshot: extracts per-metric-per-device values
// from the raw metrics array and appends to the corresponding ring buffers.
// Same-key entries within one batch are deduplicated (max value wins) —
// e.g. CPU temperature reported once per socket both map to the same key,
// matching the daemon's TrackedSeries mode 1 (max across matching).
func (t *TrendTracker) Record(nodeName, component string, metrics []RawMetric) {
	now := time.Now().Unix()
	t.mu.Lock()
	defer t.mu.Unlock()

	batch := make(map[string]float64, len(metrics))
	for _, m := range metrics {
		key := t.seriesKey(nodeName, component, m)
		if prev, ok := batch[key]; !ok || m.Value > prev {
			batch[key] = m.Value
		}
	}
	for key, v := range batch {
		ring, ok := t.rings[key]
		if !ok {
			ring = newTrendRing(t.cap)
			t.rings[key] = ring
		}
		ring.push(v, now)
	}
}

// seriesKey builds the ring key: node:component:metric:deviceSuffix.
func (t *TrendTracker) seriesKey(node, component string, m RawMetric) string {
	var b strings.Builder
	b.WriteString(node)
	b.WriteString(":")
	b.WriteString(component)
	b.WriteString(":")
	b.WriteString(m.Name)
	if dev := deviceSuffix(m.Labels); dev != "" {
		b.WriteString(":")
		b.WriteString(dev)
	}
	return b.String()
}

// deviceSuffix extracts the distinguishing device label (the same format
// used in history files: "2/0" for NPU, "sda" for disk, "eth0" for network).
func deviceSuffix(labels map[string]string) string {
	if nid, ok := labels["npu_id"]; ok && nid != "" {
		if cid, ok2 := labels["chip_id"]; ok2 && cid != "" {
			return nid + "/" + cid
		}
		return nid
	}
	if gid, ok := labels["gpu_id"]; ok && gid != "" {
		return gid
	}
	for _, lk := range []string{"device", "interface", "fan", "core", "type", "direction"} {
		if v, ok := labels[lk]; ok && v != "" {
			return v
		}
	}
	return ""
}

// Query returns all series for one node+component, in the same shape the
// chart renderer expects: [{Key, Points: [{Ts, V}]}].
type TrendSeries struct {
	Key    string       `json:"key"`
	Points []TrendPoint `json:"points"`
}

type TrendPoint struct {
	Ts int64   `json:"ts"`
	V  float64 `json:"v"`
}

func (t *TrendTracker) Query(nodeName, component string) []TrendSeries {
	t.mu.RLock()
	defer t.mu.RUnlock()

	prefix := nodeName + ":" + component + ":"
	var out []TrendSeries
	for key, ring := range t.rings {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		// Strip the "node:component:" prefix; key becomes "metric:device".
		shortKey := key[len(prefix):]
		ts, vs := ring.snapshot()
		points := make([]TrendPoint, len(ts))
		for i := range ts {
			points[i] = TrendPoint{Ts: ts[i], V: vs[i]}
		}
		out = append(out, TrendSeries{Key: shortKey, Points: points})
	}
	return out
}

// RawMetric mirrors the component snapshot's metric shape (subset of fields
// TrendTracker needs).
type RawMetric struct {
	Name   string            `json:"name"`
	Value  float64           `json:"value"`
	Labels map[string]string `json:"labels,omitempty"`
}
