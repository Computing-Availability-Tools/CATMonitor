//go:build linux

package npu

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/internal/collector"
	"github.com/Computing-Availability-Tools/CATMonitor/internal/source/dcmi"
	"github.com/Computing-Availability-Tools/CATMonitor/internal/source/hccn_tool"
	"github.com/Computing-Availability-Tools/CATMonitor/internal/source/npu_smi"
)

const (
	testdataPath = "../../../tests/testdata"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read %s: %v", path, err)
	}
	return string(data)
}

// useTestdata sets up DCMI mock + npu_smi/hccn_tool mock for 2 devices.
func useTestdata(t *testing.T) {
	t.Helper()

	// DCMI mock: 2 devices (card 0, dev 0 and 1).
	mock := &dcmi.MockProvider{
		CardListVal: []int{0, 1},
		Temp:        map[[2]int]int{{0, 0}: 42, {0, 1}: 38},
		Powers:      map[[2]int]int{{0, 0}: 65, {0, 1}: 60}, // raw 0.1W units: 65 → 6.5W, 60 → 6.0W
		Volts:       map[[2]int]uint{{0, 0}: 800, {0, 1}: 800},
		Healths:     map[[2]int]uint{{0, 0}: 0, {0, 1}: 0},
		Chips: map[[2]int]*dcmi.ChipInfo{{0, 0}: {
			ChipType:  "Ascend910A",
			ChipName:  "Ascend910A",
			ChipVer:   "V1",
			AicoreCnt: 32,
		}},
		Hbms: map[[2]int]*dcmi.HbmInfo{{0, 0}: {
			MemorySize:  32768,
			MemoryUsage: 16384,
			Temp:        55,
			Freq:        1600,
		}},
		Utils: map[[3]int]uint{
			{0, 0, 2}:  45, // AICORE
			{0, 0, 13}: 50, // NPU
			{0, 0, 3}:  30, // AICPU
			{0, 0, 4}:  20, // CTRLCPU
			{0, 0, 12}: 25, // VECTORCORE
			{0, 0, 10}: 40, // HBM_BANDWIDTH
			{0, 0, 1}:  15, // DDR
			{0, 0, 5}:  10, // DDR_BANDWIDTH
		},
		Freqs: map[[3]int]uint{
			{0, 0, 7}:  1800, // AICORE_CURRENT
			{0, 0, 9}:  2000, // AICORE_MAX
			{0, 0, 2}:  2400, // CTRLCPU
			{0, 0, 12}: 1800, // VECTORCORE_CURRENT
			{0, 0, 6}:  1600, // HBM
			{0, 0, 1}:  2400, // DDR
		},
		Sensors: map[[3]int]int{
			{0, 0, 0}:  60, // CLUSTER
			{0, 0, 1}:  58, // PERI
			{0, 0, 2}:  62, // AICORE0
			{0, 0, 3}:  61, // AICORE1
			{0, 0, 11}: 65, // SOC
			{0, 0, 12}: 50, // FP
			{0, 0, 13}: 58, // N_DIE
			{0, 0, 14}: 55, // HBM
		},
		NTCs: map[[2]int][4]int{{0, 0}: {45, 44, 43, 42}},
		DeviceInfo_: map[[4]int]uint{
			{0, 0, 8, 0}: 800,  // LP/AICORE_VOLTAGE
			{0, 0, 8, 1}: 700,  // LP/HYBRID_VOLTAGE
			{0, 0, 8, 2}: 1000, // LP/CPU_VOLTAGE
			{0, 0, 8, 3}: 1200, // LP/DDR_VOLTAGE
			{0, 0, 8, 4}: 1234, // LP/ACG
		},
		FanCounts: map[[2]int]int{{0, 0}: 2},
		FanSpeeds: map[[3]int]int{{0, 0, 0}: 65, {0, 0, 1}: 70},
		Aicpus: map[[2]int]*dcmi.AicpuInfo{{0, 0}: {
			MaxFreq:  2000,
			CurFreq:  1800,
			AicpuNum: 4,
		}},
		DvppRatios: map[[2]int]*dcmi.DvppRatio{{0, 0}: {
			VdecRatio: 10, VpcRatio: 5, VencRatio: 8, JpegeRatio: 3, JpegdRatio: 2,
		}},
		PidLists: map[[2]int][]uint{{0, 0}: {1234, 5678, 9012}},
		Eccs: map[[3]int]*dcmi.EccInfo{{0, 0, 2}: { // HBM
			SingleBitErrorCnt:         3,
			DoubleBitErrorCnt:         0,
			SingleBitIsolatedPagesCnt: 2,
			DoubleBitIsolatedPagesCnt: 0,
		}},
		Llcs: map[[2]int]*dcmi.LlcPerf{{0, 0}: {
			WrHitRate:  85,
			RdHitRate:  90,
			Throughput: 1250,
		}},
		NetHealths: map[[2]int]int{{0, 0}: 1},
		DriverVer:  "23.0.0",
		DriverHP:   0,
	}
	dcmi.SetProvider(mock)
	t.Cleanup(func() { dcmi.SetProvider(nil) })

	// npu_smi mock
	npu_smi.SetMock(func(args ...string) (string, error) {
		out := readFile(t, testdataPath+"/npu-smi-topo-output.txt")
		return out, nil
	})
	t.Cleanup(func() { npu_smi.ResetFetcher() })

	// hccn_tool mock
	hccn_tool.SetMock(func(devID int, opt string) (string, error) {
		switch opt {
		case "-bandwidth":
			return readFile(t, testdataPath+"/hccn-tool-bandwidth-output.txt"), nil
		case "-speed":
			return readFile(t, testdataPath+"/hccn-tool-speed-output.txt"), nil
		case "-link":
			return readFile(t, testdataPath+"/hccn-tool-link-output.txt"), nil
		}
		return "", nil
	})
	t.Cleanup(func() { hccn_tool.ResetFetcher() })
}

func findMetric(metrics []collector.Metric, name string) *collector.Metric {
	for i := range metrics {
		if metrics[i].Name == name {
			return &metrics[i]
		}
	}
	return nil
}

func TestCollectDevice(t *testing.T) {
	useTestdata(t)
	c := New()
	_ = c.ensureDevices()
	now := time.Now()

	metrics := c.collectDevice(npuDevice{cardID: 0, devID: 0}, now)
	if len(metrics) < 40 {
		t.Fatalf("expected at least 40 metrics for device 0, got %d", len(metrics))
	}

	// Check key metrics.
	if m := findMetric(metrics, "utilization"); m == nil || m.Value != 45 {
		t.Errorf("utilization: expected 45, got %v", m)
	}
	if m := findMetric(metrics, "memory_usage"); m == nil {
		t.Error("missing memory_usage")
	}
	if m := findMetric(metrics, "temperature"); m == nil || m.Value != 42 {
		t.Errorf("temperature: expected 42, got %v", m)
	}
	if m := findMetric(metrics, "power_draw"); m == nil || m.Value != 6.5 {
		t.Errorf("power_draw: expected 6.5 (650 raw / 10), got %v", m)
	}
	if m := findMetric(metrics, "health_status"); m == nil {
		t.Error("missing health_status")
	}
	if m := findMetric(metrics, "npu_util"); m == nil || m.Value != 50 {
		t.Errorf("npu_util: expected 50, got %v", m)
	}
	if m := findMetric(metrics, "aicore_freq"); m == nil || m.Value != 1800 {
		t.Errorf("aicore_freq: expected 1800, got %v", m)
	}
	if m := findMetric(metrics, "voltage"); m == nil {
		t.Error("missing voltage")
	}
	if m := findMetric(metrics, "aicpu_freq"); m == nil || m.Value != 1800 {
		t.Errorf("aicpu_freq: expected 1800, got %v", m)
	}
	if m := findMetric(metrics, "aicore_rated_freq"); m == nil || m.Value != 2000 {
		t.Errorf("aicore_rated_freq: expected 2000, got %v", m)
	}
	if m := findMetric(metrics, "ddr_freq"); m == nil || m.Value != 2400 {
		t.Errorf("ddr_freq: expected 2400, got %v", m)
	}
	if m := findMetric(metrics, "aicpu_util"); m == nil || m.Value != 30 {
		t.Errorf("aicpu_util: expected 30, got %v", m)
	}
	if m := findMetric(metrics, "vdec_util"); m == nil || m.Value != 10 {
		t.Errorf("vdec_util: expected 10, got %v", m)
	}
	if m := findMetric(metrics, "peri_temp"); m == nil {
		t.Error("missing peri_temp")
	}
	if m := findMetric(metrics, "ntc1_temp"); m == nil || m.Value != 45 {
		t.Errorf("ntc1_temp: expected 45, got %v", m)
	}
	if m := findMetric(metrics, "aicore_voltage"); m == nil {
		t.Error("missing aicore_voltage")
	}
	if m := findMetric(metrics, "acg_count"); m == nil || m.Value != 1234 {
		t.Errorf("acg_count: expected 1234, got %v", m)
	}
	if m := findMetric(metrics, "fan_speed"); m == nil {
		t.Error("missing fan_speed")
	}
	if m := findMetric(metrics, "process_info"); m == nil {
		t.Error("missing process_info")
	}
	if m := findMetric(metrics, "process_total"); m == nil || m.Value != 3 {
		t.Errorf("process_total: expected 3, got %v", m)
	}
	if m := findMetric(metrics, "net_tx_bandwidth"); m == nil || m.Value != 1250.0 {
		t.Errorf("net_tx_bandwidth: expected 1250, got %v", m)
	}
	if m := findMetric(metrics, "roce_speed_status"); m == nil {
		t.Error("missing roce_speed_status")
	}
	if m := findMetric(metrics, "roce_link_health"); m == nil {
		t.Error("missing roce_link_health")
	}
	if m := findMetric(metrics, "hccs_tx_bandwidth"); m == nil {
		t.Error("missing hccs_tx_bandwidth")
	}
	// ECC: first call, delta=0 (no prev)
	if m := findMetric(metrics, "hbm_single_ecc"); m == nil {
		t.Error("missing hbm_single_ecc")
	}
}

func TestCollectEccDelta(t *testing.T) {
	useTestdata(t)
	c := New()
	_ = c.ensureDevices()
	now := time.Now()

	// First call: prev=0, delta=0.
	c.collectDevice(npuDevice{cardID: 0, devID: 0}, now)

	// Bump mock ECC count.
	mock := &dcmi.MockProvider{
		CardListVal: []int{0},
		Eccs: map[[3]int]*dcmi.EccInfo{{0, 0, 2}: {
			SingleBitErrorCnt: 5, // was 3, delta=2
			DoubleBitErrorCnt: 0,
		}},
	}
	dcmi.SetProvider(mock)

	metrics := c.collectDevice(npuDevice{cardID: 0, devID: 0}, now)
	m := findMetric(metrics, "hbm_single_ecc")
	if m == nil || m.Value != 2 {
		t.Errorf("hbm_single_ecc delta: expected 2 (5-3), got %v", m)
	}
}

// TestCollectEccDeltaMultiChip is a regression test for the prevEcc key
// collision: the delta bookkeeping key must include the chip ID. With the
// old card-only key, both chips of one card shared one prevEcc entry, so
// each chip's delta was computed against the other chip's cumulative count
// (garbage, uint64 underflow). On healthy hardware prev==0 masked the bug
// via the prev>0 guard; it fired exactly when real ECC errors appeared.
func TestCollectEccDeltaMultiChip(t *testing.T) {
	useTestdata(t)
	c := New()
	now := time.Now()

	// Card 0 with two chips carrying different cumulative HBM ECC counts.
	mock := &dcmi.MockProvider{
		CardListVal: []int{0},
		Eccs: map[[3]int]*dcmi.EccInfo{
			{0, 0, 2}: {SingleBitErrorCnt: 10, DoubleBitErrorCnt: 0},
			{0, 1, 2}: {SingleBitErrorCnt: 100, DoubleBitErrorCnt: 0},
		},
	}
	dcmi.SetProvider(mock)

	// First round: both chips report delta 0 (no previous sample of their
	// own). With the old key, chip 1's first round leaked chip 0's stored
	// count and reported 100-10=90.
	m0 := c.collectDevice(npuDevice{cardID: 0, devID: 0, phyID: 0}, now)
	m1 := c.collectDevice(npuDevice{cardID: 0, devID: 1, phyID: 1}, now)
	if v := findMetric(m0, "hbm_single_ecc"); v == nil || v.Value != 0 {
		t.Errorf("chip0 round1: expected delta 0, got %v", v)
	}
	if v := findMetric(m1, "hbm_single_ecc"); v == nil || v.Value != 0 {
		t.Errorf("chip1 round1: expected delta 0, got %v", v)
	}

	// Second round: chip0 grows +5, chip1 grows +10. With the old key the
	// chips cross-read each other's prev (chip0: 15-100 underflows to a
	// huge uint64; chip1: 110-15=95).
	mock.Eccs[[3]int{0, 0, 2}] = &dcmi.EccInfo{SingleBitErrorCnt: 15, DoubleBitErrorCnt: 0}
	mock.Eccs[[3]int{0, 1, 2}] = &dcmi.EccInfo{SingleBitErrorCnt: 110, DoubleBitErrorCnt: 0}
	m0 = c.collectDevice(npuDevice{cardID: 0, devID: 0, phyID: 0}, now)
	m1 = c.collectDevice(npuDevice{cardID: 0, devID: 1, phyID: 1}, now)
	if v := findMetric(m0, "hbm_single_ecc"); v == nil || v.Value != 5 {
		t.Errorf("chip0 round2: expected delta 5, got %v", v)
	}
	if v := findMetric(m1, "hbm_single_ecc"); v == nil || v.Value != 10 {
		t.Errorf("chip1 round2: expected delta 10, got %v", v)
	}
}

func TestCollectIntegration(t *testing.T) {
	useTestdata(t)
	c := New()

	// Full Collect: static (once) + per-device (parallel, 2 devices).
	metrics, err := c.Collect()
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if len(metrics) < 15 {
		t.Errorf("expected at least 15 metrics, got %d", len(metrics))
	}

	// All metrics should be component=npu.
	for _, m := range metrics {
		if m.Component != "npu" {
			t.Errorf("expected component 'npu', got '%s'", m.Component)
		}
		if m.Timestamp.IsZero() {
			t.Error("timestamp should not be zero")
		}
	}

	// Static metrics present.
	names := make(map[string]bool)
	for _, m := range metrics {
		names[m.Name] = true
	}
	for _, n := range []string{"npu_num", "comm_topo", "driver_version", "utilization", "memory_usage", "temperature", "power_draw", "health_status", "npu_util"} {
		if !names[n] {
			t.Errorf("expected metric %q in Collect output", n)
		}
	}
}

func TestCollectParallelMultiDevice(t *testing.T) {
	// Verify device-parallel: 2 devices should both produce metrics.
	useTestdata(t)
	c := New()

	metrics, err := c.Collect()
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}

	// Device 0 metrics present.
	dev0Found := false
	for _, m := range metrics {
		if m.Labels["npu_id"] == "0" {
			dev0Found = true
			break
		}
	}
	if !dev0Found {
		t.Error("expected metrics for device 0")
	}
}

func TestNoDCMIAvailable(t *testing.T) {
	// Without DCMI provider, Collect should still work (no DCMI metrics,
	// only command-based if npu-smi/hccn_tool available — here they're not
	// set up, so all metrics empty).
	dcmi.SetProvider(nil)
	defer dcmi.SetProvider(nil)
	npu_smi.SetMock(func(args ...string) (string, error) { return "", nil })
	defer npu_smi.ResetFetcher()
	hccn_tool.SetMock(func(devID int, opt string) (string, error) { return "", nil })
	defer hccn_tool.ResetFetcher()

	c := New()
	metrics, err := c.Collect()
	if err != nil {
		t.Fatalf("Collect without DCMI should not error: %v", err)
	}
	// May have npu_num=0 but no DCMI metrics.
	for _, m := range metrics {
		if m.Component != "npu" {
			t.Errorf("expected component 'npu', got '%s'", m.Component)
		}
	}
}

func TestCollectErrorCodeList(t *testing.T) {
	// ErrorCodeList returns the full hex list; the collector must surface the
	// codes in Labels["error_codes"] and the count in Value.
	mock := &dcmi.MockProvider{
		CardListVal: []int{0},
		ErrorCodeLists: map[[2]int]*dcmi.DeviceErrors{{0, 0}: {
			Count: 2,
			Codes: []string{"0x40f84e00", "0x00000001"},
		}},
	}
	dcmi.SetProvider(mock)
	defer dcmi.SetProvider(nil)

	c := New()
	_ = c.ensureDevices()
	metrics := c.collectDevice(npuDevice{cardID: 0, devID: 0}, time.Now())

	m := findMetric(metrics, "error_code")
	if m == nil {
		t.Fatal("missing error_code metric")
	}
	if m.Value != 2 {
		t.Errorf("error_code count: expected 2, got %v", m.Value)
	}
	if m.Labels["error_codes"] != "0x40f84e00,0x00000001" {
		t.Errorf("error_codes label: expected hex list, got %q", m.Labels["error_codes"])
	}
	if m.Labels["npu_id"] != "0" {
		t.Errorf("npu_id label: expected 0, got %q", m.Labels["npu_id"])
	}
}

func TestCollectCardDrop(t *testing.T) {
	// CardDrop=true surfaces a card_drop metric valued 1; false values 0.
	mock := &dcmi.MockProvider{
		CardListVal: []int{0},
		CardDrops:   map[[2]int]bool{{0, 0}: true},
	}
	dcmi.SetProvider(mock)
	defer dcmi.SetProvider(nil)

	c := New()
	_ = c.ensureDevices()
	metrics := c.collectDevice(npuDevice{cardID: 0, devID: 0}, time.Now())

	m := findMetric(metrics, "card_drop")
	if m == nil {
		t.Fatal("missing card_drop metric")
	}
	if m.Value != 1 {
		t.Errorf("card_drop: expected 1 (dropped), got %v", m.Value)
	}
	if m.Labels["npu_id"] != "0" {
		t.Errorf("npu_id label: expected 0, got %q", m.Labels["npu_id"])
	}
}

func TestCollectCardDropHealthy(t *testing.T) {
	mock := &dcmi.MockProvider{
		CardListVal: []int{0},
		CardDrops:   map[[2]int]bool{{0, 0}: false},
	}
	dcmi.SetProvider(mock)
	defer dcmi.SetProvider(nil)

	c := New()
	_ = c.ensureDevices()
	metrics := c.collectDevice(npuDevice{cardID: 0, devID: 0}, time.Now())

	m := findMetric(metrics, "card_drop")
	if m == nil {
		t.Fatal("missing card_drop metric")
	}
	if m.Value != 0 {
		t.Errorf("card_drop: expected 0 (healthy), got %v", m.Value)
	}
}

func TestCollectorInterface(t *testing.T) {
	c := New()
	if c.Name() != "npu" {
		t.Errorf("expected name 'npu', got '%s'", c.Name())
	}
	if c.Component() != "npu" {
		t.Errorf("expected component 'npu', got '%s'", c.Component())
	}
	if c.Priority() != collector.PriorityHigh {
		t.Errorf("expected priority High, got %s", c.Priority())
	}
	if c.DefaultInterval() != 3*time.Second {
		t.Errorf("expected interval 3s, got %v", c.DefaultInterval())
	}
	if !c.DefaultEnabled() {
		t.Error("expected default enabled true")
	}
}

// --- ensureDevices phyID resolution ---

// TestEnsureDevicesPhyIDFromAPI: on hosts whose cards are NOT numbered
// consecutively from 0 (e.g. cards 2 and 5), phyID must come from the DCMI
// logic→phy translation, not the enumeration index.
func TestEnsureDevicesPhyIDFromAPI(t *testing.T) {
	dcmi.SetProvider(&dcmi.MockProvider{
		CardListVal: []int{2, 5},
		PhyIDs: map[[2]int]int{
			{2, 0}: 2,
			{5, 0}: 5,
		},
	})
	t.Cleanup(func() { dcmi.SetProvider(nil) })

	c := New()
	_ = c.ensureDevices()
	if len(c.devices) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(c.devices))
	}
	want := []int{2, 5}
	for i, d := range c.devices {
		if d.phyID != want[i] {
			t.Errorf("device %d: expected phyID=%d (physical), got %d", i, want[i], d.phyID)
		}
	}
}

// TestEnsureDevicesPhyIDFallback: when the phy-id API is unavailable (nil
// PhyIDs), phyID falls back to the enumeration index — identical to the
// pre-fix behaviour on hosts numbered 0..N-1, so 8-card trainers regress
// nothing even if the API fails there.
func TestEnsureDevicesPhyIDFallback(t *testing.T) {
	dcmi.SetProvider(&dcmi.MockProvider{
		CardListVal: []int{0, 1, 2, 3, 4, 5, 6, 7},
		PhyIDs:      nil, // API unavailable
	})
	t.Cleanup(func() { dcmi.SetProvider(nil) })

	c := New()
	_ = c.ensureDevices()
	if len(c.devices) != 8 {
		t.Fatalf("expected 8 devices, got %d", len(c.devices))
	}
	for i, d := range c.devices {
		if d.phyID != i {
			t.Errorf("device %d: expected fallback phyID=%d, got %d", i, i, d.phyID)
		}
	}
}

// TestEnsureDevicesPhyIDMultiChip: a multi-chip card (2 devices on one card)
// gets per-chip phy ids from the API.
func TestEnsureDevicesPhyIDMultiChip(t *testing.T) {
	dcmi.SetProvider(&dcmi.MockProvider{
		CardListVal: []int{4},
		DevMax:      2,
		PhyIDs: map[[2]int]int{
			{4, 0}: 9,
			{4, 1}: 11,
		},
	})
	t.Cleanup(func() { dcmi.SetProvider(nil) })

	c := New()
	_ = c.ensureDevices()
	if len(c.devices) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(c.devices))
	}
	want := []int{9, 11}
	for i, d := range c.devices {
		if d.phyID != want[i] {
			t.Errorf("chip %d: expected phyID=%d, got %d", i, want[i], d.phyID)
		}
	}
}

// A DCMI layer that initializes but cannot enumerate cards (driver half
// broken) must surface as an error, not the "no hardware" empty state.
type cardListFailProvider struct{ *dcmi.MockProvider }

func (cardListFailProvider) CardList() (int, []int, error) {
	return 0, nil, errors.New("dcmi_get_card_list failed")
}

func TestCollectCardListFailureIsError(t *testing.T) {
	dcmi.SetProvider(cardListFailProvider{&dcmi.MockProvider{}})
	t.Cleanup(func() { dcmi.SetProvider(nil) })

	c := New()
	if _, err := c.Collect(); err == nil {
		t.Fatal("card-enumeration failure must be an error (hardware exists but unreachable)")
	} else if !strings.Contains(err.Error(), "card enumeration failed") {
		t.Errorf("error should name the failing phase, got: %v", err)
	}
}

// 外部代码审查 1.7: 启动时驱动未就绪是常见场景——设备发现失败必须是
// 暂态的: 首次 Collect 报错, 驱动恢复后的下一轮重试成功并产出数据
// (旧的闩锁语义把一次失败变成进程生命周期的永久数据空洞)。
type recoverableProvider struct {
	*cardListFailProvider
	recovered bool
}

func (p *recoverableProvider) CardList() (int, []int, error) {
	if p.recovered {
		return 1, []int{0}, nil
	}
	p.recovered = true
	return 0, nil, errors.New("dcmi_get_card_list failed")
}

func TestCollectEnumerationErrorRetries(t *testing.T) {
	dcmi.SetProvider(&recoverableProvider{cardListFailProvider: &cardListFailProvider{&dcmi.MockProvider{
		DriverVer: "23.0.rc2",
		Temp:      map[[2]int]int{{0, 0}: 40},
	}}})
	t.Cleanup(func() { dcmi.SetProvider(nil) })

	c := New()
	if _, err := c.Collect(); err == nil {
		t.Fatal("first Collect (driver not ready) must error")
	}
	// 驱动就绪后: 下一轮重试成功, 设备被发现, Collect 正常返回。
	m, err := c.Collect()
	if err != nil {
		t.Fatalf("second Collect after driver recovery must succeed, got: %v", err)
	}
	if len(c.devices) == 0 {
		t.Fatal("devices must be discovered after recovery")
	}
	if len(m) == 0 {
		t.Fatal("recovered Collect must produce metrics")
	}
	found := false
	for _, mm := range m {
		if mm.Name == "temperature" {
			found = true
		}
	}
	if !found {
		t.Errorf("recovered Collect should carry device temperature, got %+v", m)
	}
}
