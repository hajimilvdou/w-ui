package brutal

import (
	"io"
	"net"
	"sync"
	"time"
)

// --- 保留原始 TCP 连接，让 io.Copy 在 Linux 上继续使用 splice ---
func relayTCP(client, backend net.Conn, drain time.Duration) {
	abort := sync.OnceFunc(func() {
		_ = client.Close()
		_ = backend.Close()
	})
	copyHalf := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err != nil {
			abort()
			return
		}
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			if err := cw.CloseWrite(); err != nil {
				abort()
				return
			}
		}

		// --- 反向复制可能卡在读取，也可能已读完但写不出去 ---
		deadline := time.Now().Add(drain)
		if dst.SetReadDeadline(deadline) != nil || src.SetWriteDeadline(deadline) != nil {
			abort()
		}
	}

	var wg sync.WaitGroup
	wg.Go(func() { copyHalf(backend, client) })
	copyHalf(client, backend)
	wg.Wait()
}
