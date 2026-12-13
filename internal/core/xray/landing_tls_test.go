package xray

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

// --- 预读握手记录，避免无缓冲管道中服务端写证书和客户端写拒绝通知相互等待 ---
type bufferedLandingConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedLandingConn) Read(p []byte) (int, error) {
	return c.reader.Read(p)
}

// --- 只在内存管道上握手，根证书池和两端密钥均为测试临时生成 ---
func offlineLandingHandshake(t *testing.T, config *tls.Config, pair tls.Certificate) error {
	t.Helper()
	left, right := net.Pipe()
	deadline := time.Now().Add(3 * time.Second)
	if err := left.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := right.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		server := tls.Server(right, &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12})
		done <- server.HandshakeContext(t.Context())
		_ = right.Close()
	}()
	client := tls.Client(bufferedLandingConn{left, bufio.NewReaderSize(left, 16<<10)}, config)
	err := client.HandshakeContext(t.Context())
	_ = left.Close()
	if serverErr := <-done; err == nil && serverErr != nil {
		t.Fatal(serverErr)
	}
	return err
}

func TestOfflineLandingTLS(t *testing.T) {
	const domain = "landing.invalid"
	makePair := func() (tls.Certificate, string) {
		t.Helper()
		cert, key, pin, err := protocol.GenerateSelfSignedCertPEM(domain)
		if err != nil {
			t.Fatal(err)
		}
		pair, err := tls.X509KeyPair([]byte(cert), []byte(key))
		if err != nil {
			t.Fatal(err)
		}
		return pair, pin
	}
	first, pin := makePair()
	next, rotated := makePair()
	var octets []string
	for i := 0; i < len(pin); i += 2 {
		octets = append(octets, pin[i:i+2])
	}
	colon := strings.ToUpper(strings.Join(octets, ":"))
	for _, tc := range []struct {
		name, format string
		parse        func(protocol.ChainOutboundSpec) (*landingTLS, string, error)
	}{
		{"anytls", `{"password":%q,"sni":"landing.invalid","certSha256":%s}`, parseAnyTLSLanding},
		{"trojan", `{"settings":{"servers":[{"password":%q}]},"streamSettings":{"tlsSettings":{"serverName":"landing.invalid","pinnedPeerCertSha256":%s}}}`, parseTrojanLanding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parse := func(value string) (*landingTLS, error) {
				settings := fmt.Sprintf(tc.format, t.Name(), value)
				landing, _, err := tc.parse(protocol.ChainOutboundSpec{TargetHost: "[2001:db8::1]", TargetPort: 443, SettingsJSON: []byte(settings)})
				return landing, err
			}
			for _, value := range []string{"null", "false", "123", `" "`, `"abc"`, fmt.Sprintf("%q", strings.Repeat("z", 64)), fmt.Sprintf("%q", pin+","), fmt.Sprintf("%q", pin+":")} {
				if _, err := parse(value); !errors.Is(err, errLandingPin) {
					t.Errorf("未拒绝无效指纹，错误 %v", err)
				}
			}
			if _, err := parse(`"` + pin); !errors.Is(err, errLandingSettings) {
				t.Fatal("截断的配置不应继续创建桥接")
			}
			key := "certSha256"
			if tc.name == "trojan" {
				key = "pinnedPeerCertSha256"
			}
			if _, err := parse(fmt.Sprintf(`%q,%q:""`, pin, strings.ToUpper(key))); !errors.Is(err, errLandingPin) {
				t.Fatal("重复字段不应清除已有指纹")
			}
			landing, err := parse(fmt.Sprintf("%q", colon))
			if err != nil {
				t.Fatal(err)
			}
			config := landing.dialer.Config
			if landing.address != "[2001:db8::1]:443" || landing.dialer.NetDialer.Timeout <= 0 || config.ServerName != domain || config.VerifyConnection == nil {
				t.Fatal("落地 TLS 参数错误")
			}
			if err := offlineLandingHandshake(t, config, first); err != nil {
				t.Fatal(err)
			}
			if err := offlineLandingHandshake(t, config, next); !errors.Is(err, errLandingMismatch) {
				t.Fatalf("错误证书未被拒绝 %v", err)
			}
			if err := config.VerifyConnection(tls.ConnectionState{DidResume: true}); !errors.Is(err, errLandingMismatch) {
				t.Fatal("缺少叶证书应拒绝恢复")
			}
			if err := config.VerifyConnection(tls.ConnectionState{DidResume: true, PeerCertificates: []*x509.Certificate{{Raw: next.Certificate[0]}, {Raw: first.Certificate[0]}}}); !errors.Is(err, errLandingMismatch) {
				t.Fatal("证书链中的其他证书不能代替叶证书")
			}
			both, err := parse(fmt.Sprintf("%q", pin+", "+rotated))
			if err != nil {
				t.Fatal(err)
			}
			if err := offlineLandingHandshake(t, both.dialer.Config, next); err != nil {
				t.Fatal(err)
			}
			standard, err := parse(`""`)
			if err != nil || standard.dialer.Config.InsecureSkipVerify {
				t.Fatal("未指定指纹时应保留 CA 校验")
			}
			roots := x509.NewCertPool()
			leaf, err := x509.ParseCertificate(first.Certificate[0])
			if err != nil {
				t.Fatal(err)
			}
			roots.AddCert(leaf)
			standard.dialer.Config.RootCAs = roots
			if err := offlineLandingHandshake(t, standard.dialer.Config, first); err != nil {
				t.Fatal(err)
			}
			if err := offlineLandingHandshake(t, standard.dialer.Config, next); err == nil {
				t.Fatal("信任池之外的证书不应通过")
			}
		})
	}
}
