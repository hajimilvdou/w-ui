package hub

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"

	"w-ui/pkg/protocol"
)

// --- 每条连接只跟踪最近一次完整配置。重试时重新读库，不缓存消息正文 ---
type configDelivery struct {
	latestConfigID string
	version        int64
	waiting        bool
	checkAt        time.Time
	retried        bool
	retryQueued    bool
}

func (h *Hub) recordConfigAck(ac *agentConn, id string, ack protocol.ConfigAckPayload) error {
	h.mu.Lock()
	if h.agents[ac.nodeID] != ac {
		h.mu.Unlock()
		return errAgentRetired
	}
	// --- 分段解码失败可能没有版本，成功回执必须同时匹配消息编号和版本 ---
	if !ac.waiting || id == "" || id != ac.latestConfigID || (ack.Version != ac.version && (ack.OK || ack.Version != 0)) {
		h.mu.Unlock()
		return nil
	}
	ac.waiting = false
	ac.deltaRepairID = ""
	message := ""
	if ack.OK || ac.retried {
		ac.checkAt = time.Time{}
		ac.retryQueued = false
	}
	if !ack.OK {
		message = strings.TrimSpace(ack.Error)
		if message == "" {
			message = "节点未能应用配置"
		}
	}
	if st := h.liveStates[ac.nodeID]; st != nil {
		st.LastConfigError = message
		if ack.OK {
			st.AppliedConfigVersion = ack.Version
		}
	}
	h.mu.Unlock()
	if !ack.OK {
		log.Printf("[hub] 节点 %d 应用配置 v%d 失败: %s", ac.nodeID, ack.Version, message)
	}
	return nil
}

// --- 复用连接心跳。每次正常下发最多补发一次，超时后仍接受对应的迟到回执 ---
func (h *Hub) dueConfigRetry(ac *agentConn, now time.Time) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.agents[ac.nodeID] != ac || ac.checkAt.IsZero() || now.Before(ac.checkAt) {
		return ""
	}
	if ac.waiting {
		if st := h.liveStates[ac.nodeID]; st != nil {
			st.LastConfigError = "等待节点配置回执超时"
		}
	}
	ac.checkAt = time.Time{}
	if ac.retried {
		return ""
	}
	ac.retryQueued = true
	return ac.latestConfigID
}

func (h *Hub) retryPendingConfig(ctx context.Context, ac *agentConn) {
	previous := h.dueConfigRetry(ac, time.Now())
	if previous == "" {
		return
	}
	sendCtx, cancel := context.WithTimeout(ctx, h.agentPushTimeout())
	defer cancel()
	if err := h.pushConfigWithID(sendCtx, ac, uuid.NewString(), previous); err != nil &&
		ctx.Err() == nil && !errors.Is(err, errAgentRetired) {
		// --- 等待发送锁超时不会生成新编号，保留旧回执的确认资格 ---
		h.mu.Lock()
		if h.agents[ac.nodeID] == ac && !ac.superseded(previous) {
			ac.retryQueued = false
			if st := h.liveStates[ac.nodeID]; st != nil {
				st.LastConfigError = "配置补发未能进入发送通道"
			}
		}
		h.mu.Unlock()
		log.Printf("[hub] 节点 %d 配置补发失败: %v", ac.nodeID, err)
	}
}

func (h *Hub) pushConfigWithID(ctx context.Context, ac *agentConn, id, retryOf string) error {
	if ac == nil {
		return nil // 离线节点重连时自动同步。
	}
	return ac.sendBuilt(ctx, func(sendCtx context.Context) (*protocol.Envelope, error) {
		return buildForCurrentAgent(h, ac, func() (*protocol.Envelope, error) {
			return h.buildConfigFrame(sendCtx, ac, id, retryOf)
		})
	})
}

// --- 等待发送锁或读取数据库期间，成功回执或新推送均可取消补发 ---
func (d configDelivery) superseded(retryOf string) bool {
	return retryOf != "" && (d.latestConfigID != retryOf || !d.retryQueued)
}

func (h *Hub) buildConfigFrame(ctx context.Context, ac *agentConn, id, retryOf string) (*protocol.Envelope, error) {
	if retryOf != "" {
		h.mu.RLock()
		skip := ac.superseded(retryOf)
		h.mu.RUnlock()
		if skip {
			return nil, nil
		}
	}
	cfg, err := BuildNodeConfig(ctx, h.store, ac.nodeID)
	return h.prepareConfigFrame(ac, id, cfg, err, retryOf)
}

// --- 配置构建、编码或校验失败也要替换旧编号，旧回执不能再清除当前错误 ---
func (h *Hub) prepareConfigFrame(ac *agentConn, id string, cfg *protocol.ConfigSyncPayload, buildErr error, retryOf string) (*protocol.Envelope, error) {
	var frame *protocol.Envelope
	state := configDelivery{latestConfigID: id, retried: retryOf != ""}
	message := "生成节点配置失败"
	err := buildErr
	if err == nil {
		state.version = cfg.Version
		err = cfg.ValidateListenerPorts()
		if err != nil {
			message = err.Error()
		}
	}
	if err == nil {
		frame, err = protocol.NewEnvelope(protocol.MsgConfigSync, id, cfg.ForAgent(ac.quotaGroups, ac.inboundGroups))
	}
	if err == nil {
		err = frame.CheckConfigSize(ac.configParts)
		if err != nil {
			message = err.Error()
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.agents[ac.nodeID] != ac {
		return nil, errAgentRetired
	}
	if ac.superseded(retryOf) {
		return nil, nil
	}
	state.waiting = err == nil
	// --- 端口冲突和消息超限需要修改配置或升级节点，原样补发无法恢复 ---
	if state.waiting || (buildErr != nil && !state.retried) {
		state.checkAt = time.Now().Add(h.agentPushTimeout())
	}
	ac.configDelivery = state
	if err != nil {
		if st := h.liveStates[ac.nodeID]; st != nil {
			st.LastConfigError = message
		}
		return nil, err
	}
	return frame, nil
}
