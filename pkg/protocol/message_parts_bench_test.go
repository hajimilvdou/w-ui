package protocol

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestOfflineEnvelopeNeedsPartsBoundary(t *testing.T) {
	small := Envelope{Type: MsgTelemetryPush, ID: "id-1", Timestamp: 1700000000, Payload: json.RawMessage(`{"node_id":1}`)}
	if small.needsParts() {
		t.Fatal("小遥测报文不应触发分段")
	}

	// 临界边界：接近 ControlMessageLimit 时仍精确测量，确保不放过超限帧。
	exactPayload := bytes.Repeat([]byte("a"), ControlMessageLimit-200)
	exactPayload[0] = '"'
	exactPayload[len(exactPayload)-1] = '"'
	near := Envelope{Type: MsgConfigSync, ID: strings.Repeat("x", 128), Timestamp: 1700000000, Payload: exactPayload}
	envCheck := near
	envCheck.Payload = json.RawMessage("0")
	hdr, err := json.Marshal(envCheck)
	if err != nil {
		t.Fatal(err)
	}
	want := len(hdr)+len(exactPayload) > ControlMessageLimit
	if got := near.needsParts(); got != want {
		t.Fatalf("near boundary needsParts=%v, want %v (hdr=%d payload=%d)", got, want, len(hdr), len(exactPayload))
	}

	// 超长 ID 即使 Payload 略小于阈值也走精确路径。
	longID := Envelope{Type: MsgConfigSync, ID: strings.Repeat("z", 1200), Timestamp: 1700000000, Payload: bytes.Repeat([]byte("1"), ControlMessageLimit-1100)}
	if !longID.needsParts() {
		t.Fatal("超长 ID 导致总长超限时必须判定需要分段")
	}
}

func BenchmarkOfflineEnvelopeNeedsParts(b *testing.B) {
	env := Envelope{
		Type:      MsgTelemetryPush,
		ID:        "telemetry-frame-001",
		Timestamp: 1700000000,
		Payload:   json.RawMessage(`{"node_id":1,"cpu_percent":12.3,"mem_used":1024000,"net_up_bps":50000,"net_down_bps":120000}`),
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if env.needsParts() {
			b.Fatal("unexpected")
		}
	}
}
