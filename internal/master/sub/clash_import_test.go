package sub

import (
	"encoding/base64"
	"slices"
	"strings"
	"testing"
)

func TestClashImportNestedFields(t *testing.T) {
	// --- 配置中的说明文字不是分享链接，顶层代理列表才是节点来源 ---
	const source = `description: |
  https://rules.invalid/ignore
proxies:
  - {name: '主,入口', type: vless, server: entry.invalid, port: "443", tls: true, network: grpc, reality-opts: {public-key: sample, short-id: "0012"}, grpc-opts: {grpc-service-name: "svc: test"}}
  - name: "落地 #1"
    type: vmess
    server: exit.invalid
    port: 443
    dialer-proxy: "主,入口"
    alterId: 7
    network: ws
    ws-opts:
      path: '/with,comma'
      headers: {Host: edge.invalid}
      v2ray-http-upgrade: true
    tls: "true"
    skip-cert-verify: false
    servername: cert.invalid # 备注
  - name: transport
    type: anytls
    server: extra.invalid
    port: 8443
    alpn:
      - h2
      - http/1.1
    sni: alpn.invalid
    skip-cert-verify: true
  - {name: last, type: hysteria2, server: last.invalid, port: 443, fingerprint: "001122", up: "20 Mbps", down: "100 Mbps"}
proxy-groups:
  - {name: default, type: select, proxies: [transport]}
`
	for _, raw := range []string{source, base64.StdEncoding.EncodeToString([]byte(source))} {
		nodes := ParseURILines(raw, []string{"tag"}, "")
		if len(nodes) != 4 {
			t.Fatalf("期望 4 个节点，得到 %d 个", len(nodes))
		}
		entry, exit, transport, last := nodes[0], nodes[1], nodes[2], nodes[3]
		if entry.Name != "主,入口" || entry.RealityPubKey != "sample" || entry.RealityShortID != "0012" || entry.ServiceName != "svc: test" || entry.Port != 443 {
			t.Error("行内嵌套字段解析错误")
		}
		if exit.Name != "落地 #1" || exit.SNI != "cert.invalid" || exit.Network != "httpupgrade" || exit.Path != "/with,comma" || exit.Host != "edge.invalid" || exit.AlterID != 7 || !exit.TLS || exit.SkipCertVerify || exit.DialerProxy != entry.Name {
			t.Error("传输或链路参数丢失")
		}
		if transport.SNI != "alpn.invalid" || !transport.SkipCertVerify || !slices.Equal(transport.ALPN, []string{"h2", "http/1.1"}) {
			t.Error("ALPN 列表截断了节点")
		}
		if last.PinSHA256 != "001122" || last.UpMbps != 20 || last.DownMbps != 100 || !last.IsExternal || !slices.Equal(last.Tags, []string{"tag"}) {
			t.Error("证书指纹、速率或来源标签丢失")
		}
	}
}

func TestClashImportRejectPartial(t *testing.T) {
	const first = "proxies:\n  - {name: first, type: http, server: first.invalid, port: 80}\n"
	for _, tail := range []string{
		"  - {name: broken",
		"  - {type: http, server: next.invalid, port: 0}",
		"  - {type: http, server: next.invalid, port: 65536}",
		"  - {type: http, server: next.invalid, port: 80, port: 81}",
		"  - {type: http, server: next.invalid, port: 80, tls: maybe}",
		"  - {type: http, server: next.invalid, port: 80, username: \"line\\nbreak\"}",
		"---\nproxies: []",
	} {
		if len(ParseURILines(first+tail, nil, "")) != 0 {
			t.Errorf("损坏的订阅返回了部分节点 %q", tail)
		}
	}
}

func TestClashImportRoundTrip(t *testing.T) {
	nodes := []ProxyNodeIR{
		{Name: "前置", Protocol: "http", Port: 80, Server: "one.invalid"},
		{Name: "外部 #2", Protocol: "vless", Network: "xhttp", Path: "/demo", Host: "edge.invalid", TLS: true, Server: "two.invalid", Port: 443, DialerProxy: "前置"},
	}
	_, body, err := Render(nodes, RenderOptions{Format: FormatClash})
	if err != nil {
		t.Fatal(err)
	}
	imported := ParseURILines(string(body), nil, "")
	if len(imported) != 2 || imported[1].Host != nodes[1].Host || imported[1].Path != nodes[1].Path || imported[1].DialerProxy != nodes[0].Name {
		t.Fatal("重新导入后传输参数不一致")
	}
	if got := ParseURILines(string(body), nil, "前置"); len(got) != 0 {
		t.Fatal("过滤前置后仍下发落地")
	}
	// --- 非 YAML 分享链接中的关键字不应触发配置解析 ---
	link := "socks5://node.invalid:1080#proxies:entry"
	if got := ParseURILines(strings.Repeat("\n", 4)+link, nil, ""); len(got) != 1 || got[0].Name != "proxies:entry" {
		t.Fatal("分享链接被误判")
	}
}
