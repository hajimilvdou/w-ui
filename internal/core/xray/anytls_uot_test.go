package xray

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	singBuf "github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"
	"github.com/xtls/xray-core/common/buf"
	xnet "github.com/xtls/xray-core/common/net"
	xcore "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/routing"
	"github.com/xtls/xray-core/transport"
	"github.com/xtls/xray-core/transport/pipe"

	"w-ui/pkg/protocol"
)

// --- 只注册内存回送链路，不启动内核、监听器或真实出站 ---
type offlineUDPDispatcher struct {
	routing.Dispatcher
	link *transport.Link
}

func (*offlineUDPDispatcher) Type() any { return routing.DispatcherType() }

func (d *offlineUDPDispatcher) Dispatch(context.Context, xnet.Destination) (*transport.Link, error) {
	return d.link, nil
}

func offlineAnyTLS(t *testing.T) *anytlsInbound {
	t.Helper()
	r, w := pipe.New()
	t.Cleanup(func() {
		r.Interrupt()
		_ = w.Close()
	})
	inst := new(xcore.Instance)
	if err := inst.AddFeature(&offlineUDPDispatcher{link: &transport.Link{Reader: r, Writer: w}}); err != nil {
		t.Fatal(err)
	}
	a := &anytlsInbound{inst: inst}
	a.spec.ExitIPMode = protocol.IPModeDualPreferV6
	a.dns = newUoTDNS(t.Context(), func(_ context.Context, network, host string) ([]netip.Addr, error) {
		if network != "ip" || host != "entry.invalid" {
			return nil, errors.New("非预期的模拟解析请求")
		}
		return []netip.Addr{testDNSv4, testDNSv6}, nil
	})
	return a
}

func offlineUoT(t *testing.T, req uot.Request, legacy bool) (*uot.Conn, context.CancelFunc, <-chan struct{}) {
	t.Helper()
	a := offlineAnyTLS(t)
	server, client := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		_ = client.Close()
		_ = server.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("未释放 UoT 会话")
		}
	})
	go func() {
		defer close(done)
		defer server.Close()
		a.handleUoT(ctx, server, legacy)
	}()
	if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if !legacy {
		if err := uot.WriteRequest(client, req); err != nil {
			t.Fatal(err)
		}
	}
	return uot.NewConn(client, req), cancel, done
}

func TestOfflineUoTFrames(t *testing.T) {
	for _, tc := range []struct {
		name              string
		connected, legacy bool
	}{
		{"固定目标", true, false},
		{"多目标", false, false},
		{"旧版多目标", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := M.SocksaddrFrom(testDNSv6, 9001)
			client, _, _ := offlineUoT(t, uot.Request{IsConnect: tc.connected, Destination: first}, tc.legacy)
			reply := make([]byte, 64*1024)
			for i, size := range []int{7, buf.Size + 1, buf.Size, 60 * 1024, 3} {
				dest := first
				if !tc.connected {
					dest.Port += uint16(i)
				}
				body := bytes.Repeat([]byte{byte(i + 1)}, size)
				target := dest
				if !tc.connected && i%2 == 0 {
					target = M.Socksaddr{Fqdn: "entry.invalid", Port: dest.Port}
				}
				if _, err := client.WriteTo(body, target); err != nil {
					t.Fatalf("第 %d 包写入失败: %v", i+1, err)
				}
				n, src, err := client.ReadFrom(reply)
				if err != nil || !bytes.Equal(body, reply[:n]) || M.SocksaddrFromNet(src) != dest {
					t.Fatalf("第 %d 包边界或来源异常，发出 %d 收到 %d: %v", i+1, size, n, err)
				}
			}
		})
	}
}

func TestOfflineUoTCancel(t *testing.T) {
	dest := M.SocksaddrFrom(netip.IPv6Loopback(), 9001)
	client, cancel, done := offlineUoT(t, uot.Request{Destination: dest}, false)
	if _, err := client.WriteTo([]byte("ok"), dest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.ReadFrom(make([]byte, 2)); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("取消后仍在等待读写")
	}
}

type shortUoTStream struct {
	net.Conn
	input *bytes.Reader
}

func (s shortUoTStream) Read(p []byte) (int, error)  { return s.input.Read(p) }
func (s shortUoTStream) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestOfflineUoTBrokenFrames(t *testing.T) {
	dest := M.SocksaddrFrom(netip.IPv6Loopback(), 9001)
	stream := shortUoTStream{input: bytes.NewReader([]byte{0, 8, 1, 2})}
	s := &uotSession{
		client: uot.NewConn(uotStream{stream}, uot.Request{IsConnect: true, Destination: dest}),
		packet: singBuf.With(make([]byte, 16)), connected: true,
	}
	reader, writer := pipe.New()
	defer reader.Interrupt()
	defer writer.Close()
	if err := s.send(t.Context(), writer, dest); err == nil || writer.Len() != 0 {
		t.Fatal("截断帧不应进入上游")
	}
	if err := s.writePacket(buf.FromBytes(make([]byte, 65536)), &dest); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("未拒绝长度溢出的回包: %v", err)
	}
	batch := buf.MultiBuffer{buf.New(), buf.New()}
	for _, b := range batch {
		b.Extend(1)
	}
	first, second := batch[0], batch[1]
	if err := writer.WriteMultiBuffer(batch); err != nil {
		t.Fatal(err)
	}
	if err := s.receive(t.Context(), reader, dest); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("短写未中止会话: %v", err)
	}
	if first.Len() != 0 || second.Len() != 0 {
		t.Fatal("回包失败后未释放整批缓冲区")
	}
}

func TestOfflineUoTFirstPacketCancel(t *testing.T) {
	_, cancel, done := offlineUoT(t, uot.Request{}, true)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("等待首包期间无法取消")
	}
}
