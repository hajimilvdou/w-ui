package hub

import (
	"encoding/json"
	"testing"

	"w-ui/internal/master/store"
)

func TestEnsureInboundAutoTLSPreservesRealityKeypairAndSkipsRedundantACMEWrite(t *testing.T) {
	// 1. REALITY inbound with existing keypair MUST NOT rotate keys even when forceRegen=true (e.g., SNI edit).
	realityInb := &store.Inbound{
		Protocol:     "vless",
		TLSMode:      "reality",
		SettingsJSON: `{"privateKey":"KEEP_PRIV_KEY","publicKey":"KEEP_PUB_KEY","shortId":"abcd1234","sni":"www.microsoft.com"}`,
	}
	if changed := EnsureInboundAutoTLS(realityInb, true); changed {
		t.Fatalf("expected REALITY with existing keypair not to be modified on forceRegen, got settings=%s", realityInb.SettingsJSON)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(realityInb.SettingsJSON), &parsed); err != nil {
		t.Fatalf("unmarshal reality settings: %v", err)
	}
	if parsed["privateKey"] != "KEEP_PRIV_KEY" || parsed["publicKey"] != "KEEP_PUB_KEY" {
		t.Fatalf("REALITY keypair was unexpectedly modified: %+v", parsed)
	}

	// 2. ACME cert with autoTlsCert already false MUST return false (no redundant DB write).
	acmeInb := &store.Inbound{
		Protocol:     "trojan",
		TLSMode:      "tls",
		SettingsJSON: `{"tlsCertSource":"acme","tlsCertPem":"CERT","tlsKeyPem":"KEY","autoTlsCert":false,"sni":"node.example.com"}`,
	}
	if changed := EnsureInboundAutoTLS(acmeInb, false); changed {
		t.Fatalf("expected ACME cert with autoTlsCert=false to return changed=false, got settings=%s", acmeInb.SettingsJSON)
	}

	// 3. ACME cert with stale autoTlsCert=true SHOULD flip it to false once, then return false on subsequent calls.
	acmeStale := &store.Inbound{
		Protocol:     "trojan",
		TLSMode:      "tls",
		SettingsJSON: `{"tlsCertSource":"acme","tlsCertPem":"CERT","tlsKeyPem":"KEY","autoTlsCert":true,"sni":"node.example.com"}`,
	}
	if changed := EnsureInboundAutoTLS(acmeStale, false); !changed {
		t.Fatal("expected ACME cert with stale autoTlsCert=true to be normalized once")
	}
	if changed := EnsureInboundAutoTLS(acmeStale, false); changed {
		t.Fatal("expected second EnsureInboundAutoTLS call on normalized ACME cert to return false")
	}
}
