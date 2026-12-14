package protocol

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const (
	// ControlMessageLimit 限制单条控制消息，包含信封和 JSON 编码器的换行。
	ControlMessageLimit = 4 << 20
	// HeaderConfigParts 表示支持按顺序接收并校验分段配置。
	HeaderConfigParts = "X-W-UI-Config-Parts"
	// MsgConfigPart 只承载 config.sync 的一部分，不能单独应用。
	MsgConfigPart MessageType = "config.part"
	// HeaderTrafficParts 由两端在同一连接中协商双向计费分段能力。
	HeaderTrafficParts = "X-W-UI-Traffic-Parts"
	// MsgTrafficReportPart 承载同一计费批次的连续片段。
	MsgTrafficReportPart MessageType = "traffic.report.part"
	// MsgTrafficAckPart 承载完整计费回执的一部分。
	MsgTrafficAckPart MessageType = "traffic.ack.part"
	// MsgTelemetryPart 承载单次遥测的连续片段。
	MsgTelemetryPart MessageType = "telemetry.part"

	// --- 分段经 JSON 自动转为 Base64，给信封和元数据留出空间 ---
	messagePartBytes = 2 << 20
	maxMessageBytes  = 32 << 20
)

// ErrConfigTooLarge 表示当前连接无法传输完整配置，重新连接也无法解决。
var ErrConfigTooLarge = errors.New("配置过大，未下发")

// ErrTrafficTooLarge 表示本次无法完整传递计费数据，必须保留原批次。
var ErrTrafficTooLarge = errors.New("计费消息过大，保留待确认批次")

// ErrTelemetryTooLarge 表示当前连接无法完整传递一次遥测。
var ErrTelemetryTooLarge = errors.New("遥测消息过大")

type messagePart struct {
	Offset int    `json:"offset"`
	Total  int    `json:"total"`
	Digest []byte `json:"sha256"`
	Data   []byte `json:"data"`
}

// --- 只有完整消息可以分段，分段本身不能再次拆分 ---
func (kind MessageType) partType() MessageType {
	switch kind {
	case MsgConfigSync:
		return MsgConfigPart
	case MsgTrafficReport:
		return MsgTrafficReportPart
	case MsgTrafficAck:
		return MsgTrafficAckPart
	case MsgTelemetryPush:
		return MsgTelemetryPart
	}
	return ""
}

// --- NewEnvelope 已生成紧凑 JSON。常规短报文直接放行，接近上限时再用单字节占位符精确测量 ---
func (env Envelope) needsParts() bool {
	if env.Type.partType() == "" {
		return false
	}
	size := len(env.Payload)
	if size > ControlMessageLimit {
		return true
	}
	// 128 字节以内的 ID 即便全部按 \uXXXX 转义，外层信封头仍严格小于 1024 字节。
	if size <= ControlMessageLimit-1024 && len(env.ID) <= 128 {
		return false
	}
	env.Payload = json.RawMessage("0")
	header, err := json.Marshal(env)
	return err != nil || len(header)+size > ControlMessageLimit // 占位符与末尾换行等长
}

// CheckConfigSize 保留旧版配置发送前的检查接口。
func (env *Envelope) CheckConfigSize(parts bool) error {
	return env.CheckFrameSize(parts)
}

// CheckFrameSize 在写入首段前确认该连接能传输整个消息。
func (env *Envelope) CheckFrameSize(parts bool) error {
	if !env.needsParts() {
		return nil
	}
	return env.validateParts(parts)
}

func (env *Envelope) validateParts(parts bool) error {
	cause := ErrConfigTooLarge
	if env.Type == MsgTelemetryPush {
		cause = ErrTelemetryTooLarge
	} else if env.Type != MsgConfigSync {
		cause = ErrTrafficTooLarge
	}
	if !parts {
		return fmt.Errorf("%w，单条消息超过 4 MiB，请确认主控和 Agent 均支持分段", cause)
	}
	if len(env.Payload) > maxMessageBytes {
		return fmt.Errorf("%w，正文超过 %d MiB", cause, maxMessageBytes>>20)
	}
	if env.ID == "" || len(env.ID) > 128 {
		return fmt.Errorf("%w，分段缺少有效的消息标识", cause)
	}
	return nil
}

// WriteFrames 在调用方持有发送锁期间逐段编码，首次写入失败即停止。
func (env *Envelope) WriteFrames(parts bool, write func(*Envelope) error) error {
	if !env.needsParts() {
		return write(env)
	}
	if err := env.validateParts(parts); err != nil {
		return err
	}
	sum := sha256.Sum256(env.Payload)
	for offset := 0; offset < len(env.Payload); offset += messagePartBytes {
		part, err := NewEnvelope(env.Type.partType(), env.ID, messagePart{
			Offset: offset, Total: len(env.Payload), Digest: sum[:],
			Data: env.Payload[offset:min(offset+messagePartBytes, len(env.Payload))],
		})
		if err != nil {
			return err
		}
		if err := write(part); err != nil {
			return err
		}
	}
	return nil
}

// MessageAssembler 仅由当前会话的读取循环持有。中断、错序或校验失败后丢弃全部暂存内容。
type MessageAssembler struct {
	kind   MessageType
	id     string
	data   []byte
	digest [sha256.Size]byte
}

// Pending 表示会话正在等待下一段，读取循环应限制等待时间。
func (a *MessageAssembler) Pending() bool {
	return a.data != nil
}

// Accept 只在整条消息验证通过后交付。计费传输中断必须中止重放，防止后续序号抢先入账。
func (a *MessageAssembler) Accept(env *Envelope) (*Envelope, error) {
	var kind MessageType
	switch env.Type {
	case MsgConfigPart:
		kind = MsgConfigSync
	case MsgTrafficReportPart:
		kind = MsgTrafficReport
	case MsgTrafficAckPart:
		kind = MsgTrafficAck
	case MsgTelemetryPart:
		kind = MsgTelemetryPush
	}
	if a.Pending() && kind != a.kind {
		previous := a.kind
		*a = MessageAssembler{}
		if previous != MsgConfigSync || kind != "" {
			return nil, errors.New("分段消息被其他消息中断")
		}
	}
	if kind == "" {
		return env, nil
	}
	var p messagePart
	if err := json.Unmarshal(env.Payload, &p); err != nil || env.ID == "" || len(env.ID) > 128 ||
		p.Total <= messagePartBytes || p.Total > maxMessageBytes || len(p.Digest) != sha256.Size ||
		p.Offset != len(a.data) || p.Offset >= p.Total || len(p.Data) != min(messagePartBytes, p.Total-p.Offset) {
		*a = MessageAssembler{}
		return nil, errors.New("消息分段格式或顺序错误")
	}
	if p.Offset == 0 {
		a.kind = kind
		a.id = env.ID
		a.digest = [sha256.Size]byte(p.Digest)
		a.data = make([]byte, 0, p.Total)
	} else if a.id != env.ID || cap(a.data) != p.Total || !slices.Equal(a.digest[:], p.Digest) {
		*a = MessageAssembler{}
		return nil, errors.New("消息分段不属于同一次传输")
	}
	a.data = append(a.data, p.Data...)
	if len(a.data) < p.Total {
		return nil, nil
	}
	defer func() { *a = MessageAssembler{} }()
	if sha256.Sum256(a.data) != a.digest {
		return nil, errors.New("完整消息校验失败")
	}
	return &Envelope{Type: a.kind, ID: a.id, Timestamp: env.Timestamp, Payload: a.data}, nil
}

// ConfigAssembler 保留旧版仅接收配置时的类型名。
type ConfigAssembler = MessageAssembler
