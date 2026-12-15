package hub

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"w-ui/pkg/protocol"
)

// --- 内存管道模拟不读消息的 Agent，不绑定端口 ---
type offlineAgentWriter struct {
	*httptest.ResponseRecorder
	peer net.Conn
}

func (w offlineAgentWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.peer, bufio.NewReadWriter(bufio.NewReader(w.peer), bufio.NewWriter(w.peer)), nil
}

func TestOfflineRemoveNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, agent := net.Pipe()
		defer agent.Close()
		defer server.Close()
		req := httptest.NewRequest("GET", "/ws/agent", nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		ws, err := websocket.Accept(offlineAgentWriter{httptest.NewRecorder(), server}, req, nil)
		if err != nil {
			t.Fatal(err)
		}

		h := NewHub(nil)
		ac := &agentConn{nodeID: 1, conn: ws, done: make(chan struct{})}
		h.agents[1] = ac

		// --- 同步退役必须先完成，不能等待读取关闭帧或对端回执 ---
		start := time.Now()
		if err := h.RemoveNode(1, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != 0 || h.IsNodeOnline(1) {
			t.Fatalf("退役未及时完成，耗时 %v", time.Since(start))
		}
		// --- 读循环随后退出，仍必须向对端发出退役码，普通断开不会清理离线快照 ---
		h.unregisterAgent(ac)
		var frame [4]byte
		if _, err := io.ReadFull(agent, frame[:]); err != nil {
			t.Fatal(err)
		}
		if frame[0] != 0x88 || binary.BigEndian.Uint16(frame[2:]) != protocol.CloseNodeRemoved {
			t.Fatalf("退役关闭帧不匹配 %x", frame)
		}
	})
}
