package xray

import (
	"context"
	"io"
	"net"
	"time"

	singBuf "github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"
	"github.com/xtls/xray-core/common/buf"
	xnet "github.com/xtls/xray-core/common/net"
	xcore "github.com/xtls/xray-core/core"

	"w-ui/internal/relay"
	"w-ui/pkg/protocol"
)

const uotIdleTimeout = time.Minute

// --- UoT 写入包含帧头，短写后不能再拼接下一帧 ---
type uotStream struct{ net.Conn }

func (s uotStream) Write(p []byte) (int, error) {
	n, err := s.Conn.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	return n, err
}

// --- 每个流只借用一块读取缓冲区，回包直接使用 Xray 交付的包 ---
type uotSession struct {
	client    *uot.Conn
	packet    *singBuf.Buffer
	mode      protocol.IPStackMode
	dns       *uotDNS
	connected bool
	idle      *time.Timer
}

func (s *uotSession) touch() {
	if s.idle != nil {
		s.idle.Reset(uotIdleTimeout)
	}
}

func (a *anytlsInbound) handleUoT(parent context.Context, stream net.Conn, legacy bool) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	// --- 在 relay 接管前，取消也要能打断请求头和首包读取 ---
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()
	req := &uot.Request{}
	if !legacy {
		// --- 只限制当前流的请求头读取，后续数据沿用各模式的空闲策略 ---
		if err := stream.SetReadDeadline(time.Now().Add(uotIdleTimeout)); err != nil {
			return
		}
		var err error
		req, err = uot.ReadRequest(stream)
		if err != nil || stream.SetReadDeadline(time.Time{}) != nil {
			return
		}
	}
	scratch := relayBufPool64K.Get().(*[]byte)
	defer relayBufPool64K.Put(scratch)
	s := &uotSession{
		client:    uot.NewConn(uotStream{stream}, *req),
		packet:    singBuf.With(*scratch),
		mode:      a.spec.ExitIPMode,
		dns:       a.dns,
		connected: req.IsConnect,
	}
	target := req.Destination
	if !s.connected {
		// --- 多目标模式用首包建立一条受计费和访问控制的会话，保留空闲回收 ---
		s.idle = time.AfterFunc(uotIdleTimeout, cancel)
		defer s.idle.Stop()
		var err error
		target, err = s.readPacket(ctx)
		if err != nil {
			return
		}
	}
	if !target.IsValid() || target.Port == 0 || ctx.Err() != nil {
		return
	}
	up, err := xcore.Dial(ctx, a.inst, socksaddrToXrayDest(xnet.Network_UDP, target))
	if err != nil {
		return
	}
	defer up.Close()
	// --- 字节流写入会按 buf.Size 拆包，直接使用同一连接的多缓冲区接口 ---
	link, ok := up.(interface {
		buf.Reader
		buf.Writer
	})
	if !ok || !stop() {
		return
	}
	relay.Run(ctx, s.client, up, func(_ io.Writer, src io.Reader) (int64, error) {
		defer cancel()
		if src == s.client {
			return 0, s.send(ctx, link, target)
		}
		return 0, s.receive(ctx, link, target)
	})
}

// --- 固定目标由 Xray 解析，多目标模式沿用节点出站地址族策略 ---
func (s *uotSession) readPacket(ctx context.Context) (M.Socksaddr, error) {
	for ctx.Err() == nil {
		s.packet.Reset()
		dest, err := s.client.ReadPacket(s.packet)
		if err != nil {
			return M.Socksaddr{}, err
		}
		if !dest.IsValid() {
			return M.Socksaddr{}, net.InvalidAddrError("无效的 UDP 目标")
		}
		if s.packet.Len() == 0 || dest.Port == 0 {
			continue
		}
		if s.connected || dest.IsIP() {
			return dest.Unwrap(), nil
		}
		if ip := s.dns.resolve(ctx, dest.Fqdn, s.mode); ip.IsValid() {
			return M.SocksaddrFrom(ip, dest.Port), nil
		}
	}
	return M.Socksaddr{}, ctx.Err()
}

func (s *uotSession) send(ctx context.Context, dst buf.Writer, target M.Socksaddr) error {
	for ctx.Err() == nil {
		// --- 首个多目标包已在拨号前读入，不能跳过或重复发送 ---
		if s.packet.Len() == 0 {
			var err error
			target, err = s.readPacket(ctx)
			if err != nil {
				return err
			}
		}
		size := int32(s.packet.Len())
		b := buf.NewWithSize(size)
		copy(b.Extend(size), s.packet.Bytes())
		s.packet.Reset()
		if !s.connected {
			dest := socksaddrToXrayDest(xnet.Network_UDP, target)
			b.UDP = &dest
		}
		if err := dst.WriteMultiBuffer(buf.MultiBuffer{b}); err != nil {
			return err
		}
		s.touch()
	}
	return ctx.Err()
}

func (s *uotSession) receive(ctx context.Context, src buf.Reader, source M.Socksaddr) error {
	for ctx.Err() == nil {
		mb, err := src.ReadMultiBuffer()
		for len(mb) > 0 {
			var b *buf.Buffer
			mb, b = buf.SplitFirst(mb)
			writeErr := s.writePacket(b, &source)
			b.Release()
			if writeErr != nil {
				buf.ReleaseMulti(mb)
				return writeErr
			}
			s.touch()
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

// --- 多目标回包沿用最近的来源，禁止把超长载荷截成 16 位长度 ---
func (s *uotSession) writePacket(b *buf.Buffer, source *M.Socksaddr) error {
	if b == nil || b.Len() > 65535 {
		return io.ErrShortBuffer
	}
	if addr := b.UDP; !s.connected && addr != nil {
		if addr.Address == nil || addr.Port == 0 {
			return net.InvalidAddrError("无效的 UDP 来源")
		}
		if addr.Address.Family().IsDomain() {
			*source = M.Socksaddr{Fqdn: addr.Address.Domain(), Port: uint16(addr.Port)}
		} else {
			*source = M.SocksaddrFrom(M.AddrFromIP(addr.Address.IP()).Unmap(), uint16(addr.Port))
		}
		if !source.IsValid() {
			return net.InvalidAddrError("无效的 UDP 来源")
		}
	}
	return s.client.WritePacket(singBuf.As(b.Bytes()), *source)
}
