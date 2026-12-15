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
	jsonPath := filepath.Join(filepath.Dir(resolved), "config.json")
	if dataDir := ""; dataDir == "" {
		jsonPath = filepath.Join("/var/lib/catmonitor-console", "config.json")
	}
	cm, err := NewConfigManager(resolved, jsonPath, logger)
	if err != nil {
		logger.Error("failed to load config", "yaml", resolved, "json", jsonPath, "error", err)
		os.Exit(1)
	}
	cfg := cm.Config()
	if addrOverride != "" {
		cfg.Listen = addrOverride
	}

	// Event pipeline: ring + JSONL audit trail + optional webhook.
	events := NewEventLog(filepath.Join(cfg.DataDir, "events.jsonl"), eventRingCap, logger)
	webhook := NewWebhook(cfg.Notify.WebhookURL, 5*time.Second, logger)
	emit := func(ev Event) {
		events.Append(ev)
		if webhook != nil {
			webhook.Notify(ev)
		}
	}

	store := NewFleetStore(cfg, events, emit, logger)
	probe := NewHTTPSnapshotProbe(cfg.Poll.Timeout)
	poller := NewPoller(store, store.reg, probe, cfg.Poll, logger)
	auth := NewAuthManager(cfg.Auth.Username, cfg.Auth.Password, logger)
	llm := NewLLMClient(cfg.AI, logger)
	ai := NewAIHandler(llm, store, logger)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	go poller.Run(ctx)

	// Full-metrics history recorder (opt-in): fetches all component snapshots
	// on an interval, appends to daily JSONL files, auto-cleans old files.
	if cfg.History.Enabled {
		histRecorder := NewHistoryRecorder(probe, store.reg, cfg.History, logger)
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
		Handler:           NewServer(store, probe, cm, poller, auth, &cfg.History, ai, logger).Routes(),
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

// discardLogger is used by tests that need a silent logger.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
