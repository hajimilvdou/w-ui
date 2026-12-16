package brutal

import (
	"fmt"
	"testing"
)

func makeOfflineController(totalConns, uniqueClients int) *Controller {
	c := &Controller{
		conns:          make(map[uint64]*trackedConn, totalConns),
		activeByClient: make(map[string]int, uniqueClients),
		currentTickMs:  tickIdleOrSingleMs,
	}
	if uniqueClients <= 0 || totalConns <= 0 {
		return c
	}
	for i := 0; i < totalConns; i++ {
		key := fmt.Sprintf("client-%d", i%uniqueClients)
		id := uint64(i + 1)
		c.conns[id] = &trackedConn{id: id, clientKey: key}
		c.activeByClient[key]++
	}
	return c
}

type fakeRawConn struct {
	fd uintptr
}

func (f fakeRawConn) Control(fn func(uintptr)) error { fn(f.fd); return nil }
func (f fakeRawConn) Read(func(uintptr) bool) error  { return nil }
func (f fakeRawConn) Write(func(uintptr) bool) error { return nil }

func TestOfflineNextAdaptiveTickMsThresholdsAndClosing(t *testing.T) {
	// 0 连接、1 客户端、2 客户端、阈值 120 与 121
	cases := []struct {
		name    string
		conns   int
		clients int
		want    int
	}{
		{"idle", 0, 0, tickIdleOrSingleMs},
		{"single_client_many_conns", 8, 1, tickIdleOrSingleMs},
		{"two_clients", 2, 2, tickMultiUserMs},
		{"at_cap_120", highConcurrencyConnCap, 10, tickMultiUserMs},
		{"above_cap_121", highConcurrencyConnCap + 1, 10, tickHighConcurrencyMs},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := makeOfflineController(tc.conns, tc.clients)
			if got := c.nextAdaptiveTickMs(); got != tc.want {
				t.Fatalf("got %dms, want %dms", got, tc.want)
			}
		})
	}

	// 模拟连接已先于加锁置位 closed（detach 处于等待锁窗口）：调度周期仍与扫描未关闭连接完全一致
	c := makeOfflineController(2, 2)
	c.closingConns.Add(1)
	c.conns[2].closed.Store(true)
	if got := c.nextAdaptiveTickMs(); got != tickIdleOrSingleMs {
		t.Fatalf("2 客户端其中 1 个已置位 closed 时应切回单客户端周期 %d，实际 %d", tickIdleOrSingleMs, got)
	}

	// 121 条连接其中 1 条正在退出，有效连接为 120：应保持 250ms 而非 350ms
	cCap := makeOfflineController(highConcurrencyConnCap+1, 10)
	cCap.closingConns.Add(1)
	cCap.conns[uint64(highConcurrencyConnCap+1)].closed.Store(true)
	if got := cCap.nextAdaptiveTickMs(); got != tickMultiUserMs {
		t.Fatalf("121 条连接有 1 条正关闭时有效连接为 120，应返回 %d，实际 %d", tickMultiUserMs, got)
	}
	// 完成锁内移除后恢复 O(1) 路径
	delete(cCap.conns, uint64(highConcurrencyConnCap+1))
	cCap.closingConns.Add(-1)
	if got := cCap.nextAdaptiveTickMs(); got != tickMultiUserMs {
		t.Fatalf("移除后应保持 %d，实际 %d", tickMultiUserMs, got)
	}
}

func BenchmarkOfflineNextAdaptiveTickMs(b *testing.B) {
	cases := []struct {
		name    string
		conns   int
		clients int
	}{
		{"idle_0", 0, 0},
		{"single_1", 1, 1},
		{"two_clients_16", 16, 2},
		{"cap_120", highConcurrencyConnCap, 20},
		{"high_200", 200, 40},
	}
	for _, tc := range cases {
		c := makeOfflineController(tc.conns, tc.clients)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = c.nextAdaptiveTickMs()
			}
		})
	}
}
