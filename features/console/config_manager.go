package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"gopkg.in/yaml.v3"
)

// ConfigManager owns the effective console configuration and its persistence.
// console.yaml is the seed (first boot); after the first web-based change the
// full effective config is persisted to <data_dir>/config.json and becomes the
// source of truth on subsequent boots.
type ConfigManager struct {
	mu     sync.Mutex
	path   string
	config *ConsoleConfig
	logger *slog.Logger
}

// NewConfigManager loads the effective config: jsonPath wins over yamlPath.
func NewConfigManager(yamlPath, jsonPath string, logger *slog.Logger) (*ConfigManager, error) {
	m := &ConfigManager{path: jsonPath, logger: logger}

	if data, err := os.ReadFile(jsonPath); err == nil {
		cfg := DefaultConfig()
		if err := yaml.Unmarshal(data, &cfg); err == nil {
			// JSON is valid YAML; parse succeeded — use it.
			normalize(&cfg)
			if err := validate(&cfg); err != nil {
				return nil, fmt.Errorf("invalid persisted config %s: %w", jsonPath, err)
			}
			m.config = &cfg
			logger.Info("config loaded from persisted state", "path", jsonPath)
			return m, nil
		}
		logger.Warn("config.json unreadable; falling back to yaml seed", "path", jsonPath, "error", err)
	}

	// Fall back to the yaml seed.
	if yamlPath == "" {
		return nil, fmt.Errorf("no config file found")
	}
	data, err := os.ReadFile(yamlPath)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg := DefaultConfig()
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", yamlPath, err)
	}
	normalize(&cfg)
	if err := validate(&cfg); err != nil {
		return nil, err
	}
	m.config = &cfg
	logger.Info("config loaded from yaml seed", "path", yamlPath)
	return m, nil
}

// Config returns the current effective config (caller must not mutate).
func (m *ConfigManager) Config() *ConsoleConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.config
}

// Save persists the config to config.json.
func (m *ConfigManager) Save() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saveLocked()
}

func (m *ConfigManager) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(m.path), 0o755); err != nil {
		return fmt.Errorf("config dir: %w", err)
	}
	// Use yaml.Marshal so field names match the yaml tags; yaml.Unmarshal
	// on reload then finds them (json.Marshal would use Go field names like
	// "Listen" which yaml tags can't match).
	data, err := yaml.Marshal(m.config)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	if err := os.Rename(tmp, m.path); err != nil {
		return fmt.Errorf("rename config: %w", err)
	}
	return nil
}

// AddNode validates and adds a node, persists, and returns the config.
func (m *ConfigManager) AddNode(nc NodeConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.config.Nodes {
		if existing.Name == nc.Name {
			return fmt.Errorf("node %q already exists", nc.Name)
		}
	}
	if nc.Interval == 0 {
		nc.Interval = m.config.Poll.Interval
	}
	if nc.Labels == nil {
		nc.Labels = map[string]string{}
	}
	m.config.Nodes = append(m.config.Nodes, nc)
	if err := validate(m.config); err != nil {
		// Roll back
		m.config.Nodes = m.config.Nodes[:len(m.config.Nodes)-1]
		return err
	}
	return m.saveLocked()
}

// RemoveNode deletes a node by name, persists.
func (m *ConfigManager) RemoveNode(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, n := range m.config.Nodes {
		if n.Name == name {
			m.config.Nodes = append(m.config.Nodes[:i], m.config.Nodes[i+1:]...)
			return m.saveLocked()
		}
	}
	return fmt.Errorf("node %q not found", name)
}

// UpdateNodeLabels replaces a node's labels, persists.
func (m *ConfigManager) UpdateNodeLabels(name string, labels map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, n := range m.config.Nodes {
		if n.Name == name {
			if labels == nil {
				labels = map[string]string{}
			}
			m.config.Nodes[i].Labels = labels
			return m.saveLocked()
		}
	}
	return fmt.Errorf("node %q not found", name)
}

// UpdateGroup replaces the groups list, persists.
func (m *ConfigManager) UpdateGroups(groups []GroupConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.config.Groups
	m.config.Groups = groups
	if err := validate(m.config); err != nil {
		m.config.Groups = old
		return err
	}
	return m.saveLocked()
}
