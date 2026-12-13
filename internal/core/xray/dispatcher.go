package xray

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xtls/xray-core/app/dispatcher"
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
	xcore "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/dns"
	"github.com/xtls/xray-core/features/outbound"
	"github.com/xtls/xray-core/features/policy"
	"github.com/xtls/xray-core/features/routing"
	"github.com/xtls/xray-core/features/stats"
	"github.com/xtls/xray-core/transport"
	"google.golang.org/protobuf/types/known/emptypb"

	"w-ui/internal/core"
	"w-ui/pkg/protocol"
)

type wuiDispatcherCtxKey struct{}

type wuiDispatcherParams struct {
	enforcer *core.PolicyEnforcer
	tagMeta  map[string]inboundMeta
}

func init() {
	common.Must(common.RegisterConfig((*emptypb.Empty)(nil), func(ctx context.Context, _ interface{}) (interface{}, error) {
		params, ok := ctx.Value(wuiDispatcherCtxKey{}).(*wuiDispatcherParams)
		if !ok || params == nil {
			return nil, fmt.Errorf("missing W-UI dispatcher params in context")
		}
		base := new(dispatcher.DefaultDispatcher)
		wui := newWuiDispatcher(base, params.enforcer, params.tagMeta)
		if err := xcore.RequireFeatures(ctx, func(om outbound.Manager, router routing.Router, pm policy.Manager, sm stats.Manager, _ dns.Client) error {
			return base.Init(&dispatcher.Config{}, om, router, pm, sm)
		}); err != nil {
			return nil, err
		}
		return wui, nil
	}))
}

type inboundMeta struct {
	InboundID   uint
	IsChain     bool
	EntryIPMode protocol.IPStackMode
}

// WuiDispatcher wraps Xray's DefaultDispatcher to intercept every proxied user connection
// in-process with W-UI's PolicyEnforcer (shared token-bucket speed limit, concurrent connection
// limit, 60s IP device sliding window, instant blocked_clients kill, and lock-free atomic accounting).
type WuiDispatcher struct {
	base     routing.Dispatcher
	enforcer *core.PolicyEnforcer

	mu      sync.RWMutex
	tagMeta map[string]inboundMeta
}

func newWuiDispatcher(base routing.Dispatcher, enforcer *core.PolicyEnforcer, meta map[string]inboundMeta) *WuiDispatcher {
	cp := make(map[string]inboundMeta, len(meta))
	for k, v := range meta {
		cp[k] = v
	}
	return &WuiDispatcher{
		base:     base,
		enforcer: enforcer,
		tagMeta:  cp,
	}
}

func (d *WuiDispatcher) Type() interface{} {
	return routing.DispatcherType()
}

func (d *WuiDispatcher) Start() error {
	return d.base.Start()
}

func (d *WuiDispatcher) Close() error {
	return d.base.Close()
}

// --- 通配监听可能被系统扩展到双栈，分发前按本地端点复核，避免误用转发的客户端 IP ---
func (d *WuiDispatcher) lookupMeta(inb *session.Inbound) (inboundMeta, error) {
	if inb == nil {
		return inboundMeta{}, nil
	}
	d.mu.RLock()
	m := d.tagMeta[inb.Tag]
	d.mu.RUnlock()
	if addr := inb.Local.Address; addr != nil {
		family := addr.Family()
		if m.EntryIPMode == protocol.IPModeV4Only && family.IsIPv6() ||
			m.EntryIPMode == protocol.IPModeV6Only && family.IsIPv4() {
			return inboundMeta{}, protocol.ErrEntryListen
		}
	}
	return m, nil
}

// Dispatch intercepts standard Xray proxy sessions.
func (d *WuiDispatcher) Dispatch(ctx context.Context, dest xnet.Destination) (*transport.Link, error) {
	inb := session.InboundFromContext(ctx)
	meta, err := d.lookupMeta(inb)
	if err != nil {
		return nil, err
	}
	if inb == nil || inb.User == nil || inb.User.Email == "" {
		return d.base.Dispatch(ctx, dest)
	}

	// Prevent kernel splice from bypassing per-user rate limit & atomic byte counting.
	inb.CanSpliceCopy = 3

	clientAddr := ""
	if inb.Source.IsValid() && inb.Source.Address != nil {
		clientAddr = inb.Source.Address.String()
	}

	var linkRef atomic.Pointer[transport.Link]
	sh, err := d.enforcer.AcquireSession(inb.User.Email, meta.InboundID, clientAddr, meta.IsChain, func() {
		if l := linkRef.Load(); l != nil {
			common.Interrupt(l.Reader)
			common.Interrupt(l.Writer)
		}
		if inb.Conn != nil {
			_ = inb.Conn.Close()
		}
	})
	if err != nil {
		return nil, err
	}

	link, err := d.base.Dispatch(ctx, dest)
	if err != nil {
		sh.Release()
		return nil, err
	}
	linkRef.Store(link)
	if sh.Context().Err() != nil {
		common.Interrupt(link.Reader)
		common.Interrupt(link.Writer)
		sh.Release()
		return nil, core.ErrUserBlocked
	}

	stopAfter := context.AfterFunc(ctx, sh.Release)
	sh.SetCleanup(func() { _ = stopAfter() })

	var doneMask atomic.Uint32
	markDone := func(bit uint32) {
		// --- Or 返回更新前的值。仅由补齐第二个方向的调用释放连接名额 ---
		if previous := doneMask.Or(bit); previous != 3 && previous|bit == 3 {
			sh.Release()
		}
	}

	return &transport.Link{
		Reader: &meteredBufReader{reader: link.Reader, handle: sh, onDone: func() { markDone(1) }},
		Writer: &meteredBufWriter{writer: link.Writer, handle: sh, onDone: func() { markDone(2) }},
	}, nil
}

// DispatchLink intercepts direct-link sessions (used by Vision/XHTTP/UDP paths).
func (d *WuiDispatcher) DispatchLink(ctx context.Context, dest xnet.Destination, link *transport.Link) error {
	inb := session.InboundFromContext(ctx)
	meta, err := d.lookupMeta(inb)
	if err != nil {
		return err
	}
	if inb == nil || inb.User == nil || inb.User.Email == "" {
		return d.base.DispatchLink(ctx, dest, link)
	}

	inb.CanSpliceCopy = 3

	clientAddr := ""
	if inb.Source.IsValid() && inb.Source.Address != nil {
		clientAddr = inb.Source.Address.String()
	}

	sh, err := d.enforcer.AcquireSession(inb.User.Email, meta.InboundID, clientAddr, meta.IsChain, func() {
		common.Interrupt(link.Reader)
		common.Interrupt(link.Writer)
		if inb.Conn != nil {
			_ = inb.Conn.Close()
		}
	})
	if err != nil {
		return err
	}
	defer sh.Release()

	// Note: In DispatchLink, link is oriented from outbound perspective:
	//   link.Reader = uplink (inbound -> outbound)
	//   link.Writer = downlink (outbound -> inbound)
	wrapped := &transport.Link{
		Reader: &meteredUplinkReader{reader: link.Reader, handle: sh},
		Writer: &meteredDownlinkWriter{writer: link.Writer, handle: sh},
	}
	return d.base.DispatchLink(ctx, dest, wrapped)
}

// meteredBufReader wraps inboundLink.Reader (downlink: target -> client).
type meteredBufReader struct {
	reader buf.Reader
	handle *core.SessionHandle
	onDone func()
}

func (r *meteredBufReader) ReadMultiBuffer() (buf.MultiBuffer, error) {
	mb, err := r.reader.ReadMultiBuffer()
	if n := int(mb.Len()); n > 0 {
		r.handle.RecordDown(int64(n))
		if waitErr := r.handle.WaitDown(n); waitErr != nil {
			buf.ReleaseMulti(mb)
			r.handle.Close()
			return nil, waitErr
		}
	}
	if err != nil {
		r.onDone()
	}
	return mb, err
}

func (r *meteredBufReader) ReadMultiBufferTimeout(d time.Duration) (buf.MultiBuffer, error) {
	tr, ok := r.reader.(buf.TimeoutReader)
	if !ok {
		return r.ReadMultiBuffer()
	}
	mb, err := tr.ReadMultiBufferTimeout(d)
	if n := int(mb.Len()); n > 0 {
		r.handle.RecordDown(int64(n))
		if waitErr := r.handle.WaitDown(n); waitErr != nil {
			buf.ReleaseMulti(mb)
			r.handle.Close()
			return nil, waitErr
		}
	}
	if err != nil && err != buf.ErrReadTimeout {
		r.onDone()
	}
	return mb, err
}

func (r *meteredBufReader) Interrupt() {
	common.Interrupt(r.reader)
	r.onDone()
}

// meteredBufWriter wraps inboundLink.Writer (uplink: client -> target).
type meteredBufWriter struct {
	writer buf.Writer
	handle *core.SessionHandle
	onDone func()
}

func (w *meteredBufWriter) WriteMultiBuffer(mb buf.MultiBuffer) error {
	n := int(mb.Len())
	if n > 0 {
		if err := w.handle.WaitUp(n); err != nil {
			buf.ReleaseMulti(mb)
			w.handle.Close()
			return err
		}
		w.handle.RecordUp(int64(n))
	}
	if err := w.writer.WriteMultiBuffer(mb); err != nil {
		w.onDone()
		return err
	}
	return nil
}

func (w *meteredBufWriter) Close() error {
	err := common.Close(w.writer)
	w.onDone()
	return err
}

func (w *meteredBufWriter) Interrupt() {
	common.Interrupt(w.writer)
	w.onDone()
}

// meteredUplinkReader wraps outboundLink.Reader in DispatchLink (uplink: client -> target).
type meteredUplinkReader struct {
	reader buf.Reader
	handle *core.SessionHandle
}

func (r *meteredUplinkReader) ReadMultiBuffer() (buf.MultiBuffer, error) {
	mb, err := r.reader.ReadMultiBuffer()
	if n := int(mb.Len()); n > 0 {
		r.handle.RecordUp(int64(n))
		if waitErr := r.handle.WaitUp(n); waitErr != nil {
			buf.ReleaseMulti(mb)
			return nil, waitErr
		}
	}
	return mb, err
}

func (r *meteredUplinkReader) ReadMultiBufferTimeout(d time.Duration) (buf.MultiBuffer, error) {
	tr, ok := r.reader.(buf.TimeoutReader)
	if !ok {
		return r.ReadMultiBuffer()
	}
	mb, err := tr.ReadMultiBufferTimeout(d)
	if n := int(mb.Len()); n > 0 {
		r.handle.RecordUp(int64(n))
		if waitErr := r.handle.WaitUp(n); waitErr != nil {
			buf.ReleaseMulti(mb)
			return nil, waitErr
		}
	}
	return mb, err
}

func (r *meteredUplinkReader) Interrupt() {
	common.Interrupt(r.reader)
}

// meteredDownlinkWriter wraps outboundLink.Writer in DispatchLink (downlink: target -> client).
type meteredDownlinkWriter struct {
	writer buf.Writer
	handle *core.SessionHandle
}

func (w *meteredDownlinkWriter) WriteMultiBuffer(mb buf.MultiBuffer) error {
	n := int(mb.Len())
	if n > 0 {
		if err := w.handle.WaitDown(n); err != nil {
			buf.ReleaseMulti(mb)
			return err
		}
		w.handle.RecordDown(int64(n))
	}
	if err := w.writer.WriteMultiBuffer(mb); err != nil {
		return err
	}
	return nil
}

func (w *meteredDownlinkWriter) Close() error {
	return common.Close(w.writer)
}

func (w *meteredDownlinkWriter) Interrupt() {
	common.Interrupt(w.writer)
}

var _ io.Closer = (*meteredBufWriter)(nil)
