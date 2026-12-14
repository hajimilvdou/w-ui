package protocol

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestUnmarshalUniqueObjectBoundary(t *testing.T) {
	// 合法对象：保留 64 位整数、零值、显式 null 与嵌套同名键
	const valid = `{"quota":9007199254740993,"zero":0,"flag":false,"empty":"","opt":null,"nested":{"quota":1}}`
	var rawMap map[string]json.RawMessage
	if err := UnmarshalUniqueObject([]byte(valid), &rawMap); err != nil {
		t.Fatalf("合法对象被拒绝: %v", err)
	}
	if string(rawMap["quota"]) != "9007199254740993" || string(rawMap["zero"]) != "0" ||
		string(rawMap["flag"]) != "false" || string(rawMap["empty"]) != `""` || string(rawMap["opt"]) != "null" {
		t.Fatalf("字段原值未保留: %+v", rawMap)
	}

	var emptyStruct struct{}
	if err := UnmarshalUniqueObject([]byte(valid), &emptyStruct); err != nil {
		t.Fatalf("空目标校验失败: %v", err)
	}

	// 非法报文：拼接、截断、尾随字符、尾逗号、非对象、非法 UTF-8、重复键（含转义和 Unicode 大小写折叠）
	for name, bad := range map[string]string{
		"empty":          "",
		"null":           "null",
		"array":          "[]",
		"primitive":      "123",
		"truncated":      `{"a":1`,
		"truncated_val":  `{"a":"abc`,
		"trailing_comma": `{"a":1,}`,
		"concat":         `{"a":1}{}`,
		"trailing_bang":  `{"a":1}!`,
		"bad_nested":     `{"a":[1,]}`,
		"dup_exact":      `{"a":1,"a":2}`,
		"dup_case":       `{"listen":"127.0.0.1","LISTEN":"::1"}`,
		"dup_escape":     `{"quota":1,"qu\u006fta":2}`,
		"dup_unicode":    `{"key":1,"\u212Aey":2}`,
		"invalid_utf8":   `{"note":"` + string([]byte{0xff}) + `"}`,
		"invalid_key_u8": `{"` + string([]byte{0xfe}) + `":1}`,
	} {
		var dst map[string]json.RawMessage
		if err := UnmarshalUniqueObject([]byte(bad), &dst); err == nil {
			t.Errorf("%s 应被拒绝，却通过了 map 解码", name)
		}
		var s struct{}
		if err := UnmarshalUniqueObject([]byte(bad), &s); err == nil {
			t.Errorf("%s 应被拒绝，却通过了 struct{} 解码", name)
		}
	}

	// 命令解析同样拒绝截断、拼接和非法 UTF-8
	for _, badCmd := range []string{
		`{"action":"rollback_network"}{}`,
		`{"action":"rollback_network"`,
		`{"action":"rollback_network","payload":{"purge_swap":true}}!`,
		`{"action":"` + string([]byte{0xff}) + `"}`,
	} {
		if _, err := ParseCommandRequest([]byte(badCmd)); err == nil {
			t.Errorf("非法命令报文应被拒绝: %q", badCmd)
		}
	}
}

func TestInboundSettingsStructureAndListenDecoupling(t *testing.T) {
	// 旧同步帧允许 null，管理接口必须拒绝 null
	if host, err := ValidateInboundSettingsObject(json.RawMessage("null"), true); err != nil || host != "" {
		t.Fatalf("旧同步帧 null 应兼容: host=%q err=%v", host, err)
	}
	if _, err := ValidateInboundSettingsObject(json.RawMessage("null"), false); !errors.Is(err, ErrInboundSettings) {
		t.Fatalf("管理接口 null 应返回 ErrInboundSettings: %v", err)
	}

	// 无效监听地址不得退回通配地址
	for _, raw := range []string{`{"listen":""}`, `{"listen":"   "}`, `{"listen":null}`, `{"listen":123}`, `{"Listen":""}`} {
		spec := InboundRuntimeSpec{EntryIPMode: IPModeDualPreferV4, SettingsJSON: json.RawMessage(raw)}
		if err := spec.ValidateEntryListen(); !errors.Is(err, ErrEntryListen) {
			t.Errorf("无效监听地址 %s 应返回 ErrEntryListen，实际: %v", raw, err)
		}
	}

	// 地址族冲突
	if err := (&InboundRuntimeSpec{EntryIPMode: IPModeV4Only, SettingsJSON: json.RawMessage(`{"Listen":"::1"}`)}).ValidateEntryListen(); !errors.Is(err, ErrEntryListen) {
		t.Fatalf("ipv4_only 与 ::1 应冲突: %v", err)
	}
	if err := (&InboundRuntimeSpec{EntryIPMode: IPModeV6Only, SettingsJSON: json.RawMessage(`{"Listen":"127.0.0.1"}`)}).ValidateEntryListen(); !errors.Is(err, ErrEntryListen) {
		t.Fatalf("ipv6_only 与 127.0.0.1 应冲突: %v", err)
	}

	// 大小写规范化、大整数与第三方扩展字段保留
	raw := json.RawMessage(`{"Listen":"::1","extBigInt":9007199254740993,"thirdParty":{"Nested":true},"tcpBrutal":{"enabled":true}}`)
	decoded, err := DecodeInboundSettings(raw)
	if err != nil {
		t.Fatalf("DecodeInboundSettings 失败: %v", err)
	}
	if decoded["listen"] != "::1" {
		t.Fatalf("Listen 未规范化为 listen: %+v", decoded)
	}
	if _, exists := decoded["Listen"]; exists {
		t.Fatal("旧 Listen 键未清理")
	}
	num, ok := decoded["extBigInt"].(json.Number)
	if !ok || num.String() != "9007199254740993" {
		t.Fatalf("大整数精度丢失: %#v", decoded["extBigInt"])
	}

	// 嵌套重复键必须拦截
	for _, bad := range []string{
		`{"streamSettings":{"tlsSettings":{"certificates":[],"Certificates":[]}}}`,
		`{"tcpBrutal":{"enabled":true,"ENABLED":false}}`,
		`{"tlsCertPem":"a","TLSCERTPEM":"b"}`,
		`null`,
	} {
		if _, err := DecodeInboundSettings(json.RawMessage(bad)); !errors.Is(err, ErrInboundSettings) {
			t.Errorf("非法配置 %s 未返回 ErrInboundSettings: %v", bad, err)
		}
	}
}

func makeBenchmarkSettingsJSON(large bool) []byte {
	if !large {
		return []byte(`{"name":"demo","listen_port":8443,"enabled":true,"entry_ip_mode":"dual_prefer_v4","tcpBrutal":{"enabled":true,"rate_mbps":200}}`)
	}
	pem := strings.Repeat("MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8A", 120)
	pad := strings.Repeat(`1=50-100\n`, 80)
	return []byte(`{"listen":"::1","tlsCertSource":"custom","autoTlsCert":false,"tlsCertPem":"` + pem +
		`","tlsKeyPem":"` + pem + `","paddingScheme":"` + pad + `","extBigInt":9007199254740993,"streamSettings":{"network":"tcp","tlsSettings":{"serverName":"example.invalid","alpn":["h2","http/1.1"]}},"tcpBrutal":{"enabled":true,"engine":"brutal","strategy":"smart_auto","rate_mbps":500,"cwnd_gain":25}}`)
}

func BenchmarkB1UnmarshalUniqueObject(b *testing.B) {
	small := makeBenchmarkSettingsJSON(false)
	large := makeBenchmarkSettingsJSON(true)

	b.Run("small/map", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var m map[string]json.RawMessage
			if err := UnmarshalUniqueObject(small, &m); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("large/map", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var m map[string]json.RawMessage
			if err := UnmarshalUniqueObject(large, &m); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("large/struct", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var dst struct {
				Listen string `json:"listen"`
			}
			if err := UnmarshalUniqueObject(large, &dst); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("large/DecodeInboundSettings", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := DecodeInboundSettings(large); err != nil {
				b.Fatal(err)
			}
		}
	})
}
