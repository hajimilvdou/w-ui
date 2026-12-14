package client

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"w-ui/internal/testutil"
	"w-ui/pkg/protocol"
)

func TestOfflineTrafficAppendTamperChecks(t *testing.T) {
	dir := testutil.TempDir(t)
	s, err := NewSnapshotStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := protocol.TrafficReportPayload{
		NodeID: 1, XrayBootID: "offline", BatchID: "b-1", Seq: 1,
		UserDeltas: make([]protocol.UserTrafficDelta, 80000),
	}
	if err := s.EnqueueTrafficBatch(first); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, pendingTrafficFileName)
	info, err := os.Stat(path)
	if err != nil || info.Size() < trafficAppendMinSize {
		t.Fatalf("未达到大队列阈值: size=%d err=%v", info.Size(), err)
	}

	// 1. 外部修改队尾内容（即使尝试伪造相同大小和 mtime），verifyAppendTarget 必须拒绝追加。
	origTime := info.ModTime()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var saved [1]byte
	pos := info.Size() - 3 // 最后一个记录内部字节
	if _, err := f.ReadAt(saved[:], pos); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	flipped := byte('9')
	if saved[0] == flipped {
		flipped = '8'
	}
	if _, err := f.WriteAt([]byte{flipped}, pos); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	_ = os.Chtimes(path, origTime, origTime)

	f2, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.queue.verifyAppendTarget(f2); err == nil {
		_ = f2.Close()
		t.Fatal("尾记录被篡改时 verifyAppendTarget 应返回错误")
	}
	// 还原字节，再仅改动 mtime 验证同文件检查会拦截。
	if _, err := f2.WriteAt(saved[:], pos); err != nil {
		_ = f2.Close()
		t.Fatal(err)
	}
	_ = f2.Close()
	_ = os.Chtimes(path, origTime.Add(2*time.Second), origTime.Add(2*time.Second))

	f3, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f3.Close()
	if err := s.queue.verifyAppendTarget(f3); err == nil {
		t.Fatal("文件修改时间变化时 verifyAppendTarget 应返回错误")
	}
}

func BenchmarkOfflineTrafficAppendVerify(b *testing.B) {
	dir := b.TempDir()
	s, err := NewSnapshotStore(dir)
	if err != nil {
		b.Fatal(err)
	}
	// 模拟 ~8 MiB 的多批次离线队列（20 批，每批 8000 条 delta）。
	for i := 1; i <= 20; i++ {
		batch := protocol.TrafficReportPayload{
			NodeID: 1, XrayBootID: "bench", BatchID: fmt.Sprintf("b-%d", i), Seq: int64(i),
			UserDeltas: make([]protocol.UserTrafficDelta, 8000),
		}
		if err := s.EnqueueTrafficBatch(batch); err != nil {
			b.Fatal(err)
		}
	}
	path := filepath.Join(dir, pendingTrafficFileName)
	info, err := os.Stat(path)
	if err != nil || info.Size() < trafficAppendMinSize {
		b.Fatalf("队列大小不足: %d, %v", info.Size(), err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = f.Close() })

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := s.queue.verifyAppendTarget(f); err != nil {
			b.Fatal(err)
		}
	}
}
