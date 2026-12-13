package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	authFileName      = "agent_auth.json"
	bootstrapFileName = "w-ui-install.token"
)

// --- 只接受安装器创建的私有普通文件，限制读取量，不把内容写进错误信息 ---
func readBootstrapToken(path string, info os.FileInfo) (string, error) {
	if info == nil {
		return "", errors.New("安装令牌文件不存在")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return "", errors.New("安装令牌文件已变更")
	}
	const limit = 4096
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(data))
	if value == "" || len(data) > limit || strings.ContainsAny(value, "\r\n\x00") {
		return "", errors.New("安装令牌格式错误")
	}
	return value, nil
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
		pending, err = os.Lstat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("检查安装令牌: %w", err)
		}
		if pending != nil && (!pending.Mode().IsRegular() || (runtime.GOOS != "windows" && pending.Mode().Perm()&0077 != 0)) {
			return nil, errors.New("安装令牌文件必须是仅所有者可读写的普通文件")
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
	if b, err := os.ReadFile(authPath); err == nil {
		var saved AuthCredentials
		if json.Unmarshal(b, &saved) == nil && saved.validIdentity() {
			return finish(&saved)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读取节点凭据: %w", err)
	}

	if bootstrap {
		var err error
		token, err = readBootstrapToken(path, pending)
		if err != nil {
			return nil, fmt.Errorf("读取安装令牌: %w", err)
		}
	}
	if token == "" || master == "" {
		return nil, errors.New("缺少节点凭据，请提供主控地址及安装令牌")
	}

	creds, err := register(ctx, master, token)
	if err != nil {
		return nil, err
	}
	if creds == nil || !creds.validIdentity() {
		return nil, errors.New("主控返回的节点凭据不完整")
	}
	// --- 先保存一次性注册结果。即使创建数据目录时中断，下次也不接管旧身份的数据 ---
	creds.ScopedState = true
	b, err := json.MarshalIndent(creds, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := atomicWriteFile(authPath, b); err != nil {
		return nil, err
	}
	return finish(creds)
}
