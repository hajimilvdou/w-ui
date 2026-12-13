package xray

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"w-ui/pkg/protocol"
)

// --- 直接检查内存中的证书和编译结果，不读取节点文件、不启动监听 ---
func TestOfflineEntryCertificates(t *testing.T) {
	cert, key, pin, err := protocol.GenerateSelfSignedCertPEM("entry.invalid")
	if err != nil {
		t.Fatal(err)
	}
	want, err := tls.X509KeyPair([]byte(cert), []byte(key))
	if err != nil {
		t.Fatal(err)
	}
	marshal := func(fields map[string]any) []byte {
		t.Helper()
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	nested := func(items ...map[string]any) map[string]any {
		return map[string]any{"streamSettings": map[string]any{"tlsSettings": map[string]any{"certificates": items}}}
	}
	inline := map[string]any{"certificate": strings.Split(cert, "\n"), "key": strings.Split(key, "\n")}
	spec := protocol.InboundRuntimeSpec{Tag: "local", ListenPort: 8443, TLSMode: "tls", EntryIPMode: protocol.IPModeV6Only}
	for _, settings := range []map[string]any{
		{"tlsCertSource": "custom", "tlsCertPem": cert, "tlsKeyPem": key},
		nested(inline),
		nested(inline, inline),
	} {
		spec.SettingsJSON = marshal(settings)
		extra, err := entrySettings(spec.SettingsJSON)
		if err != nil {
			t.Fatal(err)
		}
		got, err := loadAnyTLSCert(spec, extra)
		if err != nil || len(got.Certificate) == 0 || !bytes.Equal(got.Certificate[0], want.Certificate[0]) {
			t.Fatal("AnyTLS 未使用指定证书")
		}
		for _, name := range []string{"anytls", "trojan"} {
			spec.Protocol = name
			if _, err := CompileConfig(&protocol.ConfigSyncPayload{Inbounds: []protocol.InboundRuntimeSpec{spec}}); err != nil {
				t.Fatalf("%s 编译证书失败，错误 %v", name, err)
			}
		}
	}
	for _, settings := range []map[string]any{
		{"tlsCertSource": "acme"},
		{"autoTlsCert": false},
		{"streamSettings": map[string]any{"tlsSettings": map[string]any{"certificates": "invalid"}}},
		{"tlsCertSource": "custom", "tlsCertPem": cert},
		{"tlsKeyPem": key},
		{"certFile": "incomplete"},
		{"tlsCertPem": cert, "tlsKeyPem": key, "keyFile": "ambiguous"},
		nested(map[string]any{"certificate": strings.Split(cert, "\n")}),
	} {
		spec.SettingsJSON = marshal(settings)
		for _, name := range []string{"anytls", "trojan"} {
			spec.Protocol = name
			_, err := CompileConfig(&protocol.ConfigSyncPayload{Inbounds: []protocol.InboundRuntimeSpec{spec}})
			if !errors.Is(err, protocol.ErrInboundCertificate) {
				t.Errorf("%s 缺少完整证书时应拒绝编译，错误 %v", name, err)
			}
		}
	}
	files, err := protocol.ResolveInboundCertificate("trojan", map[string]any{"certFile": " chain.pem ", "keyFile": " key.pem "})
	if err != nil || files.CertFile != "chain.pem" || files.KeyFile != "key.pem" || files.SHA256 != "" {
		t.Error("节点文件路径应保留，不应在面板上读取")
	}
	chain, err := protocol.ParseInboundPEM(cert+"\n"+cert, key)
	if err != nil || chain.SHA256 != pin || len(chain.Pair.Certificate) != 2 {
		t.Error("应保留完整证书链并计算叶证书指纹")
	}
}
