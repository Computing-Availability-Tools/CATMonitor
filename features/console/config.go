package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/internal/config"
	"gopkg.in/yaml.v3"
)

// nodePattern bounds node/group names to URL-safe identifiers: they appear
// as path segments in the console API and UI. Uppercase allowed (group names
// like "LLM-Train" are business labels, not hostnames).
var nodePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

const (
	defaultListen         = ":19324"
	defaultInterval       = 15 * time.Second
	defaultTimeout        = 5 * time.Second
	defaultOfflineAfter   = 45 * time.Second
	defaultMaxConcurrency = 16
	defaultDataDir        = "/var/lib/catmonitor-console"
	defaultThreshold      = 60
	defaultExporterPort   = "19320"

	// eventRingCap is the in-memory recent-events ring served by
	// GET /api/v1/events.
	eventRingCap = 500
	// scoreHistoryCap is the per-node health-score ring (240 points ≈ 1h at
	// the default 15s poll), reserved for Phase 1 trend charts.
	scoreHistoryCap = 240
	// failLimit is the consecutive-failure count that transitions a node to
	// offline (the time-based offline_after may fire earlier).
	failLimit = 3
)

// PollConfig controls the pull loop.
type PollConfig struct {
	Interval       time.Duration `yaml:"interval"`
	Timeout        time.Duration `yaml:"timeout"`
	OfflineAfter   time.Duration `yaml:"offline_after"`
	MaxConcurrency int           `yaml:"max_concurrency"`
}

// AlertConfig controls threshold alerting.
type AlertConfig struct {
	HealthThreshold int `yaml:"health_threshold"`
}

// NotifyConfig controls outbound notifications.
type NotifyConfig struct {
	WebhookURL string `yaml:"webhook_url"`
}

// NodeConfig is one statically configured managed node.
type NodeConfig struct {
	Name     string            `yaml:"name" json:"name"`
	Addr     string            `yaml:"addr" json:"addr"`
	Interval time.Duration     `yaml:"interval" json:"interval,omitempty"`
	Labels   map[string]string `yaml:"labels" json:"labels,omitempty"`
	// WebURL optionally points at the node's catmonitor-web dashboard. NAT
	// deployments put it on a mapped public port; the UI renders a jump
	// button when set.
	WebURL string `yaml:"web_url" json:"web_url,omitempty"`
}

// GroupConfig defines a business group (e.g. "LLM training cluster").
// Members are resolved from an explicit node list and/or a label selector.
type GroupConfig struct {
	Name        string            `yaml:"name" json:"name"`
	Description string            `yaml:"description" json:"description,omitempty"`
	Nodes       []string          `yaml:"nodes" json:"nodes,omitempty"`
	Selector    map[string]string `yaml:"selector" json:"selector,omitempty"`
	// NodeCards maps node names to the card IDs that belong to this group
	// (per-node card assignment for heterogeneous deployments where
	// different nodes contribute different cards to the same job).
	NodeCards map[string][]string `yaml:"node_cards" json:"node_cards,omitempty"`
	Alert     GroupAlertConfig    `yaml:"alert" json:"alert"`
}

// GroupAlertConfig sets group-level thresholds (edge-triggered).
type GroupAlertConfig struct {
	MinOnline      int     `yaml:"min_online" json:"min_online,omitempty"`             // alert when online nodes < this
	MinOnlineRatio float64 `yaml:"min_online_ratio" json:"min_online_ratio,omitempty"` // alert when online/total < this (0-1)
	MinAvgScore    int     `yaml:"min_avg_score" json:"min_avg_score,omitempty"`       // alert when avg health score < this
}

// AuthConfig sets the admin credentials for session login.
// Empty password disables auth (all APIs open, backward compatible).
type AuthConfig struct {
	Username string `yaml:"username" json:"username"`
	Password string `yaml:"password" json:"-"`
}

// HistoryConfig controls the full-metrics historical recorder.
type HistoryConfig struct {
	Enabled   bool                 `yaml:"enabled" json:"enabled"`
	Interval  time.Duration        `yaml:"interval" json:"interval"`
	Retention config.RetentionDays `yaml:"retention" json:"retention"`
	Dir       string               `yaml:"dir" json:"dir"`
}

// ConsoleConfig mirrors configs/console.yaml.
type ConsoleConfig struct {
	Listen  string        `yaml:"listen"`
	Poll    PollConfig    `yaml:"poll"`
	DataDir string        `yaml:"data_dir"`
	Alert   AlertConfig   `yaml:"alert"`
	Notify  NotifyConfig  `yaml:"notify"`
	Auth    AuthConfig    `yaml:"auth"`
	History HistoryConfig `yaml:"history"`
	AI      AIConfig      `yaml:"ai"`
	Nodes   []NodeConfig  `yaml:"nodes"`
	Groups  []GroupConfig `yaml:"groups"`
}

// DefaultConfig returns the configuration defaults documented in
// console_SPEC.md §5.
func DefaultConfig() ConsoleConfig {
	return ConsoleConfig{
		Listen:  defaultListen,
		Poll:    PollConfig{Interval: defaultInterval, Timeout: defaultTimeout, OfflineAfter: defaultOfflineAfter, MaxConcurrency: defaultMaxConcurrency},
		DataDir: defaultDataDir,
		Alert:   AlertConfig{HealthThreshold: defaultThreshold},
		// History stays opt-in (enabled=false when the yaml omits the
		// section); the day-unit retention and interval defaults are preset
		// so a minimal history section only needs `enabled: true`.
		History: HistoryConfig{Interval: 15 * time.Second, Retention: 3},
		Nodes:   nil,
	}
}

// FindConfigPath resolves the config file: explicit flag first, then the
// working directory, then the platform default location.
func FindConfigPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	for _, p := range []string{"console.yaml", "/etc/catmonitor/console.yaml"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// LoadConfig reads and validates a console.yaml. Fields left unset keep their
// defaults (yaml.Unmarshal only overwrites present keys).
func LoadConfig(path string) (*ConsoleConfig, error) {
	cfg := DefaultConfig()
	if path == "" {
		return nil, fmt.Errorf("no config file found (pass -config)")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	normalize(&cfg)
	if err := validate(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// normalize fills derived fields: the exporter port is appended to node
// addresses given without one, and missing label maps become empty maps.
func normalize(cfg *ConsoleConfig) {
	if cfg.Listen == "" {
		cfg.Listen = defaultListen
	}
	if cfg.DataDir == "" {
		cfg.DataDir = defaultDataDir
	}
	if cfg.Poll.Interval <= 0 {
		cfg.Poll.Interval = defaultInterval
	}
	if cfg.Poll.Timeout <= 0 {
		cfg.Poll.Timeout = defaultTimeout
	}
	if cfg.Poll.OfflineAfter <= 0 {
		cfg.Poll.OfflineAfter = defaultOfflineAfter
	}
	if cfg.Poll.MaxConcurrency <= 0 {
		cfg.Poll.MaxConcurrency = defaultMaxConcurrency
	}
	if cfg.Alert.HealthThreshold <= 0 {
		cfg.Alert.HealthThreshold = defaultThreshold
	}
	for i := range cfg.Nodes {
		n := &cfg.Nodes[i]
		if n.Addr != "" && !hasPort(n.Addr) {
			n.Addr = n.Addr + ":" + defaultExporterPort
		}
		if n.Interval == 0 {
			n.Interval = cfg.Poll.Interval
		}
		if n.Labels == nil {
			n.Labels = map[string]string{}
		}
	}
}

func hasPort(addr string) bool {
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			return true
		}
		if addr[i] == '/' || addr[i] == ' ' {
			return false
		}
	}
	return false
}

// validate rejects configurations that would misbehave at runtime.
func validate(cfg *ConsoleConfig) error {
	if cfg.Poll.Timeout >= cfg.Poll.Interval {
		return fmt.Errorf("poll.timeout (%s) must be shorter than poll.interval (%s)", cfg.Poll.Timeout, cfg.Poll.Interval)
	}
	if cfg.Poll.OfflineAfter < cfg.Poll.Interval {
		return fmt.Errorf("poll.offline_after (%s) must be >= poll.interval (%s)", cfg.Poll.OfflineAfter, cfg.Poll.Interval)
	}
	if cfg.Alert.HealthThreshold < 0 || cfg.Alert.HealthThreshold > 100 {
		return fmt.Errorf("alert.health_threshold (%d) must be within 0-100", cfg.Alert.HealthThreshold)
	}
	seen := map[string]bool{}
	for _, n := range cfg.Nodes {
		if !nodePattern.MatchString(n.Name) {
			return fmt.Errorf("node name %q must match %s", n.Name, nodePattern.String())
		}
		if seen[n.Name] {
			return fmt.Errorf("duplicate node name %q", n.Name)
		}
		seen[n.Name] = true
		if n.Addr == "" {
			return fmt.Errorf("node %q has no addr", n.Name)
		}
		if n.Interval < time.Second {
			return fmt.Errorf("node %q interval (%s) must be >= 1s", n.Name, n.Interval)
		}
		if n.WebURL != "" && !strings.HasPrefix(n.WebURL, "http://") && !strings.HasPrefix(n.WebURL, "https://") {
			return fmt.Errorf("node %q web_url must start with http:// or https://", n.Name)
		}
	}
	for _, g := range cfg.Groups {
		if !nodePattern.MatchString(g.Name) {
			return fmt.Errorf("group name %q must match %s", g.Name, nodePattern.String())
		}
		if len(g.Nodes) == 0 && len(g.Selector) == 0 {
			return fmt.Errorf("group %q must have nodes list or selector", g.Name)
		}
		if g.Alert.MinOnlineRatio < 0 || g.Alert.MinOnlineRatio > 1 {
			return fmt.Errorf("group %q min_online_ratio (%.2f) must be 0-1", g.Name, g.Alert.MinOnlineRatio)
		}
		if g.Alert.MinAvgScore < 0 || g.Alert.MinAvgScore > 100 {
			return fmt.Errorf("group %q min_avg_score (%d) must be 0-100", g.Name, g.Alert.MinAvgScore)
		}
	}
	return nil
}
