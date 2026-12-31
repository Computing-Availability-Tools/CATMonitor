package faultsub

import (
	"sync"
	"testing"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/internal/collector"
)

// mockStorage records every Write (mirrors exporter_test.go's mock).
// Write is called concurrently in production (one goroutine per collector),
// so the recording itself must be mutex-guarded — like the real JSONLStorage.
type mockStorage struct {
	mu      sync.Mutex
	written [][]collector.Metric
}

func (m *mockStorage) Write(metrics []collector.Metric) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]collector.Metric, len(metrics))
	copy(cp, metrics)
	m.written = append(m.written, cp)
	return nil
}

func newTestStorage() (*FaultStorage, *recordingPusher) {
	rp := &recordingPusher{}
	subs := NewSubscriptionManager()
	subs.Add(&Subscription{
		Delivery: DeliveryWebhook,
		Endpoint: "http://eep/fault_event",
	})
	det := NewDetector(nil)
	disp := NewDispatcher(rp, subs, 0, 16, nil)
	fs := NewFaultStorage(&mockStorage{}, det, disp, nil)
	return fs, rp
}

func TestFaultStorageDelegatesToInner(t *testing.T) {
	mock := &mockStorage{}
	fs := NewFaultStorage(mock, NewDetector(nil), NewDispatcher(nil, NewSubscriptionManager(), 0, 0, nil), nil)

	fs.Write([]collector.Metric{mkNPU("temperature", 55, map[string]string{"npu_id": "0"})})
	if len(mock.written) != 1 {
		t.Fatalf("inner storage should get 1 write, got %d", len(mock.written))
	}
}

func TestFaultStoragePushesOnFault(t *testing.T) {
	fs, rp := newTestStorage()

	fs.Write([]collector.Metric{
		mkNPU("card_drop", 1, map[string]string{"npu_id": "3"}),
	})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && rp.count() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if rp.count() != 1 {
		t.Fatalf("expected 1 webhook push on fault, got %d", rp.count())
	}
}

func TestFaultStorageNoPushOnHealthy(t *testing.T) {
	fs, rp := newTestStorage()

	fs.Write([]collector.Metric{
		mkNPU("health_status", 1, map[string]string{"npu_id": "0", "status": "OK"}),
		mkNPU("card_drop", 0, map[string]string{"npu_id": "0"}),
	})
	time.Sleep(50 * time.Millisecond)
	if rp.count() != 0 {
		t.Fatalf("healthy batch should not push, got %d", rp.count())
	}
}

func TestFaultStorageNonNPUBatchNoPush(t *testing.T) {
	fs, rp := newTestStorage()

	fs.Write([]collector.Metric{
		{Component: "cpu", Name: "usage", Value: 99, Timestamp: time.Now()},
	})
	time.Sleep(50 * time.Millisecond)
	if rp.count() != 0 {
		t.Fatalf("cpu batch should not trigger fault push, got %d", rp.count())
	}
}

func TestFaultStorageSnapshot(t *testing.T) {
	fs, _ := newTestStorage()

	fs.Write([]collector.Metric{
		mkNPU("card_drop", 1, map[string]string{"npu_id": "3"}),
	})
	// tiny delay for async dispatch + snapshot update is sync (updateSnapshot
	// runs synchronously in Write before Dispatch), so snapshot is ready now.
	snap := fs.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("expected 1 active fault in snapshot, got %d", len(snap))
	}
	if ev, ok := snap["3"]; !ok || ev.Type != FaultCardDrop {
		t.Errorf("snapshot missing/ wrong: %+v", snap)
	}

	// Recovery clears the snapshot slot.
	fs.Write([]collector.Metric{
		mkNPU("card_drop", 0, map[string]string{"npu_id": "3"}),
	})
	if len(fs.Snapshot()) != 0 {
		t.Errorf("snapshot should be empty after recovery, got %+v", fs.Snapshot())
	}
}

// 外部代码审查场景 (1.5): 先 critical card_drop，再 warning error_code——
// 旧实现无条件覆盖快照槽位（critical 被 warning 顶掉），且 warning 恢复时
// 整槽清空，仍活跃的 critical 永久丢失（持续故障不重发事件）。
// 修复后：快照保留严重度最高者；warning 恢复只清 warning，critical 仍在。
func TestFaultStorageSnapshotSeverityOrdering(t *testing.T) {
	fs, _ := newTestStorage()

	// NPU 3 同时掉卡 (critical) 并出现错误码 (warning)。
	fs.Write([]collector.Metric{
		mkNPU("card_drop", 1, map[string]string{"npu_id": "3"}),
		mkNPU("error_code", 1, map[string]string{"npu_id": "3"}),
	})
	snap := fs.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("expected 1 rendered fault, got %d", len(snap))
	}
	if ev := snap["3"]; ev.Type != FaultCardDrop || ev.Severity != SeverityCritical {
		t.Errorf("snapshot should render the critical fault, got %+v", ev)
	}

	// 错误码恢复：只清自己，掉卡（仍活跃）继续显示。
	fs.Write([]collector.Metric{
		mkNPU("card_drop", 1, map[string]string{"npu_id": "3"}),
		mkNPU("error_code", 0, map[string]string{"npu_id": "3"}),
	})
	snap = fs.Snapshot()
	if ev, ok := snap["3"]; !ok || ev.Type != FaultCardDrop || ev.Severity != SeverityCritical {
		t.Errorf("after warning recovery the critical fault must remain, got %+v", snap)
	}
}

// 顶级故障恢复后，次级活跃故障晋升为该 NPU 的渲染项（单槽实现做不到）。
func TestFaultStorageSnapshotPromotion(t *testing.T) {
	fs, _ := newTestStorage()

	fs.Write([]collector.Metric{
		mkNPU("card_drop", 1, map[string]string{"npu_id": "3"}),
		mkNPU("error_code", 2, map[string]string{"npu_id": "3"}),
	})
	// 掉卡恢复，错误码仍在 → 快照应晋升为 warning error_code 而非清空。
	fs.Write([]collector.Metric{
		mkNPU("card_drop", 0, map[string]string{"npu_id": "3"}),
		mkNPU("error_code", 2, map[string]string{"npu_id": "3"}),
	})
	snap := fs.Snapshot()
	if ev, ok := snap["3"]; !ok || ev.Type != FaultErrorCode || ev.Severity != SeverityWarning {
		t.Errorf("after critical recovery the warning fault should be promoted, got %+v", snap)
	}

	// 错误码也恢复 → NPU 从快照消失。
	fs.Write([]collector.Metric{
		mkNPU("error_code", 0, map[string]string{"npu_id": "3"}),
	})
	if len(fs.Snapshot()) != 0 {
		t.Errorf("snapshot should be empty after all faults recover, got %+v", fs.Snapshot())
	}
}

func TestFaultStorageReady(t *testing.T) {
	fs, _ := newTestStorage()
	if fs.Ready() {
		t.Error("expected not ready before any write")
	}
	fs.Write([]collector.Metric{
		mkNPU("card_drop", 1, map[string]string{"npu_id": "3"}),
	})
	if !fs.Ready() {
		t.Error("expected ready after a fault write")
	}
}

func TestFaultStorageReadyHealthy(t *testing.T) {
	fs, _ := newTestStorage()
	if fs.Ready() {
		t.Error("expected not ready before any write")
	}
	// Write healthy metrics (no faults) — should still mark as ready
	fs.Write([]collector.Metric{
		mkNPU("health_status", 1, map[string]string{"npu_id": "0", "status": "OK"}),
		mkNPU("card_drop", 0, map[string]string{"npu_id": "0"}),
	})
	if !fs.Ready() {
		t.Error("expected ready after a healthy write")
	}
	if len(fs.Snapshot()) != 0 {
		t.Error("snapshot should be empty (no faults) but Ready should be true")
	}
}

func TestFaultStorageConcurrent(t *testing.T) {
	// Inline wiring (same as newTestStorage) so the mock's inner storage is
	// observable for the post-concurrency assertions below.
	mock := &mockStorage{}
	rp := &recordingPusher{}
	subs := NewSubscriptionManager()
	subs.Add(&Subscription{
		Delivery: DeliveryWebhook,
		Endpoint: "http://eep/fault_event",
	})
	det := NewDetector(nil)
	disp := NewDispatcher(rp, subs, 0, 16, nil)
	fs := NewFaultStorage(mock, det, disp, nil)

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			fs.Write([]collector.Metric{
				mkNPU("card_drop", float64(n%2), map[string]string{"npu_id": byteID(n)}),
			})
		}(i)
	}
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fs.Snapshot()
			fs.Ready()
		}()
	}
	wg.Wait()
	// Every concurrent write must be delegated to the inner storage exactly
	// once — a locked mock proves no batch is lost or torn under concurrency.
	if got := len(mock.written); got != 10 {
		t.Errorf("expected 10 inner writes, got %d", got)
	}
	for i, batch := range mock.written {
		if len(batch) != 1 {
			t.Errorf("write #%d has %d metrics, want 1", i, len(batch))
		}
	}
}

func byteID(n int) string {
	return string(rune('0' + n))
}
