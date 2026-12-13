package xray

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"net"
	"time"

	"github.com/anytls/sing-anytls/padding"
	"github.com/anytls/sing-anytls/session"
	"github.com/sagernet/sing/common/atomic"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
)

const anyTLSHeaderSize = sha256.Size + 2

// --- 使用原库的会话池和填充协商，只拆开取流与发送目标地址两个步骤 ---
func newAnyTLSLandingClient(ctx context.Context, dial func(context.Context) (net.Conn, error), password string) *session.Client {
	digest := sha256.Sum256([]byte(password))
	var scheme atomic.TypedValue[*padding.PaddingFactory]
	padding.UpdatePaddingScheme(padding.DefaultPaddingScheme, &scheme)
	connect := func(ctx context.Context) (net.Conn, error) {
		conn, err := dial(ctx)
		if err != nil {
			return nil, err
		}
		if err := writeAnyTLSHeader(conn, digest, scheme.Load()); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}
	return session.NewClient(ctx, logger.NOP(), connect, &scheme, 30*time.Second, time.Minute, 0, false)
}

// --- 仅新建 TLS 连接发送认证首包，大小与对端单次读取的缓冲区一致 ---
func writeAnyTLSHeader(w io.Writer, digest [sha256.Size]byte, scheme *padding.PaddingFactory) error {
	size := 0
	if sizes := scheme.GenerateRecordPayloadSizes(0); len(sizes) > 0 {
		size = sizes[0]
	}
	if size < 0 || size > buf.UDPBufferSize-anyTLSHeaderSize {
		return io.ErrShortBuffer
	}
	frame := make([]byte, anyTLSHeaderSize+size)
	copy(frame, digest[:])
	binary.BigEndian.PutUint16(frame[sha256.Size:], uint16(size))
	n, err := w.Write(frame)
	if err == nil && n != len(frame) {
		return io.ErrShortWrite
	}
	return err
}

func openAnyTLSStream(ctx context.Context, client *session.Client, dest M.Socksaddr) (net.Conn, error) {
	stream, err := client.CreateStream(ctx)
	if err != nil {
		return nil, err
	}
	// --- 复用时没有拨号回调，必须在地址写入前把流交给 openLanding 管理 ---
	watchLanding(ctx, stream)
	if err := ctx.Err(); err != nil {
		return stream, err
	}
	return stream, M.SocksaddrSerializer.WriteAddrPort(stream, dest)
}
