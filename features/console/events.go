package main

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Console event types (edge-triggered state transitions, see console_SPEC §2.4).
const (
	eventNodeOffline    = "node_offline"
	eventNodeBackOnline = "node_back_online"
	eventNodeCritical   = "node_critical"
	eventNodeRecovered  = "node_recovered"
)

// DeductionInfo is one health deduction, enriched with the component it came
// from so the UI can show "npu: temperature −8".
type DeductionInfo struct {
	Component string  `json:"component"`
	Rule      string  `json:"rule"`
	Penalty   float64 `json:"penalty"`
}

// Event is a console alert event: persisted to <data_dir>/events.jsonl,
// kept in the in-memory ring for GET /api/v1/events, and optionally pushed
// to the notify webhook.
type Event struct {
	Time   time.Time         `json:"time"`
	Node   string            `json:"node"`
	Labels map[string]string `json:"labels,omitempty"`
	Type   string            `json:"type"`
	From   string            `json:"from"`
	To     string            `json:"to"`
	Score  int               `json:"score,omitempty"`
	Detail []DeductionInfo   `json:"detail,omitempty"`
	// AISummary is the LLM-generated root-cause analysis, filled
	// asynchronously after the event fires (may be empty briefly).
	AISummary string `json:"ai_summary,omitempty"`
}

// EventLog keeps the recent-event ring and appends every event to a JSONL
// file. The file is the audit trail (restart-safe); the ring is the query
// surface. Writes are low-frequency (transitions only), so one
// open-append-close per event is fine.
type EventLog struct {
	mu     sync.Mutex
	path   string
	ring   []Event
	cap    int
	logger *slog.Logger
}

// NewEventLog creates the ring and ensures the JSONL directory exists. A
// failed directory creation only downgrades persistence (ring still works).
func NewEventLog(path string, ringCap int, logger *slog.Logger) *EventLog {
	if ringCap <= 0 {
		ringCap = eventRingCap
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			logger.Warn("event log dir unavailable; events stay in memory", "dir", dir, "error", err)
		}
	}
	return &EventLog{path: path, cap: ringCap, logger: logger}
}

// Append records an event: ring first (query path never fails), then JSONL.
func (l *EventLog) Append(ev Event) {
	l.mu.Lock()
	l.ring = append(l.ring, ev)
	if len(l.ring) > l.cap {
		l.ring = l.ring[len(l.ring)-l.cap:]
	}
	l.mu.Unlock()

	if l.path == "" {
		return
	}
	data, err := json.Marshal(ev)
	if err != nil {
		l.logger.Error("event marshal failed", "error", err)
		return
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		l.logger.Warn("event log append failed", "path", l.path, "error", err)
		return
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		l.logger.Warn("event log write failed", "path", l.path, "error", err)
	}
}

// Recent returns up to n events, newest first.
func (l *EventLog) Recent(n int) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n <= 0 || n > len(l.ring) {
		n = len(l.ring)
	}
	out := make([]Event, 0, n)
	for i := len(l.ring) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, l.ring[i])
	}
	return out
}

// UpdateAISummary fills in the AI-generated summary for a matching event in
// the ring buffer (found by timestamp+node+type). Called asynchronously by
// the AIHandler after the LLM responds.
func (l *EventLog) UpdateAISummary(ts time.Time, node, evType, summary string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.ring {
		if l.ring[i].Time.Equal(ts) && l.ring[i].Node == node && l.ring[i].Type == evType {
			l.ring[i].AISummary = summary
			return
		}
	}
}

// Count returns the number of events currently in the ring.
func (l *EventLog) Count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.ring)
}
