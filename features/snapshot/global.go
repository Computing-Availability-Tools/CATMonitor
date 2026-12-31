package snapshot

import (
	"context"
	"log/slog"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/features/health"
	"github.com/Computing-Availability-Tools/CATMonitor/internal/collector"
)

// CollectorInfo is a registered collector's metadata, written into the global
// snapshot so the web frontend can build its nav without importing collectors.
// Status/LastError carry the live run state (ok | empty | error | disabled):
// "empty" is an expected no-data state (no hardware / all metrics filtered),
// "error" means the collector is failing while hardware may exist — consumers
// must surface that instead of silently hiding the component.
type CollectorInfo struct {
	Name      string `json:"name"`
	Component string `json:"component"`
	Priority  string `json:"priority"`
	Interval  string `json:"interval"`
	Enabled   bool   `json:"enabled"`
	Status    string `json:"status,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

// MetricSource is the read-only union cache the global writer snapshots. It is
// implemented by exporter.CachingStorage (AllMetrics/Ready).
type MetricSource interface {
	AllMetrics() []collector.Metric
	Ready() bool
}

// GlobalSnapshot is the cross-component view written to <dir>/snapshot.json at
// the global cadence (C_global). It carries health (overall + per-component
// subscores, evaluated on the full union so auto scheme detection is correct),
// the per-component collection intervals, collector metadata, and the
// cross-component system specs (device_model / os_info). Per-component metrics
// + history live in the per-component files, NOT here.
type GlobalSnapshot struct {
	SessionID       string             `json:"session_id"`
	Timestamp       time.Time          `json:"timestamp"`
	RefreshInterval int                `json:"refresh_interval_ms"`
	Intervals       map[string]int     `json:"intervals_ms,omitempty"`
	Health          health.HealthScore `json:"health"`
	Collectors      []CollectorInfo    `json:"collectors"`
	SystemSpecs     []collector.Metric `json:"system_specs,omitempty"`
}

// GlobalWriter periodically reads a MetricSource, evaluates health on the full
// union, and atomically writes the global snapshot. It is the only writer of
// <dir>/snapshot.json. Health, collectors, intervals and system specs are set
// by the daemon (startup hardware specs, registry metadata, derived cadence);
// collector run statuses are merged live from the scheduler on every write.
type GlobalWriter struct {
	source    MetricSource
	path      string
	interval  time.Duration
	evaluator *health.Evaluator
	sessionID string
	logger    *slog.Logger

	mu          sync.Mutex
	collectors  []CollectorInfo
	intervals   map[string]int
	systemSpecs []collector.Metric
	statusSrc   func() map[string]collector.RunStatus
}

// NewGlobalWriter creates a GlobalWriter that writes <dir>/snapshot.json at the
// given global cadence. interval <= 0 defaults to 5s.
func NewGlobalWriter(source MetricSource, dir string, interval time.Duration, logger *slog.Logger) *GlobalWriter {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	return &GlobalWriter{
		source:    source,
		path:      filepath.Join(dir, "snapshot.json"),
		interval:  interval,
		evaluator: health.NewEvaluator(health.GetScheme("auto")),
		sessionID: strconv.FormatInt(time.Now().Unix(), 10),
		logger:    logger,
	}
}

// SetCollectors sets the collector metadata written into every global snapshot.
func (w *GlobalWriter) SetCollectors(c []CollectorInfo) {
	w.mu.Lock()
	w.collectors = c
	w.mu.Unlock()
}

// SetIntervals sets the per-component collection cadence (ms) written into the
// global snapshot so consumers can align their polling.
func (w *GlobalWriter) SetIntervals(m map[string]int) {
	w.mu.Lock()
	w.intervals = m
	w.mu.Unlock()
}

// SetSystemSpecs sets the cross-component static identity specs
// (device_model / os_info) collected once at daemon startup.
func (w *GlobalWriter) SetSystemSpecs(s []collector.Metric) {
	w.mu.Lock()
	w.systemSpecs = s
	w.mu.Unlock()
}

// SetStatusSource installs a live per-collector run-status source (keyed by
// collector name), typically the scheduler's RunStatuses. Statuses are merged
// into every written snapshot's collector list.
func (w *GlobalWriter) SetStatusSource(fn func() map[string]collector.RunStatus) {
	w.mu.Lock()
	w.statusSrc = fn
	w.mu.Unlock()
}

// collectorStatusMap builds the per-collector status map for health scoring:
// collectors disabled by config are marked "disabled" (derived from the
// registry metadata — the scheduler never runs them, so its RunStatuses has
// no entry); enabled collectors carry the live run status (ok/empty/error).
// A collector that has not ticked yet maps to "" (unknown → 未采集到).
func (w *GlobalWriter) collectorStatusMap() map[string]string {
	w.mu.Lock()
	collectors, statusSrc := w.collectors, w.statusSrc
	w.mu.Unlock()

	out := make(map[string]string, len(collectors))
	for _, c := range collectors {
		if !c.Enabled {
			out[c.Name] = health.StatusDisabled
		}
	}
	if statusSrc != nil {
		for name, st := range statusSrc() {
			if _, disabled := out[name]; !disabled {
				out[name] = st.Status
			}
		}
	}
	return out
}

// Run blocks until ctx is canceled, writing a global snapshot immediately and
// then on every interval tick.
func (w *GlobalWriter) Run(ctx context.Context) {
	w.writeOnce()
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.writeOnce()
		}
	}
}

func (w *GlobalWriter) writeOnce() {
	// Skip until the cache has received at least one write (avoids an empty
	// first snapshot racing the first collector tick).
	if !w.source.Ready() {
		return
	}
	all := w.source.AllMetrics()
	score := w.evaluator.EvaluateWithStatus(all, w.collectorStatusMap())

	w.mu.Lock()
	collectors := append([]CollectorInfo(nil), w.collectors...)
	intervals := w.intervals
	systemSpecs := append([]collector.Metric(nil), w.systemSpecs...)
	statusSrc := w.statusSrc
	w.mu.Unlock()

	// Merge live collector run statuses (ok/empty/error + last error) into
	// the static registry metadata so consumers can tell "no such hardware"
	// apart from "collector is failing".
	if statusSrc != nil {
		statuses := statusSrc()
		for i := range collectors {
			if st, ok := statuses[collectors[i].Name]; ok {
				collectors[i].Status = st.Status
				collectors[i].LastError = st.LastError
			}
		}
	}

	snap := &GlobalSnapshot{
		SessionID:       w.sessionID,
		Timestamp:       time.Now(),
		RefreshInterval: int(w.interval / time.Millisecond),
		Intervals:       intervals,
		Health:          score,
		Collectors:      collectors,
		SystemSpecs:     systemSpecs,
	}
	if err := WriteJSONAtomic(w.path, snap); err != nil {
		w.logger.Error("global snapshot write failed", "error", err)
	}
}
