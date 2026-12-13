package xray

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xtls/xray-core/common/buf"
	xnet "github.com/xtls/xray-core/common/net"
	xprotocol "github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/features/routing"
	"github.com/xtls/xray-core/transport"

	"w-ui/internal/core"
	"w-ui/pkg/protocol"
)

// --- 两个方向都在内存中结束，控制上下文保持有效 ---
type finishedLink struct {
	routing.Dispatcher
}

func (d finishedLink) Dispatch(context.Context, xnet.Destination) (*transport.Link, error) {
	return &transport.Link{Reader: d, Writer: d}, nil
}

func (finishedLink) ReadMultiBuffer() (buf.MultiBuffer, error) { return nil, io.EOF }
func (finishedLink) WriteMultiBuffer(buf.MultiBuffer) error    { return nil }
func (finishedLink) Close() error                              { return nil }

func dispatchFixture(t *testing.T, base routing.Dispatcher) (*WuiDispatcher, context.Context) {
	t.Helper()
	e := core.NewPolicyEnforcer(core.NewTrafficTracker())
	u := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true, MaxConnections: 1}
	e.UpsertUser(u)
	d := newWuiDispatcher(base, e, map[string]inboundMeta{"entry": {InboundID: 1}})
	ctx := session.ContextWithInbound(t.Context(), &session.Inbound{
		Tag: "entry", User: &xprotocol.MemoryUser{Email: u.UUID},
	})
	return d, ctx
}

func TestOfflineDispatchSessionRelease(t *testing.T) {
	for _, first := range []string{"read", "write"} {
		t.Run(first, func(t *testing.T) {
			d, ctx := dispatchFixture(t, finishedLink{})
			e := d.enforcer
			link, err := d.Dispatch(ctx, xnet.Destination{})
			if err != nil {
				t.Fatal(err)
			}
			read := func() {
				t.Helper()
				if _, err := link.Reader.ReadMultiBuffer(); !errors.Is(err, io.EOF) {
					t.Fatal("读取没有正常结束")
				}
			}
			write := func() {
				t.Helper()
				if err := link.Writer.(io.Closer).Close(); err != nil {
					t.Fatal(err)
				}
			}
			finishFirst, finishLast := read, write
			if first == "write" {
				finishFirst, finishLast = write, read
			}
			// --- 同一方向重复通知不能提前释放，两个方向都完成后立即归还名额 ---
			finishFirst()
			finishFirst()
			if n, _, _ := e.ActiveSummary(); n != 1 {
				t.Fatalf("半关闭后剩余 %d 条连接", n)
			}
			finishLast()
			if n, _, _ := e.ActiveSummary(); n != 0 {
				t.Fatalf("双向结束后仍占用 %d 个连接名额", n)
			}
			replacement, err := e.AcquireSession(t.Name(), 1, "", false, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer replacement.Release()
			finishLast()
			if n, _, _ := e.ActiveSummary(); n != 1 {
				t.Fatal("旧连接的重复通知影响了新连接")
			}
		})
	}
}

// --- 模拟只响应中断的底层读写，整个测试不创建网络连接 ---
type blockedDispatch struct {
	finishedLink
	once         sync.Once
	stopped      chan struct{}
	interrupts   atomic.Int32
	beforeReturn func()
}

func (b *blockedDispatch) Interrupt() {
	b.interrupts.Add(1)
	b.once.Do(func() { close(b.stopped) })
}

func (b *blockedDispatch) ReadMultiBuffer() (buf.MultiBuffer, error) {
	<-b.stopped
	return nil, io.ErrClosedPipe
}

func (b *blockedDispatch) Dispatch(context.Context, xnet.Destination) (*transport.Link, error) {
	if b.beforeReturn != nil {
		b.beforeReturn()
	}
	return &transport.Link{Reader: b, Writer: b}, nil
}

func (b *blockedDispatch) DispatchLink(_ context.Context, _ xnet.Destination, link *transport.Link) error {
	_, err := link.Reader.ReadMultiBuffer()
	return err
}

func TestOfflineDispatchCancel(t *testing.T) {
	for _, direct := range []bool{false, true} {
		t.Run(fmt.Sprintf("direct=%v", direct), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := &blockedDispatch{stopped: make(chan struct{})}
				defer base.Interrupt()
				d, parent := dispatchFixture(t, base)
				ctx, cancel := context.WithCancel(parent)
				defer cancel()
				done := make(chan error, 1)
				go func() {
					if direct {
						done <- d.DispatchLink(ctx, xnet.Destination{}, &transport.Link{Reader: base, Writer: base})
						return
					}
					link, err := d.Dispatch(ctx, xnet.Destination{})
					if err == nil {
						_, err = link.Reader.ReadMultiBuffer()
					}
					done <- err
				}()
				synctest.Wait()
				if n, _, _ := d.enforcer.ActiveSummary(); n != 1 || len(done) != 0 {
					t.Fatal("模拟读取未进入等待")
				}
				cancel()
				synctest.Wait()
				if n, _, _ := d.enforcer.ActiveSummary(); n != 0 || len(done) != 1 || base.interrupts.Load() != 2 {
					t.Fatalf("取消后仍有 %d 条会话，完成 %d 次，读写中断共 %d 次", n, len(done), base.interrupts.Load())
				}
				if err := <-done; !errors.Is(err, io.ErrClosedPipe) {
					t.Fatalf("意外的读取结果: %v", err)
				}
			})
		})
	}
}

func TestOfflineDispatchLateLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := &blockedDispatch{stopped: make(chan struct{})}
		d, parent := dispatchFixture(t, base)
		ctx, cancel := context.WithCancel(parent)
		defer cancel()
		base.beforeReturn = func() {
			cancel()
			synctest.Wait()
			if n, _, _ := d.enforcer.ActiveSummary(); n != 0 {
				t.Fatal("等待底层链路返回时未归还名额")
			}
		}
		link, err := d.Dispatch(ctx, xnet.Destination{})
		synctest.Wait()
		if !errors.Is(err, context.Canceled) || link != nil || base.interrupts.Load() != 2 {
			t.Fatalf("迟到链路未正确清理，中断次数 %d，返回 %v", base.interrupts.Load(), err)
		}
		// --- 已取消的请求在准入前退出，不再进入底层分发 ---
		base.beforeReturn = func() { t.Fatal("已取消的请求仍触发分发") }
		if _, err := d.Dispatch(ctx, xnet.Destination{}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

type timedOutReader struct{ finishedLink }

func (timedOutReader) ReadMultiBufferTimeout(time.Duration) (buf.MultiBuffer, error) {
	return nil, fmt.Errorf("模拟上层包装: %w", buf.ErrReadTimeout)
}

func TestOfflineDispatchUnsupportedTimeout(t *testing.T) {
	d, ctx := dispatchFixture(t, finishedLink{})
	link, err := d.Dispatch(ctx, xnet.Destination{})
	if err != nil {
		t.Fatal(err)
	}
	for _, reader := range []buf.TimeoutReader{link.Reader.(buf.TimeoutReader), &meteredUplinkReader{reader: finishedLink{}}} {
		if _, err := reader.ReadMultiBufferTimeout(time.Second); !errors.Is(err, buf.ErrNotTimeoutReader) {
			t.Errorf("不支持限时读取时调用了普通读取: %v", err)
		}
	}
	if err := link.Writer.(io.Closer).Close(); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := d.enforcer.ActiveSummary(); n != 1 {
		t.Fatal("限时读取不可用时不应结束读方向")
	}
	reader := link.Reader.(*meteredBufReader)
	reader.reader = timedOutReader{}
	if _, err := reader.ReadMultiBufferTimeout(time.Second); !errors.Is(err, buf.ErrReadTimeout) {
		t.Fatal("未保留底层超时结果")
	}
	if n, _, _ := d.enforcer.ActiveSummary(); n != 1 {
		t.Fatal("包装过的超时错误不应结束读方向")
	}
	if _, err := reader.ReadMultiBuffer(); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if n, _, _ := d.enforcer.ActiveSummary(); n != 0 {
		t.Fatal("超时后再次读取到文件末尾未释放名额")
	}
}
