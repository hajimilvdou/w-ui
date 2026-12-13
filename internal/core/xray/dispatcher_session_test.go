package xray

import (
	"context"
	"errors"
	"io"
	"testing"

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

func TestOfflineDispatchSessionRelease(t *testing.T) {
	for _, first := range []string{"read", "write"} {
		t.Run(first, func(t *testing.T) {
			e := core.NewPolicyEnforcer(core.NewTrafficTracker())
			u := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true, MaxConnections: 1}
			e.UpsertUser(u)
			d := newWuiDispatcher(finishedLink{}, e, map[string]inboundMeta{"entry": {InboundID: 1}})
			ctx := session.ContextWithInbound(t.Context(), &session.Inbound{
				Tag: "entry", User: &xprotocol.MemoryUser{Email: u.UUID},
			})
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
			replacement, err := e.AcquireSession(u.UUID, 1, "", false, nil)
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
