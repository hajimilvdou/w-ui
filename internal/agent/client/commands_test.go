package client

import (
	"context"
	"math"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"w-ui/pkg/protocol"
)

func offlineCommand(t *testing.T, ms int64) *protocol.Envelope {
	t.Helper()
	env, err := protocol.NewEnvelope(protocol.MsgCmdExec, "one", protocol.CmdExecPayload{
		CmdID: "one", Action: "check_env", TimeoutMS: ms,
	})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestOfflineCommandSessionIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var workers sync.WaitGroup
		write := func(context.Context, *protocol.Envelope) error {
			t.Error("取消后仍回传了结果")
			return nil
		}
		old, current := newControlSession(t.Context(), write), newControlSession(t.Context(), write)
		defer old.stop()
		defer current.stop()
		started := make(chan context.Context, 4)
		run := func(ctx context.Context, cmd protocol.CmdExecPayload) commandResult {
			started <- ctx
			<-ctx.Done()
			return commandResult{}
		}
		env := offlineCommand(t, 0)
		old.handleCommand(env, &workers, run, nil)
		first := <-started
		old.handleCommand(env, &workers, run, nil)
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("重复执行")
		}
		current.handleCommand(env, &workers, run, nil)
		second := <-started
		old.handleCommand(&protocol.Envelope{Type: protocol.MsgCmdCancel, ID: "one"}, &workers, run, nil)
		synctest.Wait()
		if first.Err() != context.Canceled || second.Err() != nil {
			t.Fatal("取消跨越了连接")
		}
		current.stop()
		workers.Wait()
		if second.Err() != context.Canceled || len(old.commands)+len(current.commands) != 0 {
			t.Fatal("断线后命令未清理")
		}
	})
}

func TestOfflineCommandTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newControlSession(t.Context(), func(context.Context, *protocol.Envelope) error {
			t.Error("超时后仍回传了结果")
			return nil
		})
		defer s.stop()
		var workers sync.WaitGroup
		for _, tc := range []struct {
			ms   int64
			want time.Duration
		}{
			{17, 17 * time.Millisecond}, {0, 30 * time.Second}, {math.MaxInt64, 30 * time.Second},
		} {
			start := time.Now()
			s.handleCommand(offlineCommand(t, tc.ms), &workers, func(ctx context.Context, _ protocol.CmdExecPayload) commandResult {
				<-ctx.Done()
				if ctx.Err() != context.DeadlineExceeded {
					t.Error(ctx.Err())
				}
				return commandResult{}
			}, nil)
			workers.Wait()
			if time.Since(start) != tc.want || len(s.commands) != 0 {
				t.Fatalf("时限 %d，耗时 %v", tc.ms, time.Since(start))
			}
		}
	})
}

func TestOfflineCommandCommittedUpdate(t *testing.T) {
	var workers sync.WaitGroup
	parent, restart := context.WithCancelCause(t.Context())
	defer restart(nil)
	s := newControlSession(parent, nil)
	defer s.stop()
	bad := offlineCommand(t, 0)
	bad.ID = "two"
	for _, env := range []*protocol.Envelope{bad, offlineCommand(t, -1)} {
		s.handleCommand(env, &workers, func(context.Context, protocol.CmdExecPayload) commandResult {
			t.Error("错误的命令仍被执行")
			return commandResult{}
		}, nil)
	}
	workers.Wait()
	s.handleCommand(offlineCommand(t, 0), &workers, func(ctx context.Context, cmd protocol.CmdExecPayload) commandResult {
		s.cancel(nil)
		return commandResult{CmdResultPayload: protocol.CmdResultPayload{CmdID: cmd.CmdID, OK: true}, restartPath: "updated"}
	}, restart)
	workers.Wait()
	if context.Cause(parent) != agentRestart("updated") {
		t.Fatal("更新完成后断线，未触发重启")
	}
}
