package xray

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/iotest"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/protocol/socks/socks5"
)

// --- 仅使用内存字节流，未实现的网络操作会直接使测试失败 ---
type offlineBridgeConn struct {
	net.Conn
	input           io.Reader
	out             bytes.Buffer
	shortAt, writes int
	closed          bool
}

func (c *offlineBridgeConn) Read(p []byte) (int, error)  { return c.input.Read(p) }
func (c *offlineBridgeConn) SetDeadline(time.Time) error { return nil }
func (c *offlineBridgeConn) Close() error                { c.closed = true; return nil }
func (c *offlineBridgeConn) Write(p []byte) (int, error) {
	c.writes++
	if c.writes == c.shortAt {
		return len(p) - 1, nil
	}
	return c.out.Write(p)
}

func offlineBridgeGreeting(t *testing.T, b *landingBridge) []byte {
	t.Helper()
	var wire bytes.Buffer
	if err := socks5.WriteAuthRequest(&wire, socks5.AuthRequest{Methods: []byte{0, 2}}); err != nil {
		t.Fatal(err)
	}
	if err := socks5.WriteUsernamePasswordAuthRequest(&wire, socks5.UsernamePasswordAuthRequest{Username: b.user, Password: b.pass}); err != nil {
		t.Fatal(err)
	}
	return wire.Bytes()
}

func TestOfflineLandingBridgeFrames(t *testing.T) {
	b := newLandingBridge(t.Context(), t.Name())
	defer b.Close()
	for _, dest := range []M.Socksaddr{
		M.SocksaddrFrom(testDNSv4, 80),
		M.SocksaddrFrom(testDNSv6, 65535),
		{Fqdn: "entry.invalid", Port: 443},
	} {
		var wire bytes.Buffer
		wire.Write(offlineBridgeGreeting(t, b))
		offset := wire.Len() + 3
		if err := socks5.WriteRequest(&wire, socks5.Request{Command: socks5.CommandConnect, Destination: dest}); err != nil {
			t.Fatal(err)
		}
		frame := wire.Bytes()
		for end := 0; end < len(frame); end++ {
			c := &offlineBridgeConn{input: bytes.NewReader(frame[:end])}
			if _, ok := readBridgeTarget(c, b.user, b.pass); ok {
				t.Fatalf("截断到 %d/%d 字节仍被接受", end, len(frame))
			}
		}
		source := bytes.NewReader(append(frame, "data"...))
		c := &offlineBridgeConn{input: iotest.OneByteReader(source)}
		target, ok := readBridgeTarget(c, b.user, b.pass)
		if !ok || !bytes.Equal(target, frame[offset:]) || source.Len() != 4 || !bytes.Equal(c.out.Bytes(), []byte{5, 2, 1, 0}) {
			t.Fatalf("地址编码、业务数据边界或握手响应不一致，目标 %v", dest)
		}
		var hdr bytes.Buffer
		if err := writeTrojanHeader(&hdr, t.Name(), target); err != nil {
			t.Fatal(err)
		}
		want := append([]byte(t.Name()+"\r\n\x01"), frame[offset:]...)
		if !bytes.Equal(hdr.Bytes(), append(want, '\r', '\n')) {
			t.Fatal("Trojan 首包地址编码不兼容")
		}
	}
}

func TestOfflineLandingBridgeReject(t *testing.T) {
	b := newLandingBridge(t.Context(), t.Name())
	defer b.Close()
	b.dial = func(context.Context, []byte) (net.Conn, error) {
		t.Fatal("无效请求进入了上游")
		return nil, io.ErrUnexpectedEOF
	}
	hello := offlineBridgeGreeting(t, b)
	badAuth := bytes.Clone(hello)
	badAuth[len(badAuth)-1] ^= 1
	for _, tc := range []struct {
		name               string
		prefix, req, reply []byte
	}{
		{"没有可选方式", []byte{5, 0}, nil, []byte{5, 255}},
		{"没有共同方式", []byte{5, 1, 0}, nil, []byte{5, 255}},
		{"认证失败", badAuth, nil, []byte{5, 2, 1, 1}},
		{"错误版本", hello, []byte{4, 1, 0, 1}, []byte{1}},
		{"不支持的命令", hello, []byte{5, 3, 0, 1}, []byte{7}},
		{"保留字节错误", hello, []byte{5, 1, 1, 1}, []byte{1}},
		{"未知地址类型", hello, []byte{5, 1, 0, 9}, []byte{8}},
		{"空域名", hello, []byte{5, 1, 0, 3, 0, 0, 80}, []byte{8}},
		{"域名格式错误", hello, []byte{5, 1, 0, 3, 2, 'a', ' ', 0, 80}, []byte{8}},
		{"零端口", hello, []byte{5, 1, 0, 1, 1, 2, 3, 4, 0, 0}, []byte{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &offlineBridgeConn{input: io.MultiReader(bytes.NewReader(tc.prefix), bytes.NewReader(tc.req))}
			b.trackConn(c)
			b.handleSocks5(c)
			want := tc.reply
			if len(tc.req) > 0 {
				want = []byte{5, 2, 1, 0, 5, tc.reply[0], 0, 1, 0, 0, 0, 0, 0, 0}
			}
			if !bytes.Equal(c.out.Bytes(), want) || !c.closed || len(b.conns) != 0 {
				t.Fatalf("失败响应或清理异常，响应 %v", c.out.Bytes())
			}
		})
	}
}

func TestOfflineLandingBridgeClose(t *testing.T) {
	b := newLandingBridge(t.Context(), t.Name())
	client := &offlineBridgeConn{}
	b.client = client
	local, upstream := &offlineBridgeConn{}, &offlineBridgeConn{}
	if !b.trackConn(local) || !b.trackConn(upstream) {
		t.Fatal("未能登记桥接连接")
	}
	b.Close()
	b.untrackConn(upstream)
	if !local.closed || !upstream.closed || !client.closed || b.ctx.Err() == nil || b.trackConn(&offlineBridgeConn{}) {
		t.Fatal("关闭桥接后仍持有连接或接收新连接")
	}
}

func TestOfflineLandingBridgeShortWrite(t *testing.T) {
	b := newLandingBridge(t.Context(), t.Name())
	defer b.Close()
	wire := append(offlineBridgeGreeting(t, b), 5, 1, 0, 1, 1, 2, 3, 4, 0, 80)
	for step := 1; step <= 3; step++ {
		up := &offlineBridgeConn{}
		b.dial = func(context.Context, []byte) (net.Conn, error) {
			if step != 3 {
				t.Fatal("握手响应短写仍然拨号")
			}
			return up, nil
		}
		c := &offlineBridgeConn{input: bytes.NewReader(wire), shortAt: step}
		b.trackConn(c)
		b.handleSocks5(c)
		if c.writes != step || !c.closed || up.closed != (step == 3) || len(b.conns) != 0 {
			t.Fatalf("第 %d 次短写后未正确释放", step)
		}
	}
	if err := writeTrojanHeader(&offlineBridgeConn{shortAt: 1}, t.Name(), wire[len(wire)-7:]); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal("Trojan 首包短写未中止")
	}
}
