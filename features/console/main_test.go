package main

import (
	"os"
	"path/filepath"
	"testing"
)

// persistedConfigPath anchors config.json to <data_dir>/config.json where
// data_dir is read from the seed yaml — not to a hardcoded directory, and not
// to the yaml's own directory. The web editor persists node/group changes
// there; the seed yaml stays the boot-time constant.
func TestPersistedConfigPathFollowsSeedDataDir(t *testing.T) {
	dir := t.TempDir()
	seed := filepath.Join(dir, "console.yaml")
	body := "listen: \":19324\"\ndata_dir: " + filepath.Join(dir, "fleet-data") + "\n"
	if err := os.WriteFile(seed, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := persistedConfigPath(seed), filepath.Join(dir, "fleet-data", "config.json"); got != want {
		t.Errorf("persistedConfigPath = %q, want %q", got, want)
	}
}

// A seed without data_dir falls back to the built-in default.
func TestPersistedConfigPathDefaults(t *testing.T) {
	dir := t.TempDir()
	seed := filepath.Join(dir, "console.yaml")
	if err := os.WriteFile(seed, []byte("listen: \":19324\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := persistedConfigPath(seed), filepath.Join(defaultDataDir, "config.json"); got != want {
		t.Errorf("persistedConfigPath = %q, want %q", got, want)
	}
}

// Unreadable or invalid seeds keep the default location; the ConfigManager
// surfaces the seed error separately.
func TestPersistedConfigPathBadSeedFallsBack(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent.yaml")
	if got, want := persistedConfigPath(absent), filepath.Join(defaultDataDir, "config.json"); got != want {
		t.Errorf("absent seed: persistedConfigPath = %q, want %q", got, want)
	}

	dir := t.TempDir()
	broken := filepath.Join(dir, "broken.yaml")
	if err := os.WriteFile(broken, []byte("data_dir: [not, a, string]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := persistedConfigPath(broken), filepath.Join(defaultDataDir, "config.json"); got != want {
		t.Errorf("broken seed: persistedConfigPath = %q, want %q", got, want)
	}
}
