package xray

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"testing"
	"time"

	"github.com/xtls/xray-core/common/net/cnc"
	"github.com/xtls/xray-core/transport/pipe"

	"w-ui/pkg/protocol"
)

// --- 使用与 xcore.Dial 相同的虚拟连接，其截止时间方法不会打断内存管道 ---
func offlineUpstream(t *testing.T) net.Conn {
	t.Helper()
	reader, writer := pipe.New()
	c := cnc.NewConnection(cnc.ConnectionOutputMulti(reader), cnc.ConnectionInputMulti(writer))
	t.Cleanup(func() { _ = c.Close() })
	return c
}

type finishedRequest struct{ net.Conn }

func (finishedRequest) Read([]byte) (int, error) { return 0, io.EOF }

func TestOfflineRelayXrayDrain(t *testing.T) {
	client, peer := net.Pipe()
	defer client.Close()
	defer peer.Close()
	up := offlineUpstream(t)
	start := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		relayBidirectional(t.Context(), finishedRequest{client}, up, &relayBufPool32K)
	}()
	select {
	case <-done:
		if time.Since(start) < 2*time.Second {
			t.Fatal("不支持半关闭的连接未保留回包时间")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("请求结束后 Xray 管道仍在等待数据")
	}
}

// --- 模拟 Trojan 桥接的 TLS 半关闭，握手与数据只经过内存管道 ---
func TestOfflineRelayTLSReply(t *testing.T) {
	const host = "relay.invalid"
	pem, key, _, err := protocol.GenerateSelfSignedCertPEM(host)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair([]byte(pem), []byte(key))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(pem)) {
		t.Fatal("临时测试证书无效")
	}
	raw, other := net.Pipe()
	defer raw.Close()
	defer other.Close()
	client, peer := net.Pipe()
	defer client.Close()
	defer peer.Close()
	for _, c := range []net.Conn{raw, other, peer} {
		if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	up := tls.Client(raw, &tls.Config{ServerName: host, RootCAs: roots})
	server := tls.Server(other, &tls.Config{Certificates: []tls.Certificate{cert}})
	handshake := make(chan error, 1)
	go func() { handshake <- server.HandshakeContext(t.Context()) }()
	if err := up.HandshakeContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-handshake; err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		relayBidirectional(t.Context(), finishedRequest{client}, up, &relayBufPool32K)
	}()
	var buf [2]byte
	if _, err := server.Read(buf[:]); err != io.EOF {
		t.Fatalf("未收到 TLS 半关闭: %v", err)
	}
	if _, err := server.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(peer, buf[:]); err != nil || string(buf[:]) != "ok" {
		t.Fatalf("TLS 半关闭后回包丢失: %v", err)
	}
	if err := server.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("TLS 双向结束后仍未退出")
	}
}

func TestOfflineRelayCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client, peer := net.Pipe()
	defer client.Close()
	defer peer.Close()
	up := offlineUpstream(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		relayBidirectional(ctx, client, up, &relayBufPool64K)
	}()
	if err := peer.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// --- 同一条 Xray 内存管道回送数据，确认取消发生在转发已开始之后 ---
	if _, err := peer.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	var reply [2]byte
	if _, err := io.ReadFull(peer, reply[:]); err != nil || string(reply[:]) != "ok" {
		t.Fatalf("回包异常: %v", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("上下文取消后读写仍然阻塞")
	}
}
