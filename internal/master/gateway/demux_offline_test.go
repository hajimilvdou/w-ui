package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caddyserver/certmagic"
)

// --- 只在内存中模拟端口占用和释放，验证保存失败不会中断旧配置 ---
func TestOfflineDemuxSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewHTTPSRuntime(&Gateway{}, &TLSManager{magic: &certmagic.Config{}}, nil, ":8443", "", "")
		defer r.Stop()
		const original = ":8443"
		ports := map[string]*ChanListener{}
		r.listen = func(_, addr string) (net.Listener, error) {
			if addr == ":9443" {
				return nil, syscall.EADDRINUSE
			}
			if previous := ports[addr]; previous != nil {
				select {
				case <-previous.closed:
				default:
					return nil, syscall.EADDRINUSE
				}
			}
			port := 8443
			if addr != original {
				port = 10443
			}
			ports[addr] = NewChanListener(&net.TCPAddr{Port: port})
			return ports[addr], nil
		}
		if err := r.Start("mode_c", original, ""); err != nil {
			t.Fatal(err)
		}
		old := ports[original]
		waiting := newTrackedConn()
		if !old.Enqueue(waiting) {
			t.Fatal("模拟连接入队失败")
		}
		synctest.Wait()
		calls := 0
		saveErr := errors.New("模拟保存失败")
		fail := func() error { calls++; return saveErr }
		if err := r.StartAndPersist("mode_a", ":9443", "", fail); err == nil || calls != 0 {
			t.Fatal("端口占用时仍尝试保存")
		}
		if err := r.StartAndPersist("mode_a", ":10443", "", fail); !errors.Is(err, saveErr) {
			t.Fatal("候选配置保存失败没有上报")
		}
		if _, err := ports[":10443"].Accept(); !errors.Is(err, net.ErrClosed) {
			t.Fatal("候选端口未回收")
		}
		if err := r.StartAndPersist("mode_c_sni_mux", original, "", fail); !errors.Is(err, saveErr) || calls != 2 {
			t.Fatal("相同监听仍需保存配置")
		}
		if r.rawLn != old || waiting.closed.Load() != 0 {
			t.Fatal("无需释放端口时中断了已有连接")
		}
		if err := r.StartAndPersist("mode_a", original, "", fail); !errors.Is(err, saveErr) {
			t.Fatal("同端口切换失败没有上报")
		}
		if !r.servingLocked() || r.activeMode != "mode_c" || r.rawLn == old || r.rawLn != ports[original] || waiting.closed.Load() != 1 {
			t.Fatal("同端口切换失败后未恢复旧模式")
		}
		_ = ports[original].Close()
		synctest.Wait()
		if r.servingLocked() {
			t.Fatal("意外退出后仍报告已启动")
		}
		if err := r.Start("mode_c", original, ""); err != nil || !r.servingLocked() {
			t.Fatal("未能重新启用意外关闭的监听")
		}
	})
}

// --- 只使用内存管道与虚拟时间，停机时不能靠五秒握手超时释放连接 ---
func TestOfflineDemuxRuntimeStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw := NewChanListener(dummyAddr{})
		challenge := NewChanListener(dummyAddr{})
		d := NewSNIDemuxer(raw.Addr(), nil, nil)
		done := startSNIDemux(d, raw)
		r := &HTTPSRuntime{
			active: true, activeMode: "mode_c", rawLn: raw, demuxDone: done,
			challengeLn: challenge, challengeSrv: &http.Server{},
		}
		peek, queued := newTrackedConn(), newTrackedConn()
		if !raw.Enqueue(peek) || !d.panelListener.Enqueue(queued) {
			t.Fatal("模拟连接入队失败")
		}
		synctest.Wait()
		start := time.Now()
		r.Stop()
		r.Stop()
		if r.active || r.rawLn != nil || r.demuxDone != nil || r.challengeLn != nil || time.Since(start) != 0 {
			t.Fatal("旧分流任务未及时退出")
		}
		select {
		case <-done:
		default:
			t.Fatal("停机返回时分流任务仍未结束")
		}
		if peek.closed.Load() != 1 || queued.closed.Load() != 1 {
			t.Fatal("握手或排队连接未正确释放")
		}
		if _, err := challenge.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Fatal("启动中途回滚后仍保留验证端口")
		}
	})
}

func TestOfflineDemuxHTTPHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw := NewChanListener(dummyAddr{})
		d := NewSubIPHTTPSDemux(raw, nil)
		d.Start()
		waiting, handed := newTrackedConn(), newTrackedConn()
		if !raw.Enqueue(waiting) || !raw.Enqueue(handed) {
			t.Fatal("模拟连接入队失败")
		}
		if _, err := handed.peer.Write([]byte("G")); err != nil {
			t.Fatal(err)
		}
		conn, err := d.HTTPListener().Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		synctest.Wait()
		start := time.Now()
		d.Shutdown(t.Context())
		if time.Since(start) != 0 || waiting.closed.Load() != 1 || handed.closed.Load() != 0 {
			t.Fatal("停机时未释放首字节等待，或误关已移交的 HTTP 连接")
		}
		var first [1]byte
		if _, err := io.ReadFull(conn, first[:]); err != nil || first[0] != 'G' {
			t.Fatal("已移交的 HTTP 请求首字节丢失")
		}
	})
}

func TestOfflineDemuxStopBeforeStart(t *testing.T) {
	raw := NewChanListener(dummyAddr{})
	d := NewSubIPHTTPSDemux(raw, nil)
	d.Shutdown(t.Context())
	d.Start()
	d.Shutdown(t.Context())
	for _, l := range []net.Listener{raw, d.HTTPListener(), d.tlsLn} {
		if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Fatal("关闭后仍可接入连接")
		}
	}
}

// --- 分别在回放前缀和双向复制时停机，验证取消能打断已经阻塞的写入 ---
func TestOfflineDemuxCancelForward(t *testing.T) {
	for _, phase := range []string{"prefix", "copy"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				raw := NewChanListener(dummyAddr{})
				client, backend := newTrackedConn(), newTrackedConn()
				done := make(chan error, 1)
				go func() {
					done <- serveDemux(raw, func(ctx context.Context, c net.Conn) func() {
						return func() {
							defer c.Close()
							defer backend.Close()
							relayTCP(ctx, &PrefixConn{Conn: c, prefix: []byte("hello")}, backend)
						}
					})
				}()
				if !raw.Enqueue(client) {
					t.Fatal("模拟连接入队失败")
				}
				if phase == "copy" {
					var buf [5]byte
					if _, err := io.ReadFull(backend.peer, buf[:]); err != nil || string(buf[:]) != "hello" {
						t.Fatal("前缀回放错误")
					}
					if _, err := client.peer.Write([]byte("blocked")); err != nil {
						t.Fatal(err)
					}
				}
				synctest.Wait()
				if backend.closed.Load() != 0 || client.closed.Load() != 0 {
					t.Fatal("模拟连接提前关闭")
				}
				start := time.Now()
				_ = raw.Close()
				if err := <-done; err != nil || time.Since(start) != 0 || backend.closed.Load() == 0 || client.closed.Load() == 0 {
					t.Fatal("分流器未立即关闭转发两端")
				}
			})
		})
	}
}
