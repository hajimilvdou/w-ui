package client

import (
	"context"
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
	for ctx.Err() == nil {
		flushPendingTraffic(ctx, store, send)
		select {
		case <-ctx.Done():
			return
		case <-ready:
		}
	}
}

func flushPendingTraffic(ctx context.Context, store *SnapshotStore, send func(*protocol.Envelope) error) {
	if ctx.Err() != nil {
		return
	}
	batches, err := store.replayIndex()
	if err != nil {
		log.Printf("[agent] 读取待重放的计费队列失败: %v", err)
		return
	}
	for _, b := range batches {
		if ctx.Err() != nil {
			return
		}
		payload, err := store.replayPayload(b)
		if err != nil {
			// --- 不跳过失败批次，否则主控会把较早的序号判为重复 ---
			log.Printf("[agent] 读取待重放的计费批次失败: %v", err)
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
			return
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
