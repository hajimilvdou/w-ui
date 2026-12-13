package xray

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

// --- 内存管道不读取首包，模拟 TLS 成功后卡在协议写入阶段 ---
func TestOfflineLandingSetupBlockedWrite(t *testing.T) {
	for _, tc := range []struct {
		name string
		wait time.Duration
		want error
	}{
		{"共享本地握手剩余时间", 3 * time.Second, context.DeadlineExceeded},
		{"桥接关闭", 0, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				local, peer := net.Pipe()
				defer local.Close()
				defer peer.Close()
				deadline := time.Now().Add(bridgeSetupTimeout)
				time.Sleep(12 * time.Second)
				done := make(chan error, 1)
				go func() {
					_, err := openLanding(ctx, deadline, func(ctx context.Context) (net.Conn, error) {
						watchLanding(ctx, local)
						_, err := local.Write([]byte{1})
						return nil, err
					})
					done <- err
				}()
				synctest.Wait()
				if len(done) != 0 {
					t.Fatal("上游写入提前结束")
				}
				if tc.wait == 0 {
					cancel()
				} else {
					time.Sleep(tc.wait)
				}
				synctest.Wait()
				select {
				case err := <-done:
					if !errors.Is(err, tc.want) {
						t.Fatalf("错误原因不一致: %v", err)
					}
				default:
					t.Fatal("建连结束后首包仍阻塞")
				}
			})
		})
	}
}

func TestOfflineLandingSetupHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local, peer := net.Pipe()
		defer local.Close()
		defer peer.Close()
		deadline := time.Now().Add(bridgeSetupTimeout)
		conn, err := openLanding(t.Context(), deadline, func(ctx context.Context) (net.Conn, error) {
			watchLanding(ctx, local)
			return local, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		// --- 建连上下文已取消，原期限已过，已交接的连接仍可继续读写 ---
		time.Sleep(time.Minute)
		go func() { _, _ = peer.Write([]byte{1}) }()
		var got [1]byte
		if _, err := io.ReadFull(conn, got[:]); err != nil || got[0] != 1 {
			t.Fatalf("成功交接后连接被误关: %v", err)
		}
		if _, err := openLanding(t.Context(), deadline, func(context.Context) (net.Conn, error) {
			t.Fatal("本地握手已经超时，不应再申请上游流")
			return nil, nil
		}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("未拒绝过期请求: %v", err)
		}
	})
}

func TestOfflineLandingSetupLateStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, fresh := range []bool{true, false} {
			raw, remote := net.Pipe()
			stream, peer := net.Pipe()
			ctx, cancel := context.WithCancel(t.Context())
			conn, err := openLanding(ctx, time.Now().Add(bridgeSetupTimeout), func(ctx context.Context) (net.Conn, error) {
				if fresh {
					watchLanding(ctx, raw)
				}
				cancel()
				return stream, nil
			})
			synctest.Wait()
			if conn != nil || !errors.Is(err, context.Canceled) || peer.SetDeadline(time.Time{}) == nil {
				t.Fatal("取消后迟到的流未释放")
			}
			if closed := remote.SetDeadline(time.Time{}) != nil; closed != fresh {
				t.Fatalf("新建连接=%t 时底层连接关闭状态异常", fresh)
			}
			_ = peer.Close()
			_ = remote.Close()
			_ = raw.Close()
		}
	})
}
