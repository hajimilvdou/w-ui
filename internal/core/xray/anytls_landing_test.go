package xray

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/anytls/sing-anytls/padding"
	M "github.com/sagernet/sing/common/metadata"
)

// --- 仅使用内存管道。模拟旧会话能发控制帧，但随后写入目标地址时阻塞 ---
type offlineLandingPipe struct {
	net.Conn
	stallNext, blocked bool
	waiting            chan struct{}
}

func (c *offlineLandingPipe) SetWriteDeadline(d time.Time) error {
	if c.stallNext && d.IsZero() {
		c.stallNext = false
		c.blocked = true
	}
	return c.Conn.SetWriteDeadline(d)
}

func (c *offlineLandingPipe) Write(p []byte) (int, error) {
	if c.blocked {
		select {
		case c.waiting <- struct{}{}:
		default:
		}
		return c.Conn.Write(p)
	}
	return len(p), nil
}

func TestOfflineAnyTLSLandingReuse(t *testing.T) {
	// --- 控制帧与数据帧争用互斥锁，虚拟时钟无法推进，使用真实写入期限 ---
	local, peer := net.Pipe()
	defer peer.Close()
	defer local.Close()
	raw := &offlineLandingPipe{Conn: local, waiting: make(chan struct{}, 1)}
	dials := 0
	client := newAnyTLSLandingClient(t.Context(), func(ctx context.Context) (net.Conn, error) {
		dials++
		watchLanding(ctx, raw)
		return raw, nil
	}, t.Name())
	defer client.Close()
	var target bytes.Buffer
	if err := M.SocksaddrSerializer.WriteAddrPort(&target, M.SocksaddrFrom(testDNSv6, 9001)); err != nil {
		t.Fatal(err)
	}
	open := func(ctx context.Context) (net.Conn, error) {
		return openAnyTLSStream(ctx, client, target.Bytes())
	}
	first, err := openLanding(t.Context(), time.Now().Add(bridgeSetupTimeout), open)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Write([]byte{1}); err != nil {
		t.Fatalf("首条流交接后提前关闭: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	raw.stallNext = true
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, err := openLanding(ctx, time.Now().Add(bridgeSetupTimeout), open)
		done <- err
	}()
	select {
	case <-raw.waiting:
		if dials != 1 {
			t.Fatal("未复用原有连接")
		}
	case err := <-done:
		t.Fatalf("地址写入提前结束: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("未停在目标地址写入")
	}
	// --- 取消会关闭当前流，依赖库的结束控制帧最多再等待 5 秒 ---
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("未返回原始取消原因: %v", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("复用流在请求取消后仍阻塞")
	}
}

func TestOfflineAnyTLSLandingHeader(t *testing.T) {
	digest := sha256.Sum256([]byte(t.Name()))
	for _, tc := range []struct {
		scheme string
		size   int
	}{
		{"stop=1", 0},
		{"stop=1\n0=30-30", 30},
	} {
		var out bytes.Buffer
		if err := writeAnyTLSHeader(&out, digest, padding.NewPaddingFactory([]byte(tc.scheme))); err != nil {
			t.Fatal(err)
		}
		frame := out.Bytes()
		if len(frame) != 34+tc.size || !bytes.Equal(frame[:32], digest[:]) ||
			int(binary.BigEndian.Uint16(frame[32:])) != tc.size || !bytes.Equal(frame[34:], make([]byte, tc.size)) {
			t.Fatalf("填充长度为 %d 时首包不兼容", tc.size)
		}
	}
	oversized := padding.NewPaddingFactory([]byte("stop=1\n0=65535-65535"))
	if err := writeAnyTLSHeader(io.Discard, digest, oversized); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatal("未拒绝超出对端缓冲区的填充")
	}
	if err := writeAnyTLSHeader(shortUoTStream{}, digest, padding.NewPaddingFactory(padding.DefaultPaddingScheme)); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal("首包短写应中止建连")
	}
}
