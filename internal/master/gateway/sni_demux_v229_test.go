package gateway

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
)

type trackedConn struct {
	net.Conn
	peer   net.Conn
	closed atomic.Int32
}

func newTrackedConn() *trackedConn {
	a, b := net.Pipe()
	return &trackedConn{Conn: a, peer: b}
}

func (c *trackedConn) Close() error {
	c.closed.Add(1)
	_ = c.peer.Close()
	return c.Conn.Close()
}

func TestW07ChanListenerConcurrentEnqueueAcceptCloseNoLeak(t *testing.T) {
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443}

	for round := 0; round < 30; round++ {
		ln := NewChanListener(addr)
		const producers = 8
		const perProducer = 32
		total := producers * perProducer
		conns := make([]*trackedConn, total)
		for i := range conns {
			conns[i] = newTrackedConn()
		}

		var acceptWG sync.WaitGroup
		for range 4 {
			acceptWG.Add(1)
			go func() {
				defer acceptWG.Done()
				for {
					c, err := ln.Accept()
					if err != nil {
						if !errors.Is(err, net.ErrClosed) {
							t.Errorf("unexpected Accept error: %v", err)
						}
						return
					}
					_ = c.Close()
				}
			}()
		}

		var prodWG sync.WaitGroup
		for p := 0; p < producers; p++ {
			prodWG.Add(1)
			go func(pid int) {
				defer prodWG.Done()
				base := pid * perProducer
				for i := 0; i < perProducer; i++ {
					ln.Enqueue(conns[base+i])
				}
			}(p)
		}

		// Close mid-flight concurrently from multiple goroutines.
		var closeWG sync.WaitGroup
		for range 3 {
			closeWG.Add(1)
			go func() {
				defer closeWG.Done()
				_ = ln.Close()
			}()
		}

		prodWG.Wait()
		closeWG.Wait()
		acceptWG.Wait()

		// Post-close Enqueue must reject and close the passed connection.
		late := newTrackedConn()
		if ln.Enqueue(late) {
			t.Fatalf("round %d: Enqueue after Close returned true", round)
		}
		if late.closed.Load() < 1 {
			t.Fatalf("round %d: post-close rejected connection was not closed", round)
		}

		// Post-close Accept must return net.ErrClosed.
		if c, err := ln.Accept(); !errors.Is(err, net.ErrClosed) || c != nil {
			t.Fatalf("round %d: expected (nil, net.ErrClosed), got (%v, %v)", round, c, err)
		}

		// Every single connection created in this round must have been closed cleanly.
		for i, c := range conns {
			if c.closed.Load() < 1 {
				t.Fatalf("round %d: connection %d leaked (never closed)", round, i)
			}
		}
	}
}
