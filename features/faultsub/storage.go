package faultsub

import (
	"log/slog"
	"sync"

	"github.com/Computing-Availability-Tools/CATMonitor/internal/collector"
)

// FaultStorage wraps an inner collector.Storage (e.g. exporter.CachingStorage
// wrapping JSONLStorage), implementing collector.Storage itself. On each Write
// it delegates to the inner storage (preserving JSONL + Prometheus behavior),
// then taps the metrics through FaultDetector and pushes resulting events to
// subscribers via the Dispatcher.
//
// When faultsub is disabled the daemon wires the inner storage directly, so
// this type is only constructed when the feature is opted in.
type FaultStorage struct {
	inner      collector.Storage
	detector   *FaultDetector
	dispatcher *Dispatcher
	mu         sync.RWMutex
	// active tracks the FULL set of active faults per NPU (npu_id → fault
	// type → last transition event). Snapshot() renders one event per NPU
	// from it — the highest-severity active fault. Keeping every active
	// fault is what makes recovery correct: a recovery clears only its own
	// type, and when the top fault recovers the next one is promoted
	// instead of the slot silently going empty while lower faults persist.
	active  map[string]map[FaultType]FaultEvent
	written bool // at least one Write has occurred
	logger  *slog.Logger
}

// NewFaultStorage wires the detector and dispatcher around an inner storage.
func NewFaultStorage(inner collector.Storage, det *FaultDetector, disp *Dispatcher, logger *slog.Logger) *FaultStorage {
	if logger == nil {
		logger = slog.Default()
	}
	return &FaultStorage{
		inner:      inner,
		detector:   det,
		dispatcher: disp,
		active:     make(map[string]map[FaultType]FaultEvent),
		logger:     logger,
	}
}

// Write implements collector.Storage. Scheduler calls it per collector batch.
// Errors from the inner storage are logged but not returned to the caller:
// a fault-detection miss must not abort the JSONL/Prometheus pipeline.
func (s *FaultStorage) Write(metrics []collector.Metric) error {
	if err := s.inner.Write(metrics); err != nil {
		s.logger.Error("faultsub: inner storage write failed", "error", err)
	}
	s.mu.Lock()
	s.written = true
	s.mu.Unlock()
	events := s.detector.Detect(metrics)
	for _, ev := range events {
		s.updateSnapshot(ev)
		s.dispatcher.Dispatch(ev)
	}
	return nil
}

// updateSnapshot maintains the full active set. An active fault upserts its
// (npu, type) slot; a recovery removes exactly that type — the NPU's
// rendered top fault (see Snapshot) promotes the next active fault, or
// disappears once every fault on that NPU has recovered. Only npu events
// are tracked (component-agnostic check kept simple).
func (s *FaultStorage) updateSnapshot(ev FaultEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ev.Recovered {
		if types := s.active[ev.NPUID]; types != nil {
			delete(types, ev.Type)
			if len(types) == 0 {
				delete(s.active, ev.NPUID)
			}
		}
		return
	}
	if s.active[ev.NPUID] == nil {
		s.active[ev.NPUID] = make(map[FaultType]FaultEvent)
	}
	s.active[ev.NPUID][ev.Type] = ev
}

// Snapshot returns the highest-severity active fault per NPU. Used by the
// REST GET /faultsub/snapshot endpoint. Ties on severity break by recency.
func (s *FaultStorage) Snapshot() map[string]FaultEvent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]FaultEvent, len(s.active))
	for npuID, types := range s.active {
		out[npuID] = topFault(types)
	}
	return out
}

// topFault returns the highest-severity event of a per-NPU active set;
// ties on severity break by recency.
func topFault(types map[FaultType]FaultEvent) FaultEvent {
	var best FaultEvent
	for _, ev := range types {
		if severityRank(ev.Severity) > severityRank(best.Severity) ||
			(severityRank(ev.Severity) == severityRank(best.Severity) && ev.Timestamp.After(best.Timestamp)) {
			best = ev
		}
	}
	return best
}

// Ready reports whether at least one Write has occurred (i.e. the daemon has
// done a collection cycle). Used by /-/ready.
func (s *FaultStorage) Ready() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.written
}
