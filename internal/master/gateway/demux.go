package gateway

import (
	"context"
	"errors"
	"net"
	"sync"
	"syscall"
	"time"
)

const maxConcurrentPeeks = 512

func isTransientAcceptError(err error) bool {
	if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EAGAIN) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && (ne.Timeout() || ne.Temporary())
}

// --- 只在分流阶段接管连接。移交给 HTTP 服务前必须解除取消回调 ---
func interruptOnCancel(ctx context.Context, conn net.Conn) func() bool {
	closeConn := sync.OnceFunc(func() { _ = conn.Close() })
	stop := context.AfterFunc(ctx, closeConn)
	return func() bool {
		if stop() && ctx.Err() == nil {
			return true
		}
		closeConn()
		return false
	}
}

// --- 每代监听单独管理分流任务，停机时先打断读写、释放排队连接，再等待任务结束 ---
func serveDemux(raw net.Listener, dispatch func(context.Context, net.Conn) func(), outputs ...*ChanListener) error {
	ctx, cancel := context.WithCancel(context.Background())
	slots := make(chan struct{}, maxConcurrentPeeks)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		for _, out := range outputs {
			_ = out.Close()
		}
		workers.Wait()
	}()

	var delay time.Duration
	for {
		conn, err := raw.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			if !isTransientAcceptError(err) {
				return err
			}
			delay = min(max(delay*2, 5*time.Millisecond), time.Second)
			time.Sleep(delay)
			continue
		}
		delay = 0
		select {
		case slots <- struct{}{}:
			workers.Go(func() {
				forward := dispatch(ctx, conn)
				<-slots
				// --- 已完成分流的长连接不占用握手名额 ---
				if forward != nil {
					forward()
				}
			})
		default:
			_ = conn.Close()
		}
	}
}
