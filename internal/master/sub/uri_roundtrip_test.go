package sub

import (
	"encoding/base64"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestURIRoundTripCharacters(t *testing.T) {
	// --- 只用虚构标识，失败时不打印认证字段或完整链接 ---
	const label = "样例 + %2F % #/?"
	const account = "user + @/%"
	const value = "甲 乙+%40:#?/&@"
	for _, kind := range []string{"anytls", "trojan", "hysteria2", "vless", "vmess", "ss", "socks5", "http"} {
		node := ProxyNodeIR{Name: label, Server: "2001:db8::1", Port: 443, Protocol: kind}
		switch kind {
		case "vless", "vmess":
			node.UUID = account
			node.TLS = true
		case "socks5", "http":
			node.Username, node.Password = account, value
			node.TLS = kind == "http"
		case "ss":
			node.Method = "aes-256-gcm"
			node.Password = value
		default:
			node.Password = value
			node.TLS = true
		}
		if kind == "anytls" {
			node.ALPN = []string{"h2", "http/1.1"}
			node.Fingerprint = "firefox"
		}
		if kind == "trojan" || kind == "vless" {
			node.Network = "grpc"
			node.ServiceName = "x + /?&"
			node.SNI = "service.invalid"
			node.PinSHA256 = "a+b/c="
		}
		encoded, exported := ExportURIs([]ProxyNodeIR{node})
		imported := ParseURILines(string(encoded), nil, "")
		if len(exported) != 1 || len(imported) != 1 {
			t.Errorf("%s 往返时丢失节点", kind)
			continue
		}
		got := imported[0]
		if got.Name != label || got.Protocol != kind || got.Server != node.Server || got.Port != node.Port {
			t.Errorf("%s 名称或端点改变", kind)
		}
		if got.Password != node.Password || got.Username != node.Username || got.UUID != node.UUID {
			t.Errorf("%s 认证字段改变", kind)
		}
		if got.TLS != node.TLS || got.ServiceName != node.ServiceName || got.SNI != node.SNI || got.PinSHA256 != node.PinSHA256 || !slices.Equal(got.ALPN, node.ALPN) || (node.Fingerprint != "" && got.Fingerprint != node.Fingerprint) {
			t.Errorf("%s 传输参数改变", kind)
		}
	}
}

func TestURIUserInfo(t *testing.T) {
	for _, kind := range []string{"anytls", "trojan", "hysteria2"} {
		for _, value := range []string{"one:two", "one:", ":two", "one:two:three"} {
			node, err := parseSingleURI(kind+"://"+value+"@example.invalid:443#A+B%252F", 1)
			if err != nil || node.Password != value || node.Name != "A+B%2F" {
				t.Errorf("%s 未保留原始分隔符和名称", kind)
			}
		}
	}
	for _, kind := range []string{"http", "socks5"} {
		for _, user := range []string{"", "a:b"} {
			node := ProxyNodeIR{Name: "round", Protocol: kind, Server: "example.invalid", Port: 80, Username: user, Password: strings.Join([]string{"u", "v"}, " ")}
			got, err := parseSingleURI(formatSingleURI(node), 1)
			if err != nil || got.Username != node.Username || got.Password != node.Password {
				t.Errorf("%s 账号为空或含冒号时认证字段不一致", kind)
			}
		}
	}
}

func TestURISocksTLS(t *testing.T) {
	for _, query := range []string{"tls=1", "tls=true", "security=tls"} {
		n, err := parseSingleURI("socks5://secure.invalid:443?"+query, 1)
		if err != nil || !n.TLS || formatSingleURI(n) != "" {
			t.Errorf("忽略了加密要求 %s", query)
		}
	}
	const source = `proxies:
  - {name: secure, type: socks5, server: secure.invalid, port: 443, tls: true}
  - {name: dependent, type: http, server: dependent.invalid, port: 80, dialer-proxy: secure}
  - {name: final, type: http, server: final.invalid, port: 80, dialer-proxy: dependent}
  - {name: allowed, type: socks5, server: allowed.invalid, port: 1080}`
	nodes := ParseURILines(source, nil, "")
	if len(nodes) != 4 || !nodes[0].TLS {
		t.Fatal("未读取原始 TLS 要求")
	}
	if _, body, err := Render(nodes[:3], RenderOptions{Format: FormatSingBox}); err != ErrNoGroupMembers || len(body) != 0 {
		t.Error("不可用节点不能作为默认出口")
	}
	encoded, exported := ExportURIs(nodes)
	decoded, err := base64.StdEncoding.DecodeString(string(encoded))
	if err != nil || len(exported) != 1 || exported[0].Name != "allowed" || strings.Count(string(decoded), "://") != 1 {
		t.Error("分享链接错误降级了加密节点")
	}
	endpoint, err := url.Parse(string(decoded))
	if err != nil || endpoint.Hostname() != "allowed.invalid" {
		t.Error("未保留可独立导出的节点")
	}
	for _, format := range []ClientFormat{FormatClash, FormatSurge, FormatSingBox, FormatURI} {
		_, body, err := Render(nodes, RenderOptions{Format: format})
		if err != nil {
			t.Fatal(err)
		}
		if format == FormatURI {
			if string(body) != string(encoded) {
				t.Fatal("公开和管理端导出内容不同")
			}
			continue
		}
		if !strings.Contains(string(body), "allowed.invalid") {
			t.Errorf("%s 未保留普通节点", format)
		}
		for _, host := range []string{"secure.invalid", "dependent.invalid", "final.invalid"} {
			if strings.Contains(string(body), host) != (format != FormatSingBox) {
				t.Errorf("%s 未按能力处理链路 %s", format, host)
			}
		}
		if format == FormatClash && !strings.Contains(string(body), "tls: true") || format == FormatSurge && !strings.Contains(string(body), "socks5-tls") {
			t.Errorf("%s 缺少 TLS", format)
		}
	}
}
