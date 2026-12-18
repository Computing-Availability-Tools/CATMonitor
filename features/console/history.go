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
// It also feeds the TrendTracker (in-memory ring buffers for real-time
// charts, independent of the daemon's TrackedSeries).
// Auto-cleanup removes files older than the configured retention.
type HistoryRecorder struct {
	probe  Probe
	reg    *Registry
	cfg    HistoryConfig
	logger *slog.Logger
	trend  *TrendTracker
	mu     sync.Mutex // serializes file writes
	// Components is the list of components to record (all by default).
	Components []string
}

// NewHistoryRecorder builds the recorder; the caller starts it via Run(ctx).
// Retention defaults are preset by DefaultConfig (3 days; "0d" in the yaml
// keeps history files forever and disables cleanup).
func NewHistoryRecorder(probe Probe, reg *Registry, cfg HistoryConfig, trend *TrendTracker, logger *slog.Logger) *HistoryRecorder {
	if cfg.Interval <= 0 {
		cfg.Interval = 15 * time.Second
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
		trend:      trend,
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
// Each fetch feeds both the TrendTracker (in-memory, real-time charts) and
// the daily history files.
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
			// Feed the TrendTracker (real-time charts use these ring buffers).
			if r.trend != nil && snap != nil && len(snap.Metrics) > 0 {
				raw := make([]RawMetric, len(snap.Metrics))
				for i, m := range snap.Metrics {
					raw[i] = RawMetric{Name: m.Name, Value: m.Value, Labels: m.Labels}
				}
				r.trend.Record(v.Name, comp, raw)
			}
			// Write to history files.
			r.appendSnapshot(v.Name, snap)
		}
	}
}

// appendSnapshot writes one JSONL line per component-timestamp.
// Metric keys are flattened as "name" or "name:npu/chip" for NPU/GPU
// metrics (unified identifier: card_id/chip_id) or "name:label_value" for
// other per-device metrics. Per-core CPU entries (1684 metrics) are
// skipped — only the 26 known series are stored, keeping files small
// (a full day of CPU data drops from ~400MB to ~1MB).
func (r *HistoryRecorder) appendSnapshot(nodeName string, snap *snapshot.CompSnapshot) {
	if len(snap.Metrics) == 0 {
		return
	}
	ts := time.Now().Unix()
	metrics := make(map[string]float64, 64)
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

		// Whitelist filter: only store known series (matches the frontend's
		// SERIES_META). Skips per-core CPU, per-field memory, raw noise.
		seriesKey := snap.Component + "_" + m.Name
		if !knownSeries[seriesKey] {
			// Special mapping for network error/dropped.
			if snap.Component == "network" && m.Name == "error_count" {
				if v, ok := m.Labels["type"]; ok {
					if strings.Contains(v, "err") {
						seriesKey = "network_error_packets"
					} else if strings.Contains(v, "drop") {
						seriesKey = "network_dropped_packets"
					}
				}
			}
			if !knownSeries[seriesKey] {
				continue // not a known series, skip
			}
		}

		metrics[key] = m.Value
	}

	if len(metrics) == 0 {
		return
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
	// One directory per node, one file per component per day.
	nodeDir := filepath.Join(r.cfg.Dir, nodeName)
	os.MkdirAll(nodeDir, 0o755)
	file := filepath.Join(nodeDir, "metrics-"+time.Now().Format("20060102")+"-"+snap.Component+".jsonl")
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		r.logger.Warn("history write failed", "file", file, "error", err)
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

// Cleanup removes history files older than the configured retention.
// Walks each node directory (dir/<node>/metrics-YYYYMMDD-component.jsonl).
// Retention 0 ("0d") keeps files forever — cleanup is skipped entirely.
func (r *HistoryRecorder) Cleanup() {
	if r.cfg.Retention <= 0 {
		return
	}
	cutoff := time.Now().Add(-r.cfg.Retention.Duration()).Format("20060102")
	var removed int

	// Iterate node directories
	nodeEntries, err := os.ReadDir(r.cfg.Dir)
	if err != nil {
		return
	}
	for _, nodeEntry := range nodeEntries {
		if !nodeEntry.IsDir() {
			continue // old-format flat files handled below
		}
		nodeDir := filepath.Join(r.cfg.Dir, nodeEntry.Name())
		entries, err := os.ReadDir(nodeDir)
		if err != nil {
			continue
		}
		removed += r.cleanupDir(nodeDir, entries, cutoff)
	}
	if removed > 0 {
		r.logger.Info("history cleanup", "removed_files", removed)
	}
}

func (r *HistoryRecorder) cleanupDir(dir string, entries []os.DirEntry, cutoff string) int {
	var removed int
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "metrics-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		rest := strings.TrimSuffix(strings.TrimPrefix(name, "metrics-"), ".jsonl")
		if len(rest) < 8 {
			continue
		}
		if rest[:8] >= cutoff {
			continue
		}
		if os.Remove(filepath.Join(dir, name)) == nil {
			removed++
		}
	}
	return removed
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

// filterHistoryFiles returns matching file paths from a directory listing,
// filtered by date range and component.
func filterHistoryFiles(dir string, entries []os.DirEntry, startDate, endDate, component string) []string {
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
		if rest[:8] < startDate || rest[:8] > endDate {
			continue
		}
		// Component-specific file: only include if it matches the query.
		if len(rest) > 8 {
			compPart := rest[9:] // after "YYYYMMDD-"
			if component != "" && compPart != component {
				continue
			}
		}
		files = append(files, filepath.Join(dir, name))
	}
	return files
}

// QueryHistory reads history files and returns matching time series.
// New format: dir/<node>/metrics-YYYYMMDD-component.jsonl — a node query
// reads only that node's directory. Old flat formats are still scanned
// for backward compatibility.
func QueryHistory(dir string, q HistoryQuery) []HistorySeries {
	if q.Duration <= 0 {
		q.Duration = time.Hour
	}
	cutoff := time.Now().Add(-q.Duration)
	startDate := cutoff.Format("20060102")
	endDate := time.Now().Format("20060102")

	var files []string

	// New format: per-node directories. If the query specifies a node,
	// read only that node's directory.
	if q.Node != "" {
		nodeDir := filepath.Join(dir, q.Node)
		if entries, err := os.ReadDir(nodeDir); err == nil {
			files = append(files, filterHistoryFiles(nodeDir, entries, startDate, endDate, q.Component)...)
		}
	}

	// Old flat format: scan the root directory for files that don't belong
	// to a node subdirectory (backward compatibility).
	if rootEntries, err := os.ReadDir(dir); err == nil {
		var flatEntries []os.DirEntry
		for _, e := range rootEntries {
			if !e.IsDir() {
				flatEntries = append(flatEntries, e)
			}
		}
		files = append(files, filterHistoryFiles(dir, flatEntries, startDate, endDate, q.Component)...)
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
