package sub

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSurgeSkipsBrokenDialerProxyAndClashDedupAndSingBoxInterval(t *testing.T) {
	nodes := []ProxyNodeIR{
		{
			Name:          "VLESS-Entry",
			Protocol:      "vless",
			Server:        "198.51.100.1",
			Port:          443,
			UUID:          "11111111-2222-3333-4444-555555555555",
			Network:       "tcp",
			TLS:           true,
			SNI:           "www.apple.com",
			RealityPubKey: "pub123",
		},
		{
			Name:        "Trojan-Landing-Via-VLESS",
			Protocol:    "trojan",
			Server:      "198.51.100.2",
			Port:        443,
			Password:    "pass123",
			TLS:         true,
			SNI:         "landing.example.com",
			DialerProxy: "VLESS-Entry",
		},
		{
			Name:     "Trojan-Direct",
			Protocol: "trojan",
			Server:   "198.51.100.3",
			Port:     443,
			Password: "pass456",
			TLS:      true,
			SNI:      "direct.example.com",
		},
	}

	// 1. Surge does not support VLESS, so VLESS-Entry is skipped AND Trojan-Landing-Via-VLESS
	// MUST also be skipped so no broken `underlying-proxy=VLESS-Entry` is emitted.
	_, surgeBody, err := Render(nodes, RenderOptions{
		Format: FormatSurge,
		Groups: []GroupSpec{
			{Name: "Proxy", Type: "select", IncludeAll: true},
		},
	})
	if err != nil {
		t.Fatalf("Render Surge failed: %v", err)
	}
	surgeStr := string(surgeBody)
	for _, line := range strings.Split(surgeStr, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "Trojan-Landing-Via-VLESS") || strings.Contains(trimmed, "underlying-proxy=VLESS-Entry") {
			t.Fatalf("Surge emitted active broken underlying-proxy line %q:\n%s", trimmed, surgeStr)
		}
	}
	if !strings.Contains(surgeStr, "Trojan-Direct = trojan,") {
		t.Fatalf("Surge should retain independent Trojan-Direct node:\n%s", surgeStr)
	}

	// 2. Clash must deduplicate repeated proxy names within a proxy-group.
	_, clashBody, err := Render(nodes, RenderOptions{
		Format: FormatClash,
		Groups: []GroupSpec{
			{
				Name:       "Select",
				Type:       "select",
				IncludeAll: true,
				Proxies:    []string{"Trojan-Direct", "DIRECT", "DIRECT"},
			},
		},
	})
	if err != nil {
		t.Fatalf("Render Clash failed: %v", err)
	}
	clashStr := string(clashBody)
	idx := strings.Index(clashStr, "proxy-groups:")
	if idx < 0 {
		t.Fatalf("missing proxy-groups in Clash output:\n%s", clashStr)
	}
	groupsSection := clashStr[idx:]
	if strings.Count(groupsSection, `- "Trojan-Direct"`) != 1 {
		t.Fatalf("expected Trojan-Direct once in Clash proxy-group, got:\n%s", groupsSection)
	}
	if strings.Count(groupsSection, `- "DIRECT"`) != 1 {
		t.Fatalf("expected DIRECT once in Clash proxy-group, got:\n%s", groupsSection)
	}

	// 3. Sing-box urltest group must honor GroupSpec.Interval and Tolerance.
	_, sbBody, err := Render(nodes, RenderOptions{
		Format: FormatSingBox,
		Groups: []GroupSpec{
			{
				Name:       "AutoFast",
				Type:       "url-test",
				IncludeAll: true,
				Interval:   120,
				Tolerance:  80,
			},
		},
	})
	if err != nil {
		t.Fatalf("Render Sing-box failed: %v", err)
	}
	var sbDoc struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(sbBody, &sbDoc); err != nil {
		t.Fatalf("unmarshal sing-box JSON: %v", err)
	}
	foundAuto := false
	for _, ob := range sbDoc.Outbounds {
		if ob["tag"] == "AutoFast" {
			foundAuto = true
			if ob["interval"] != "120s" {
				t.Fatalf("expected sing-box interval=120s, got %v", ob["interval"])
			}
			if tol, ok := ob["tolerance"].(float64); !ok || int(tol) != 80 {
				t.Fatalf("expected sing-box tolerance=80, got %v", ob["tolerance"])
			}
		}
	}
	if !foundAuto {
		t.Fatalf("AutoFast urltest outbound not found in sing-box output")
	}
}
