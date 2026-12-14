package client

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"w-ui/pkg/protocol"
)

// controlSession 只管理当前控制连接，独立于代理内核和离线计费循环。
type controlSession struct {
	ctx          context.Context
	cancel       context.CancelCauseFunc
	workers      sync.WaitGroup
	commandMu    sync.Mutex
	commands     map[string]context.CancelFunc
	writeMu      sync.Mutex
	write        func(context.Context, *protocol.Envelope) error
	incoming     protocol.MessageAssembler
	trafficParts bool
	liveSpeeds   bool
}

// --- 仅半包设置等待期限，避免连接静默时长期保留未完成的消息 ---
func (s *controlSession) readContext() (context.Context, context.CancelFunc) {
	if s.incoming.Pending() {
		return context.WithTimeout(s.ctx, 20*time.Second)
	}
	return s.ctx, func() {}
}

// --- 仅完整回执可以更新余额和清除队列，传输失败后由下次会话重放 ---
func (s *controlSession) receive(env *protocol.Envelope) *protocol.Envelope {
	if env.Type == protocol.MsgTrafficReportPart || env.Type == protocol.MsgTelemetryPart {
		s.cancel(errors.New("节点收到方向错误的消息分段"))
		return nil
	}
	frame, err := s.incoming.Accept(env)
	if err != nil {
		if env.Type == protocol.MsgConfigPart {
			sendConfigAck(env.ID, protocol.ConfigAckPayload{Error: err.Error()}, s.send)
		} else {
			s.cancel(err)
		}
		return nil
	}
	return frame
}

// --- 只在更新回执发送结束后通知主循环退出，执行文件路径不进入回执 ---
type agentRestart string

func (agentRestart) Error() string { return "节点更新已就绪" }

type commandResult struct {
	protocol.CmdResultPayload
	restartPath string
}

// --- 每条连接独立登记命令，旧连接的取消消息不能影响重连后的同名任务 ---
func (s *controlSession) handleCommand(env *protocol.Envelope, workers *sync.WaitGroup,
	exec func(context.Context, protocol.CmdExecPayload) commandResult, restart context.CancelCauseFunc) {
	if env.Type == protocol.MsgCmdCancel {
		s.commandMu.Lock()
		cancel := s.commands[env.ID]
		s.commandMu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}
	var cmd protocol.CmdExecPayload
	if err := json.Unmarshal(env.Payload, &cmd); err != nil || cmd.CmdID == "" || cmd.Action == "" ||
		(env.ID != "" && env.ID != cmd.CmdID) || cmd.TimeoutMS < 0 {
		return
	}
	s.commandMu.Lock()
	if s.commands[cmd.CmdID] != nil {
		s.commandMu.Unlock()
		return
	}
	if s.commands == nil {
		s.commands = make(map[string]context.CancelFunc)
	}
	ctx, cancel := context.WithTimeout(s.ctx, cmd.Timeout())
	s.commands[cmd.CmdID] = cancel
	s.commandMu.Unlock()

	workers.Go(func() {
		defer func() {
			cancel()
			s.commandMu.Lock()
			delete(s.commands, cmd.CmdID)
			s.commandMu.Unlock()
		}()
		if ctx.Err() != nil {
			return
		}
		res := exec(ctx, cmd)
		// --- 已完成文件替换的更新仍需重启，其他过期结果不再回传 ---
		if ctx.Err() == nil || res.restartPath != "" {
			res.deliver(s.send, restart)
		}
	})
}

func (res commandResult) deliver(send func(*protocol.Envelope) error, cancel context.CancelCauseFunc) {
	reply, err := protocol.NewEnvelope(protocol.MsgCmdResult, res.CmdID, res.CmdResultPayload)
	if err == nil {
		err = send(reply)
	}
	if err != nil {
		log.Printf("[agent] 维护命令回执发送失败: %v", err)
	}
	// --- 二进制文件已经替换。即使发送中途断线，也要由主循环完成收尾 ---
	if res.OK && res.restartPath != "" && cancel != nil {
		cancel(agentRestart(res.restartPath))
	}
}

func sendConfigAck(id string, ack protocol.ConfigAckPayload, send func(*protocol.Envelope) error) {
	reply, err := protocol.NewEnvelope(protocol.MsgConfigAck, id, ack)
	if err == nil {
		err = send(reply)
	}
	if err != nil {
		log.Printf("[agent] 配置回执发送失败: %v", err)
	}
}

func newControlSession(parent context.Context, write func(context.Context, *protocol.Envelope) error) *controlSession {
	ctx, cancel := context.WithCancelCause(parent)
	return &controlSession{ctx: ctx, cancel: cancel, write: write}
}

func (s *controlSession) stop() {
	s.cancel(nil)
	s.workers.Wait()
}

func (s *controlSession) send(env *protocol.Envelope) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := context.Cause(s.ctx); err != nil {
		return err
	}
	// --- 整批共用写锁，避免计费、遥测与命令回执交错 ---
	parts := s.trafficParts
	if env.Type == protocol.MsgTelemetryPush {
		parts = s.liveSpeeds
	}
	err := env.WriteFrames(parts, func(frame *protocol.Envelope) error {
		if err := context.Cause(s.ctx); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
		defer cancel()
		return s.write(ctx, frame)
	})
	if err != nil {
		if errors.Is(err, protocol.ErrTrafficTooLarge) {
			// 在首段发送前已停止，本次重放不跳过队首，也不反复重连。
			log.Printf("[agent] 暂停计费重放: %v", err)
			return err
		}
		// --- 唤醒等待中的读取和发送任务，保留第一次失败原因 ---
		s.cancel(err)
		return err
	}
	return nil
}

func replayBilling(ctx context.Context, store *SnapshotStore, ready <-chan struct{}, send func(*protocol.Envelope) error) {
	// --- 先合并离线期间的通知，再读队列。读盘期间的新通知留给下一轮 ---
	select {
	case <-ready:
	default:
	}
	var window replayWindow
	// --- 队首回执和读盘重试共用一个定时器，普通通知不推迟已有期限 ---
	retry := time.NewTimer(replayRetryDelay)
	retry.Stop()
	defer retry.Stop()
	for ctx.Err() == nil {
		previous := window.retryAt
		window.flushPendingTraffic(ctx, store, send)
		if window.retryAt.IsZero() {
			retry.Stop()
		} else if window.retryAt != previous {
			retry.Reset(time.Until(window.retryAt))
		}
		select {
		case <-ctx.Done():
			return
		case <-ready:
		case <-retry.C:
		}
	}
}

// --- 每条控制连接单独记录已发送的批次，不持有载荷，重连后从磁盘队首重新开始 ---
const (
	replayWindowSize = 4
	replayRetryDelay = 10 * time.Second
)

type replayWindow struct {
	sent    [replayWindowSize]trafficRecord
	retryAt time.Time
}

// --- 首次读盘可能尚无已发记录，回执超时也可能已经消耗了定时器事件 ---
func (w *replayWindow) retryRead() {
	now := time.Now()
	if !w.retryAt.After(now) {
		w.retryAt = now.Add(replayRetryDelay)
	}
}

func (w *replayWindow) flushPendingTraffic(ctx context.Context, store *SnapshotStore, send func(*protocol.Envelope) error) {
	if ctx.Err() != nil {
		return
	}
	batches, err := store.replayIndex()
	if err != nil {
		log.Printf("[agent] 读取待重放的计费队列失败: %v", err)
		w.retryRead()
		return
	}
	w.sendPending(ctx, store, batches, send)
}

// --- 发送与额度预判共用窗口。需要分段的大批次独占窗口，不能追加新批次 ---
func replayPrefix(batches []trafficRecord) (prefix []trafficRecord, canAppend bool) {
	batches = batches[:min(len(batches), replayWindowSize)]
	remaining := protocol.ControlMessageLimit
	for i, b := range batches {
		if i > 0 && b.size > remaining {
			return batches[:i], false
		}
		remaining -= b.size
	}
	return batches, len(batches) < replayWindowSize && remaining > 0
}

func (w *replayWindow) sendPending(ctx context.Context, store *SnapshotStore, batches []trafficRecord, send func(*protocol.Envelope) error) {
	// --- 回执可合并或乱序，按持久化顺序保留未确认记录，重连不继承旧窗口 ---
	batches, _ = replayPrefix(batches)
	var next [replayWindowSize]trafficRecord
	for i, b := range batches {
		if pos := trafficBatchIndex(w.sent[:], b.id); pos >= 0 {
			next[i] = w.sent[pos]
		}
	}
	if len(batches) == 0 {
		w.retryAt = time.Time{}
	} else if next[0].id != "" && w.sent[0].id != next[0].id {
		// --- 已发出的后续批次接替队首，从现在起重新等待回执 ---
		w.retryAt = time.Now().Add(replayRetryDelay)
	}
	w.sent = next
	for i, b := range batches {
		if ctx.Err() != nil {
			return
		}
		if sent := w.sent[i]; sent.id != "" {
			if sent.digest != b.digest {
				log.Print("[agent] 等待确认时计费批次内容发生变化，已暂停本次重放")
				return
			}
			// --- 短时间内的计费通知只补发新批次。无进展时只重试队首 ---
			if i != 0 || time.Now().Before(w.retryAt) {
				continue
			}
		}
		payload, err := store.replayPayload(b)
		if err != nil {
			// --- 不跳过失败批次，否则主控会把较早的序号判为重复 ---
			log.Printf("[agent] 读取待重放的计费批次失败: %v", err)
			w.retryRead()
			return
		}
		if payload == nil {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		env := &protocol.Envelope{Type: protocol.MsgTrafficReport, ID: b.id, Timestamp: time.Now().Unix(), Payload: payload}
		if err := send(env); err != nil {
			// --- 发送失败由连接层处理，不延续读盘重试 ---
			if i == 0 {
				w.retryAt = time.Time{}
			}
			return
		}
		w.sent[i] = b
		if i == 0 {
			w.retryAt = time.Now().Add(replayRetryDelay)
		}
	}
}

// pendingAfterSend 仅清理发送成功且未被新样本替换的记录，调用方持有 Runner.mu。
func pendingAfterSend(pending, sent []protocol.CarrierSample) []protocol.CarrierSample {
	if slices.Equal(pending, sent) {
		return nil
	}
	delivered := make(map[uint]protocol.CarrierSample, len(sent))
	for _, sample := range sent {
		delivered[sample.TargetID] = sample
	}
	return slices.DeleteFunc(pending, func(sample protocol.CarrierSample) bool {
		old, ok := delivered[sample.TargetID]
		return ok && old == sample
	})
}
