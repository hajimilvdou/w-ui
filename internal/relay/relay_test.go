package relay

import (
	"io"
	"net"
	"testing"
	"time"
)

// --- 仅使用内存管道，等反向写入开始后再模拟 FIN 或连接重置 ---
type blockedPeer struct {
	net.Conn
	writing chan struct{}
	readErr error
}

func (p *blockedPeer) Read([]byte) (int, error) {
	<-p.writing
	return 0, p.readErr
}

// --- 模拟接受设置但不能打断已开始写入的虚拟连接 ---
func (p *blockedPeer) SetWriteDeadline(time.Time) error { return nil }

func (p *blockedPeer) Write(b []byte) (int, error) {
	close(p.writing)
	return p.Conn.Write(b)
}

func relayPipe(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	if err := b.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return a, b
}

func runRelay(t *testing.T, a, b net.Conn, drain time.Duration) func() {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(t.Context(), a, b, io.Copy, drain, drain)
	}()
	return func() {
		t.Helper()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("转发未及时退出")
		}
	}
}

func TestRelayBlockedWrite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reverse bool
		err     error
		drain   time.Duration
	}{
		{"客户端半关闭", false, io.EOF, 10 * time.Millisecond},
		{"后端半关闭", true, io.EOF, 10 * time.Millisecond},
		{"连接异常", false, io.ErrUnexpectedEOF, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := relayPipe(t)
			b, sender := relayPipe(t)
			a = &blockedPeer{Conn: a, writing: make(chan struct{}), readErr: tc.err}
			if tc.reverse {
				a, b = b, a
			}
			wait := runRelay(t, a, b, tc.drain)
			if _, err := sender.Write([]byte("data")); err != nil {
				t.Fatal(err)
			}
			wait()
		})
	}
}

type halfClosedPeer struct {
	net.Conn
	written chan struct{}
}

func (p *halfClosedPeer) CloseWrite() error { close(p.written); return nil }

func TestRelayDrainsReply(t *testing.T) {
	client, receiver := relayPipe(t)
	backend, sender := relayPipe(t)
	// --- 模拟请求结束，后端收到半关闭后才开始回包 ---
	fin := make(chan struct{})
	wait := runRelay(t, &eofPeer{client}, &halfClosedPeer{backend, fin}, time.Second)
	select {
	case <-fin:
	case <-time.After(time.Second):
		t.Fatal("未通知后端请求结束")
	}
	if _, err := sender.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(receiver, buf); err != nil || string(buf) != "ok" {
		t.Fatalf("回包丢失: %v", err)
	}
	_ = sender.Close()
	wait()
}

type eofPeer struct{ net.Conn }

func (*eofPeer) Read([]byte) (int, error) { return 0, io.EOF }

func TestRelayShutdown(t *testing.T) {
	a, _ := relayPipe(t)
	b, _ := relayPipe(t)
	wait := runRelay(t, a, b, time.Hour)
	_ = a.Close()
	_ = b.Close()
	wait()
}
