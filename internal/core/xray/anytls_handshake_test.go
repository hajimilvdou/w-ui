package xray

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	singBuf "github.com/sagernet/sing/common/buf"
)

// --- 仅模拟 TLS 解密后的字节流，按依赖库的方式只读一次首包 ---
func offlineAnyTLSHandshake(t *testing.T, interval time.Duration, parts ...[]byte) *anyTLSHandshakeConn {
	t.Helper()
	left, right := net.Pipe()
	t.Cleanup(func() {
		_ = left.Close()
		_ = right.Close()
	})
	go func() {
		for i, part := range parts {
			if i > 0 {
				time.Sleep(interval)
			}
			if _, err := right.Write(part); err != nil {
				return
			}
		}
	}()
	return &anyTLSHandshakeConn{Conn: left}
}

func TestOfflineAnyTLSHandshakeFragments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		packet := singBuf.NewPacket()
		defer packet.Release()
		for _, padding := range []int{0, 30, singBuf.UDPBufferSize - 34} {
			frame := make([]byte, 34+padding)
			digest := sha256.Sum256([]byte(t.Name()))
			copy(frame, digest[:])
			binary.BigEndian.PutUint16(frame[32:], uint16(padding))
			tail := []byte("next")
			split := 33 + padding/2
			conn := offlineAnyTLSHandshake(t, 0, frame[:1], frame[1:33], frame[33:split], append(frame[split:], tail...))
			packet.Reset()
			n, err := packet.ReadOnceFrom(conn)
			if err != nil || n != len(frame) || !bytes.Equal(packet.Bytes(), frame) {
				t.Fatalf("分段首包应读到 %d 字节，实际 %d，错误 %v", len(frame), n, err)
			}
			// --- 后续帧与首包在同一段到达，超过握手期限仍应原样可读 ---
			time.Sleep(time.Minute)
			got := make([]byte, len(tail))
			if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, tail) {
				t.Fatalf("下一帧丢失或沿用了握手期限: %v", err)
			}
		}
	})
}

func TestOfflineAnyTLSHandshakeTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		header := make([]byte, 34)
		binary.BigEndian.PutUint16(header[32:], 2)
		// --- 第 7 秒读完头，第 14 秒收到部分填充，仍应在第 15 秒结束 ---
		for _, tc := range []struct {
			parts [][]byte
			want  int
		}{
			{nil, 0},
			{[][]byte{header[:33]}, 33},
			{[][]byte{header[:33], header[33:], {1}}, 35},
		} {
			conn := offlineAnyTLSHandshake(t, 7*time.Second, tc.parts...)
			start := time.Now()
			n, err := conn.Read(make([]byte, 64))
			if n != tc.want || !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != 15*time.Second {
				t.Fatalf("应收到 %d 字节，实际 %d，等待 %v，错误 %v", tc.want, n, time.Since(start), err)
			}
		}
	})
}

func TestOfflineAnyTLSHandshakeInvalidLength(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		header := make([]byte, 34)
		binary.BigEndian.PutUint16(header[32:], 65535)
		conn := offlineAnyTLSHandshake(t, 0, header)
		start := time.Now()
		if _, err := conn.Read(make([]byte, singBuf.UDPBufferSize)); !errors.Is(err, io.ErrShortBuffer) || time.Since(start) != 0 {
			t.Fatalf("超出首包容量的填充应立即拒绝: %v", err)
		}
	})
}
