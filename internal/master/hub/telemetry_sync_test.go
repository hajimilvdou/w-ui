package hub

import (
	"errors"
	"path/filepath"
	"testing"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

func telemetryTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SetSetting(t.Context(), store.SettingProbeEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestTelemetryReconnectDropsOldCounters(t *testing.T) {
	h := NewHub(telemetryTestStore(t))
	old := &agentConn{nodeID: 1, done: make(chan struct{})}
	h.agents[1] = old
	h.liveStates[1] = &NodeLiveState{
		Online:        true,
		LastTelemetry: protocol.TelemetryPushPayload{OnlineUsers: 7, NetUpBps: 100, ActiveConns: 11},
		UserSpeeds:    map[uint]protocol.UserLiveSpeed{1: {UpBps: 100}},
		SpeedHistory:  []LiveSpeedPoint{{UpBps: 100}},
	}
	h.registerAgent(t.Context(), &agentConn{nodeID: 1}, store.Node{ID: 1})
	h.recordTelemetry(t.Context(), old, protocol.TelemetryPushPayload{NodeID: 1, OnlineUsers: 5})
	st := h.liveStates[1]
	if !st.Online || len(st.SpeedHistory) != 1 || len(st.UserSpeeds) != 0 ||
		st.LastTelemetry.OnlineUsers != 0 || st.LastTelemetry.NetUpBps != 0 || st.LastTelemetry.ActiveConns != 0 {
		t.Fatal("重连应保留历史曲线，清空上次连接的实时统计")
	}
}

func TestTelemetryRetryOnceAndPreserveManualSettings(t *testing.T) {
	st := telemetryTestStore(t)
	ctx := t.Context()
	node := store.Node{Name: "test", RegionCode: "AUTO", PublicIPv6: "2001:db8::9"}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHub(st)
	ac := &agentConn{nodeID: node.ID}
	h.agents[node.ID] = ac
	send := func(data protocol.TelemetryPushPayload) {
		t.Helper()
		frame, err := protocol.NewEnvelope(protocol.MsgTelemetryPush, "", data)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.handleCurrentAgentFrame(ctx, ac, frame); err != nil {
			t.Fatal(err)
		}
	}
	// --- 首帧写盘失败，之后 Agent 不再重发地址和地区 ---
	failing, writes := true, 0
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:telemetry_failure", func(tx *gorm.DB) {
		writes++
		if failing {
			tx.AddError(errors.New("temporary failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	send(protocol.TelemetryPushPayload{OS: "TestOS", Arch: "amd64", CountryCode: "ca", PublicIPv6: "2001:db8::8"})
	failing = false
	writes = 0
	send(protocol.TelemetryPushPayload{})
	send(protocol.TelemetryPushPayload{})
	var got store.Node
	if err := st.ReadDB().First(&got, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if writes != 1 || got.OSInfo != "TestOS" || got.Arch != "amd64" || got.RegionCode != "CA" || got.PublicIPv6 != node.PublicIPv6 {
		t.Errorf("补写失败或覆盖手工设置: 写入次数=%d，系统=%q，架构=%q，地区=%q", writes, got.OSInfo, got.Arch, got.RegionCode)
	}
	send(protocol.TelemetryPushPayload{Arch: "arm64"})
	if err := st.ReadDB().First(&got, node.ID).Error; err != nil || got.Arch != "arm64" {
		t.Fatalf("同一连接的架构变更未同步: %q, %v", got.Arch, err)
	}
	if err := st.DB().Model(&node).Updates(map[string]any{"public_ipv6": "::1", "has_ipv6": false}).Error; err != nil {
		t.Fatal(err)
	}
	send(protocol.TelemetryPushPayload{PublicIPv6: "2001:db8::7", CountryCode: "DE"})
	if err := st.ReadDB().First(&got, node.ID).Error; err != nil || got.PublicIPv6 != "2001:db8::7" || !got.HasIPv6 || got.RegionCode != "CA" {
		t.Fatalf("未按当前占位值补全地址和协议栈，或覆盖了已有地区: %v", err)
	}
}
