package main

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Poller runs one goroutine per node pulling the global snapshot at the
// node's cadence. A bounded semaphore caps in-flight requests
// (max_concurrency). Every outcome flows through FleetStore, which owns the
// state machines; the poller itself keeps no per-node state beyond the
// per-node cancel map for dynamic add/remove.
type Poller struct {
	store    *FleetStore
	reg      *Registry
	probe    Probe
	cfg      PollConfig
	logger   *slog.Logger
	sem      chan struct{}
	ctx      context.Context
	mu       sync.Mutex
	nodeDone map[string]context.CancelFunc
}

// NewPoller builds the poll loop for the configured nodes.
func NewPoller(store *FleetStore, reg *Registry, probe Probe, cfg PollConfig, logger *slog.Logger) *Poller {
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = defaultMaxConcurrency
	}
	return &Poller{
		store:    store,
		reg:      reg,
		probe:    probe,
		cfg:      cfg,
		logger:   logger,
		sem:      make(chan struct{}, cfg.MaxConcurrency),
		nodeDone: map[string]context.CancelFunc{},
	}
}

// Run blocks until ctx is canceled, polling every configured node forever
// (offline nodes keep being polled — that is how recovery is detected).
func (p *Poller) Run(ctx context.Context) {
	p.ctx = ctx
	for _, v := range p.reg.Views() {
		p.startNodeLoop(ctx, v.Name, v.Addr, v.Interval)
	}
	p.logger.Info("poller started", "nodes", len(p.reg.Views()), "interval", p.cfg.Interval.String(),
		"timeout", p.cfg.Timeout.String(), "max_concurrency", p.cfg.MaxConcurrency)
	<-ctx.Done()
}

// AddNode starts polling a newly registered node.
func (p *Poller) AddNode(name, addr string, interval time.Duration) {
	if p.ctx == nil {
		return
	}
	p.startNodeLoop(p.ctx, name, addr, interval)
	p.logger.Info("poller: node added", "name", name)
}

// RemoveNode stops polling a node.
func (p *Poller) RemoveNode(name string) {
	p.mu.Lock()
	if cancel, ok := p.nodeDone[name]; ok {
		cancel()
		delete(p.nodeDone, name)
	}
	p.mu.Unlock()
	p.logger.Info("poller: node removed", "name", name)
}

func (p *Poller) startNodeLoop(ctx context.Context, name, addr string, interval time.Duration) {
	p.mu.Lock()
	if _, exists := p.nodeDone[name]; exists {
		p.mu.Unlock()
		return
	}
	nodeCtx, cancel := context.WithCancel(ctx)
	p.nodeDone[name] = cancel
	p.mu.Unlock()
	go p.nodeLoop(nodeCtx, name, addr, interval)
}

// nodeLoop polls one node: an immediate first pull, then a fixed ticker.
func (p *Poller) nodeLoop(ctx context.Context, name, addr string, interval time.Duration) {
	if interval <= 0 {
		interval = p.cfg.Interval
	}
	p.pollNode(ctx, name, addr)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.pollNode(ctx, name, addr)
		}
	}
}

// pollNode performs one bounded, time-limited pull of a node.
func (p *Poller) pollNode(ctx context.Context, name, addr string) {
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-p.sem }()

	ctx2, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()

	snap, err := p.probe.FetchGlobal(ctx2, addr)
	if err != nil {
		p.store.RecordFailure(name)
		return
	}
	p.store.UpdateNode(name, snap)
}
