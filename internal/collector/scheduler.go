package collector

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Collector run statuses — the "why is there no data" signal surfaced to
// consumers (global snapshot -> console/web). They distinguish the expected
// empty state from a broken collector that should have data.
const (
	// StatusOK: the collector produced metrics that survived the filter.
	StatusOK = "ok"
	// StatusEmpty: the collector ran cleanly but produced nothing (no such
	// hardware, or every metric was filtered out by feature scope/priority).
	StatusEmpty = "empty"
	// StatusError: the collector failed — hardware may exist but is
	// unreachable (driver down, tool missing permissions, parser broken).
	StatusError = "error"
)

// RunStatus is the last observed state of one collector.
type RunStatus struct {
	Status    string
	LastError string
	LastRun   time.Time
}

// Scheduler manages periodic collection of metrics from all registered collectors.
type Scheduler struct {
	registry   *Registry
	collectors []Collector
	storage    Storage
	logger     *slog.Logger
	wg         sync.WaitGroup
	cancel     context.CancelFunc
	filter     func([]Metric) []Metric // optional metric-selection filter (DI to avoid import cycle)

	statuses map[string]RunStatus
	statusMu sync.Mutex
}

// Storage is the interface for persisting collected metrics.
type Storage interface {
	Write(metrics []Metric) error
}

// NewScheduler creates a new Scheduler with the given registry and storage.
func NewScheduler(reg *Registry, storage Storage, logger *slog.Logger) *Scheduler {
	return &Scheduler{
		registry: reg,
		storage:  storage,
		logger:   logger,
		statuses: map[string]RunStatus{},
	}
}

// SetFilter installs a metric-selection filter applied to every batch before it
// is stored. The filter is provided by the caller (e.g. metrics.Filter) so this
// package need not import the metrics package (avoids an import cycle).
func (s *Scheduler) SetFilter(f func([]Metric) []Metric) {
	s.filter = f
}

// CollectorConfig holds per-collector configuration overrides.
type CollectorConfig struct {
	Enabled  bool          `yaml:"enabled"`
	Interval time.Duration `yaml:"interval"`
}

// Start begins periodic collection for all registered collectors.
// Each collector runs in its own goroutine with its configured interval.
func (s *Scheduler) Start(ctx context.Context, configs map[string]CollectorConfig) {
	ctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel

	s.collectors = s.registry.All()

	for _, c := range s.collectors {
		cfg, ok := configs[c.Name()]
		if !ok {
			if !c.DefaultEnabled() {
				continue
			}
			cfg = CollectorConfig{
				Enabled:  true,
				Interval: c.DefaultInterval(),
			}
		}
		if !cfg.Enabled {
			s.logger.Info("collector disabled by config", "collector", c.Name())
			continue
		}
		if cfg.Interval <= 0 {
			// Defense in depth: NewTicker panics on a non-positive
			// interval. Sources: a partial YAML entry that bypassed the
			// config merge, or direct API use of the scheduler.
			cfg.Interval = c.DefaultInterval()
			s.logger.Warn("collector interval invalid; fell back to default",
				"collector", c.Name(), "interval", cfg.Interval)
		}

		s.wg.Add(1)
		go s.runCollector(ctx, c, cfg.Interval)
	}
}

// runCollector periodically collects metrics from a single collector.
func (s *Scheduler) runCollector(ctx context.Context, c Collector, interval time.Duration) {
	defer s.wg.Done()

	s.logger.Info("starting collector", "name", c.Name(), "interval", interval)

	// Collect immediately on start.
	s.collectAndStore(c)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.logger.Info("stopping collector", "name", c.Name())
			return
		case <-ticker.C:
			s.collectAndStore(c)
		}
	}
}

// collectAndStore collects metrics from a collector and stores them.
// Failing collections are retried by design (transient sources such as a
// driver still loading recover on a later cycle), so the error log is
// transition-driven: the first failure logs at Error, an identical repeat
// at Debug, and a recovery at Info — one error line per 2s boot window
// would otherwise be log spam.
func (s *Scheduler) collectAndStore(c Collector) {
	metrics, err := c.Collect()
	if err != nil {
		prev := s.getRunStatus(c.Name())
		if prev.Status == StatusError && prev.LastError == err.Error() {
			s.logger.Debug("collection still failing", "collector", c.Name(), "error", err)
		} else {
			s.logger.Error("collection failed", "collector", c.Name(), "error", err)
		}
		s.setRunStatus(c.Name(), RunStatus{Status: StatusError, LastError: err.Error(), LastRun: time.Now()})
		return
	}
	if prev := s.getRunStatus(c.Name()); prev.Status == StatusError {
		s.logger.Info("collection recovered", "collector", c.Name())
	}
	if s.filter != nil {
		metrics = s.filter(metrics)
	}
	status := StatusEmpty
	if len(metrics) > 0 {
		status = StatusOK
	}
	s.setRunStatus(c.Name(), RunStatus{Status: status, LastRun: time.Now()})
	if len(metrics) == 0 {
		return
	}
	if err := s.storage.Write(metrics); err != nil {
		s.logger.Error("storage write failed", "collector", c.Name(), "error", err)
	}
}

// RunStatuses returns a copy of the last observed run status per collector
// (by collector name). Collectors disabled by config never appear.
func (s *Scheduler) RunStatuses() map[string]RunStatus {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	out := make(map[string]RunStatus, len(s.statuses))
	for k, v := range s.statuses {
		out[k] = v
	}
	return out
}

func (s *Scheduler) setRunStatus(name string, st RunStatus) {
	s.statusMu.Lock()
	s.statuses[name] = st
	s.statusMu.Unlock()
}

// getRunStatus returns the last observed run status of one collector.
func (s *Scheduler) getRunStatus(name string) RunStatus {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	return s.statuses[name]
}

// Stop signals all collectors to stop and waits for them to finish.
func (s *Scheduler) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
}
