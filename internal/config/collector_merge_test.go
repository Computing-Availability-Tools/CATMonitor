package config

import (
	"testing"
	"time"
)

// yaml.v3 replaces map entries wholesale instead of merging them
// field-by-field: a partial `cpu: {enabled: true}` used to drop the default
// interval (0 → NewTicker panic) and a partial `cpu: {interval: 5s}` used
// to drop enabled (silent disable). Load now backfills omitted fields from
// Default() while keeping explicit values — including an explicit
// `enabled: false` — intact.
func TestPartialCollectorEntryMerge(t *testing.T) {
	cases := []struct {
		name        string
		yaml        string
		wantEnabled bool
		wantGap     time.Duration
	}{
		{"only enabled: interval backfilled", "collectors:\n  cpu:\n    enabled: true\n", true, 3 * time.Second},
		{"only interval: enabled backfilled", "collectors:\n  cpu:\n    interval: 5s\n", true, 5 * time.Second},
		{"explicit disabled: stays disabled", "collectors:\n  cpu:\n    enabled: false\n", false, 3 * time.Second},
		{"explicit zero interval: backfilled", "collectors:\n  cpu:\n    enabled: true\n    interval: 0s\n", true, 3 * time.Second},
		{"full entry: user values stand", "collectors:\n  cpu:\n    enabled: true\n    interval: 7s\n", true, 7 * time.Second},
	}
	for _, tc := range cases {
		cfg, err := Load(writeCfg(t, tc.yaml))
		if err != nil {
			t.Fatalf("%s: Load: %v", tc.name, err)
		}
		got := cfg.Collectors["cpu"]
		if got.Enabled != tc.wantEnabled {
			t.Errorf("%s: enabled = %v, want %v", tc.name, got.Enabled, tc.wantEnabled)
		}
		if got.Interval != tc.wantGap {
			t.Errorf("%s: interval = %v, want %v", tc.name, got.Interval, tc.wantGap)
		}
	}

	// Entries the YAML does not mention keep their Default() values.
	cfg, err := Load(writeCfg(t, "collectors:\n  cpu:\n    enabled: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Collectors["memory"].Interval != 3*time.Second || !cfg.Collectors["memory"].Enabled {
		t.Errorf("untouched entry memory = %+v, want the default", cfg.Collectors["memory"])
	}
	if cfg.Collectors["disk"].Interval != 5*time.Second {
		t.Errorf("untouched entry disk interval = %v, want default 5s", cfg.Collectors["disk"].Interval)
	}
	if len(cfg.Collectors) != 7 {
		t.Errorf("collectors = %d entries, want the 7 defaults", len(cfg.Collectors))
	}
}

// A config with no collectors section at all keeps every Default() entry.
func TestNoCollectorsSectionKeepsDefaults(t *testing.T) {
	cfg, err := Load(writeCfg(t, "server:\n  type: auto\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Collectors) != 7 || !cfg.Collectors["cpu"].Enabled || cfg.Collectors["cpu"].Interval != 3*time.Second {
		t.Errorf("defaults not preserved: %+v", cfg.Collectors)
	}
}
