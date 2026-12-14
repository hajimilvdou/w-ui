package hub

import (
	"encoding/json"
	"testing"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func TestOfflineExternalExitSettings(t *testing.T) {
	user, pass := " sample ", " a:b+% "
	raw := buildExternalProxyOutboundSettings("example.invalid", 80, user, pass)
	var cfg struct {
		Settings struct {
			Servers []struct {
				Users []struct{ User, Pass string }
			}
		}
	}
	if json.Unmarshal(raw, &cfg) != nil || len(cfg.Settings.Servers) != 1 || len(cfg.Settings.Servers[0].Users) != 1 {
		t.Fatal("外部出口配置缺少认证字段")
	}
	auth := cfg.Settings.Servers[0].Users[0]
	if auth.User != user || auth.Pass != pass {
		t.Fatal("服务端链路更改了认证字段")
	}
}

func TestOfflineEntryTLSSettings(t *testing.T) {
	const conflicting = `{"AutoTlsCert":false}`
	row := store.Inbound{Protocol: "vless", TLSMode: "tls", SettingsJSON: conflicting}
	if changed, err := EnsureInboundAutoTLS(&row, false); err == nil || changed || row.SettingsJSON != conflicting {
		t.Fatal("自动补全证书不应写入大小写冲突的字段")
	}
	for _, mode := range []string{"tls", "reality"} {
		for _, raw := range []string{"null", "[]", `{"listen":"::1"`, `{"Listen":"::1","listen":"::"}`, `{"autoTlsCert":false,"autoTlsCert":true}`} {
			inb := store.Inbound{Protocol: "vless", TLSMode: mode, SettingsJSON: raw}
			if changed, err := EnsureInboundAutoTLS(&inb, true); err == nil || changed || inb.SettingsJSON != raw {
				t.Errorf("%s 不应覆盖损坏或有歧义的配置", mode)
			}
		}
		inb := store.Inbound{Protocol: "vless", TLSMode: mode, SettingsJSON: `{"LISTEN":"::1","id":9007199254740993}`}
		if changed, err := EnsureInboundAutoTLS(&inb, false); err != nil || !changed {
			t.Fatalf("未能补全 %s 参数，错误 %v", mode, err)
		}
		var got map[string]json.RawMessage
		if json.Unmarshal([]byte(inb.SettingsJSON), &got) != nil || string(got["listen"]) != `"::1"` || got["LISTEN"] != nil || string(got["id"]) != "9007199254740993" {
			t.Errorf("%s 补全后未保留地址或数字精度", mode)
		}
	}
}

func TestEnsureInboundAutoTLSPreservesRealityKeypairAndSkipsRedundantACMEWrite(t *testing.T) {
	// 1. REALITY inbound with existing keypair MUST NOT rotate keys even when forceRegen=true (e.g., SNI edit).
	realityInb := &store.Inbound{
		Protocol:     "vless",
		TLSMode:      "reality",
		SettingsJSON: `{"privateKey":"KEEP_PRIV_KEY","publicKey":"KEEP_PUB_KEY","shortId":"abcd1234","sni":"www.microsoft.com"}`,
	}
	if changed, err := EnsureInboundAutoTLS(realityInb, true); err != nil || changed {
		t.Fatalf("不应替换已有 REALITY 密钥，错误 %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(realityInb.SettingsJSON), &parsed); err != nil {
		t.Fatalf("unmarshal reality settings: %v", err)
	}
	if parsed["privateKey"] != "KEEP_PRIV_KEY" || parsed["publicKey"] != "KEEP_PUB_KEY" {
		t.Fatalf("REALITY keypair was unexpectedly modified: %+v", parsed)
	}

	// --- 指纹和自动签发标识正确时，不应重复写库 ---
	cert, key, pin, err := protocol.GenerateSelfSignedCertPEM("node.invalid")
	if err != nil {
		t.Fatal(err)
	}
	settings := func(auto bool, fingerprint string) string {
		t.Helper()
		data, err := json.Marshal(map[string]any{"tlsCertSource": "acme", "tlsCertPem": cert, "tlsKeyPem": key, "autoTlsCert": auto, "certSha256": fingerprint})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	acmeInb := &store.Inbound{
		Protocol:     "trojan",
		TLSMode:      "tls",
		SettingsJSON: settings(false, pin),
	}
	if changed, err := EnsureInboundAutoTLS(acmeInb, false); err != nil || changed {
		t.Fatalf("不应重复写入已有 ACME 证书，错误 %v", err)
	}

	// 3. ACME cert with stale autoTlsCert=true SHOULD flip it to false once, then return false on subsequent calls.
	acmeStale := &store.Inbound{
		Protocol:     "trojan",
		TLSMode:      "tls",
		SettingsJSON: settings(true, "stale"),
	}
	if changed, err := EnsureInboundAutoTLS(acmeStale, true); err != nil || !changed || acmeStale.SettingsJSON != acmeInb.SettingsJSON {
		t.Fatal("expected ACME cert with stale autoTlsCert=true to be normalized once")
	}
	if changed, err := EnsureInboundAutoTLS(acmeStale, false); err != nil || changed {
		t.Fatal("expected second EnsureInboundAutoTLS call on normalized ACME cert to return false")
	}
}
