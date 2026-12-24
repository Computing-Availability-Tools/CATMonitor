package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/features/stress"
	"github.com/Computing-Availability-Tools/CATMonitor/internal/platform"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Server          ServerConfig            `yaml:"server"`
	Collectors      map[string]CollectorCfg `yaml:"collectors"`
	Storage         StorageConfig           `yaml:"storage"`
	Health          HealthConfig            `yaml:"health"`
	Stress          stress.Config           `yaml:"stress"`
	Collection      CollectionConfig        `yaml:"collection"`
	Features        []string                `yaml:"features"`
	FaultSub        FaultSubConfig          `yaml:"faultsub"`
	StragglerOutput StragglerOutputConfig   `yaml:"straggler_output"`
	Snapshot        SnapshotConfig          `yaml:"snapshot"`
	Exporter        ExporterConfig          `yaml:"exporter"`
}

type ServerConfig struct {
	Type string `yaml:"type"`
}
type CollectorCfg struct {
	Enabled  bool          `yaml:"enabled"`
	Interval time.Duration `yaml:"interval"`
}
type StorageConfig struct {
	DataDir    string        `yaml:"data_dir"`
	MaxFileAge RetentionDays `yaml:"max_file_age"`
	Rotation   string        `yaml:"rotation"`
}

// RetentionDays is a retention length in whole days, shared by the daemon
// (storage.max_file_age) and the console (history.retention). The YAML value
// must use the day unit only ("3d"); "0d" keeps files forever. Sub-day
// precision is rejected on purpose: both users age files from the date
// embedded in the file name and run cleanup on calendar-day rollover or
// periodic sweeps, so anything finer than a day would silently round up
// anyway.
type RetentionDays int

// Duration converts the retention to a time.Duration (0 = keep forever).
func (d RetentionDays) Duration() time.Duration {
	return time.Duration(d) * 24 * time.Hour
}

// String renders the day form ("3d") for logs and errors.
func (d RetentionDays) String() string {
	return strconv.Itoa(int(d)) + "d"
}

// UnmarshalYAML enforces the day-suffixed form ("3d"): the value must be a
// scalar whose digits are suffixed with a single "d". Legacy hour-style
// values such as "168h" are rejected with a migration hint.
func (d *RetentionDays) UnmarshalYAML(node *yaml.Node) error {
	n, ok := parseDays(node.Value)
	if !ok {
		return fmt.Errorf("retention %q 仅支持天单位, 格式如 \"3d\" (\"0d\" 永久保留; 旧的时长写法如 \"168h\" 需改为 \"7d\")", node.Value)
	}
	*d = RetentionDays(n)
	return nil
}

func parseDays(s string) (int, bool) {
	if !strings.HasSuffix(s, "d") {
		return 0, false
	}
	num := strings.TrimSuffix(s, "d")
	if num == "" {
		return 0, false
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

type HealthConfig struct {
	Enabled      bool   `yaml:"enabled"`
	WeightScheme string `yaml:"weight_scheme"`
}
type CollectionConfig struct {
	MinPriority string `yaml:"min_priority"`
}

type FaultSubConfig struct {
	Enabled        bool             `yaml:"enabled"`
	RestAddr       string           `yaml:"rest_addr"`
	WebhookTimeout time.Duration    `yaml:"webhook_timeout"`
	WebhookRetry   int              `yaml:"webhook_retry"`
	EventBuffer    int              `yaml:"event_buffer"`
	Defaults       FaultSubDefaults `yaml:"defaults"`
	Rules          map[string]bool  `yaml:"rules"`
}
type FaultSubDefaults struct {
	DebounceMs  int    `yaml:"debounce_ms"`
	MinSeverity string `yaml:"min_severity"`
}
type StragglerOutputConfig struct {
	Enabled       bool          `yaml:"enabled"`
	DataDir       string        `yaml:"data_dir"`
	Retention     time.Duration `yaml:"retention"`
	FlushInterval time.Duration `yaml:"flush_interval"`
	Metrics       []string      `yaml:"metrics"`
}
type SnapshotConfig struct {
	Enabled bool   `yaml:"enabled"`
	Dir     string `yaml:"dir"`
}

// ExporterConfig configures the daemon's built-in Prometheus/snapshot HTTP
// exporter. The default keeps the historical :19320; deployments behind a
// NAT that maps a dedicated public port range to each machine (fleet
// topologies) override it so remote consumers such as catmonitor-console can
// reach the node.
type ExporterConfig struct {
	Addr string `yaml:"addr"`
}

type legacyStressConfig struct {
	Enabled    bool   `yaml:"enabled"`
	ScriptPath string `yaml:"script_path"`
	Benchmarks map[string]struct {
		ResultDir string `yaml:"result_dir"`
	} `yaml:"benchmarks"`
}

func (c legacyStressConfig) usesLegacyExecutionFields() bool {
	if c.ScriptPath != "" {
		return true
	}
	for _, benchmark := range c.Benchmarks {
		if benchmark.ResultDir != "" {
			return true
		}
	}
	return false
}

func validateLegacyStressCompatibility(data []byte) error {
	var probe struct {
		Stress legacyStressConfig `yaml:"stress"`
		Health struct {
			Stress *legacyStressConfig `yaml:"stress"`
		} `yaml:"health"`
	}
	if err := yaml.Unmarshal(data, &probe); err != nil {
		return err
	}
	if probe.Stress.Enabled && probe.Stress.usesLegacyExecutionFields() {
		return fmt.Errorf("legacy stress configuration is not supported; regenerate the V2 stress configuration")
	}
	if probe.Health.Stress != nil && probe.Health.Stress.Enabled {
		return fmt.Errorf("legacy health.stress configuration is not supported; migrate to the V2 top-level stress configuration")
	}
	return nil
}
func Default() *Config {
	return &Config{
		Server: ServerConfig{Type: "auto"},
		Collectors: map[string]CollectorCfg{
			"chassis": {Enabled: true, Interval: 3 * time.Second},
			"cpu":     {Enabled: true, Interval: 3 * time.Second},
			"memory":  {Enabled: true, Interval: 3 * time.Second},
			"disk":    {Enabled: true, Interval: 5 * time.Second},
			"gpu":     {Enabled: true, Interval: 3 * time.Second},
			"npu":     {Enabled: true, Interval: 3 * time.Second},
			"network": {Enabled: true, Interval: 3 * time.Second},
		},
		Storage: StorageConfig{DataDir: platform.DataDir(), MaxFileAge: 3, Rotation: "daily"},
		Health:  HealthConfig{Enabled: true, WeightScheme: "auto"},
		// The deployed default keeps Low diagnostics off at BOTH gates
		// (collection + filter); see metrics.IsWanted / Catalog.Selected.
		Collection: CollectionConfig{MinPriority: "medium"},
		Stress: stress.Config{
			Enabled: false, WebEnabled: false,
			ControlSocket:     "/run/catmonitor/control.sock",
			ReportPath:        platform.DataDir() + "/stress/stress-latest.json",
			DefaultBenchmarks: []string{"stream"},
			Executor:          stress.ExecutorConfig{Type: "docker_exec", DockerBinary: "/usr/bin/docker", DockerSocket: "/var/run/docker.sock"},
			Benchmarks: map[string]stress.BenchmarkConfig{
				"stream":   {Plugin: "stream", Container: "catmonitor-stress-cpu", User: "65532:65532", Timeout: time.Minute},
				"hpl":      {Plugin: "hpl", Container: "catmonitor-stress-cpu", User: "65532:65532", Timeout: 2 * time.Hour},
				"hpcg":     {Plugin: "hpcg", Container: "catmonitor-stress-cpu", User: "65532:65532", Timeout: 3 * time.Minute},
				"npu_burn": {Plugin: "npu_burn", Container: "catmonitor-stress-npu", Timeout: 2 * time.Hour},
			},
		},
		FaultSub: FaultSubConfig{
			Enabled: false, RestAddr: ":9101", WebhookTimeout: 5 * time.Second,
			WebhookRetry: 1, EventBuffer: 1024,
			Defaults: FaultSubDefaults{DebounceMs: 0, MinSeverity: "warning"},
		},
		StragglerOutput: StragglerOutputConfig{
			Enabled: false, DataDir: platform.DataDir() + "/straggler",
			Retention: 15 * 24 * time.Hour, FlushInterval: 60 * time.Second,
		},
		Snapshot: SnapshotConfig{Enabled: false, Dir: platform.DataDir() + "/snapshot"},
		Exporter: ExporterConfig{Addr: ":19320"},
	}
}

func Load(path string) (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file %s: %w", path, err)
	}
	if err := validateLegacyStressCompatibility(data); err != nil {
		return nil, fmt.Errorf("failed to parse config file %s: %w", path, err)
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config file %s: %w", path, err)
	}
	mergeCollectorEntryDefaults(cfg, data)
	if err := stress.ValidateConfig(cfg.Stress); err != nil {
		return nil, fmt.Errorf("invalid stress configuration: %w", err)
	}
	return cfg, nil
}

// mergeCollectorEntryDefaults repairs the collectors map after unmarshal.
// yaml.v3 REPLACES map entries wholesale instead of merging them
// field-by-field: a YAML entry setting only one field (`cpu: {enabled:
// true}`) silently drops the other default — interval becomes 0 (time
// .NewTicker panics) or enabled becomes false (collector silently
// disabled). For every entry the YAML actually provides, omitted fields
// are backfilled from Default()'s entries. An explicit `enabled: false`
// keeps disabling (the presence probe distinguishes omitted from false);
// an interval <= 0 is always invalid and backfilled too. Entries absent
// from the YAML keep their Default() values untouched.
func mergeCollectorEntryDefaults(cfg *Config, data []byte) {
	var probe struct {
		Collectors map[string]struct {
			Enabled  *bool          `yaml:"enabled"`
			Interval *time.Duration `yaml:"interval"`
		} `yaml:"collectors"`
	}
	if err := yaml.Unmarshal(data, &probe); err != nil {
		return // malformed yaml is reported by the main unmarshal
	}
	if len(probe.Collectors) == 0 {
		return // no collectors section: every entry keeps its Default()
	}
	defs := Default()
	for name, entry := range cfg.Collectors {
		def, known := defs.Collectors[name]
		if !known {
			continue // unknown collector name: nothing to backfill from
		}
		p, provided := probe.Collectors[name]
		if !provided {
			continue // entry came from Default(), not the yaml: already complete
		}
		if p.Enabled == nil {
			entry.Enabled = def.Enabled
		}
		if entry.Interval <= 0 {
			entry.Interval = def.Interval
		}
		cfg.Collectors[name] = entry
	}
}
