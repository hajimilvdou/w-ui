// Package relay 统一双向连接的半关闭、超时和取消处理。
package relay

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

// Run 在两个方向并发复制。正常结束后由调用方释放连接，错误或取消时立即中断两端。
func Run(ctx context.Context, client, backend net.Conn, copyData func(io.Writer, io.Reader) (int64, error)) {
	RunWithDrain(ctx, client, backend, copyData, 10*time.Second)
}

// RunWithDrain 指定半关闭后等待对端传完剩余数据的时限。
func RunWithDrain(ctx context.Context, client, backend net.Conn, copyData func(io.Writer, io.Reader) (int64, error), drain time.Duration) {
	run(ctx, client, backend, copyData, drain, 2*time.Second)
}

func run(ctx context.Context, client, backend net.Conn, copyData func(io.Writer, io.Reader) (int64, error), drain, fallback time.Duration) {
	abort := sync.OnceFunc(func() {
		_ = backend.Close()
		_ = client.Close()
	})
	stopCancel := context.AfterFunc(ctx, abort)

	var once sync.Once
	var timer *time.Timer
	copyHalf := func(dst, src net.Conn) {
		if _, err := copyData(dst, src); err != nil {
			abort()
			return
		}
		cw, halfClose := dst.(interface{ CloseWrite() error })
		once.Do(func() {
			wait := drain
			if !halfClose {
				wait = fallback
			}
			// --- 原生 TCP 的截止时间能中断读写，部分虚拟连接却会静默忽略 ---
			_, rawDst := dst.(*net.TCPConn)
			_, rawSrc := src.(*net.TCPConn)
			deadline := time.Now().Add(wait)
			readErr := dst.SetReadDeadline(deadline)
			writeErr := src.SetWriteDeadline(deadline)
			if !rawDst || !rawSrc || readErr != nil || writeErr != nil {
				timer = time.AfterFunc(wait, abort)
			}
		})
		if halfClose && cw.CloseWrite() != nil {
			abort()
		}
	}

	var wg sync.WaitGroup
	wg.Go(func() { copyHalf(backend, client) })
	copyHalf(client, backend)
	wg.Wait()

	// --- 回调若已启动，等待同一次关闭完成，避免返回后还在操作连接 ---
	if timer != nil && !timer.Stop() {
		abort()
	}
	if !stopCancel() {
		abort()
	}
}
