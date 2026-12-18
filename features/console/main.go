package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// parseOptions handles the console command line.
func parseOptions(args []string) (configPath string, addrOverride string, err error) {
	flags := flag.NewFlagSet("catmonitor-console", flag.ContinueOnError)
	flags.StringVar(&configPath, "config", "", "console.yaml path (default: ./console.yaml, then /etc/catmonitor/console.yaml)")
	flags.StringVar(&addrOverride, "addr", "", "override the configured listen address (port taken => auto +1)")
	if err := flags.Parse(args); err != nil {
		return "", "", err
	}
	if flags.NArg() != 0 {
		return "", "", fmt.Errorf("unexpected arguments: %v", flags.Args())
	}
	return configPath, addrOverride, nil
}

// persistedConfigPath returns the config.json location: <data_dir>/config.json,
// where data_dir comes from the seed yaml (via the normal LoadConfig path, so
// defaults apply). The seed is the boot-time constant for locating the
// persisted config — the web editor only mutates nodes/groups and can never
// relocate it — which avoids the circular dependency of needing config.json
// to find config.json. An unreadable/invalid seed falls back to the built-in
// default data dir; the ConfigManager reports the seed error afterwards.
func persistedConfigPath(yamlPath string) string {
	cfg, err := LoadConfig(yamlPath)
	if err != nil {
		return filepath.Join(defaultDataDir, "config.json")
	}
	return filepath.Join(cfg.DataDir, "config.json")
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	configPath, addrOverride, err := parseOptions(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		logger.Error("invalid command line", "error", err)
		os.Exit(2)
	}

	resolved := FindConfigPath(configPath)

	// ConfigManager: config.json (persisted web changes) wins over console.yaml.
	jsonPath := persistedConfigPath(resolved)
	cm, err := NewConfigManager(resolved, jsonPath, logger)
	if err != nil {
		logger.Error("failed to load config", "yaml", resolved, "json", jsonPath, "error", err)
		os.Exit(1)
	}
	cfg := cm.Config()
	if addrOverride != "" {
		cfg.Listen = addrOverride
	}

	// Event pipeline: ring + JSONL audit trail + optional webhook + AI summary.
	// The emit closure references ai/store which are defined below (Go
	// closures capture by reference), so we declare them first.
	events := NewEventLog(filepath.Join(cfg.DataDir, "events.jsonl"), eventRingCap, logger)
	webhook := NewWebhook(cfg.Notify.WebhookURL, 5*time.Second, logger)
	var ai *AIHandler
	var store *FleetStore
	emit := func(ev Event) {
		events.Append(ev)
		if webhook != nil {
			webhook.Notify(ev)
		}
		if ai != nil {
			ai.SummarizeEvent(ev, buildEventContext(store, ev))
		}
	}

	store = NewFleetStore(cfg, events, emit, logger)
	probe := NewHTTPSnapshotProbe(cfg.Poll.Timeout)
	poller := NewPoller(store, store.reg, probe, cfg.Poll, logger)
	auth := NewAuthManager(cfg.Auth.Username, cfg.Auth.Password, logger)
	llm := NewLLMClient(cfg.AI, logger)
	ai = NewAIHandler(llm, store, logger)

	// TrendTracker: console's own in-memory ring buffers for real-time
	// charts. Fed by the history recorder; served via the component API
	// (replaces the daemon's history — console is independent of the
	// daemon's TrackedSeries, so web's series are never modified).
	trend := NewTrendTracker(60, logger)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	go poller.Run(ctx)

	// Full-metrics history recorder (opt-in): fetches all component snapshots
	// on an interval, feeds TrendTracker, appends to daily JSONL files,
	// auto-cleans old files.
	if cfg.History.Enabled {
		histRecorder := NewHistoryRecorder(probe, store.reg, cfg.History, trend, logger)
		go histRecorder.Run(ctx)
	}

	// Group-level alert checks run on the same cadence as node polling.
	if len(cfg.Groups) > 0 {
		go func() {
			ticker := time.NewTicker(cfg.Poll.Interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					store.CheckGroups()
				}
			}
		}()
	}

	listener, bound, err := listenWithFallback(cfg.Listen, logger)
	if err != nil {
		logger.Error("failed to listen", "addr", cfg.Listen, "error", err)
		os.Exit(1)
	}
	server := &http.Server{
		Handler:           NewServer(store, probe, cm, poller, auth, &cfg.History, ai, trend, logger).Routes(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	errorsCh := make(chan error, 1)
	go func() {
		logger.Info("console server starting",
			"addr", bound, "nodes", len(cfg.Nodes), "config", resolved,
			"poll_interval", cfg.Poll.Interval.String(), "offline_after", cfg.Poll.OfflineAfter.String())
		errorsCh <- server.Serve(listener)
	}()
	select {
	case <-ctx.Done():
	case serveErr := <-errorsCh:
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			logger.Error("console server failed", "error", serveErr)
		}
		cancel()
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	_ = server.Shutdown(shutdownCtx)
}

// listenWithFallback binds the requested address, falling back to +1 ports
// on EADDRINUSE (mirrors features/web/main.go).
func listenWithFallback(initialAddr string, logger *slog.Logger) (net.Listener, string, error) {
	host, portString, err := net.SplitHostPort(initialAddr)
	if err != nil {
		listener, listenErr := net.Listen("tcp", initialAddr)
		return listener, initialAddr, listenErr
	}
	port, err := strconv.Atoi(portString)
	if err != nil {
		listener, listenErr := net.Listen("tcp", initialAddr)
		return listener, initialAddr, listenErr
	}
	addr := initialAddr
	for {
		listener, listenErr := net.Listen("tcp", addr)
		if listenErr == nil {
			return listener, addr, nil
		}
		if !errors.Is(listenErr, syscall.EADDRINUSE) {
			return nil, addr, listenErr
		}
		logger.Warn("port in use, trying next", "addr", addr)
		port++
		addr = net.JoinHostPort(host, strconv.Itoa(port))
	}
}

// buildEventContext gathers the node's current state for the AI to analyze
// when an event fires.
func buildEventContext(store *FleetStore, ev Event) string {
	if store == nil {
		return "节点数据不可用"
	}
	d, ok := store.NodeDetail(ev.Node)
	if !ok {
		return "节点数据不可用"
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("节点: %s, 状态: %s\n", ev.Node, d.Node.Status))
	if d.Snapshot != nil {
		sb.WriteString(fmt.Sprintf("健康分: %d, 等级: %s\n", d.Snapshot.Health.Score, d.Snapshot.Health.Grade))
		for comp, cs := range d.Snapshot.Health.Components {
			sb.WriteString(fmt.Sprintf("  %s: %d/%d\n", comp, cs.Score, cs.Max))
			for _, ded := range cs.Deductions {
				sb.WriteString(fmt.Sprintf("    扣分: %s -%.1f\n", ded.Rule, ded.Penalty))
			}
		}
	}
	return sb.String()
}

// discardLogger is used by tests that need a silent logger.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
