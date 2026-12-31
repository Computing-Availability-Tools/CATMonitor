package health

import (
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/internal/collector"
)

// HealthScore represents the overall health evaluation result.
type HealthScore struct {
	Score      int                       `json:"score"`
	Grade      string                    `json:"grade"`
	ServerType string                    `json:"server_type"`
	Components map[string]ComponentScore `json:"components"`
	// MissingComponents lists components that produced no metrics this
	// cycle. Their weight is credited at full score — unknown is not
	// unhealthy — so an absent component neither drags the score down nor
	// hides behind it; the reason tells why, separating the ignorable "no
	// hardware" from the investigate-me "collection failed".
	MissingComponents []MissingComponent `json:"missing_components,omitempty"`
	Timestamp         time.Time          `json:"timestamp"`
}

// MissingComponent records one absent component and why it produced no
// metrics.
type MissingComponent struct {
	Component string `json:"component"`
	Reason    string `json:"reason"`
}

// StatusDisabled marks a collector disabled by config. The scheduler never
// reports it (disabled collectors do not run); callers derive it from the
// registry metadata (CollectorInfo.Enabled) when building the status map.
const StatusDisabled = "disabled"

// ComponentScore holds the score and deductions for a single component.
type ComponentScore struct {
	Score      int         `json:"score"`
	Max        int         `json:"max"`
	Deductions []Deduction `json:"deductions"`
}

// Deduction represents a single penalty applied to a component.
type Deduction struct {
	Rule    string  `json:"rule"`
	Penalty float64 `json:"penalty"`
}

// Evaluator evaluates server health based on collected metrics.
type Evaluator struct {
	scheme WeightScheme
}

// NewEvaluator creates an Evaluator with the given weight scheme.
func NewEvaluator(scheme WeightScheme) *Evaluator {
	return &Evaluator{scheme: scheme}
}

// Evaluate takes all collected metrics and produces a health score.
// Components without metrics are credited at full weight and listed in
// MissingComponents with reason "未采集到" (no run statuses available — the
// one-shot CLI path).
func (e *Evaluator) Evaluate(metrics []collector.Metric) HealthScore {
	return e.EvaluateWithStatus(metrics, nil)
}

// EvaluateWithStatus is Evaluate with the per-collector run statuses
// (collector name -> ok/empty/error/disabled), which refine the reason
// attached to each missing component: "无硬件或被过滤" (expected on
// hardware-less machines), "采集失败" (investigate — hardware may exist
// but is unreachable), "配置关闭" (deliberate user choice). All three are
// credited at full weight the same way.
func (e *Evaluator) EvaluateWithStatus(metrics []collector.Metric, statuses map[string]string) HealthScore {
	byComponent := groupByComponent(metrics)

	// Auto-detect server type into a local scheme copy so the evaluation
	// stays pure and idempotent: the daemon reuses one Evaluator across
	// cycles, and mutating e.scheme would leave a stale accelerated scheme
	// after the first detection even on later cpu-only batches.
	scheme := e.scheme
	if _, hasGPU := byComponent["gpu"]; hasGPU {
		scheme = Accelerated8CardScheme
	} else if npuMetrics, hasNPU := byComponent["npu"]; hasNPU {
		switch npuCardCount(npuMetrics) {
		case 5, 6, 7, 8:
			scheme = Accelerated8CardScheme
		case 3, 4:
			scheme = Accelerated4CardScheme
		default: // 1-2 cards
			scheme = Accelerated2CardScheme
		}
	}

	components := make(map[string]ComponentScore)
	var missing []MissingComponent
	totalScore := 0

	// GPU and NPU share one accelerator seat (scheme.GPU): an absent
	// sibling is credited 0 — the seat is held by the present one — and an
	// entirely empty seat is credited once (to the gpu slot). Coexistence
	// (both present) keeps today's behavior and is deliberately deferred.
	gpuPresent := byComponent["gpu"] != nil
	npuPresent := byComponent["npu"] != nil
	gpuMissingCredit, npuMissingCredit := 0, 0
	if !gpuPresent && !npuPresent {
		gpuMissingCredit = scheme.GPU // empty accelerator seat, credited once
	}

	type compEval struct {
		weight        int                                          // evaluation weight (present path)
		missingCredit int                                          // score credited when absent
		eval          func([]collector.Metric, int) ComponentScore // present-path scorer
	}
	evals := map[string]compEval{
		"cpu":     {scheme.CPU, scheme.CPU, evaluateCPU},
		"memory":  {scheme.Memory, scheme.Memory, evaluateMemory},
		"disk":    {scheme.Disk, scheme.Disk, evaluateDisk},
		"gpu":     {scheme.GPU, gpuMissingCredit, evaluateGPU},
		"npu":     {scheme.GPU, npuMissingCredit, evaluateNPU},
		"network": {scheme.Network, scheme.Network, evaluateNetwork},
		"chassis": {scheme.Chassis, scheme.Chassis, evaluateChassis},
	}
	// Fixed order keeps the missing list stable for tests and consumers.
	for _, comp := range []string{"cpu", "memory", "disk", "gpu", "npu", "network", "chassis"} {
		ce := evals[comp]
		if m, ok := byComponent[comp]; ok {
			score := ce.eval(m, ce.weight)
			components[comp] = score
			totalScore += score.Score
			continue
		}
		// Absent: credit the full weight — unknown is not unhealthy — and
		// disclose it. (The former special case — chassis weight merging
		// into CPU on BMC-less machines — is retired; this general rule
		// replaces it, so every component's max stays at its scheme value.)
		totalScore += ce.missingCredit
		missing = append(missing, MissingComponent{Component: comp, Reason: missingReason(statuses[comp])})
	}

	serverType := "cpu_only"
	if scheme.GPU > 0 {
		if _, hasGPU := byComponent["gpu"]; hasGPU {
			serverType = "accelerated"
		} else if _, hasNPU := byComponent["npu"]; hasNPU {
			serverType = "accelerated"
		}
	}

	return HealthScore{
		Score:             totalScore,
		Grade:             gradeForScore(totalScore),
		ServerType:        serverType,
		Components:        components,
		MissingComponents: missing,
		Timestamp:         time.Now(),
	}
}

// missingReason explains why a component produced no metrics, from the
// collector's run status: a collector that ran cleanly and found nothing is
// expected on hardware-less machines; a failing collector must be
// investigated (the score still credits it in full — the fault surfaces via
// this reason, the console's red collector status, and faultsub events,
// not via a silent score drop); a disabled collector is a deliberate user
// choice.
func missingReason(status string) string {
	switch status {
	case collector.StatusEmpty:
		return "无硬件或被过滤"
	case collector.StatusError:
		return "采集失败"
	case StatusDisabled:
		return "配置关闭"
	default:
		return "未采集到" // no run statuses (one-shot CLI) or not yet run
	}
}

// groupByComponent groups metrics by their component field.
func groupByComponent(metrics []collector.Metric) map[string][]collector.Metric {
	result := make(map[string][]collector.Metric)
	for _, m := range metrics {
		result[m.Component] = append(result[m.Component], m)
	}
	return result
}

// npuCardCount counts unique NPU card IDs (npu_id label) across all NPU
// metrics. chip0 + chip1 share the same card_id, so this gives the physical
// card count rather than chip count.
func npuCardCount(metrics []collector.Metric) int {
	seen := map[string]bool{}
	for _, m := range metrics {
		if id, ok := m.Labels["npu_id"]; ok {
			seen[id] = true
		}
	}
	if len(seen) == 0 {
		// Fallback: use npu_num metric (chip count / 2).
		if m := findMetric(metrics, "npu", "npu_num", "", ""); m != nil {
			n := int(m.Value) / 2
			if n == 0 {
				n = 1
			}
			return n
		}
	}
	return len(seen)
}

// gradeForScore maps a numeric score to a health grade.
func gradeForScore(score int) string {
	switch {
	case score >= 90:
		return "Excellent"
	case score >= 75:
		return "Good"
	case score >= 60:
		return "Warning"
	default:
		return "Critical"
	}
}
