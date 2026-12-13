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

	// --- 分段经 JSON 自动转为 Base64，给信封和元数据留出空间 ---
	configPartBytes = 2 << 20
	maxConfigBytes  = 32 << 20
)

// ErrConfigTooLarge 表示当前连接无法传输完整配置，重新连接也无法解决。
var ErrConfigTooLarge = errors.New("配置过大，未下发")

type configPart struct {
	Offset int    `json:"offset"`
	Total  int    `json:"total"`
	Digest []byte `json:"sha256"`
	Data   []byte `json:"data"`
}

// --- NewEnvelope 已生成紧凑 JSON。用单字节占位符计算外层开销，避免再次复制配置 ---
func (env Envelope) needsParts() bool {
	if env.Type != MsgConfigSync {
		return false
	}
	size := len(env.Payload)
	if size > ControlMessageLimit {
		return true
	}
	env.Payload = json.RawMessage("0")
	header, err := json.Marshal(env)
	return err != nil || len(header)+size > ControlMessageLimit // 占位符与末尾换行等长
}

// CheckConfigSize 在写入首段前确认该连接能传输整个配置。
func (env *Envelope) CheckConfigSize(parts bool) error {
	if !env.needsParts() {
		return nil
	}
	return env.validateParts(parts)
}

func (env *Envelope) validateParts(parts bool) error {
	if !parts {
		return fmt.Errorf("%w，单条消息超过 4 MiB，请升级 Agent 或缩减配置", ErrConfigTooLarge)
	}
	if len(env.Payload) > maxConfigBytes {
		return fmt.Errorf("%w，配置正文超过 %d MiB，请缩减配置", ErrConfigTooLarge, maxConfigBytes>>20)
	}
	if env.ID == "" || len(env.ID) > 128 {
		return errors.New("分段配置缺少有效的消息标识")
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
	for offset := 0; offset < len(env.Payload); offset += configPartBytes {
		part, err := NewEnvelope(MsgConfigPart, env.ID, configPart{
			Offset: offset, Total: len(env.Payload), Digest: sum[:],
			Data: env.Payload[offset:min(offset+configPartBytes, len(env.Payload))],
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

// ConfigAssembler 仅由当前会话的读取循环持有。中断、错序或校验失败后丢弃全部暂存内容。
type ConfigAssembler struct {
	id     string
	data   []byte
	digest [sha256.Size]byte
}

// Pending 表示会话正在等待下一段，读取循环应限制等待时间。
func (a *ConfigAssembler) Pending() bool {
	return a.data != nil
}

// Accept 只在收到完整配置时还原原始消息，普通消息直接透传。
func (a *ConfigAssembler) Accept(env *Envelope) (*Envelope, error) {
	if env.Type != MsgConfigPart {
		*a = ConfigAssembler{}
		return env, nil
	}
	var p configPart
	if err := json.Unmarshal(env.Payload, &p); err != nil || env.ID == "" || len(env.ID) > 128 ||
		p.Total <= configPartBytes || p.Total > maxConfigBytes || len(p.Digest) != sha256.Size ||
		p.Offset != len(a.data) || p.Offset >= p.Total || len(p.Data) != min(configPartBytes, p.Total-p.Offset) {
		*a = ConfigAssembler{}
		return nil, errors.New("配置分段格式或顺序错误")
	}
	if p.Offset == 0 {
		a.id = env.ID
		a.digest = [sha256.Size]byte(p.Digest)
		a.data = make([]byte, 0, p.Total)
	} else if a.id != env.ID || cap(a.data) != p.Total || !slices.Equal(a.digest[:], p.Digest) {
		*a = ConfigAssembler{}
		return nil, errors.New("配置分段不属于同一次同步")
	}
	a.data = append(a.data, p.Data...)
	if len(a.data) < p.Total {
		return nil, nil
	}
	defer func() { *a = ConfigAssembler{} }()
	if sha256.Sum256(a.data) != a.digest {
		return nil, errors.New("完整配置校验失败")
	}
	return &Envelope{Type: MsgConfigSync, ID: a.id, Timestamp: env.Timestamp, Payload: a.data}, nil
}
