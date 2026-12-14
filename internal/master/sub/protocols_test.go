package sub

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestRenderAndParseAllEightProtocols(t *testing.T) {
	nodes := []ProxyNodeIR{
		{
			ID:             "n-anytls",
			Name:           "US-AnyTLS",
			Protocol:       "anytls",
			Server:         "1.2.3.4",
			Port:           8443,
			Password:       "11111111-2222-3333-4444-555555555555",
			TLS:            true,
			SNI:            "www.bing.com",
			ALPN:           []string{"h2", "http/1.1"},
			Fingerprint:    "chrome",
			SkipCertVerify: true,
		},
		{
			ID:             "n-vless-hu",
			Name:           "US-VLESS-HU",
			Protocol:       "vless",
			Server:         "1.2.3.4",
			Port:           443,
			UUID:           "11111111-2222-3333-4444-555555555555",
			Network:        "httpupgrade",
			Path:           "/hu",
			Host:           "cdn.example.com",
			TLS:            true,
			SNI:            "cdn.example.com",
			Fingerprint:    "chrome",
			PinSHA256:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			SkipCertVerify: true,
		},
		{
			ID:             "n-trojan",
			Name:           "US-Trojan",
			Protocol:       "trojan",
			Server:         "1.2.3.4",
			Port:           8444,
			Password:       "11111111-2222-3333-4444-555555555555",
			Network:        "ws",
			Path:           "/tr",
			Host:           "tr.example.com",
			TLS:            true,
			SNI:            "tr.example.com",
			Fingerprint:    "chrome",
			SkipCertVerify: true,
		},
		{
			ID:             "n-vmess",
			Name:           "US-VMess-CF",
			Protocol:       "vmess",
			Server:         "1.2.3.4",
			Port:           8445,
			UUID:           "11111111-2222-3333-4444-555555555555",
			Security:       "auto",
			AlterID:        0,
			Network:        "ws",
			Path:           "/vm",
			Host:           "cf.example.com",
			TLS:            true,
			SNI:            "cf.example.com",
			SkipCertVerify: true,
		},
		{
			ID:             "n-hy2",
			Name:           "US-Hy2-Sal",
			Protocol:       "hysteria2",
			Server:         "1.2.3.4",
			Port:           8446,
			PortHopRange:   "20000-20999",
			Password:       "11111111-2222-3333-4444-555555555555",
			Obfs:           "salamander",
			ObfsPassword:   "sal-secret-123",
			UpMbps:         200,
			DownMbps:       100,
			TLS:            true,
			SNI:            "www.bing.com",
			SkipCertVerify: true,
		},
		{
			ID:       "n-ss",
			Name:     "US-SS-AEAD",
			Protocol: "ss",
			Server:   "1.2.3.4",
			Port:     10443,
			Method:   "aes-256-gcm",
			Password: "aead-password-999",
		},
		{
			ID:       "n-socks",
			Name:     "US-SOCKS5",
			Protocol: "socks5",
			Server:   "1.2.3.4",
			Port:     10808,
			Username: "11111111-2222-3333-4444-555555555555",
			Password: "socks-pass-123",
		},
		{
			ID:       "n-http",
			Name:     "US-HTTP",
			Protocol: "http",
			Server:   "1.2.3.4",
			Port:     18080,
			Username: "11111111-2222-3333-4444-555555555555",
			Password: "http-pass-123",
		},
	}

	// 1. Clash / Mihomo YAML checks
	_, clashBytes, err := Render(nodes, RenderOptions{Format: FormatClash})
	if err != nil {
		t.Fatalf("render clash: %v", err)
	}
	clashStr := string(clashBytes)
	for _, want := range []string{
		"type: anytls",
		"idle-session-check-interval: 30",
		"v2ray-http-upgrade: true",
		"type: trojan",
		"type: vmess",
		`cipher: "auto"`,
		`obfs: "salamander"`,
		`obfs-password: "sal-secret-123"`,
		`up: "200 Mbps"`,
		"type: ss",
		"type: socks5",
		"type: http",
	} {
		if !strings.Contains(clashStr, want) {
			t.Fatalf("clash yaml missing %q\n%s", want, clashStr)
		}
	}

	// 2. sing-box JSON checks
	_, sbBytes, err := Render(nodes, RenderOptions{Format: FormatSingBox})
	if err != nil {
		t.Fatalf("render sing-box: %v", err)
	}
	var sbDoc map[string]any
	if err := json.Unmarshal(sbBytes, &sbDoc); err != nil {
		t.Fatalf("invalid sing-box json: %v", err)
	}
	sbStr := string(sbBytes)
	for _, want := range []string{
		`"type": "anytls"`,
		`"idle_session_check_interval": "30s"`,
		`"type": "httpupgrade"`,
		`"type": "trojan"`,
		`"type": "vmess"`,
		`"type": "salamander"`,
		`"up_mbps": 200`,
		`"type": "shadowsocks"`,
		`"type": "socks"`,
		`"type": "http"`,
	} {
		if !strings.Contains(sbStr, want) {
			t.Fatalf("sing-box json missing %q", want)
		}
	}

	// 3. Base64 Share URI render + ParseURILines round-trip check for ALL 8 protocols!
	_, b64Bytes, err := Render(nodes, RenderOptions{Format: FormatURI})
	if err != nil {
		t.Fatalf("render base64 uri: %v", err)
	}
	decoded, err := base64.StdEncoding.DecodeString(string(b64Bytes))
	if err != nil {
		t.Fatalf("decode base64 uri: %v", err)
	}
	parsed := ParseURILines(string(decoded), []string{"test"}, "")
	if len(parsed) != len(nodes) {
		t.Fatalf("round-trip ParseURILines count=%d want=%d\nURIs:\n%s", len(parsed), len(nodes), string(decoded))
	}
	gotProtos := map[string]bool{}
	for _, p := range parsed {
		gotProtos[p.Protocol] = true
	}
	for _, wantProto := range []string{"anytls", "vless", "trojan", "vmess", "hysteria2", "ss", "socks5", "http"} {
		if !gotProtos[wantProto] {
			t.Fatalf("round-trip missing protocol %q (got=%+v)", wantProto, gotProtos)
		}
	}

	// 4. Surge .conf native rendering & UA sniffing checks
	if got := SniffClientFormat("surge", ""); got != FormatSurge {
		t.Fatalf("SniffClientFormat(?t=surge) = %q, want surge", got)
	}
	if got := SniffClientFormat("", "Surge/5.14.0 CFNetwork/1496"); got != FormatSurge {
		t.Fatalf("SniffClientFormat(Surge UA) = %q, want surge", got)
	}
	_, surgeBytes, err := Render(nodes, RenderOptions{
		Format: FormatSurge,
		SubURL: "https://panel.example.com/s/testtoken?t=surge",
	})
	if err != nil {
		t.Fatalf("render surge: %v", err)
	}
	surgeStr := string(surgeBytes)
	for _, want := range []string{
		"#!MANAGED-CONFIG https://panel.example.com/s/testtoken?t=surge interval=43200 strict=false",
		"[General]",
		"[Proxy]",
		"US-AnyTLS = anytls, 1.2.3.4, 8443",
		"# [本导出器暂跳过 VLESS（兼容 Surge 5/旧版），建议开启 AnyTLS / Hysteria2 / Trojan / VMess / SS] US-VLESS-HU",
		"US-Trojan = trojan, 1.2.3.4, 8444",
		"US-VMess-CF = vmess, 1.2.3.4, 8445",
		"US-Hy2-Sal = hysteria2, 1.2.3.4, 8446",
		"port-hopping=20000-20999",
		"obfs=salamander, obfs-password=sal-secret-123",
		"US-SS-AEAD = ss, 1.2.3.4, 10443",
		"US-SOCKS5 = socks5, 1.2.3.4, 10808",
		"US-HTTP = http, 1.2.3.4, 18080",
		"[Proxy Group]",
		"[Rule]",
		"MetaCubeX/meta-rules-dat@meta/geo/geosite/classical/category-ai-!cn.list",
		"FINAL,节点选择,dns-failed",
	} {
		if !strings.Contains(surgeStr, want) {
			t.Fatalf("surge conf missing %q\n%s", want, surgeStr)
		}
	}
}
