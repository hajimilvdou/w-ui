package sub

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestURIListRejectsPartialResults(t *testing.T) {
	const first = "socks5://first.invalid:1080#first"
	vmess := func(port string) string {
		data := `{"add":"next.invalid","id":"example","port":` + port + `}`
		return "vmess://" + base64.RawStdEncoding.EncodeToString([]byte(data))
	}
	for _, bad := range []string{
		"socks5://next.invalid:0", "socks5://next.invalid:", "socks5://next.invalid:65536",
		"socks5://next.invalid:bad", "socks5://next.invalid?tls=maybe", "socks5://next.invalid?tls=%zz",
		"trojan://", "vless://next.invalid:443", "ss://bad@next.invalid:443",
		"vmess://!", "anytls://:443", "socks5://next.invalid#bad%XX",
		vmess("0"), vmess("443.9"), vmess("null"), vmess(`"invalid"`),
	} {
		raw := first + "\n" + bad
		for _, body := range []string{raw, base64.RawURLEncoding.EncodeToString([]byte(raw))} {
			if got := ParseURILines(body, nil, ""); len(got) != 0 {
				t.Errorf("损坏的 %s 链接仍返回了部分节点", strings.SplitN(bad, ":", 2)[0])
				break
			}
		}
	}
	if len(ParseURILines(first, nil, "[")) != 0 {
		t.Error("错误的过滤规则不能按未设置处理")
	}
}

func TestURIListCompatibleInputs(t *testing.T) {
	if _, err := ParseExternalSubscription("\n\nsocks5://one.invalid:bad", nil, ""); err == nil || !strings.Contains(err.Error(), "第 3 行") {
		t.Fatal("开头空行改变了报错位置")
	}
	const raw = "# subscription\nstatus line\nother://unsupported.invalid\nsocks5://one.invalid#first\nsocks5://two.invalid:65535#second\nsocks://ignored.invalid#skip"
	encoded := base64.RawURLEncoding.EncodeToString([]byte(raw))
	for _, body := range []string{raw, encoded, encoded[:20] + "\r\n" + encoded[20:]} {
		nodes := ParseURILines(body, nil, "^skip$")
		if len(nodes) != 2 || nodes[0].ID != "ext-4" || nodes[0].Port != 1080 || nodes[1].Port != 65535 {
			t.Error("忽略说明、过滤、默认端口或行号发生变化")
		}
	}
}
