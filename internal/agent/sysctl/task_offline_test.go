package sysctl

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
)

// --- 只模拟任务登记和内存参数变化，不触发真实测速或网卡操作 ---
func TestOfflineTaskDistinctIDs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tuner := &Tuner{dryRunSystem: true}
		start := func() string {
			t.Helper()
			st, err := tuner.startTask(t.Context(), TaskRequest{Mode: "verify"}, func(context.Context, TaskRequest) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			return st.TaskID
		}
		if first, second := start(), start(); first == second {
			t.Error("同一毫秒内的新旧任务共用编号")
		}
	})
}

func TestOfflineTaskStaleCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tuner := &Tuner{dryRunSystem: true}
		defer tuner.StopTasks()
		start := func() string {
			t.Helper()
			st, err := tuner.startTask(t.Context(), TaskRequest{Mode: "auto"}, func(ctx context.Context, _ TaskRequest) error {
				<-ctx.Done()
				return ctx.Err()
			})
			if err != nil {
				t.Fatal(err)
			}
			return st.TaskID
		}
		previous := start()
		tuner.StopTasks()
		current := start()
		for _, id := range []string{"", previous} {
			if _, err := tuner.CancelTaskByID(id); err == nil {
				t.Fatal("过期取消请求被接受")
			}
		}
		synctest.Wait()
		if st := tuner.GetTaskStatus(); st.Status != "running" || st.TaskID != current {
			t.Fatal("新任务被误停")
		}
		if _, err := tuner.CancelTaskByID(current); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if st, err := tuner.CancelTaskByID(current); err != nil || st.Status != "canceled" {
			t.Fatal("重复取消没有返回当前终态", err)
		}
	})
}

func TestOfflineTaskBlocksTemporarySnapshot(t *testing.T) {
	tuner, values := offlineArchiveTuner(t)
	if _, err := tuner.SaveArchive("initial", "proxy", 0, 0); err != nil {
		t.Fatal(err)
	}
	values["net.core.rmem_max"] = "256"
	_, err := tuner.startTask(t.Context(), TaskRequest{Mode: " Sweep "}, func(ctx context.Context, req TaskRequest) error {
		if req.Mode != "sweep" {
			t.Error("工作函数收到的模式没有规范化")
		}
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tuner.StopTasks()
	if _, err := tuner.SaveArchive("temporary", "proxy", 0, 0); err == nil {
		t.Error("临时状态被写入存档")
	}
	if _, err := tuner.RestoreArchive("1"); err == nil {
		t.Error("任务期间允许恢复存档")
	}
	if _, err := tuner.Rollback(); err == nil {
		t.Error("任务期间允许回滚")
	}
	if _, err := tuner.Apply(); err == nil {
		t.Error("任务期间允许手动调优")
	}
	if values["net.core.rmem_max"] != "256" || len(tuner.ListArchives()) != 2 {
		t.Error("任务期间修改了配置或存档")
	}
	if err := tuner.RenameArchive("1", "renamed"); err != nil {
		t.Error("重命名不应被阻塞", err)
	}
	tuner.StopTasks()
	if _, err := tuner.SaveArchive("after", "proxy", 0, 0); err != nil {
		t.Fatal(err)
	}
}

// --- 将清理过程停在回调中，验证终态、任务接管和停机等待 ---
func TestOfflineTaskCleanupBarrier(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tuner := &Tuner{dryRunSystem: true}
		release := make(chan struct{})
		simulate := func(ctx context.Context, _ TaskRequest) error {
			<-ctx.Done()
			return restoreTaskQueue(ctx.Err(), func() error {
				<-release
				return errors.New("模拟队列错误")
			})
		}
		req := TaskRequest{Mode: "auto"}
		if _, err := tuner.startTask(t.Context(), req, simulate); err != nil {
			t.Fatal(err)
		}
		tuner.CancelTask()
		stopped := make(chan struct{})
		go func() { tuner.StopTasks(); close(stopped) }()
		synctest.Wait()
		select {
		case <-stopped:
			t.Fatal("清理还未结束，停机已返回")
		default:
		}
		if st := tuner.GetTaskStatus(); st.Status != "running" || st.FinishedAt != "" {
			t.Fatal("提前发布终态", st)
		}
		if _, err := tuner.startTask(t.Context(), req, simulate); err == nil {
			t.Fatal("旧任务尚未清理就启动了新任务")
		}
		if err := tuner.lockManual(); err == nil {
			tuner.opMu.Unlock()
			t.Fatal("清理期间未保护临时状态")
		}
		close(release)
		<-stopped
		st := tuner.GetTaskStatus()
		if st.Status != "error" || st.FinishedAt == "" || !strings.Contains(st.Error, "模拟队列错误") {
			t.Fatal("恢复失败被取消状态掩盖", st)
		}
		if _, err := tuner.startTask(t.Context(), req, func(ctx context.Context, _ TaskRequest) error {
			<-ctx.Done()
			return ctx.Err()
		}); err != nil {
			t.Fatal(err)
		}
		tuner.StopTasks()
		if st := tuner.GetTaskStatus(); st.Status != "canceled" || st.Error != "" {
			t.Fatal("新任务状态错误", st)
		}
	})
}

func TestOfflineTaskVerifyAndAutomaticSave(t *testing.T) {
	tuner, _ := offlineArchiveTuner(t)
	if _, err := tuner.startTask(t.Context(), TaskRequest{Mode: "verify"}, func(ctx context.Context, _ TaskRequest) error {
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	defer tuner.StopTasks()
	if _, err := tuner.SaveArchive("manual", "mixed", 300, 80); err != nil {
		t.Fatal("只读复验期间应允许保存", err)
	}
	tuner.StopTasks()
	release := make(chan struct{})
	if _, err := tuner.startTask(t.Context(), TaskRequest{Mode: "auto"}, func(ctx context.Context, _ TaskRequest) error {
		<-release
		_, err := tuner.tuneForTask(ctx, TuneOptions{SaveName: "automatic", Role: "mixed", BWMbps: 500})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tuner.taskMu.Lock()
	done := tuner.taskDone
	tuner.taskMu.Unlock()
	close(release)
	<-done
	if st := tuner.GetTaskStatus(); st.Status != "done" || st.ProgressPct != 100 {
		t.Fatal(st)
	}
	if items := tuner.ListArchives(); len(items) != 3 || items[2].Name != "automatic" {
		t.Fatal("自动保存被错误拦截", items)
	}
}

func TestOfflineTaskCancelledBeforeMutation(t *testing.T) {
	tuner, _ := offlineArchiveTuner(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := tuner.startTask(ctx, TaskRequest{Mode: "auto"}, func(context.Context, TaskRequest) error {
		t.Error("已取消的请求启动了后台任务")
		return nil
	}); !errors.Is(err, context.Canceled) || tuner.GetTaskStatus().Status != "idle" {
		t.Fatalf("过期请求被登记 %v", err)
	}
	if _, err := tuner.tuneForTask(ctx, TuneOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(tuner.ListArchives()) != 0 {
		t.Fatal("任务已取消仍写入了存档")
	}
}
