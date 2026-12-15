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
// Metric keys are flattened as "name" or "name:label_key=label_val" so one
// line carries the full component batch compactly.
func (r *HistoryRecorder) appendSnapshot(nodeName string, snap *snapshot.CompSnapshot) {
	if len(snap.Metrics) == 0 {
		return
	}
	ts := time.Now().Unix()
	metrics := make(map[string]float64, len(snap.Metrics))
	for _, m := range snap.Metrics {
		key := m.Name
		// Flatten one distinguishing label into the key for per-device metrics.
		for _, lk := range []string{"npu_id", "gpu_id", "device", "interface", "fan", "core", "type", "direction", "mount_point", "field"} {
			if v, ok := m.Labels[lk]; ok && v != "" {
				key = m.Name + ":" + lk + "=" + v
				break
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
	file := filepath.Join(r.cfg.Dir, "metrics-"+time.Now().Format("20060102")+".jsonl")
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		r.logger.Warn("history write failed", "file", file, "error", err)
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

// Cleanup removes history files older than the configured retention.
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
		// Filename format: metrics-YYYYMMDD.jsonl
		datePart := strings.TrimSuffix(strings.TrimPrefix(name, "metrics-"), ".jsonl")
		if len(datePart) != 8 || datePart >= cutoff {
			continue // still within retention (or malformed name)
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
// It scans all files within the query duration, filtering by node/component.
func QueryHistory(dir string, q HistoryQuery) []HistorySeries {
	if q.Duration <= 0 {
		q.Duration = time.Hour
	}
	cutoff := time.Now().Add(-q.Duration)
	startDate := cutoff.Format("20060102")
	endDate := time.Now().Format("20060102")

	// Collect all files in range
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
		datePart := strings.TrimSuffix(strings.TrimPrefix(name, "metrics-"), ".jsonl")
		if datePart >= startDate && datePart <= endDate {
			files = append(files, filepath.Join(dir, name))
		}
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
