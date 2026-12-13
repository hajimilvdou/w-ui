package protocol

import (
	"encoding/json"
	"testing"
)

func TestNetworkCommandInvalid(t *testing.T) {
	for action, cases := range map[string][]string{
		"shape_network": {
			"", "null", "[]", "{}", `{"rate_mbit":null}`, `{"off":false}`,
			`{"rate_mbit":0}`, `{"rate_mbit":-2}`, `{"rate_mbit":40001}`,
			`{"rate_mbit":1.5}`, `{"rate_mbit":"5"}`, `{"rate_mbit":1,"off":true}`,
			`{"off":true,"rate_mbit":0}`, `{"off":true,"off":false}`,
			`{"off":true,"OFF":false}`, `{"off":true,"\u006fff":true}`,
			`{"off":null,"rate_mbit":10}`, `{"rate_mbit":1} {}`,
		},
		"harden_swap":      {"{}", `{"size_gb":5}`, `{"size_gb":0}`, `{"size_gb":null}`},
		"rollback_network": {`{"purge_swap":"true"}`, `{"purge_swap":null}`, `{"purge":true}`},
		"tune_network": {
			`{"role":"typo"}`, `{"role":"proxy","rtt_ms":"150"}`, `{"bw_mbps":40001}`,
			`{"rtt_ms":2001}`, `{"bw_mbps":-1}`, `{"enable_initcwnd":null}`,
		},
		"tcpfit_archives":    {`{"op":"other"}`, `{"op":"delete","id":1}`, `{"op":"restore"}`, `{"op":"rename","id":"1","name":" "}`},
		"open_firewall_port": {`{"port":65536}`, `{"port":0}`, `{"port":80,"protocol":""}`, `{"port":80,"protocol":"error"}`},
	} {
		for _, raw := range cases {
			cmd := CmdExecPayload{Action: action, Payload: json.RawMessage(raw)}
			if args, err := cmd.NetworkArgs(); err == nil || args != (NetworkCommandArgs{}) {
				t.Errorf("%s 错误接受 %q", action, raw)
			}
		}
	}
}

func TestNetworkCommandRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want NetworkCommandArgs
	}{
		{`{"action":"shape_network","payload":{"rate_mbit":1}}`, NetworkCommandArgs{RateMbit: 1}},
		{`{"action":"shape_network","payload":{"off":false,"rate_mbit":40000}}`, NetworkCommandArgs{RateMbit: 40000}},
		{`{"action":"shape_network","payload":{"off":true}}`, NetworkCommandArgs{Off: true}},
		{`{"action":"rollback_network","payload":{"purge_swap":true}}`, NetworkCommandArgs{PurgeSwap: true}},
		{`{"action":"rollback_network"}`, NetworkCommandArgs{}},
		{`{"action":"tune_network"}`, NetworkCommandArgs{}},
		{`{"action":"tune_network","payload":{"role":"mixed","bw_mbps":40000,"rtt_ms":2000}}`, NetworkCommandArgs{Role: "mixed", BWMbps: 40000, RTTMs: 2000}},
		{`{"action":"harden_swap","payload":{"size_gb":4}}`, NetworkCommandArgs{SizeGB: 4}},
		{`{"action":"tcpfit_archives","payload":{"op":"save","name":"节点","role":"bulk"}}`, NetworkCommandArgs{Op: "save", Name: "节点", Role: "bulk"}},
		{`{"action":"tcpfit_archives","payload":{"op":"rename","id":"1","name":"新名称"}}`, NetworkCommandArgs{Op: "rename", ID: "1", Name: "新名称"}},
		{`{"action":"tcpfit_archives","payload":{"op":"restore","id":"0000","name":"","role":"proxy","bw_mbps":1000,"rtt_ms":150}}`, NetworkCommandArgs{Op: "restore", ID: "0000", Role: "proxy", BWMbps: 1000, RTTMs: 150}},
		{`{"action":"open_firewall_port","payload":{"port":1}}`, NetworkCommandArgs{Port: 1, Protocol: "tcp"}},
		{`{"action":"open_firewall_port","payload":{"port":65535,"protocol":" UDP "}}`, NetworkCommandArgs{Port: 65535, Protocol: "udp"}},
	} {
		cmd, err := ParseCommandRequest([]byte(tc.raw))
		if err != nil {
			t.Errorf("%s: %v", tc.raw, err)
			continue
		}
		// --- 经过主控的 JSON 重编码后，旧请求的省略参数也必须可解码 ---
		cmd.Payload, err = json.Marshal(cmd.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if args, err := cmd.NetworkArgs(); err != nil || args != tc.want {
			t.Errorf("%s: %+v %v", tc.raw, args, err)
		}
	}
}

func TestNetworkCommandExplicitFalse(t *testing.T) {
	cmd, err := ParseCommandRequest([]byte(`{"action":"tune_network","payload":{"role":"proxy","enable_initcwnd":false}}`))
	if err != nil {
		t.Fatal(err)
	}
	args, err := cmd.NetworkArgs()
	if err != nil || args.EnableInitCWND == nil || *args.EnableInitCWND {
		t.Fatalf("显式关闭被覆盖 %v", err)
	}
}
