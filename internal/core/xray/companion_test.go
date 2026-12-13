package xray

import (
	"context"
	"slices"
	"testing"

	xprotocol "github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/features/inbound"
	"github.com/xtls/xray-core/proxy"

	"w-ui/pkg/protocol"
)

// --- 只记录用户变更实际到达的处理器，不创建端口或启动实例 ---
type offlineCompanionManager struct {
	inbound.Manager
	calls []string
}

func (*offlineCompanionManager) Type() any { return inbound.ManagerType() }

func (m *offlineCompanionManager) GetHandler(_ context.Context, tag string) (inbound.Handler, error) {
	return &offlineCompanionHandler{manager: m, tag: tag}, nil
}

type offlineCompanionHandler struct {
	inbound.Handler
	proxy.Inbound
	proxy.UserManager
	manager *offlineCompanionManager
	tag     string
}

func (h *offlineCompanionHandler) GetInbound() proxy.Inbound { return h }

func (h *offlineCompanionHandler) AddUser(context.Context, *xprotocol.MemoryUser) error {
	h.manager.calls = append(h.manager.calls, "+"+h.tag)
	return nil
}

func (h *offlineCompanionHandler) RemoveUser(context.Context, string) error {
	h.manager.calls = append(h.manager.calls, "-"+h.tag)
	return nil
}

func TestOfflineCompanionMembership(t *testing.T) {
	base := protocol.InboundRuntimeSpec{Tag: "entry", InboundID: 1, Protocol: "ss", ListenPort: 15001, EntryIPMode: protocol.IPModeV4Only,
		SettingsJSON: []byte(`{"network":"tcp","method":"aes-128-gcm","tcpBrutal":{"enabled":true}}`), UserIDs: []uint{}}
	// --- 第二个独立入站自带后缀，只有它会生成真正的 UDP 伴随入站 ---
	other := base
	other.Tag, other.InboundID, other.ListenPort = "entry__udp", 2, 15002
	other.SettingsJSON = []byte(`{"network":"tcp,udp","method":"aes-128-gcm","tcpBrutal":{"enabled":true}}`)
	user := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true}
	cfg := &protocol.ConfigSyncPayload{Inbounds: []protocol.InboundRuntimeSpec{base, other}, Users: []protocol.UserPolicy{user}}
	_, plan, err := prepareBrutalInbounds(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := offlineQuotaEngine(cfg)
	e.recordInboundsLocked(cfg, plan.companionTags)
	m := new(offlineCompanionManager)
	if err := e.instance.AddFeature(m); err != nil {
		t.Fatal(err)
	}
	check := func(want ...string) {
		t.Helper()
		if !slices.Equal(m.calls, want) {
			t.Fatalf("实际变更 %v，期望 %v", m.calls, want)
		}
		m.calls = nil
	}
	if err := e.AddUser([]string{base.Tag}, user); err != nil {
		t.Fatal(err)
	}
	check("+entry")
	if err := e.AddUser([]string{other.Tag}, user); err != nil {
		t.Fatal(err)
	}
	check("+entry__udp", "+entry__udp__udp")

	next := cloneProxyConfig(cfg)
	next.Inbounds[1].UserIDs = []uint{user.UserID}
	if hot, err := e.ApplyConfigHot(t.Context(), next); err != nil || !hot {
		t.Fatalf("完整配置未能热更新: %v", err)
	}
	check("-entry")
	if err := e.RemoveUserByUUID([]string{other.Tag}, user.UserID, user.UUID); err != nil {
		t.Fatal(err)
	}
	check("-entry__udp", "-entry__udp__udp")

	// --- 关闭接管后，之前生成的关联也要一并清空 ---
	_, plain, err := e.brutalMgr.PrepareInbounds(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.recordInboundsLocked(cfg, plain.companionTags)
	for _, spec := range cfg.Inbounds {
		if tags := e.targetHandlerTagsLocked(spec.Tag); !slices.Equal(tags, []string{spec.Tag}) {
			t.Fatalf("关闭接管后 %q 仍关联了其他入站: %v", spec.Tag, tags)
		}
	}
}
