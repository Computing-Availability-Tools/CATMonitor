package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// max_file_age is day-unit only: "3d" style. Sub-day or legacy hour-style
// values are rejected with a migration hint; "0d" means keep forever; an
// absent key falls back to the Default() of 3 days.
func TestMaxFileAgeDayUnitOnly(t *testing.T) {
	cases := []struct {
		value string
		want  time.Duration
	}{
		{"3d", 72 * time.Hour},
		{"7d", 168 * time.Hour},
		{"0d", 0},
		{"14d", 336 * time.Hour},
		{"365d", 365 * 24 * time.Hour},
	}
	for _, tc := range cases {
		cfg, err := loadWithMaxFileAge(t, tc.value)
		if err != nil {
			t.Errorf("max_file_age %q must be accepted: %v", tc.value, err)
			continue
		}
		if got := cfg.Storage.MaxFileAge.Duration(); got != tc.want {
			t.Errorf("max_file_age %q = %v, want %v", tc.value, got, tc.want)
		}
	}
}

func TestMaxFileAgeRejectsNonDayUnits(t *testing.T) {
	for _, value := range []string{"168h", "3", "0", "d", "3.5d", "-1d", "3w", "3dd", "3 d"} {
		if _, err := loadWithMaxFileAge(t, value); err == nil {
			t.Errorf("max_file_age %q must be rejected", value)
		}
	}
}

// The error must carry a migration hint for the legacy hour-style default.
func TestMaxFileAgeLegacyHint(t *testing.T) {
	_, err := loadWithMaxFileAge(t, "168h")
	if err == nil {
		t.Fatal("168h must be rejected")
	}
	msg := err.Error()
	if !strings.Contains(msg, "168h") || !strings.Contains(msg, "7d") {
		t.Errorf("error must hint the 168h→7d migration, got: %s", msg)
	}
}

// An absent max_file_age keeps the Default() of 3 days.
func TestMaxFileAgeAbsentDefaultsToThreeDays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catmonitor.yaml")
	content := "server:\n  type: auto\nstorage:\n  data_dir: /tmp/catmonitor-data\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Storage.MaxFileAge.Duration(); got != 72*time.Hour {
		t.Errorf("absent max_file_age = %v, want 3 days", got)
	}
}

func loadWithMaxFileAge(t *testing.T, value string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catmonitor.yaml")
	content := "server:\n  type: auto\nstorage:\n  data_dir: /tmp/catmonitor-data\n  max_file_age: " + value + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}
