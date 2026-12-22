package smartctl

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func readMock(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read %s: %v", path, err)
	}
	return string(data)
}

// classifyOutput must pass stdout through when the exit code is smartctl's
// way of reporting a FAILED disk (exit bit 3, value 8), and keep it an
// error otherwise (command missing, device open failure, timeout kill) —
// those go to the negative cache, not to the parser.
func TestClassifyOutput(t *testing.T) {
	exitErr := &exec.ExitError{}
	cases := []struct {
		name    string
		out     string
		err     error
		wantOut bool // stdout expected to be passed through
		wantErr bool
	}{
		{"ata failed exit 8", "SMART overall-health self-assessment test result: FAILED!\n", exitErr, true, false},
		{"ata passed exit 8", "SMART overall-health self-assessment test result: PASSED\n", exitErr, true, false},
		{"nvme verdict", "SMART Health Status: CRITICAL\n", exitErr, true, false},
		{"happy path", "SMART overall-health self-assessment test result: PASSED\n", nil, true, false},
		{"open device failure message has no verdict", "smartctl: open device /dev/sda failed: No such file or directory\n", exitErr, false, true},
		{"empty stdout with exit code", "", exitErr, false, true},
		{"binary missing", "", exec.ErrNotFound, false, true},
	}
	for _, tc := range cases {
		out, err := classifyOutput([]byte(tc.out), tc.err)
		if tc.wantOut && out != tc.out {
			t.Errorf("%s: stdout = %q, want passthrough of %q", tc.name, out, tc.out)
		}
		if !tc.wantOut && out != "" {
			t.Errorf("%s: stdout = %q, want empty", tc.name, out)
		}
		if tc.wantErr && err == nil {
			t.Errorf("%s: expected error to be preserved", tc.name)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%s: unexpected error: %v", tc.name, err)
		}
	}
}

// End-to-end over the REAL exec path: a fake smartctl on PATH prints a
// FAILED verdict and exits 8 — realFetch must hand the output to the
// parser (smart_status=0 territory), while an open-device error without a
// verdict line must stay an error (negative cache).
func TestRealFetchFailedDiskVerdict(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fake smartctl shell script requires linux")
	}
	dir := t.TempDir()

	writeScript := func(name, body string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// smartctl semantics: FAILED disk -> verdict on stdout + exit code 8.
	writeScript("smartctl", "#!/bin/sh\necho 'SMART overall-health self-assessment test result: FAILED!'\nexit 8\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	out, err := realFetch("sda")
	if err != nil {
		t.Fatalf("FAILED verdict must pass through, got error: %v", err)
	}
	if !strings.Contains(out, "FAILED") {
		t.Fatalf("expected FAILED verdict in output, got %q", out)
	}

	// No verdict line -> real failure -> error preserved.
	writeScript("smartctl", "#!/bin/sh\necho 'smartctl: open device /dev/sdb failed: Permission denied'\nexit 2\n")
	out, err = realFetch("sdb")
	if err == nil || out != "" {
		t.Fatalf("open-device failure must stay an error with empty output, got out=%q err=%v", out, err)
	}
}

func TestHealthMockInject(t *testing.T) {
	want := readMock(t, "../../../tests/testdata/smartctl-health-output.txt")
	SetFetcher(func(dev string) (string, error) { return want, nil })
	defer ResetFetcher()

	got, err := Default().Health("sda")
	if err != nil {
		t.Fatalf("Health with mock failed: %v", err)
	}
	if got != want {
		t.Errorf("expected %d bytes, got %d", len(want), len(got))
	}
}

func TestHealthCacheHitsWithinTTL(t *testing.T) {
	SetCacheTTL(1 * time.Hour)
	defer SetCacheTTL(defaultCacheTTL)
	defer ResetFetcher()

	calls := 0
	want := readMock(t, "../../../tests/testdata/smartctl-health-output.txt")
	SetFetcher(func(dev string) (string, error) {
		calls++
		return want, nil
	})

	Default().Health("sda")
	Default().Health("sda")
	if calls != 1 {
		t.Errorf("fetcher should be called once per device (cache hit), got %d", calls)
	}
}

func TestHealthCachePerDevice(t *testing.T) {
	SetCacheTTL(1 * time.Hour)
	defer SetCacheTTL(defaultCacheTTL)
	defer ResetFetcher()

	calls := map[string]int{}
	want := readMock(t, "../../../tests/testdata/smartctl-health-output.txt")
	SetFetcher(func(dev string) (string, error) {
		calls[dev]++
		return want, nil
	})

	Default().Health("sda")
	Default().Health("sdb")
	Default().Health("sda")
	if calls["sda"] != 1 || calls["sdb"] != 1 {
		t.Errorf("expected 1 call per device, got sda=%d sdb=%d", calls["sda"], calls["sdb"])
	}
}

func TestHealthCacheMissAfterTTL(t *testing.T) {
	SetCacheTTL(0)
	defer SetCacheTTL(defaultCacheTTL)
	defer ResetFetcher()

	calls := 0
	want := readMock(t, "../../../tests/testdata/smartctl-health-output.txt")
	SetFetcher(func(dev string) (string, error) {
		calls++
		return want, nil
	})

	Default().Health("sda")
	Default().Health("sda")
	if calls != 2 {
		t.Errorf("with TTL=0 each call should re-fetch, expected 2, got %d", calls)
	}
}

func TestHealthCachesFailure(t *testing.T) {
	SetCacheTTL(1 * time.Hour)
	defer SetCacheTTL(defaultCacheTTL)
	defer ResetFetcher()

	calls := 0
	SetFetcher(func(dev string) (string, error) {
		calls++
		return "", errFail
	})
	if _, err := Default().Health("sda"); err != nil {
		t.Fatalf("failed fetch should return nil,nil (graceful), got %v", err)
	}
	if _, err := Default().Health("sda"); err != nil {
		t.Fatalf("second call should not error, got %v", err)
	}
	if calls != 1 {
		t.Errorf("failed fetcher should be cached (1 call), got %d", calls)
	}
}

var errFail = &testErr{"simulated smartctl failure"}

type testErr struct{ msg string }

func (e *testErr) Error() string { return e.msg }

func TestParseDiskInfo(t *testing.T) {
	out := readMock(t, "../../../tests/testdata/smartctl-info-output.txt")
	di := parseDiskInfo(out)
	if di == nil {
		t.Fatal("expected DiskInfo, got nil")
	}
	if di.Model != "Samsung SSD 970 EVO 500GB" {
		t.Errorf("Model: got %q", di.Model)
	}
	if di.Serial != "S4P2NX0K123456A" {
		t.Errorf("Serial: got %q", di.Serial)
	}
	if di.Firmware != "2B2QEXE7" {
		t.Errorf("Firmware: got %q", di.Firmware)
	}
	if di.Size != "500 GB" {
		t.Errorf("Size: got %q", di.Size)
	}
	if di.Interface != "PCIe" {
		t.Errorf("Interface: got %q want PCIe", di.Interface)
	}
}

func TestInfoMockInject(t *testing.T) {
	want := readMock(t, "../../../tests/testdata/smartctl-info-output.txt")
	SetInfoFetcher(func(dev string) (string, error) { return want, nil })
	defer ResetFetcher()

	di, err := Default().Info("sda")
	if err != nil || di == nil {
		t.Fatalf("Info with mock failed: %v", err)
	}
	if di.Model != "Samsung SSD 970 EVO 500GB" {
		t.Errorf("Model: got %q", di.Model)
	}
}

func TestInfoCacheHit(t *testing.T) {
	SetCacheTTL(1 * time.Hour)
	defer SetCacheTTL(defaultCacheTTL)
	defer ResetFetcher()

	calls := 0
	want := readMock(t, "../../../tests/testdata/smartctl-info-output.txt")
	SetInfoFetcher(func(dev string) (string, error) { calls++; return want, nil })

	Default().Info("sda")
	Default().Info("sda")
	if calls != 1 {
		t.Errorf("info fetcher should be called once (cache), got %d", calls)
	}
}

func TestInfoCachesFailure(t *testing.T) {
	SetCacheTTL(1 * time.Hour)
	defer SetCacheTTL(defaultCacheTTL)
	defer ResetFetcher()

	calls := 0
	SetInfoFetcher(func(dev string) (string, error) { calls++; return "", errFail })
	if _, err := Default().Info("sda"); err != nil {
		t.Fatalf("failed fetch should return nil,nil, got %v", err)
	}
	if _, err := Default().Info("sda"); err != nil {
		t.Fatalf("second call should not error, got %v", err)
	}
	if calls != 1 {
		t.Errorf("failed info fetcher should be cached (1 call), got %d", calls)
	}
}

func TestExtractCapacity(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"User Capacity:    500,107,862,016 bytes [500 GB]", "500 GB"},
		{"User Capacity:    1,000,000,000 bytes [1.00 TB]", "1.00 TB"},
		{"User Capacity:    1,000,000,000 bytes", "1,000,000,000 bytes"},
	}
	for _, c := range cases {
		if got := extractCapacity(c.in); got != c.want {
			t.Errorf("extractCapacity(%q): got %q want %q", c.in, got, c.want)
		}
	}
}
