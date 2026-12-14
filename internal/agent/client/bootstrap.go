package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	authFileName      = "agent_auth.json"
	authFileLimit     = 64 << 10
	bootstrapFileName = "w-ui-install.token"
)

// --- 注册正文含一次性令牌，握手头含签名。两者只发给配置的主控端点 ---
func masterHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// --- 令牌和长期凭据只从私有普通文件读取，错误信息不包含文件内容 ---
func privateFileInfo(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("必须是仅所有者可读写的普通文件")
	}
	return info, nil
}

func readBootstrapToken(path string, info os.FileInfo) (string, error) {
	if info == nil {
		return "", errors.New("安装令牌文件不存在")
	}
	data, err := readPrivateFile(path, info, 4096)
	if err != nil {
		return "", fmt.Errorf("读取安装令牌: %w", err)
	}
	value := strings.TrimSpace(string(data))
	if value == "" || strings.ContainsAny(value, "\r\n\x00") {
		return "", errors.New("安装令牌格式错误")
	}
	return value, nil
}

// --- 仅凭据缺失时允许注册，损坏或不可读时保留原件 ---
func loadAgentCredentials(path, master string) (*AuthCredentials, error) {
	info, err := privateFileInfo(path)
	if err != nil || info == nil {
		return nil, err
	}
	data, err := readPrivateFile(path, info, authFileLimit)
	if err != nil {
		return nil, err
	}
	var saved AuthCredentials
	if json.Unmarshal(data, &saved) != nil || !saved.validIdentity() {
		return nil, errors.New("节点凭据损坏，已保留原文件和安装令牌")
	}
	if master == "" {
		master = saved.MasterWS
	}
	if _, err := parseMasterWS(master); err != nil {
		return nil, err
	}
	return &saved, nil
}

// --- 注册失败保留重试文件。已持久化凭据优先，重启无需再次提交一次性令牌 ---
func loadOrRegisterAgent(ctx context.Context, dir, master, token string, bootstrap bool,
	register func(context.Context, string, string) (*AuthCredentials, error),
) (*AuthCredentials, error) {
	if bootstrap && token != "" {
		return nil, errors.New("不能同时指定两种安装令牌来源")
	}
	path := filepath.Join(dir, bootstrapFileName)
	var pending os.FileInfo
	if bootstrap {
		var err error
		pending, err = privateFileInfo(path)
		if err != nil {
			return nil, fmt.Errorf("检查安装令牌: %w", err)
		}
	}
	finish := func(creds *AuthCredentials) (*AuthCredentials, error) {
		if pending != nil {
			current, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				return creds, nil
			}
			if err != nil || !os.SameFile(pending, current) {
				return nil, errors.New("安装令牌文件已变更，已保留新文件")
			}
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("清理安装令牌: %w", err)
			}
		}
		return creds, nil
	}
	authPath := filepath.Join(dir, authFileName)
	saved, err := loadAgentCredentials(authPath, master)
	if err != nil {
		return nil, fmt.Errorf("读取节点凭据: %w", err)
	}
	if saved != nil {
		// --- 上次可能在提交凭据后、目录同步前退出 ---
		if pending != nil {
			if err := syncStateDir(dir); err != nil {
				return nil, fmt.Errorf("同步节点凭据目录: %w", err)
			}
		}
		return finish(saved)
	}

	if bootstrap {
		token, err = readBootstrapToken(path, pending)
		if err != nil {
			return nil, fmt.Errorf("读取安装令牌: %w", err)
		}
	}
	if token == "" || master == "" {
		return nil, errors.New("缺少节点凭据，请提供主控地址及安装令牌")
	}

	if _, err := parseMasterWS(master); err != nil {
		return nil, err
	}
	// --- 主控注册成功即作废令牌。先确认能创建私有文件，再提交注册请求 ---
	var creds AuthCredentials
	err = createPrivateFile(authPath, func(f *os.File) error {
		// --- 提前验证文件系统支持提交凭据所需的硬链接和目录同步 ---
		probe := f.Name() + ".check"
		if err := os.Link(f.Name(), probe); err != nil {
			return fmt.Errorf("检查凭据目录硬链接支持: %w", err)
		}
		if err := errors.Join(os.Remove(probe), syncStateDir(dir)); err != nil {
			return fmt.Errorf("检查凭据目录同步: %w", err)
		}
		registered, err := register(ctx, master, token)
		if err != nil {
			return err
		}
		if registered == nil || !registered.validIdentity() {
			return errors.New("主控返回的节点凭据不完整")
		}
		creds = *registered
		creds.MasterWS = master
		creds.ScopedState = true
		data, err := json.MarshalIndent(&creds, "", "  ")
		if err != nil {
			return err
		}
		if len(data) > authFileLimit {
			return errors.New("节点凭据超过文件大小限制")
		}
		_, err = f.Write(data)
		return err
	})
	if err != nil {
		return nil, err
	}
	return finish(&creds)
}
