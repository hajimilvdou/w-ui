package client

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"w-ui/pkg/protocol"
)

// AuthCredentials 是一次注册后保存在节点本地的凭据。
type AuthCredentials struct {
	NodeID      uint   `json:"node_id"`
	NodeSecret  string `json:"node_secret"`
	MasterWS    string `json:"master_ws"`
	ScopedState bool   `json:"scoped_state,omitempty"`
}

func (c AuthCredentials) validIdentity() bool {
	return c.NodeID != 0 && strings.TrimSpace(c.NodeSecret) != ""
}

var errNodeMismatch = errors.New("数据归属与当前节点不一致")

// --- 未绑定的存储仍可用于文件检查；正式节点在离线恢复和建立连接前完成绑定 ---
func (s *SnapshotStore) checkNode(id uint) error {
	if s.nodeID != 0 && s.nodeID != id {
		return errNodeMismatch
	}
	return nil
}

func (s *SnapshotStore) decodeNodeConfig(data []byte, cfg *protocol.ConfigSyncPayload) error {
	if err := json.Unmarshal(data, cfg); err != nil {
		return errors.New("配置格式错误，已保留原配置")
	}
	if err := s.checkNode(cfg.NodeID); err != nil {
		return err
	}
	// --- 在线下发和离线恢复共用此入口，在任何端口管理器接收配置前过滤 ---
	applyNodeMode(cfg, s.forceMonitorOnly)
	return cfg.ValidateListenerPorts()
}

// --- 目录标识不包含明文地址或密钥。内置节点的本地端口可以随主控重启而改变 ---
func (c AuthCredentials) stateID(embedded bool) (string, error) {
	u, err := url.Parse(c.MasterWS)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Hostname() == "" || !c.validIdentity() {
		return "", errors.New("节点凭据或主控地址不完整")
	}
	endpoint := "embedded"
	if !embedded {
		u.Host = strings.ToLower(u.Host)
		endpoint = u.String()
	}
	mac := hmac.New(sha256.New, []byte(c.NodeSecret))
	fmt.Fprintf(mac, "w-ui/agent-state/v1/%d/%s", c.NodeID, endpoint)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

const stateOwnerFile = snapshotFileName + ".owner"

// --- 旧目录只在首次升级时核对一次。不能仅凭相同编号把无主数据交给刚注册的节点 ---
func (s *SnapshotStore) canAdoptLegacy(trusted bool) (bool, error) {
	if !trusted {
		for _, name := range []string{snapshotFileName, snapshotPendingName, pendingTrafficFileName, deferredTrafficFileName} {
			if _, err := os.Lstat(filepath.Join(s.dataDir, name)); err == nil {
				return false, nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
		}
		return true, nil
	}
	if _, err := s.LoadConfig(); errors.Is(err, errNodeMismatch) {
		return false, nil
	}
	// --- 归属未确认前只读扫描，不触发队列修复或合并重试文件 ---
	if _, err := s.scanTrafficQueue(filepath.Join(s.dataDir, pendingTrafficFileName)); errors.Is(err, errNodeMismatch) {
		return false, nil
	}
	_, err := s.readDeferredTraffic(filepath.Join(s.dataDir, deferredTrafficFileName), nil)
	return !errors.Is(err, errNodeMismatch), nil
}

// --- 原节点继续使用原目录。切换身份时独立保存快照、计费队列、确认进度和重试批次 ---
func (s *SnapshotStore) forNode(creds *AuthCredentials, embedded bool, override string) (*SnapshotStore, error) {
	trustedLegacy := !creds.ScopedState
	if override != "" && override != creds.MasterWS {
		creds.MasterWS = override
		trustedLegacy = false
	}
	id, err := creds.stateID(embedded)
	if err != nil {
		return nil, err
	}
	root := &SnapshotStore{dataDir: s.dataDir, nodeID: creds.NodeID}
	separateDir := filepath.Join(s.dataDir, snapshotFileName+".nodes", id)
	path := filepath.Join(s.dataDir, stateOwnerFile)
	owner, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// --- 已分开的身份继续使用原位置。无法认领的旧目录原样留给原节点 ---
		if _, err := os.Lstat(separateDir); errors.Is(err, os.ErrNotExist) {
			adopt, err := root.canAdoptLegacy(trustedLegacy)
			if err != nil {
				return nil, err
			}
			if adopt {
				if err := root.claimState(path, id); err != nil {
					return nil, err
				}
				return root, nil
			}
		} else if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if hmac.Equal(owner, []byte(id)) {
		return root, nil
	}
	separate, err := NewSnapshotStore(separateDir)
	if err != nil {
		return nil, err
	}
	separate.nodeID = creds.NodeID
	return separate, nil
}

// --- 首次绑定只允许创建，不覆盖另一个进程刚确认的归属 ---
func (s *SnapshotStore) claimState(path, id string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(id)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return s.syncConfigDir()
}
