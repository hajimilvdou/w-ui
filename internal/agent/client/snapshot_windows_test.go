package client

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// --- 用真实的 Windows 共享模式占住旧临时文件，避免靠时序碰撞复现 ---
func TestSnapshotCheckpointBusyTemp(t *testing.T) {
	store, queue := checkpointQueue(t)
	path := filepath.Join(store.dataDir, trafficAckFileName)
	tmp := path + ".tmp"
	original := []byte("occupied")
	if err := os.WriteFile(tmp, original, 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.UTF16PtrFromString(tmp)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(handle)

	for _, id := range []string{"1", "2"} {
		if err := store.AckTrafficBatch(id); err != nil {
			t.Fatalf("旧临时文件被占用时确认失败: %v", err)
		}
	}
	// --- 写入中断必须保留上次进度，只清理本次创建的临时文件 ---
	interrupted := errors.New("模拟写入中断")
	err = atomicWrite(path, func(f *os.File) error {
		if _, err := f.WriteString("partial"); err != nil {
			return err
		}
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("写入中断返回值不符: %v", err)
	}
	checkRestartedQueue(t, store.dataDir, queue[2:])
	if got, err := os.ReadFile(tmp); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("占用中的临时文件发生变化: %v", err)
	}
	entries, err := os.ReadDir(store.dataDir)
	if err != nil || len(entries) != 3 {
		t.Fatalf("目录应只保留主队列、确认进度及原临时文件: %v, %v", entries, err)
	}
}
