package snapshot

import (
	"testing"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/internal/collector"
)

// metric is a compact builder for test metrics.
func metric(component, name string, value float64, labels map[string]string) collector.Metric {
	return collector.Metric{
		Component: component, Name: name, Value: value, Unit: "",
		Labels: labels, Timestamp: time.Now(),
	}
}

func names(ms []collector.Metric) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Name
	}
	return out
}

// TestTrackedSeriesInvariants guards the spec list against typos that would
// silently break the frontend's per-component prefix grouping.
func TestTrackedSeriesInvariants(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range TrackedSeries {
		prefix := s.component + "_"
		if len(s.key) <= len(prefix) || s.key[:len(prefix)] != prefix {
			t.Errorf("key %q must start with %q (component=%q)", s.key, prefix, s.component)
		}
		if s.component == "" {
			t.Errorf("spec key=%q has empty component", s.key)
		}
		if s.name == "" {
			t.Errorf("spec key=%q has empty name", s.key)
		}
		if seen[s.key] {
			t.Errorf("duplicate TrackedSeries key %q", s.key)
		}
		seen[s.key] = true
	}
	for _, want := range []string{
		"cpu_temperature", "cpu_avg_freq",
		"memory_fragmentation", "memory_swap_in",
		"disk_iops", "disk_throughput", "disk_read_latency", "disk_write_latency",
		"network_throughput", "network_packet_count", "network_error_packets", "network_dropped_packets",
		"chassis_inlet_temp", "chassis_outlet_temp", "chassis_power", "chassis_fan_speed",
	} {
		if !seen[want] {
			t.Errorf("v0.2.0 series %q missing from TrackedSeries", want)
		}
	}
	for _, gone := range []string{"disk_io_wait", "disk_space_usage"} {
		if seen[gone] {
			t.Errorf("series %q must no longer be tracked (deliberately dropped)", gone)
		}
	}
}

// TestFilterStatic verifies that one-shot static specs are extracted by name
// while dynamic metrics are excluded.
func TestFilterStatic(t *testing.T) {
	in := []collector.Metric{
		metric("cpu", "usage", 12.3, map[string]string{"core": "total"}),         // dynamic
		metric("cpu", "model_info", 4, map[string]string{"model_name": "Xeon"}),  // static
		metric("cpu", "max_freq", 2400, nil),                                     // static
		metric("cpu", "online_core_num", 4, nil),                                 // dynamic (every cycle)
		metric("memory", "module_info", 8192, map[string]string{"type": "DDR4"}), // static
		metric("memory", "usage", 60, nil),                                       // dynamic
		metric("network", "throughput", 100, nil),                                // dynamic
		metric("system", "device_model", 1, map[string]string{"product_name": "X"}),
		metric("gpu", "gpu_info", 0, map[string]string{"name": "T4"}),
		metric("disk", "disk_info", 0, map[string]string{"model": "970"}),
	}
	out := FilterStatic(in)
	if len(out) != 3 {
		t.Fatalf("FilterStatic len=%d want 3, got %+v", len(out), names(out))
	}
	want := map[string]bool{"model_info": false, "max_freq": false, "module_info": false}
	for _, m := range out {
		if _, ok := want[m.Name]; !ok {
			t.Errorf("FilterStatic leaked non-stashed metric %q", m.Name)
		}
		want[m.Name] = true
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("FilterStatic dropped static metric %q", name)
		}
	}
}

// TestUpdateHistoryV02Metrics feeds synthetic v0.2.0 metrics and verifies the
// history keys are produced with the correct value under each mode/label rule.
// Split specs emit one series per distinct device next to the aggregate:
// the aggregate stays max-across-cards (backward compatible), per-device keys
// carry "<key>@<npu_id>" for consumers that filter per device.
func TestUpdateHistorySplitSeries(t *testing.T) {
	h := NewHistory(60)
	h.Update([]collector.Metric{
		metric("npu", "temperature", 49, map[string]string{"npu_id": "5"}),
	})
	hist := h.Update([]collector.Metric{
		metric("npu", "temperature", 53, map[string]string{"npu_id": "2"}),
		metric("npu", "temperature", 49, map[string]string{"npu_id": "5"}),
		metric("npu", "temperature", 51, map[string]string{"npu_id": "2", "chip_id": "0"}),
		metric("npu", "utilization", 10, map[string]string{"npu_id": "2"}),
		metric("npu", "utilization", 30, map[string]string{"npu_id": "5"}),
	})

	cases := []struct {
		key  string
		want []float64
	}{
		{"npu_temperature", []float64{49, 53}}, // aggregate max per cycle
		{"npu_temperature@2", []float64{53}},   // card 2 first reports in cycle 2 (max of 53/51)
		{"npu_temperature@5", []float64{49, 49}},
		{"npu_utilization", []float64{30}},
		{"npu_utilization@2", []float64{10}},
		{"npu_utilization@5", []float64{30}},
	}
	for _, c := range cases {
		got, ok := hist[c.key]
		if !ok {
			t.Errorf("history[%q] not produced", c.key)
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("history[%q] = %v want %v", c.key, got, c.want)
			continue
		}
		for i := range c.want {
			if got[i] != c.want[i] {
				t.Errorf("history[%q] = %v want %v", c.key, got, c.want)
				break
			}
		}
	}

	// Non-split specs gain no extra keys.
	if _, ok := hist["cpu_usage@0"]; ok {
		t.Error("non-split specs must not emit @-keys")
	}
}

// A dual-chip card (same npu_id, chip_id 0 and 1) emits three levels beside
// the aggregate: card (max across its chips, "@<npu>") and per-chip
// ("@<npu>.<chip>"). Consumers show "all" at card level and reveal chips
// inside a card view.
func TestUpdateHistorySplitNestedChips(t *testing.T) {
	h := NewHistory(60)
	hist := h.Update([]collector.Metric{
		metric("npu", "temperature", 53, map[string]string{"npu_id": "0", "chip_id": "0"}),
		metric("npu", "temperature", 57, map[string]string{"npu_id": "0", "chip_id": "1"}),
		metric("npu", "temperature", 44, map[string]string{"npu_id": "5", "chip_id": "0"}),
		metric("npu", "temperature", 40, map[string]string{"npu_id": "7"}), // no chip_id label
	})

	cases := []struct {
		key  string
		want []float64
	}{
		{"npu_temperature", []float64{57}},   // aggregate max across everything
		{"npu_temperature@0", []float64{57}}, // card 0 = max(53 chip0, 57 chip1)
		{"npu_temperature@0.0", []float64{53}},
		{"npu_temperature@0.1", []float64{57}},
		{"npu_temperature@5", []float64{44}}, // single-chip card
		{"npu_temperature@5.0", []float64{44}},
	}
	for _, c := range cases {
		got, ok := hist[c.key]
		if !ok {
			t.Errorf("history[%q] not produced", c.key)
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("history[%q] = %v want %v", c.key, got, c.want)
			continue
		}
		for i := range c.want {
			if got[i] != c.want[i] {
				t.Errorf("history[%q] = %v want %v", c.key, got, c.want)
				break
			}
		}
	}

	// Metrics without the chip label still join card + aggregate levels only.
	if _, ok := hist["npu_temperature@7"]; !ok {
		t.Error("card-level key must exist for metrics without chip_id")
	}
	if _, ok := hist["npu_temperature@7.0"]; ok {
		t.Error("metrics missing chip_id must not emit chip-level keys")
	}
}

// splitTrim normalizes split values so metrics whose label formats differ
// join one device dimension. No shipped spec needs it anymore (space_usage
// left the list), so the mechanism is exercised through a temporarily
// injected spec.
func TestUpdateHistorySplitTrim(t *testing.T) {
	orig := TrackedSeries
	TrackedSeries = append(append([]seriesSpec(nil), orig...),
		seriesSpec{component: "disk", name: "space_usage", key: "disk_space_usage", mode: 1, split: "device", splitTrim: "/dev/"})
	defer func() { TrackedSeries = orig }()

	h := NewHistory(60)
	hist := h.Update([]collector.Metric{
		metric("disk", "space_usage", 50, map[string]string{"device": "/dev/sda", "mount_point": "/"}),
		metric("disk", "iops", 100, map[string]string{"device": "sda", "direction": "read"}),
		metric("network", "throughput", 5000, map[string]string{"interface": "eth0", "direction": "rx"}),
	})
	for _, k := range []string{"disk_space_usage@sda", "disk_iops@sda", "network_throughput@eth0"} {
		if _, ok := hist[k]; !ok {
			t.Errorf("history[%q] not produced", k)
		}
	}
	if _, ok := hist["disk_space_usage@/dev/sda"]; ok {
		t.Error("splitTrim must strip the /dev/ prefix from split keys")
	}
}

func TestUpdateHistoryV02Metrics(t *testing.T) {
	h := NewHistory(60)
	metrics := []collector.Metric{
		metric("cpu", "usage", 12.3, map[string]string{"core": "total"}),
		metric("cpu", "load_average", 1.5, map[string]string{"interval": "1m"}),
		metric("memory", "usage", 30.0, nil),
		metric("memory", "swap_usage", 0.0, nil),
		metric("disk", "space_usage", 50.0, map[string]string{"device": "/dev/sda1", "mount_point": "/"}),
		metric("disk", "space_usage", 80.0, map[string]string{"device": "/dev/sdb1", "mount_point": "/data"}),
		metric("disk", "space_usage", 95.0, map[string]string{"device": "155.25.78.151:/AIdata", "mount_point": "/AIdata"}),
		metric("cpu", "temperature", 55.0, map[string]string{"cpu": "0"}),
		metric("cpu", "temperature", 60.0, map[string]string{"cpu": "1"}),
		metric("cpu", "avg_freq", 2400, nil),
		metric("memory", "fragmentation", 30.0, map[string]string{"node": "0", "zone": "Normal"}),
		metric("memory", "fragmentation", 45.0, map[string]string{"node": "1", "zone": "Normal"}),
		metric("memory", "swap_in", 10, nil),
		metric("disk", "io_wait", 1.2, nil),
		metric("disk", "iops", 100, map[string]string{"device": "sda", "direction": "read"}),
		metric("disk", "iops", 150, map[string]string{"device": "sda", "direction": "write"}),
		metric("disk", "throughput", 10.0, map[string]string{"device": "sda", "direction": "read"}),
		metric("disk", "throughput", 20.0, map[string]string{"device": "sda", "direction": "write"}),
		metric("disk", "read_latency", 0.5, map[string]string{"device": "sda"}),
		metric("disk", "write_latency", 2.5, map[string]string{"device": "sda"}),
		metric("npu", "power_draw", 6.5, map[string]string{"npu_id": "0"}),
		metric("npu", "power_draw", 8.0, map[string]string{"npu_id": "1"}),
		metric("network", "throughput", 5000, map[string]string{"interface": "eth0", "direction": "rx"}),
		metric("network", "throughput", 3000, map[string]string{"interface": "eth0", "direction": "tx"}),
		metric("network", "packet_count", 100, map[string]string{"interface": "eth0", "direction": "rx"}),
		metric("network", "packet_count", 80, map[string]string{"interface": "eth0", "direction": "tx"}),
		metric("network", "error_count", 1, map[string]string{"interface": "eth0", "type": "rx_err"}),
		metric("network", "error_count", 2, map[string]string{"interface": "eth0", "type": "tx_err"}),
		metric("network", "error_count", 3, map[string]string{"interface": "eth0", "type": "rx_drop"}),
		metric("network", "error_count", 5, map[string]string{"interface": "eth0", "type": "tx_drop"}),
	}

	hist := h.Update(metrics)

	cases := []struct {
		key   string
		want  float64
		exact bool
	}{
		{"cpu_usage", 12.3, true},
		{"cpu_load_average", 1.5, true},
		{"memory_usage", 30.0, true},
		{"memory_swap_usage", 0.0, false},
		{"cpu_temperature", 60.0, true},
		{"cpu_avg_freq", 2400, true},
		{"memory_fragmentation", 45.0, true},
		{"memory_swap_in", 10, true},
		{"disk_iops", 150, true},
		{"disk_throughput", 20.0, true},
		{"disk_read_latency", 0.5, true},
		{"disk_write_latency", 2.5, true},
		{"npu_power_draw", 8.0, true},
		{"network_throughput", 5000, true},
		{"network_packet_count", 100, true},
		{"network_error_packets", 2, true},
		{"network_dropped_packets", 5, true},
	}
	// Dropped series must not be produced even though the fixture still
	// carries the metrics (collectors keep emitting them).
	for _, gone := range []string{"disk_space_usage", "disk_io_wait"} {
		if _, ok := hist[gone]; ok {
			t.Errorf("history[%q] must not be produced (series dropped)", gone)
		}
	}
	for _, c := range cases {
		arr, ok := hist[c.key]
		if !ok {
			t.Errorf("history[%q] not produced", c.key)
			continue
		}
		if len(arr) != 1 {
			t.Errorf("history[%q] len=%d want 1", c.key, len(arr))
			continue
		}
		if got := arr[0]; got != c.want {
			t.Errorf("history[%q] = %v want %v", c.key, got, c.want)
		}
	}
}

// TestUpdateHistoryRingBuffer verifies the cap is enforced and history grows
// across multiple cycles.
func TestUpdateHistoryRingBuffer(t *testing.T) {
	h := NewHistory(3)
	for i := 0; i < 5; i++ {
		h.Update([]collector.Metric{
			metric("cpu", "usage", float64(i), map[string]string{"core": "total"}),
		})
	}
	arr := h.data["cpu_usage"]
	if len(arr) != 3 {
		t.Fatalf("ring buffer len=%d want 3 (cap=3, 5 cycles)", len(arr))
	}
	want := []float64{2, 3, 4}
	for i := range want {
		if arr[i] != want[i] {
			t.Errorf("ring buf[%d]=%v want %v", i, arr[i], want[i])
		}
	}
}

// TestUpdateHistoryMissingMetric verifies that a series with no matching metric
// in this cycle is absent from the returned history (no zero-fill).
func TestUpdateHistoryMissingMetric(t *testing.T) {
	h := NewHistory(60)
	hist := h.Update([]collector.Metric{
		metric("cpu", "usage", 50, map[string]string{"core": "total"}),
	})
	if _, ok := hist["cpu_temperature"]; ok {
		t.Error("cpu_temperature should be absent when no temperature metric emitted")
	}
	if _, ok := hist["cpu_usage"]; !ok {
		t.Error("cpu_usage should be present")
	}
}
