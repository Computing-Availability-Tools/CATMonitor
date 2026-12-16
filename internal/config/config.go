package config

import (
	"fmt"
	"os"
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
	MaxFileAge time.Duration `yaml:"max_file_age"`
	Rotation   string        `yaml:"rotation"`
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
		Storage: StorageConfig{DataDir: platform.DataDir(), MaxFileAge: 168 * time.Hour, Rotation: "daily"},
		Health:  HealthConfig{Enabled: true, WeightScheme: "auto"},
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
	if err := stress.ValidateConfig(cfg.Stress); err != nil {
		return nil, fmt.Errorf("invalid stress configuration: %w", err)
	}
	return cfg, nil
}
