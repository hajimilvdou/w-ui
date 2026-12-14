package client

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// --- 注册和重启使用相同的地址校验，避免消耗令牌后才发现无法建立控制连接 ---
func parseMasterWS(master string) (*url.URL, error) {
	u, err := url.Parse(master)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Hostname() == "" {
		return nil, errors.New("主控地址须包含 ws 或 wss 协议和主机名")
	}
	return u, nil
}

// --- 目录标识不包含明文地址或密钥。内置节点的本地端口可以随主控重启而改变 ---
func (c AuthCredentials) stateID(embedded bool) (string, error) {
	u, err := parseMasterWS(c.MasterWS)
	if err != nil || !c.validIdentity() {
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

var errInvalidStateOwner = errors.New("节点目录归属标记损坏，请核对原目录并从备份恢复标记")

// --- 打开后复核文件身份，并限制对安装令牌、长期凭据和归属标记的读取量 ---
func readPrivateFile(path string, info os.FileInfo, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return nil, errors.New("文件已变更")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("文件过大")
	}
	return data, err
}

// --- 空文件、半条摘要和非普通文件都不能证明目录属于另一个节点 ---
func readStateOwner(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	const size = sha256.Size * 2
	if !info.Mode().IsRegular() || info.Size() != size {
		return nil, errInvalidStateOwner
	}
	data, err := readPrivateFile(path, info, size)
	if err != nil {
		return nil, err
	}
	if len(data) != size || strings.Trim(string(data), "0123456789abcdef") != "" {
		return nil, errInvalidStateOwner
	}
	return data, nil
}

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
	// --- 只读节点编号，旧监听规则不兼容时仍可由主控重新下发配置 ---
	data, err := os.ReadFile(filepath.Join(s.dataDir, snapshotFileName))
	if err == nil {
		var header struct {
			NodeID uint `json:"node_id"`
		}
		if err := json.Unmarshal(data, &header); err != nil {
			return false, errors.New("无法核对旧配置的节点编号")
		}
		if err := s.checkNode(header.NodeID); err != nil {
			return false, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("读取旧配置: %w", err)
	}
	// --- 归属未确认前只读扫描，不触发队列修复或合并重试文件 ---
	records, err := s.scanTrafficQueue(filepath.Join(s.dataDir, pendingTrafficFileName))
	if errors.Is(err, errNodeMismatch) {
		return false, nil
	}
	// --- 只有已核对归属的完整前缀可以交给现有的截断恢复流程 ---
	truncated := len(records) > 0 && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF))
	if err != nil && !errors.Is(err, os.ErrNotExist) && !truncated {
		return false, fmt.Errorf("核对旧计费队列: %w", err)
	}
	_, err = s.readDeferredTraffic(filepath.Join(s.dataDir, deferredTrafficFileName), nil)
	if errors.Is(err, errNodeMismatch) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("核对旧计费重试文件: %w", err)
	}
	return true, nil
}

// --- 原节点继续使用原目录。切换身份时独立保存快照、计费队列、确认进度和重试批次 ---
func (s *SnapshotStore) forNode(creds *AuthCredentials, embedded bool, override string) (*SnapshotStore, error) {
	// --- 绑定成功后才更新凭据，失败重试仍须识别主控变更 ---
	effective := *creds
	if override != "" && override != creds.MasterWS {
		effective.MasterWS = override
		effective.ScopedState = true
	}
	id, err := effective.stateID(embedded)
	if err != nil {
		return nil, err
	}
	root := &SnapshotStore{dataDir: s.dataDir, nodeID: creds.NodeID}
	store, err := root.bindState(id, !effective.ScopedState)
	if err == nil {
		*creds = effective
	}
	return store, err
}

func (root *SnapshotStore) bindState(id string, trustedLegacy bool) (*SnapshotStore, error) {
	separateDir := filepath.Join(root.dataDir, snapshotFileName+".nodes", id)
	path := filepath.Join(root.dataDir, stateOwnerFile)
	owner, err := readStateOwner(path)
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
	} else if errors.Is(err, errInvalidStateOwner) {
		// --- 已分开的节点继续使用自己的目录，禁止因归属损坏而新建空目录 ---
		if info, statErr := os.Lstat(separateDir); statErr != nil || !info.IsDir() {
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
	separate.nodeID = root.nodeID
	return separate, nil
}

func (s *SnapshotStore) claimState(path, id string) error {
	return createPrivateFile(path, func(f *os.File) error {
		_, err := f.WriteString(id)
		return err
	})
}

// --- 节点身份文件先独立写入并同步，再以硬链接发布，禁止覆盖并发写入的身份 ---
func createPrivateFile(path string, write func(*os.File) error) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	if err = errors.Join(write(f), f.Sync(), f.Close()); err == nil {
		err = os.Link(f.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return errors.Join(os.Remove(f.Name()), syncStateDir(dir))
}
