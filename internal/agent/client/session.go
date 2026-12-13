package client

import (
	"context"
	"log"
	"slices"
	"sync"
	"time"

	"w-ui/pkg/protocol"
)

// controlSession 只管理当前控制连接，独立于代理内核和离线计费循环。
type controlSession struct {
	ctx     context.Context
	cancel  context.CancelCauseFunc
	workers sync.WaitGroup
	writeMu sync.Mutex
	write   func(context.Context, *protocol.Envelope) error
	config  protocol.ConfigAssembler
}

// --- 仅半包设置等待期限，避免连接静默时长期保留未完成的配置 ---
func (s *controlSession) readContext() (context.Context, context.CancelFunc) {
	if s.config.Pending() {
		return context.WithTimeout(s.ctx, 20*time.Second)
	}
	return s.ctx, func() {}
}

// --- 只向配置应用流程交付完整消息，分段传输只产生一次最终回执 ---
func (s *controlSession) receive(env *protocol.Envelope) *protocol.Envelope {
	frame, err := s.config.Accept(env)
	if err != nil {
		sendConfigAck(env.ID, protocol.ConfigAckPayload{Error: err.Error()}, s.send)
		return nil
	}
	return frame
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
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	if err := s.write(ctx, env); err != nil {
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
	batches, err := store.PendingTrafficBatches()
	if err != nil {
		log.Printf("[agent] 读取待重放的计费队列失败: %v", err)
		return
	}
	for _, b := range batches {
		if ctx.Err() != nil {
			return
		}
		env, err := protocol.NewEnvelope(protocol.MsgTrafficReport, b.BatchID, b)
		if err != nil {
			// --- 不跳过失败批次，否则主控会把较早的序号判为重复 ---
			log.Printf("[agent] 编码待重放的计费批次失败: %v", err)
			return
		}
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
