package snapshot

import (
	"strings"
	"sync"

	"github.com/Computing-Availability-Tools/CATMonitor/internal/collector"
)

// seriesSpec describes one history series to track. To add a sparkline for a
// new metric, append a spec here — it then appears on that component's detail
// page automatically (the frontend renders every "<component>_*" series key).
type seriesSpec struct {
	component   string
	name        string
	labelKey    string // optional label filter ("" = any)
	labelVal    string
	labelPrefix string // if set + labelKey set, m.Labels[labelKey] must start with this
	labelSuffix string // if set + labelKey set, m.Labels[labelKey] must end with this
	key         string // must be "<component>_<suffix>" so detail pages can group it
	mode        int    // 0 = first matching, 1 = max across matching
	// split optionally additionally emits one series per distinct
	// Labels[split] value (keyed "<key>@<value>"), next to the aggregated
	// series. The aggregate stays authoritative for consumers that only
	// know plain keys (web sparklines); split keys let richer consumers
	// (console) filter per device.
	split string
	// split2 optionally nests a second level below split (keyed
	// "<key>@<split>.<split2>", e.g. npu_temperature@0.1 = NPU 0, chip 1).
	// Metrics missing either label simply skip the nested level. Consumers
	// render "all" at the split level (one line per device) and reveal the
	// nested level inside a device view.
	split2 string
	// splitTrim optionally strips this prefix from split values before they
	// become part of the series key, so metrics whose label formats differ
	// ("/dev/sda" vs "sda") join one device dimension.
	splitTrim string
}

// TrackedSeries is the single place to extend which metrics get trend history.
//
// disk space_usage & io_wait are intentionally NOT tracked: space is a
// slow-changing state (served by latest values + health rules) and io_wait is
// a system-level symptom (kept by the disk health rule) — neither makes a
// useful trend line.
var TrackedSeries = []seriesSpec{
	// Core utilization (always present).
	{component: "cpu", name: "usage", labelKey: "core", labelVal: "total", key: "cpu_usage", mode: 0},
	{component: "cpu", name: "load_average", labelKey: "interval", labelVal: "1m", key: "cpu_load_average", mode: 0},
	{component: "memory", name: "usage", key: "memory_usage", mode: 0},
	{component: "memory", name: "swap_usage", key: "memory_swap_usage", mode: 0},
	{component: "gpu", name: "utilization", key: "gpu_utilization", mode: 1, split: "gpu_id"},
	{component: "gpu", name: "memory_usage", key: "gpu_memory_usage", mode: 1, split: "gpu_id"},
	{component: "gpu", name: "temperature", key: "gpu_temperature", mode: 1, split: "gpu_id"},
	{component: "npu", name: "utilization", key: "npu_utilization", mode: 1, split: "npu_id", split2: "chip_id"},
	{component: "npu", name: "temperature", key: "npu_temperature", mode: 1, split: "npu_id", split2: "chip_id"},
	{component: "npu", name: "memory_usage", key: "npu_memory_usage", mode: 1, split: "npu_id", split2: "chip_id"},
	{component: "npu", name: "power_draw", key: "npu_power_draw", mode: 1, split: "npu_id", split2: "chip_id"},
	// v0.2.0 source-layer metrics. Hardware-dependent: a series only appears
	// once its source produces a value (e.g. ipmi/mce/dmidecode absent => no
	// data, never an error). Mode 1 = max across devices/sockets/zones.
	{component: "cpu", name: "temperature", key: "cpu_temperature", mode: 1},
	{component: "cpu", name: "avg_freq", key: "cpu_avg_freq", mode: 0},
	{component: "memory", name: "swap_in", key: "memory_swap_in", mode: 0},
	{component: "memory", name: "fragmentation", key: "memory_fragmentation", mode: 1},
	{component: "disk", name: "iops", key: "disk_iops", mode: 1, split: "device", splitTrim: "/dev/"},
	{component: "disk", name: "throughput", key: "disk_throughput", mode: 1, split: "device", splitTrim: "/dev/"},
	// Per-device service time (iostat r_await/w_await): the per-disk answer
	// to "which disk is slow" that the system-wide io_wait cannot give.
	{component: "disk", name: "read_latency", key: "disk_read_latency", mode: 1, split: "device", splitTrim: "/dev/"},
	{component: "disk", name: "write_latency", key: "disk_write_latency", mode: 1, split: "device", splitTrim: "/dev/"},
	{component: "network", name: "throughput", key: "network_throughput", mode: 1, split: "interface"},
	{component: "network", name: "packet_count", key: "network_packet_count", mode: 1, split: "interface"},
	{component: "network", name: "error_count", labelKey: "type", labelSuffix: "_err", key: "network_error_packets", mode: 1, split: "interface"},
	{component: "network", name: "error_count", labelKey: "type", labelSuffix: "_drop", key: "network_dropped_packets", mode: 1, split: "interface"},
	// Chassis (BMC via ipmitool): inlet/outlet temperatures feed the chassis
	// health rules, power and fan speed are facility-relevant. Fans split by
	// the fan id label.
	{component: "chassis", name: "inlet_temp", key: "chassis_inlet_temp", mode: 1},
	{component: "chassis", name: "outlet_temp", key: "chassis_outlet_temp", mode: 1},
	{component: "chassis", name: "power", key: "chassis_power", mode: 1},
	{component: "chassis", name: "fan_speed", key: "chassis_fan_speed", mode: 1, split: "fan"},
}

// StaticMetricNames is the set of metric names the collectors emit once at
// startup then suppress via flags (see cpu/memory collectors). FilterStatic
// extracts these so they can be stashed for the Specs snapshot field. The
// cross-component identity metrics (device_model/gpu_info/npu_info/disk_info/
// net_info) are NOT here — they are collected once by hwinfo.go at startup,
// not via the periodic collectors.
var StaticMetricNames = map[string]bool{
	// CPU model + topology (lscpu / /proc/cpuinfo).
	"model_info": true, "numa_node_num": true, "core_num": true,
	"numa_core_num": true, "cpu_num": true,
	// CPU frequency range + cache sizes (/sys).
	"min_freq": true, "max_freq": true,
	"l1d_cache_size": true, "l1i_cache_size": true,
	"l2_cache_size": true, "l3_cache_size": true,
	// Memory DIMM inventory (dmidecode type 17).
	"module_info": true, "module_size": true, "module_num": true,
}

// FilterStatic returns the subset of metrics whose names are in
// StaticMetricNames. These are the one-shot device specs that must be stashed.
func FilterStatic(metrics []collector.Metric) []collector.Metric {
	var out []collector.Metric
	for _, m := range metrics {
		if StaticMetricNames[m.Name] {
			out = append(out, m)
		}
	}
	return out
}

// History is the per-component trend ring buffer: one point per tracked series
// (max across devices where configured) into a ring, returned as a copy.
type History struct {
	mu   sync.Mutex
	data map[string][]float64
	cap  int
}

// NewHistory creates a History with the given ring capacity (defaults to 60
// when <= 0).
func NewHistory(cap int) *History {
	if cap <= 0 {
		cap = 60
	}
	return &History{data: map[string][]float64{}, cap: cap}
}

// Update appends one point per tracked series (max across matching entries
// where configured) into the ring buffer and returns a copy. Specs with a
// split label additionally append one point per distinct device (keyed
// "<key>@<device>"), and with split2 a nested per-sub-device level
// ("<key>@<device>.<subdevice>", e.g. per chip within an NPU card) — each
// level applying the spec's mode (max/first) within its own scope, beside
// the aggregate series.
func (h *History) Update(metrics []collector.Metric) map[string][]float64 {
	h.mu.Lock()
	defer h.mu.Unlock()

	for _, spec := range TrackedSeries {
		var found float64 = -1
		splitFound := map[string]float64{}
		var splitOrder []string
		split2Found := map[string]float64{}
		var split2Order []string
		// acc accumulates one split level under the spec's mode
		// (mode 1 = max, mode 0 = first matching).
		acc := func(dst map[string]float64, order *[]string, k string, val float64) {
			if _, seen := dst[k]; !seen {
				*order = append(*order, k)
			}
			if cur, seen := dst[k]; !seen || (spec.mode == 1 && val > cur) {
				dst[k] = val
			}
		}
		for _, m := range metrics {
			if m.Component != spec.component || m.Name != spec.name {
				continue
			}
			if spec.labelKey != "" {
				v, ok := m.Labels[spec.labelKey]
				if !ok {
					continue
				}
				if spec.labelVal != "" && v != spec.labelVal {
					continue
				}
				if spec.labelPrefix != "" && !strings.HasPrefix(v, spec.labelPrefix) {
					continue
				}
				if spec.labelSuffix != "" && !strings.HasSuffix(v, spec.labelSuffix) {
					continue
				}
			}
			switch spec.mode {
			case 1: // max across matching entries
				if m.Value > found {
					found = m.Value
				}
			default: // first matching
				if found < 0 {
					found = m.Value
				}
			}
			if spec.split == "" {
				continue
			}
			v, ok := m.Labels[spec.split]
			if !ok || v == "" {
				continue // cannot join a per-device series
			}
			if spec.splitTrim != "" {
				v = strings.TrimPrefix(v, spec.splitTrim)
			}
			acc(splitFound, &splitOrder, v, m.Value)
			if spec.split2 == "" {
				continue
			}
			if c, ok2 := m.Labels[spec.split2]; ok2 && c != "" {
				acc(split2Found, &split2Order, v+"."+c, m.Value)
			}
		}
		if found < 0 {
			continue
		}
		h.appendPoint(spec.key, found)
		for _, v := range splitOrder {
			h.appendPoint(spec.key+"@"+v, splitFound[v])
		}
		for _, ck := range split2Order {
			h.appendPoint(spec.key+"@"+ck, split2Found[ck])
		}
	}

	out := make(map[string][]float64, len(h.data))
	for k, v := range h.data {
		cp := make([]float64, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

func (h *History) appendPoint(key string, value float64) {
	arr := append(h.data[key], value)
	if len(arr) > h.cap {
		arr = arr[len(arr)-h.cap:]
	}
	h.data[key] = arr
}
