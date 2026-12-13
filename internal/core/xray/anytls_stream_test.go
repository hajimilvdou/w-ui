package xray

import (
	"context"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	singAuth "github.com/sagernet/sing/common/auth"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"
	xcore "github.com/xtls/xray-core/core"
)

// --- 模拟 AnyTLS 流的确认回调，不创建监听器或访问网络 ---
type offlineAnyTLSStream struct {
	net.Conn
	accepted, rejected int
	writeErr           error
}

func (s *offlineAnyTLSStream) HandshakeSuccess() error {
	s.accepted++
	return s.writeErr
}

func (s *offlineAnyTLSStream) HandshakeFailure(error) error {
	s.rejected++
	return nil
}

func TestOfflineAnyTLSStreamHandshake(t *testing.T) {
	for _, tc := range []struct {
		name, magic string
	}{
		{"TCP", ""},
		{"UoT", uot.MagicAddress},
		{"旧版UoT", uot.LegacyMagicAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a := offlineAnyTLS(t)
				server, client := net.Pipe()
				defer client.Close()
				stream := &offlineAnyTLSStream{Conn: server}
				ctx, cancel := context.WithCancel(singAuth.ContextWithUser(t.Context(), t.Name()))
				defer cancel()
				dest := M.SocksaddrFrom(testDNSv6, 9001)
				if tc.magic != "" {
					dest = M.Socksaddr{Fqdn: tc.magic}
				}
				closed := 0
				go a.NewConnectionEx(ctx, stream, M.Socksaddr{}, dest, func(error) { closed++ })
				synctest.Wait()
				if stream.accepted != 1 || stream.rejected != 0 || closed != 0 {
					t.Fatal("等待首包前应确认一次并保留当前流")
				}
				cancel()
				synctest.Wait()
				if closed != 1 || stream.accepted != 1 || stream.rejected != 0 {
					t.Fatal("流未正常释放或重复发送握手结果")
				}
			})
		})
	}
}

func TestOfflineAnyTLSStreamHeaderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := offlineAnyTLS(t)
		ctx, cancel := context.WithCancel(singAuth.ContextWithUser(t.Context(), t.Name()))
		defer cancel()
		open := func() (net.Conn, <-chan struct{}) {
			server, client := net.Pipe()
			done := make(chan struct{})
			go a.NewConnectionEx(ctx, server, M.Socksaddr{}, M.Socksaddr{Fqdn: uot.MagicAddress}, func(error) { close(done) })
			return client, done
		}

		// --- 两条流共享父上下文，只有请求头不完整的流应超时 ---
		client, active := open()
		defer client.Close()
		req := uot.Request{IsConnect: true, Destination: M.SocksaddrFrom(testDNSv6, 9001)}
		if err := uot.WriteRequest(client, req); err != nil {
			t.Fatal(err)
		}
		stalled, expired := open()
		defer stalled.Close()
		if _, err := stalled.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		select {
		case <-expired:
		default:
			t.Fatal("残缺请求头超时后仍占用流")
		}
		select {
		case <-active:
			t.Fatal("请求头期限影响已建立的流")
		default:
		}
		conn := uot.NewConn(client, req)
		if _, err := conn.WriteTo([]byte("ok"), req.Destination); err != nil {
			t.Fatal(err)
		}
		var reply [2]byte
		if n, _, err := conn.ReadFrom(reply[:]); err != nil || n != len(reply) || string(reply[:]) != "ok" {
			t.Fatalf("另一条流无法继续收发: %v", err)
		}
	})
}

func TestOfflineAnyTLSStreamFailure(t *testing.T) {
	for _, reject := range []bool{true, false} {
		a := offlineAnyTLS(t)
		server, client := net.Pipe()
		if err := server.SetDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		stream := &offlineAnyTLSStream{Conn: server}
		if reject {
			a.inst = new(xcore.Instance)
		} else {
			stream.writeErr = io.ErrClosedPipe
		}
		ctx := singAuth.ContextWithUser(t.Context(), t.Name())
		closed := 0
		a.NewConnectionEx(ctx, stream, M.Socksaddr{}, M.SocksaddrFrom(testDNSv6, 9001), func(err error) {
			closed++
			if err == nil {
				t.Error("握手失败未通知调用方")
			}
		})
		_ = client.Close()
		if closed != 1 || stream.accepted+stream.rejected != 1 || (stream.rejected == 1) != reject {
			t.Fatalf("分发拒绝=%t 时握手结果异常，成功 %d，拒绝 %d，关闭 %d", reject, stream.accepted, stream.rejected, closed)
		}
	}
}
