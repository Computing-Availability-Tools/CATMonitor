package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/features/snapshot"
)

// defaultHistoryComponents lists every component to record per cycle.
var defaultHistoryComponents = []string{"cpu", "memory", "disk", "gpu", "npu", "network", "chassis"}

// HistoryRecorder periodically fetches ALL component snapshots for every
// online node and appends them as compact JSONL lines to daily files.
// Auto-cleanup removes files older than the configured retention.
type HistoryRecorder struct {
	probe  Probe
	reg    *Registry
	cfg    HistoryConfig
	logger *slog.Logger
	mu     sync.Mutex // serializes file writes
	// Components is the list of components to record (all by default).
	Components []string
}

// NewHistoryRecorder builds the recorder; the caller starts it via Run(ctx).
func NewHistoryRecorder(probe Probe, reg *Registry, cfg HistoryConfig, logger *slog.Logger) *HistoryRecorder {
	if cfg.Interval <= 0 {
		cfg.Interval = 15 * time.Second
	}
	if cfg.Retention <= 0 {
		cfg.Retention = 72 * time.Hour // default: 3 days
	}
	if cfg.Dir == "" {
		cfg.Dir = "/var/lib/catmonitor-console/history"
	}
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		logger.Warn("history dir creation failed; history recording degraded", "dir", cfg.Dir, "error", err)
	}
	return &HistoryRecorder{
		probe:      probe,
		reg:        reg,
		cfg:        cfg,
		logger:     logger,
		Components: defaultHistoryComponents,
	}
}

// Run blocks until ctx is canceled, recording all node metrics on every tick
// and running periodic cleanup.
func (r *HistoryRecorder) Run(ctx context.Context) {
	if !r.cfg.Enabled {
		r.logger.Info("history recording disabled")
		return
	}
	r.logger.Info("history recorder started",
		"interval", r.cfg.Interval.String(),
		"retention", r.cfg.Retention.String(),
		"dir", r.cfg.Dir)

	// Initial cleanup on startup
	r.Cleanup()

	// Periodic cleanup (every hour)
	cleanupTicker := time.NewTicker(time.Hour)
	defer cleanupTicker.Stop()

	recordTicker := time.NewTicker(r.cfg.Interval)
	defer recordTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-cleanupTicker.C:
			r.Cleanup()
		case <-recordTicker.C:
			r.recordAll(ctx)
		}
	}
}

// recordAll fetches and records all component snapshots for all online nodes.
func (r *HistoryRecorder) recordAll(ctx context.Context) {
	for _, v := range r.reg.Views() {
		if v.Status != StatusOnline {
			continue
		}
		for _, comp := range r.Components {
			snap, err := r.probe.FetchComp(ctx, v.Addr, comp)
			if err != nil {
				continue // silently skip: component may not exist on this node
			}
			r.appendSnapshot(v.Name, snap)
		}
	}
}

// appendSnapshot writes one JSONL line per component-timestamp.
// Metric keys are flattened as "name" or "name:npu/chip" for NPU/GPU
// metrics (unified identifier: card_id/chip_id) or "name:label_value" for
// other per-device metrics. This preserves chip-level distinction and
// prevents same-card different-chip metrics from overwriting each other.
func (r *HistoryRecorder) appendSnapshot(nodeName string, snap *snapshot.CompSnapshot) {
	if len(snap.Metrics) == 0 {
		return
	}
	ts := time.Now().Unix()
	metrics := make(map[string]float64, len(snap.Metrics))
	for _, m := range snap.Metrics {
		key := m.Name
		// NPU/GPU: unified "npu/chip" or "npu" (when chip is absent/empty).
		if nid, ok := m.Labels["npu_id"]; ok && nid != "" {
			key = m.Name + ":" + nid
			if cid, ok2 := m.Labels["chip_id"]; ok2 && cid != "" {
				key += "/" + cid
			}
		} else if gid, ok := m.Labels["gpu_id"]; ok && gid != "" {
			key = m.Name + ":" + gid
		} else {
			// Other per-device metrics: first matching label value.
			for _, lk := range []string{"device", "interface", "fan", "core", "type", "direction", "mount_point", "field"} {
				if v, ok := m.Labels[lk]; ok && v != "" {
					key = m.Name + ":" + v
					break
				}
			}
		}
		metrics[key] = m.Value
	}

	line, err := json.Marshal(map[string]any{
		"ts": ts,
		"n":  nodeName,
		"c":  snap.Component,
		"m":  metrics,
	})
	if err != nil {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	// One file per component per day: a CPU query only reads the CPU file,
	// not a mixed file containing all components (the mixed file would be
	// ~600MB/day and the query would timeout parsing it).
	file := filepath.Join(r.cfg.Dir, "metrics-"+time.Now().Format("20060102")+"-"+snap.Component+".jsonl")
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		r.logger.Warn("history write failed", "file", file, "error", err)
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

// Cleanup removes history files older than the configured retention.
// Handles both old-format (metrics-YYYYMMDD.jsonl) and new-format
// (metrics-YYYYMMDD-component.jsonl) filenames.
func (r *HistoryRecorder) Cleanup() {
	entries, err := os.ReadDir(r.cfg.Dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-r.cfg.Retention).Format("20060102")
	var removed int
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "metrics-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		// Extract the date part (first 8 chars after "metrics-"), ignoring
		// any component suffix: "20261215-cpu" → "20261215".
		rest := strings.TrimSuffix(strings.TrimPrefix(name, "metrics-"), ".jsonl")
		if len(rest) < 8 {
			continue // malformed
		}
		datePart := rest[:8]
		if len(datePart) != 8 || datePart >= cutoff {
			continue // still within retention
		}
		if err := os.Remove(filepath.Join(r.cfg.Dir, name)); err == nil {
			removed++
		}
	}
	if removed > 0 {
		r.logger.Info("history cleanup", "removed_files", removed)
	}
}

// ---- History query API (read-side) -------------------------------------------

// HistoryQuery specifies what to read from the history files.
type HistoryQuery struct {
	Node      string        // filter by node name (required)
	Component string        // filter by component (optional)
	Metric    string        // filter by metric key prefix (optional)
	Duration  time.Duration // how far back to read
}

// HistoryPoint is one timestamped metric value.
type HistoryPoint struct {
	Timestamp int64   `json:"ts"`
	Value     float64 `json:"v"`
}

// HistorySeries is a named metric with its data points.
type HistorySeries struct {
	Key    string         `json:"key"`
	Points []HistoryPoint `json:"points"`
}

// QueryHistory reads history files and returns matching time series.
// It scans only the relevant component's files (new format:
// metrics-YYYYMMDD-component.jsonl) or all files (old mixed format),
// filtering by node/component/timestamp.
func QueryHistory(dir string, q HistoryQuery) []HistorySeries {
	if q.Duration <= 0 {
		q.Duration = time.Hour
	}
	cutoff := time.Now().Add(-q.Duration)
	startDate := cutoff.Format("20060102")
	endDate := time.Now().Format("20060102")

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "metrics-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		rest := strings.TrimSuffix(strings.TrimPrefix(name, "metrics-"), ".jsonl")
		if len(rest) < 8 {
			continue
		}
		datePart := rest[:8]
		if datePart < startDate || datePart > endDate {
			continue
		}
		// Component-specific file: only read if it matches the query.
		// Format: "20261215-cpu" → component is "cpu".
		if len(rest) > 8 {
			compPart := rest[9:] // after "YYYYMMDD-"
			if q.Component != "" && compPart != q.Component {
				continue // different component's file, skip
			}
		}
		// Old mixed-format file (rest is exactly 8 chars = date only): read
		// it regardless of component, filtering happens per-record below.
		files = append(files, filepath.Join(dir, name))
	}
	if len(files) == 0 {
		return nil
	}
	sort.Strings(files)

	// Scan files and collect matching series
	seriesMap := map[string][]HistoryPoint{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if line == "" {
				continue
			}
			var record struct {
				Ts int64              `json:"ts"`
				N  string             `json:"n"`
				C  string             `json:"c"`
				M  map[string]float64 `json:"m"`
			}
			if json.Unmarshal([]byte(line), &record) != nil {
				continue
			}
			// Filters
			if q.Node != "" && record.N != q.Node {
				continue
			}
			if q.Component != "" && record.C != q.Component {
				continue
			}
			ts := time.Unix(record.Ts, 0)
			if ts.Before(cutoff) {
				continue
			}
			for key, value := range record.M {
				if q.Metric != "" && !strings.HasPrefix(key, q.Metric) {
					continue
				}
				seriesMap[key] = append(seriesMap[key], HistoryPoint{Timestamp: record.Ts, Value: value})
			}
		}
	}

	// Convert to sorted slice
	var out []HistorySeries
	for key, points := range seriesMap {
		out = append(out, HistorySeries{Key: key, Points: points})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// HistoryStats returns basic info about the history storage.
func HistoryStats(dir string) map[string]any {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return map[string]any{"files": 0, "total_bytes": 0}
	}
	var files int
	var totalBytes int64
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "metrics-") && strings.HasSuffix(e.Name(), ".jsonl") {
			files++
			if info, err := e.Info(); err == nil {
				totalBytes += info.Size()
			}
		}
	}
	return map[string]any{
		"files":       files,
		"total_bytes": totalBytes,
		"size_mb":     fmt.Sprintf("%.1f", float64(totalBytes)/1024/1024),
	}
}
