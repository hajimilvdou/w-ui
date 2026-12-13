package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

// --- 使用与控制连接相同的 JSON 编码器，连同末尾换行一起计量 ---
func TestConfigPartsBoundary(t *testing.T) {
	env := &Envelope{Type: MsgConfigSync, ID: "offline", Timestamp: 1, Payload: json.RawMessage(`""`)}
	var wire bytes.Buffer
	encode := func(frame *Envelope) int {
		t.Helper()
		wire.Reset()
		if err := json.NewEncoder(&wire).Encode(frame); err != nil {
			t.Fatal(err)
		}
		return wire.Len()
	}
	padding := ControlMessageLimit - encode(env)
	for _, extra := range []int{0, 1} {
		raw := bytes.Repeat([]byte{'a'}, padding+extra+2)
		raw[0], raw[len(raw)-1] = '"', '"'
		env.Payload = raw
		if encode(env) != ControlMessageLimit+extra {
			t.Fatal("边界消息长度错误")
		}
		count := 0
		err := env.WriteFrames(false, func(frame *Envelope) error {
			count++
			if frame != env {
				t.Fatal("小配置不应分段")
			}
			return nil
		})
		if extra == 0 && (err != nil || count != 1) || extra == 1 && (!errors.Is(err, ErrConfigTooLarge) || count != 0) {
			t.Fatalf("旧节点边界判断错误 %d %v", count, err)
		}
	}
	var parts []*Envelope
	err := env.WriteFrames(true, func(part *Envelope) error {
		if part.Type != MsgConfigPart || encode(part) > ControlMessageLimit {
			t.Fatal("配置分段超过读取限制")
		}
		var received Envelope
		if err := json.Unmarshal(wire.Bytes(), &received); err != nil {
			return err
		}
		parts = append(parts, &received)
		return nil
	})
	if err != nil || len(parts) != 2 {
		t.Fatalf("分段异常 %v", err)
	}
	var receiver ConfigAssembler
	accept := func(part *Envelope, wantError bool) *Envelope {
		t.Helper()
		got, err := receiver.Accept(part)
		if (err != nil) != wantError || wantError && (got != nil || receiver.data != nil) {
			t.Fatalf("分段处理异常 %v", err)
		}
		return got
	}
	first := func() {
		t.Helper()
		if accept(parts[0], false) != nil {
			t.Fatal("配置尚未完整就被交付")
		}
	}
	accept(parts[1], true)
	first()
	accept(parts[0], true)
	first()
	wrong := *parts[1]
	wrong.ID = "different"
	accept(&wrong, true)
	first()
	var corrupt messagePart
	if err := json.Unmarshal(parts[1].Payload, &corrupt); err != nil {
		t.Fatal(err)
	}
	corrupt.Data[0] ^= 1
	damaged, err := NewEnvelope(MsgConfigPart, env.ID, corrupt)
	if err != nil {
		t.Fatal(err)
	}
	accept(damaged, true)
	first()
	other := &Envelope{Type: MsgWatchLive}
	if accept(other, false) != other || receiver.data != nil {
		t.Fatal("普通消息未中止残留配置")
	}
	first()
	got := accept(parts[1], false)
	if got == nil || got.Type != MsgConfigSync || got.ID != env.ID || !bytes.Equal(got.Payload, env.Payload) || receiver.data != nil {
		t.Fatal("完整配置未按原标识还原")
	}
}

func TestConfigPartsBoundedWrite(t *testing.T) {
	env := &Envelope{Type: MsgConfigSync, ID: "offline", Payload: make([]byte, maxMessageBytes+1)}
	calls := 0
	failure := errors.New("模拟写入中断")
	write := func(*Envelope) error {
		calls++
		return failure
	}
	if err := env.WriteFrames(true, write); !errors.Is(err, ErrConfigTooLarge) || calls != 0 {
		t.Fatal("超出总上限仍尝试写入")
	}
	env.Payload = env.Payload[:maxMessageBytes]
	if err := env.WriteFrames(true, write); !errors.Is(err, failure) || calls != 1 {
		t.Fatal("首段失败后未立即停止")
	}
	var assembler ConfigAssembler
	for _, total := range []int{-1, 0, maxMessageBytes + 1} {
		bad, err := NewEnvelope(MsgConfigPart, env.ID, messagePart{Total: total, Digest: make([]byte, 32), Data: env.Payload[:messagePartBytes]})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := assembler.Accept(bad); err == nil || got != nil || assembler.data != nil {
			t.Fatal("分段长度错误时仍保留数据")
		}
	}
}
