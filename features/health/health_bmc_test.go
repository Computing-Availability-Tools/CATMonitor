package health

import (
	"testing"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/internal/collector"
)

// mkComp 构造指定部件的一条健康指标。
func mkComp(component, name string, value float64, labels map[string]string) collector.Metric {
	if labels == nil {
		labels = map[string]string{}
	}
	return collector.Metric{Component: component, Name: name, Value: value, Labels: labels, Timestamp: time.Now()}
}

func chassisMetrics() []collector.Metric {
	return []collector.Metric{
		mkComp("chassis", "inlet_temp", 25, map[string]string{"sensor": "inlet"}),
		mkComp("chassis", "outlet_temp", 30, map[string]string{"sensor": "outlet"}),
	}
}

// 无 BMC（无 chassis 指标）时: chassis 缺席按满分计入并进缺席清单，CPU
// 满额保持方案原值 25/20/15/15——旧的"并入 CPU"转移特例已退役。
func TestNoBMCChassisFullCredit(t *testing.T) {
	cases := []struct {
		scheme     WeightScheme
		wantCPUMax int
	}{
		{CPUOnlyScheme, 25},
		{Accelerated2CardScheme, 20},
		{Accelerated4CardScheme, 15},
		{Accelerated8CardScheme, 15},
	}
	for _, tc := range cases {
		// 输入不含任何 chassis 指标；采集器状态报 empty（无 BMC）。
		metrics := []collector.Metric{
			mkComp("cpu", "usage", 45, map[string]string{"core": "total"}),
			mkComp("memory", "usage", 50, nil),
			mkComp("disk", "space_usage", 40, nil),
			mkComp("network", "error_count", 0, nil),
		}
		score := NewEvaluator(tc.scheme).EvaluateWithStatus(metrics,
			map[string]string{"chassis": collector.StatusEmpty})
		comp, ok := score.Components["cpu"]
		if !ok || comp.Max != tc.wantCPUMax {
			t.Errorf("scheme %+v 无 BMC: cpu Max = %v(ok=%v), want %d", tc.scheme, comp, ok, tc.wantCPUMax)
		}
		if chas, ok := score.Components["chassis"]; ok {
			t.Errorf("scheme %+v 无 BMC: chassis 不应被评估, got %+v", tc.scheme, chas)
		}
		// 全健康 + chassis 满分计入 → 总分 100。
		if score.Score != 100 || score.Grade != "Excellent" {
			t.Errorf("scheme %+v 无 BMC 全健康: score=%d grade=%s, want 100/Excellent", tc.scheme, score.Score, score.Grade)
		}
		if miss := findMissing(score.MissingComponents, "chassis"); miss == nil || miss.Reason != "无硬件或被过滤" {
			t.Errorf("scheme %+v 无 BMC: chassis 缺席理由 = %+v, want 无硬件或被过滤", tc.scheme, miss)
		}
	}
}

func findMissing(list []MissingComponent, comp string) *MissingComponent {
	for i := range list {
		if list[i].Component == comp {
			return &list[i]
		}
	}
	return nil
}

// 有 chassis 指标时权重不转移（四方案原值）。
func TestNoTransferWhenChassisPresent(t *testing.T) {
	cases := []struct {
		scheme     WeightScheme
		wantCPUMax int
	}{
		{CPUOnlyScheme, 25},
		{Accelerated8CardScheme, 15},
	}
	for _, tc := range cases {
		metrics := []collector.Metric{
			mkComp("cpu", "usage", 45, map[string]string{"core": "total"}),
			mkComp("memory", "usage", 50, nil),
			mkComp("disk", "space_usage", 40, nil),
		}
		metrics = append(metrics, chassisMetrics()...)
		score := NewEvaluator(tc.scheme).Evaluate(metrics)
		if comp, ok := score.Components["cpu"]; !ok || comp.Max != tc.wantCPUMax {
			t.Errorf("scheme %+v 有 chassis: cpu Max = %v(ok=%v), want %d", tc.scheme, comp, ok, tc.wantCPUMax)
		}
		if chas, ok := score.Components["chassis"]; !ok || chas.Max != 10 {
			t.Errorf("scheme %+v 有 chassis: chassis Max = %v(ok=%v), want 10", tc.scheme, chas, ok)
		}
	}
}

// 分组存在性决定评估与否：有指标（哪怕值为 0）即正常评估；分组为空即按
// 满分计入并进缺席清单（不再转移到 CPU）。
func TestPresenceGatesEvaluation(t *testing.T) {
	withZero := []collector.Metric{
		mkComp("cpu", "usage", 45, map[string]string{"core": "total"}),
		mkComp("chassis", "inlet_temp", 0, map[string]string{"sensor": "inlet"}),
	}
	score := NewEvaluator(CPUOnlyScheme).Evaluate(withZero)
	if comp, ok := score.Components["cpu"]; !ok || comp.Max != 25 {
		t.Errorf("chassis 值为 0 但分组存在: cpu Max = %v(ok=%v), want 25", comp, ok)
	}

	emptyGroup := []collector.Metric{
		mkComp("cpu", "usage", 45, map[string]string{"core": "total"}),
		mkComp("memory", "usage", 50, nil),
	}
	score = NewEvaluator(CPUOnlyScheme).Evaluate(emptyGroup)
	if comp, ok := score.Components["cpu"]; !ok || comp.Max != 25 {
		t.Errorf("chassis 分组为空: cpu Max = %v(ok=%v), want 25（不再转移）", comp, ok)
	}
	if findMissing(score.MissingComponents, "chassis") == nil {
		t.Error("chassis 分组为空: 应进缺席清单")
	}
}

// 检测到 GPU/NPU 指标时自动检测结果优先于传入方案（Evaluate 内部覆盖），
// 且调用幂等（纯函数，两次结果一致）。
func TestAutoDetectOverridesPassedScheme(t *testing.T) {
	metrics := []collector.Metric{
		mkComp("cpu", "usage", 45, map[string]string{"core": "total"}),
		mkComp("memory", "usage", 50, nil),
		mkComp("disk", "space_usage", 40, nil),
		// 4 卡 NPU → 自动检测应选 accelerated_4card（GPU 满额 30）。
		mkComp("npu", "temperature", 40, map[string]string{"npu_id": "0"}),
		mkComp("npu", "temperature", 40, map[string]string{"npu_id": "1"}),
		mkComp("npu", "temperature", 40, map[string]string{"npu_id": "2"}),
		mkComp("npu", "temperature", 40, map[string]string{"npu_id": "3"}),
	}
	e := NewEvaluator(CPUOnlyScheme) // 显式传入 cpu_only，但有 NPU 指标。
	s1 := e.Evaluate(metrics)
	s2 := e.Evaluate(metrics)

	if comp, ok := s1.Components["npu"]; !ok || comp.Max != 30 {
		t.Errorf("auto 覆盖传入方案: npu Max = %v(ok=%v), want 30（4card 档）", comp, ok)
	}
	if s1.Score != s2.Score || len(s1.Components) != len(s2.Components) {
		t.Error("Evaluate 应幂等：两次结果不一致")
	}
}

// npu_num/2 fallback 结果为 0 时取 1（如 npu_num=1 → 1-2 卡档，GPU 满额 20）。
func TestFallbackCardCountZeroBecomesOne(t *testing.T) {
	metrics := []collector.Metric{
		mkComp("cpu", "usage", 45, map[string]string{"core": "total"}),
		mkComp("memory", "usage", 50, nil),
		// npu_num=1 且无 npu_id 标签：1/2=0 → 取 1。
		mkComp("npu", "npu_num", 1, nil),
	}
	score := NewEvaluator(CPUOnlyScheme).Evaluate(metrics)
	comp, ok := score.Components["npu"]
	if !ok || comp.Max != 20 {
		t.Errorf("npu_num=1 fallback: npu Max = %v(ok=%v), want 20（1-2 卡档）", comp, ok)
	}
}

// 审查场景复现 (1.4): CPU/Memory 健康、Disk/Network/Chassis 缺失——
// 修复前总分 60 (Warning, 缺席静默扣满额)；修复后缺席按满分计入 →
// 100/Excellent + 缺席清单披露。
func TestMissingComponentsFullScore(t *testing.T) {
	metrics := []collector.Metric{
		mkComp("cpu", "usage", 45, map[string]string{"core": "total"}),
		mkComp("memory", "usage", 50, nil),
	}
	score := NewEvaluator(CPUOnlyScheme).Evaluate(metrics)
	if score.Score != 100 || score.Grade != "Excellent" {
		t.Errorf("healthy cpu+memory with the rest absent: score=%d grade=%s, want 100/Excellent", score.Score, score.Grade)
	}
	for _, comp := range []string{"disk", "network", "chassis"} {
		if miss := findMissing(score.MissingComponents, comp); miss == nil {
			t.Errorf("%s should be in the missing list", comp)
		} else if miss.Reason != "未采集到" {
			t.Errorf("%s reason = %q, want 未采集到 (no statuses)", comp, miss.Reason)
		}
	}
}

// 四态理由映射: empty=无硬件或被过滤 / error=采集失败 / disabled=配置关闭 /
// 未知=未采集到。分数一视同仁按满分计入。
func TestMissingReasonsByStatus(t *testing.T) {
	metrics := []collector.Metric{
		mkComp("cpu", "usage", 45, map[string]string{"core": "total"}),
		mkComp("memory", "usage", 50, nil),
		mkComp("disk", "space_usage", 40, nil),
		mkComp("network", "error_count", 0, nil),
	}
	statuses := map[string]string{
		"gpu":     collector.StatusEmpty,
		"npu":     collector.StatusError,
		"chassis": StatusDisabled,
	}
	score := NewEvaluator(CPUOnlyScheme).EvaluateWithStatus(metrics, statuses)
	want := map[string]string{"gpu": "无硬件或被过滤", "npu": "采集失败", "chassis": "配置关闭"}
	for comp, reason := range want {
		miss := findMissing(score.MissingComponents, comp)
		if miss == nil {
			t.Fatalf("%s not in missing list", comp)
		}
		if miss.Reason != reason {
			t.Errorf("%s reason = %q, want %q", comp, miss.Reason, reason)
		}
	}
	// cpu_only 下加速器权重 0，三者缺席仍然满分计入 → 总分 100。
	if score.Score != 100 {
		t.Errorf("score = %d, want 100", score.Score)
	}
}

// GPU/NPU 共用一个加速器座位: NPU 在场评估，缺席的 GPU 记 0 分
// (座位被占)，NPU 机器总分不被缺席兄弟撑爆。
func TestAcceleratorSeatAbsentSiblingZeroCredit(t *testing.T) {
	metrics := []collector.Metric{
		mkComp("cpu", "usage", 45, map[string]string{"core": "total"}),
		mkComp("memory", "usage", 50, nil),
		mkComp("disk", "space_usage", 40, nil),
		mkComp("network", "error_count", 0, nil),
		mkComp("chassis", "inlet_temp", 25, map[string]string{"sensor": "inlet"}),
		// 4 卡 NPU → accelerated_4card, GPU 权重 30。
		mkComp("npu", "temperature", 40, map[string]string{"npu_id": "0"}),
		mkComp("npu", "temperature", 40, map[string]string{"npu_id": "1"}),
		mkComp("npu", "temperature", 40, map[string]string{"npu_id": "2"}),
		mkComp("npu", "temperature", 40, map[string]string{"npu_id": "3"}),
	}
	score := NewEvaluator(CPUOnlyScheme).EvaluateWithStatus(metrics,
		map[string]string{"gpu": collector.StatusEmpty})
	if score.Score != 100 {
		t.Errorf("NPU machine with absent GPU sibling: score=%d, want 100 (seat held by NPU, no double credit)", score.Score)
	}
	if miss := findMissing(score.MissingComponents, "gpu"); miss == nil || miss.Reason != "无硬件或被过滤" {
		t.Errorf("gpu missing entry = %+v, want reason 无硬件或被过滤", miss)
	}
}
