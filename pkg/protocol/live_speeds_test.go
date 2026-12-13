package protocol

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"slices"
	"testing"
)

func liveSample(count int) TelemetryPushPayload {
	tp := TelemetryPushPayload{NodeID: 1, OnlineUsers: count, ActiveConns: 2 * count,
		UserSpeeds: make([]UserLiveSpeed, count), Carriers: []CarrierSample{{TargetID: 7, RTTMs: 9}}}
	for i := range tp.UserSpeeds {
		tp.UserSpeeds[i] = UserLiveSpeed{UserID: uint(count - i), UpBps: 123456, DownBps: 7890123, ActiveConns: 2, OnlineIPs: 1}
	}
	return tp
}

func TestLiveSpeedsFormats(t *testing.T) {
	tp := liveSample(3)
	tp.UserSpeeds[1] = UserLiveSpeed{UserID: math.MaxUint, UpBps: math.MaxInt64, DownBps: math.MaxInt64, ActiveConns: math.MaxInt, OnlineIPs: math.MaxInt}
	for _, compact := range []bool{false, true} {
		env, omitted, err := tp.LiveEnvelope(compact)
		if err != nil || omitted {
			t.Fatalf("编码失败 %v", err)
		}
		var got TelemetryPushPayload
		if err := json.Unmarshal(env.Payload, &got); err != nil || (got.PackedSpeeds != nil) != compact {
			t.Fatalf("格式错误 %v", err)
		}
		index, order, err := got.TakeLiveSpeeds()
		if err != nil || len(index) != 3 || len(order) != 3 || got.UserSpeeds != nil || got.PackedSpeeds != nil {
			t.Fatalf("明细索引错误或传输缓存未释放 %v", err)
		}
		for i, row := range tp.UserSpeeds {
			if row.UserID != order[i] || index[row.UserID] != row {
				t.Fatal("明细还原改变了数值或顺序")
			}
		}
	}
}

func TestLiveSpeedsSizeAndFallback(t *testing.T) {
	tp := liveSample(60000)
	size := func(env *Envelope) int {
		t.Helper()
		data, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		return len(data) + 1
	}
	original, err := NewEnvelope(MsgTelemetryPush, "", tp)
	if err != nil {
		t.Fatal(err)
	}
	compact, omitted, err := tp.LiveEnvelope(true)
	if err != nil || omitted {
		t.Fatalf("紧凑格式遗漏用户明细 %v", err)
	}
	before, after := size(original), size(compact)
	t.Logf("60000 用户的普通消息 %d 字节，紧凑消息 %d 字节", before, after)
	if before <= ControlMessageLimit || after >= ControlMessageLimit || after > before/3 {
		t.Fatal("未覆盖超限消息压缩")
	}
	old, omitted, err := tp.LiveEnvelope(false)
	if err != nil || !omitted || size(old) > ControlMessageLimit {
		t.Fatalf("旧版超限回退异常 %v", err)
	}
	var summary TelemetryPushPayload
	if err := json.Unmarshal(old.Payload, &summary); err != nil || summary.OnlineUsers != tp.OnlineUsers || summary.ActiveConns != tp.ActiveConns ||
		!slices.Equal(summary.Carriers, tp.Carriers) || summary.UserSpeeds != nil || summary.PackedSpeeds != nil {
		t.Fatal("回退后应保留节点总量和测点，不发送部分用户")
	}
}

func TestLiveSpeedsRejectInvalid(t *testing.T) {
	valid := liveSample(1)
	data, err := packSpeeds(valid.UserSpeeds)
	if err != nil {
		t.Fatal(err)
	}
	overflow := binary.AppendUvarint([]byte{1, 1}, math.MaxUint64)
	overflow = append(overflow, 0, 0, 0)
	for _, raw := range [][]byte{{}, {1}, {1, 1, 1, 1, 1, 128}, binary.AppendUvarint(nil, maxLiveRows+1),
		data[:len(data)-1], append(slices.Clone(data), 0), overflow} {
		tp := TelemetryPushPayload{PackedSpeeds: raw}
		if index, order, err := tp.TakeLiveSpeeds(); err == nil || index != nil || order != nil {
			t.Fatal("无效明细产生了部分数据")
		}
	}
	valid.PackedSpeeds = data
	if _, _, err := valid.TakeLiveSpeeds(); err == nil {
		t.Fatal("同时提供两种格式应被拒绝")
	}
}

// --- 对比同一份数据的编码、解码及建立索引，不包含网络等待 ---
func BenchmarkLiveSpeeds(b *testing.B) {
	tp := liveSample(30000)
	for _, compact := range []bool{false, true} {
		name := "json"
		if compact {
			name = "packed"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				env, omitted, err := tp.LiveEnvelope(compact)
				if err != nil || omitted {
					b.Fatal("编码失败")
				}
				var decoded TelemetryPushPayload
				if err := json.Unmarshal(env.Payload, &decoded); err != nil {
					b.Fatal(err)
				}
				index, _, err := decoded.TakeLiveSpeeds()
				if err != nil || len(index) != len(tp.UserSpeeds) {
					b.Fatal("明细不完整")
				}
			}
		})
	}
}
