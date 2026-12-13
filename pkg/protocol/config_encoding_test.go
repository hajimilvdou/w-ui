package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"
)

// --- 固定名单规模，单独测量编码，不包含磁盘写入时间 ---
func BenchmarkAgentConfigEncoding(b *testing.B) {
	ids := make([]uint, 8192)
	for i := range ids {
		ids[i] = uint(i + 1)
	}
	cfg := ConfigSyncPayload{}
	for i := range 128 {
		cfg.Inbounds = append(cfg.Inbounds, InboundRuntimeSpec{InboundID: uint(i + 1), UserIDs: ids})
	}
	b.Run("hash", func(b *testing.B) {
		for b.Loop() {
			if cfg.ProxyConfigHash() == "" {
				b.Fatal("摘要计算失败")
			}
		}
	})
	b.Run("snapshot", func(b *testing.B) {
		for b.Loop() {
			if err := cfg.WriteSnapshot(io.Discard); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestAgentConfigEncoding(t *testing.T) {
	ids := []uint{1, 2, 3}
	rule := &QuotaRule{Multiplier: 2}
	cfg := ConfigSyncPayload{Users: []UserPolicy{{UserID: 1, QuotaRule: rule}, {UserID: 2, QuotaRule: rule}}}
	for i, list := range [][]uint{ids, ids[:2], ids, {}, nil, ids[1:]} {
		cfg.Inbounds = append(cfg.Inbounds, InboundRuntimeSpec{InboundID: uint(i + 1), UserIDs: list})
	}
	want := cfg.ProxyConfigHash()
	if want == "" || (*ConfigSyncPayload)(nil).ProxyConfigHash() != "" {
		t.Fatal("空配置和有效摘要未区分")
	}
	old, err := json.Marshal(cfg.WithQuotaGroups())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cfg.WriteSnapshot(&out); err != nil || !bytes.Equal(bytes.TrimSpace(out.Bytes()), old) {
		t.Fatalf("离线名单或计费分组与旧格式不一致: %v", err)
	}
	for _, data := range [][]byte{old, out.Bytes()} {
		var restored ConfigSyncPayload
		if err := json.Unmarshal(data, &restored); err != nil || restored.ProxyConfigHash() != want {
			t.Fatalf("读盘后摘要变化: %v", err)
		}
	}
	cfg.Version++
	cfg.ReportSec++
	cfg.ProbeTargets = []ProbeTargetSpec{{TargetID: 1}}
	if cfg.ProxyConfigHash() != want {
		t.Fatal("仅采集配置变化时不应重载代理")
	}
	for _, change := range []func(*ConfigSyncPayload){
		func(c *ConfigSyncPayload) { c.Inbounds[3].UserIDs = nil },
		func(c *ConfigSyncPayload) { c.Inbounds[1].UserIDs = ids[1:] },
		func(c *ConfigSyncPayload) { c.Inbounds[2].UserIDs = []uint{1, 2} },
		func(c *ConfigSyncPayload) {
			c.Inbounds[0].UserIDs, c.Inbounds[1].UserIDs = c.Inbounds[1].UserIDs, c.Inbounds[0].UserIDs
		},
		func(c *ConfigSyncPayload) { c.Inbounds[1].ListenPort++ },
		func(c *ConfigSyncPayload) { c.Users[0].QuotaBilledBytes++ },
		func(c *ConfigSyncPayload) { c.BlockedUsers = []string{"member"} },
		func(c *ConfigSyncPayload) { c.MonitorOnly = true },
		func(c *ConfigSyncPayload) { c.ChainOutbounds = []ChainOutboundSpec{{RouteID: 1}} },
	} {
		next := cfg
		next.Inbounds = slices.Clone(cfg.Inbounds)
		next.Users = slices.Clone(cfg.Users)
		change(&next)
		if got := next.ProxyConfigHash(); got == "" || got == want {
			t.Fatal("代理配置变化未反映在摘要中")
		}
	}
	if err := cfg.WriteSnapshot(failedSnapshotWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("写入失败未上报: %v", err)
	}
	cfg.Inbounds[0].SettingsJSON = json.RawMessage("{")
	if cfg.ProxyConfigHash() != "" || cfg.WriteSnapshot(io.Discard) == nil {
		t.Fatal("损坏的原始设置不应命中缓存或落盘")
	}
}

type failedSnapshotWriter struct{}

func (failedSnapshotWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
