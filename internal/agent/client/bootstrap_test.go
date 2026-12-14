package client

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"w-ui/pkg/protocol"
)

type bootstrapTransport func(*http.Request) (*http.Response, error)

func (fn bootstrapTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	return fn(req)
}

func runOfflineMasterRequest(t *testing.T, c AuthCredentials, client *http.Client, handshake bool) error {
	t.Helper()
	if handshake {
		_, _, err := dialMaster(t.Context(), client, &c)
		return err
	}
	u, err := parseMasterWS(c.MasterWS)
	if err != nil {
		t.Fatal(err)
	}
	_, err = postRegistration(t.Context(), client, *u, protocol.RegisterRequest{InstallToken: t.Name()})
	return err
}

// --- 内存传输模拟注册和握手跳转，不打开端口或连接主控 ---
func TestOfflineBootstrapRedirect(t *testing.T) {
	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		for _, handshake := range []bool{false, true} {
			c := nodeIdentityFixture(t)
			client := masterHTTPClient()
			calls := 0
			client.Transport = bootstrapTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls > 1 {
					return nil, errors.New("意外的第二次请求")
				}
				return &http.Response{
					StatusCode: code, Body: http.NoBody, Request: req,
					Header: http.Header{"Location": {"//other.invalid/next"}},
				}, nil
			})
			err := runOfflineMasterRequest(t, c, client, handshake)
			if err == nil || !strings.Contains(err.Error(), strconv.Itoa(code)) {
				t.Error("未报告主控跳转状态码")
			}
			if calls != 1 {
				t.Errorf("状态码 %d，握手 %v，共发出 %d 次请求", code, handshake, calls)
			}
		}
	}
}

func TestOfflineMasterErrors(t *testing.T) {
	c := nodeIdentityFixture(t)
	c.MasterWS += "?scope=" + t.Name()
	client := masterHTTPClient()
	failure := errors.New(t.Name())
	client.Transport = bootstrapTransport(func(*http.Request) (*http.Response, error) {
		return nil, failure
	})
	for _, handshake := range []bool{false, true} {
		err := runOfflineMasterRequest(t, c, client, handshake)
		if !errors.Is(err, failure) || strings.Contains(err.Error(), t.Name()) || strings.Contains(err.Error(), "node.invalid") {
			t.Errorf("未保留错误链或错误文本泄露了主控信息，握手 %v", handshake)
		}
	}
	// --- 无效的升级响应会让底层库把响应头直接放入错误文本 ---
	client.Transport = bootstrapTransport(func(req *http.Request) (*http.Response, error) {
		h := req.Header
		if h.Get(protocol.HeaderNodeID) != strconv.FormatUint(uint64(c.NodeID), 10) ||
			protocol.VerifyHandshake(c.NodeID, h.Get(protocol.HeaderTimestamp), h.Get(protocol.HeaderSignature), c.NodeSecret, time.Now()) != nil {
			t.Fatal("控制连接握手签名无效")
		}
		for _, key := range []string{protocol.HeaderQuotaGroups, protocol.HeaderInboundGroups,
			protocol.HeaderConfigParts, protocol.HeaderTrafficParts, protocol.HeaderLiveSpeeds} {
			if h.Get(key) != "1" {
				t.Errorf("握手缺少能力声明 %s", key)
			}
		}
		return &http.Response{StatusCode: http.StatusSwitchingProtocols, Request: req,
			Header: http.Header{"Connection": {t.Name()}}, Body: http.NoBody}, nil
	})
	err := runOfflineMasterRequest(t, c, client, true)
	if err == nil || strings.Contains(err.Error(), t.Name()) || !strings.Contains(err.Error(), "101") {
		t.Error("握手失败应只报告状态码和失败阶段")
	}
}

func TestOfflineMasterErrorChain(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{websocket.CloseError{Code: websocket.StatusPolicyViolation, Reason: t.Name()}, "1008"},
		{errors.Join(context.DeadlineExceeded, errors.New(t.Name())), "超时"},
		{errors.Join(context.Canceled, errors.New(t.Name())), "取消"},
		{&net.DNSError{Name: t.Name()}, "域名解析"},
		{&tls.CertificateVerificationError{Err: errors.New(t.Name())}, "证书验证"},
		{errors.Join(syscall.ECONNREFUSED, errors.New(t.Name())), "连接被拒绝"},
		{errors.Join(io.ErrUnexpectedEOF, errors.New(t.Name())), "连接提前关闭"},
	} {
		err := &masterIOError{"读取主控消息失败", tc.cause}
		if !errors.Is(err, tc.cause) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), t.Name()) {
			t.Error("主控错误诊断不完整或输出了底层原文")
		}
	}
}

func TestOfflineMasterRegistrationBody(t *testing.T) {
	c := nodeIdentityFixture(t)
	u, err := parseMasterWS(c.MasterWS)
	if err != nil {
		t.Fatal(err)
	}
	client := masterHTTPClient()
	raw, err := json.Marshal(protocol.RegisterResponse{NodeID: c.NodeID, NodeSecret: c.NodeSecret})
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{"\n", "{}", strings.Repeat(" ", protocol.RegistrationLimit)} {
		client.Transport = bootstrapTransport(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodPost || req.URL.Scheme != "https" || req.URL.Path != u.Path+"/register" {
				t.Fatal("注册请求目标错误")
			}
			var payload protocol.RegisterRequest
			if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || payload.InstallToken != t.Name() {
				t.Fatal("注册请求缺少安装令牌")
			}
			return &http.Response{StatusCode: http.StatusOK, Request: req,
				Body: io.NopCloser(strings.NewReader(string(raw) + extra))}, nil
		})
		got, err := postRegistration(t.Context(), client, *u, protocol.RegisterRequest{InstallToken: t.Name()})
		if extra == "\n" {
			if err != nil || got == nil || *got != c {
				t.Fatal("正常注册回复无法恢复")
			}
		} else if err == nil || got != nil || strings.Contains(err.Error(), c.NodeSecret) {
			t.Error("应拒绝多段或超长注册回复，且不回显凭据")
		}
	}
}

// --- 全程模拟主控响应，检查失败重试、成功清理和离线重启 ---
func TestOfflineBootstrapRegistration(t *testing.T) {
	dir := queueTestDir(t)
	path := filepath.Join(dir, bootstrapFileName)
	value := t.Name()
	save := func() {
		t.Helper()
		if err := os.WriteFile(path, []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save()
	calls := 0
	creds := nodeIdentityFixture(t)
	unavailable := errors.New("模拟注册失败")
	register := func(_ context.Context, endpoint, received string) (*AuthCredentials, error) {
		calls++
		if endpoint != creds.MasterWS || received != value {
			t.Fatal("注册请求不符")
		}
		if calls == 1 {
			return nil, unavailable
		}
		if calls > 2 {
			t.Fatal("重启后重复提交了一次性令牌")
		}
		return &creds, nil
	}
	load := func() (*AuthCredentials, error) {
		return loadOrRegisterAgent(t.Context(), dir, creds.MasterWS, "", true, register)
	}
	if _, err := load(); !errors.Is(err, unavailable) {
		t.Fatalf("未上报注册失败: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("注册失败丢失重试文件")
	}
	for i := range 3 {
		if i == 2 {
			save()
		} // 模拟写入长期凭据后、删除令牌前退出
		got, err := load()
		if err != nil || got == nil || got.NodeID != creds.NodeID || !got.ScopedState {
			t.Fatalf("恢复节点凭据失败: %v", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("凭据保存后未清理令牌")
		}
	}
}

func TestOfflineBootstrapGuards(t *testing.T) {
	dir := queueTestDir(t)
	path := filepath.Join(dir, bootstrapFileName)
	creds := nodeIdentityFixture(t)
	reject := func(plain string) {
		t.Helper()
		_, err := loadOrRegisterAgent(t.Context(), dir, creds.MasterWS, plain, true, func(context.Context, string, string) (*AuthCredentials, error) {
			t.Fatal("异常输入不应发起注册")
			return nil, nil
		})
		if err == nil || strings.Contains(err.Error(), t.Name()) {
			t.Fatal("安装错误未上报或泄露了输入")
		}
	}
	reject("")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	reject("")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", t.Name() + "\nsecond", strings.Repeat("x", 4097)} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		reject("")
	}
	if err := os.WriteFile(path, []byte(t.Name()), 0600); err != nil {
		t.Fatal(err)
	}
	reject(t.Name())
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		reject("")
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// --- 模拟主控返回凭据前目标位置被占用，不能宣称安装成功 ---
	if _, err := loadOrRegisterAgent(t.Context(), dir, creds.MasterWS, "", true, func(context.Context, string, string) (*AuthCredentials, error) {
		if err := os.Mkdir(filepath.Join(dir, authFileName), 0o700); err != nil {
			t.Fatal(err)
		}
		return &creds, nil
	}); err == nil {
		t.Fatal("忽略了凭据写入失败")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("写盘失败提前删除了安装文件")
	}
}

func TestOfflineBootstrapBeforeRegister(t *testing.T) {
	c := nodeIdentityFixture(t)
	dir := queueTestDir(t)
	path := filepath.Join(dir, bootstrapFileName)
	if err := os.WriteFile(path, []byte(t.Name()), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	load := func(dir, master string, bootstrap bool) {
		t.Helper()
		token := ""
		if !bootstrap {
			token = t.Name()
		}
		_, err := loadOrRegisterAgent(t.Context(), dir, master, token, bootstrap, func(context.Context, string, string) (*AuthCredentials, error) {
			calls++
			return nil, errors.New("不应提交安装令牌")
		})
		if err == nil || calls != 0 {
			t.Errorf("本地检查失败时仍尝试注册或忽略失败: %v", err)
		}
		calls = 0
	}
	load(dir, strings.TrimPrefix(c.MasterWS, "wss:"), true)
	load(dir, "ws://", true)
	load(dir, strings.Replace(c.MasterWS, "wss", "https", 1), true)
	load(filepath.Join(dir, "missing"), c.MasterWS, false)
	for _, invalid := range []string{"{", strings.Repeat(" ", authFileLimit+1)} {
		if err := os.WriteFile(filepath.Join(dir, authFileName), []byte(invalid), 0o600); err != nil {
			t.Fatal(err)
		}
		load(dir, c.MasterWS, true)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("本地检查失败后丢失安装令牌")
	}
}

func TestOfflineBootstrapSavedEndpoint(t *testing.T) {
	dir := queueTestDir(t)
	c := nodeIdentityFixture(t)
	master := c.MasterWS
	c.MasterWS = ""
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, authFileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, bootstrapFileName)
	if err := os.WriteFile(path, []byte(t.Name()), 0o600); err != nil {
		t.Fatal(err)
	}
	load := func(endpoint string) (*AuthCredentials, error) {
		return loadOrRegisterAgent(t.Context(), dir, endpoint, "", true, func(context.Context, string, string) (*AuthCredentials, error) {
			t.Fatal("已有凭据时不应重复注册")
			return nil, nil
		})
	}
	if _, err := load(""); err == nil {
		t.Fatal("主控地址缺失未上报")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("地址无效时提前删除了令牌")
	}
	if saved, err := load(master); err != nil || *saved != c {
		t.Fatalf("指定主控后未保留原始节点身份: %v", err)
	}
}

func TestOfflineBootstrapPublish(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		dir := queueTestDir(t)
		c := nodeIdentityFixture(t)
		tokenPath := filepath.Join(dir, bootstrapFileName)
		authPath := filepath.Join(dir, authFileName)
		if err := os.WriteFile(tokenPath, []byte(t.Name()), 0o600); err != nil {
			t.Fatal(err)
		}
		// --- 旧临时文件可能有其他硬链接，不能截断或写入凭据 ---
		original := []byte("untouched")
		if err := os.WriteFile(authPath+".tmp", original, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := loadOrRegisterAgent(t.Context(), dir, c.MasterWS, "", true, func(context.Context, string, string) (*AuthCredentials, error) {
			if conflict {
				other := c
				other.NodeID++
				data, err := json.Marshal(other)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(authPath, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return &c, nil
		})
		if (err != nil) != conflict {
			t.Errorf("并发注册冲突判断有误: %v", err)
		}
		if data, err := os.ReadFile(authPath + ".tmp"); err != nil || string(data) != string(original) {
			t.Error("复用了旧临时文件")
		}
		if _, err := os.Stat(tokenPath); conflict && err != nil || !conflict && !errors.Is(err, os.ErrNotExist) {
			t.Error("安装令牌清理时机错误")
		}
		var saved AuthCredentials
		data, err := os.ReadFile(authPath)
		want := c.NodeID
		if conflict {
			want++
		}
		if err != nil || json.Unmarshal(data, &saved) != nil || saved.NodeID != want {
			t.Error("覆盖了其他节点的长期凭据")
		}
	}
}

func TestOfflineBootstrapManual(t *testing.T) {
	creds := nodeIdentityFixture(t)
	got, err := loadOrRegisterAgent(t.Context(), queueTestDir(t), creds.MasterWS, t.Name(), false, func(_ context.Context, _, value string) (*AuthCredentials, error) {
		if value != t.Name() {
			t.Fatal("原有手动注册参数丢失")
		}
		return &creds, nil
	})
	if err != nil || got == nil || !got.ScopedState {
		t.Fatalf("手动注册失败: %v", err)
	}
}
