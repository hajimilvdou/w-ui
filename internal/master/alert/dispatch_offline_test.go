package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// --- 所有请求都在内存中结束，不监听端口、不访问通知服务 ---
type heldTransport struct {
	started      chan struct{}
	release      chan struct{}
	mu           sync.Mutex
	active, peak int
	counts       map[string]int
}

func (h *heldTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	var body struct{ Node string }
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.active++
	h.peak = max(h.peak, h.active)
	h.counts[body.Node]++
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.active--
		h.mu.Unlock()
	}()
	h.started <- struct{}{}
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-h.release:
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	}
}

func offlineDispatchEngine(t *testing.T, total int) (*Engine, *heldTransport) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := NewEngine(st, hub.NewHub(st))
	tr := &heldTransport{started: make(chan struct{}, total*2), release: make(chan struct{}), counts: make(map[string]int)}
	e.httpClient.Transport = tr
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Channels.Webhook.Enabled = true
	cfg.Channels.Webhook.URL = "https://offline.invalid/alert"
	if err := SaveConfig(t.Context(), st, cfg); err != nil {
		t.Fatal(err)
	}
	nodes := make([]store.Node, total)
	for i := range nodes {
		nodes[i] = store.Node{Name: fmt.Sprintf("node-%d", i), MonthlyQuotaBytes: 100, TrafficOffsetRx: 85}
	}
	if err := st.DB().CreateInBatches(nodes, 10).Error; err != nil {
		t.Fatal(err)
	}
	return e, tr
}

func startOfflineDispatch(t *testing.T, e *Engine, rounds int) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ticks := make(chan time.Time, rounds)
	for range rounds {
		ticks <- time.Now()
	}
	close(ticks)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.run(ctx, ticks)
	}()
	t.Cleanup(func() {
		cancel()
		waitForDispatch(t, done, 1)
	})
	return cancel, done
}

func waitForDispatch(t *testing.T, ch <-chan struct{}, count int) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for i := range count {
		select {
		case <-ch:
		case <-timer.C:
			t.Fatalf("等待告警处理超时，完成 %d/%d", i, count)
		}
	}
}

func TestOfflineDispatchBurst(t *testing.T) {
	const total = dispatchWorkers + dispatchQueueSize + 11
	e, tr := offlineDispatchEngine(t, total)
	// --- 第一次检查触发的事件超出队列容量，第二次检查相同状态不应重复发送 ---
	_, done := startOfflineDispatch(t, e, 2)
	waitForDispatch(t, tr.started, dispatchWorkers)
	close(tr.release)
	waitForDispatch(t, done, 1)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.active != 0 || tr.peak != 8 || len(tr.counts) != total {
		t.Fatalf("未退出 %d，峰值 %d，实际发送 %d/%d", tr.active, tr.peak, len(tr.counts), total)
	}
	for name, count := range tr.counts {
		if count != 1 {
			t.Errorf("%s 发送次数 %d", name, count)
		}
	}
	var saved int64
	if err := e.store.DB().Model(&store.AlertEvent{}).Where("channel = ? AND status = ?", "webhook", "sent").Count(&saved).Error; err != nil || saved != int64(total) {
		t.Fatalf("应保存 %d 条成功记录，实际 %d，错误 %v", total, saved, err)
	}
}

func TestOfflineDispatchCancellation(t *testing.T) {
	e, tr := offlineDispatchEngine(t, dispatchWorkers+dispatchQueueSize+1)
	cancel, done := startOfflineDispatch(t, e, 1)
	waitForDispatch(t, tr.started, dispatchWorkers)
	cancel()
	waitForDispatch(t, done, 1)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.active != 0 || len(tr.counts) != dispatchWorkers {
		t.Fatalf("取消时仍有 %d 条在发送，启动了 %d 条", tr.active, len(tr.counts))
	}
}

func TestOfflineDispatchChannelIsolation(t *testing.T) {
	e, tr := offlineDispatchEngine(t, 1)
	close(tr.release)
	cfg := LoadConfig(t.Context(), e.store)
	// --- 首个通道缺少配置，在本地校验时失败，后续模拟通道仍要工作 ---
	cfg.Channels.Telegram.Enabled = true
	if err := SaveConfig(t.Context(), e.store, cfg); err != nil {
		t.Fatal(err)
	}
	_, done := startOfflineDispatch(t, e, 1)
	waitForDispatch(t, done, 1)
	var events []store.AlertEvent
	if err := e.store.ReadDB().Order("id").Find(&events).Error; err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Channel != "telegram" || events[0].Status != "failed" ||
		events[1].Channel != "webhook" || events[1].Status != "sent" {
		t.Fatal("不同通道的发送结果应分别保存")
	}
}
