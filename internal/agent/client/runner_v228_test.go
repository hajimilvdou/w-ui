package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"w-ui/internal/agent/firewall"
	"w-ui/pkg/protocol"
)

func TestApplyUserDeltaToConfigTagScopedRemoveAndBlock(t *testing.T) {
	u1 := protocol.UserPolicy{UserID: 1, Username: "alice", UUID: "uuid-1", Enabled: true}
	u2 := protocol.UserPolicy{UserID: 2, Username: "bob", UUID: "uuid-2", Enabled: true}
	cfg := &protocol.ConfigSyncPayload{
		Version: 1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{Tag: "inb-a", UserIDs: []uint{1, 2}},
			{Tag: "inb-b", UserIDs: []uint{1, 2}},
		},
		Users:        []protocol.UserPolicy{u1, u2},
		BlockedUsers: []string{},
	}

	// Tag-scoped remove must keep user in snap.Users and on inb-b.
	applyUserDeltaToConfig(cfg, protocol.UserDeltaPayload{
		Action:      protocol.UserDeltaRemove,
		InboundTags: []string{"inb-a"},
		User:        u1,
	})
	if len(cfg.Users) != 2 {
		t.Fatalf("tag-scoped remove must preserve snap.Users, got %d", len(cfg.Users))
	}
	if !slices.Equal(cfg.Inbounds[0].UserIDs, []uint{2}) {
		t.Fatalf("expected inb-a UserIDs=[2], got %#v", cfg.Inbounds[0].UserIDs)
	}
	if !slices.Equal(cfg.Inbounds[1].UserIDs, []uint{1, 2}) {
		t.Fatalf("expected inb-b UserIDs=[1 2], got %#v", cfg.Inbounds[1].UserIDs)
	}

	// Block disables user, appends to BlockedUsers, and removes from remaining inbounds.
	applyUserDeltaToConfig(cfg, protocol.UserDeltaPayload{
		Action: protocol.UserDeltaBlock,
		User:   u1,
	})
	if cfg.Users[0].Enabled {
		t.Fatal("expected blocked user Enabled=false")
	}
	if !slices.Contains(cfg.BlockedUsers, u1.UUID) {
		t.Fatalf("expected %s in BlockedUsers, got %#v", u1.UUID, cfg.BlockedUsers)
	}
	if !slices.Equal(cfg.Inbounds[1].UserIDs, []uint{2}) {
		t.Fatalf("expected blocked user removed from inb-b, got %#v", cfg.Inbounds[1].UserIDs)
	}

	// Global remove (empty InboundTags) deletes user from snap.Users and all inbounds.
	applyUserDeltaToConfig(cfg, protocol.UserDeltaPayload{
		Action: protocol.UserDeltaRemove,
		User:   u2,
	})
	if len(cfg.Users) != 1 || cfg.Users[0].UserID != 1 {
		t.Fatalf("expected u2 removed from snap.Users, got %#v", cfg.Users)
	}
	if cfg.Inbounds[0].UserIDs == nil || len(cfg.Inbounds[0].UserIDs) != 0 {
		t.Fatalf("expected non-nil empty UserIDs on inb-a, got %#v", cfg.Inbounds[0].UserIDs)
	}
}

func TestRunnerSnapshotSaveErrorsPropagatedInAcks(t *testing.T) {
	dir := t.TempDir()
	r, err := NewRunner(RunnerConfig{DataDir: dir, MonitorOnly: false})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		_ = r.engine.Stop()
	}()
	r.mu.Lock()
	r.runCtx = ctx
	r.mu.Unlock()

	port := allocFreeLoopbackPort(t)
	u1 := protocol.UserPolicy{UserID: 1, Username: "alice", UUID: "11111111-2222-3333-4444-555555555551", Enabled: true}
	cfg := protocol.ConfigSyncPayload{
		Version: 1,
		NodeID:  1,
		Inbounds: []protocol.InboundRuntimeSpec{
			{
				InboundID:    1,
				Tag:          "vless-1",
				Protocol:     "vless",
				ListenPort:   port,
				TLSMode:      "none",
				EntryIPMode:  protocol.IPModeV4Only,
				ExitIPMode:   protocol.IPModeV4Only,
				SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1"}`),
				UserIDs:      []uint{1},
			},
		},
		Users: []protocol.UserPolicy{u1},
	}

	var sent []*protocol.Envelope
	captureSend := func(env *protocol.Envelope) error {
		sent = append(sent, env)
		return nil
	}

	// Start normally first so engine is initialized.
	env1, _ := protocol.NewEnvelope(protocol.MsgConfigSync, "s1", cfg)
	r.handleMasterFrame(ctx, env1, captureSend)
	if len(sent) != 1 || sent[0].Type != protocol.MsgConfigAck {
		t.Fatalf("expected ConfigAck, got %+v", sent)
	}
	var ack1 protocol.ConfigAckPayload
	_ = json.Unmarshal(sent[0].Payload, &ack1)
	if !ack1.OK {
		t.Fatalf("initial sync failed: %+v", ack1)
	}

	// Make snapshot save fail by replacing snapshot.json.tmp with a non-empty directory.
	badTmp := filepath.Join(dir, "snapshot.json.tmp")
	if err := os.MkdirAll(filepath.Join(badTmp, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}

	// MsgUserDelta must surface snapshot write failure in UserDeltaAckPayload.
	sent = nil
	envDelta, _ := protocol.NewEnvelope(protocol.MsgUserDelta, "d1", protocol.UserDeltaPayload{
		Action:      protocol.UserDeltaRemove,
		InboundTags: []string{"vless-1"},
		User:        u1,
	})
	r.handleMasterFrame(ctx, envDelta, captureSend)
	if len(sent) != 1 || sent[0].Type != protocol.MsgUserDeltaAck {
		t.Fatalf("expected UserDeltaAck, got %+v", sent)
	}
	var dAck protocol.UserDeltaAckPayload
	_ = json.Unmarshal(sent[0].Payload, &dAck)
	if dAck.OK || !strings.Contains(dAck.Error, "保存用户授权快照") {
		t.Fatalf("expected snapshot save failure in UserDeltaAck, got %+v", dAck)
	}

	// MsgConfigSync must surface snapshot write failure in ConfigAckPayload.
	sent = nil
	cfg.Version = 2
	env2, _ := protocol.NewEnvelope(protocol.MsgConfigSync, "s2", cfg)
	r.handleMasterFrame(ctx, env2, captureSend)
	if len(sent) != 1 || sent[0].Type != protocol.MsgConfigAck {
		t.Fatalf("expected ConfigAck, got %+v", sent)
	}
	var ack2 protocol.ConfigAckPayload
	_ = json.Unmarshal(sent[0].Payload, &ack2)
	if ack2.OK || !strings.Contains(ack2.Error, "保存完整代理快照") {
		t.Fatalf("expected snapshot save failure in ConfigAck, got %+v", ack2)
	}
}

func TestRunnerPortHoppingFollowsAppliedCoreAndRetriesOnFirewallFailure(t *testing.T) {
	dir := t.TempDir()
	r, err := NewRunner(RunnerConfig{DataDir: dir, MonitorOnly: false})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		_ = r.engine.Stop()
	}()
	r.mu.Lock()
	r.runCtx = ctx
	r.mu.Unlock()

	var (
		fwMu        sync.Mutex
		failIP6     bool
		syncCalls   int
		lastApplied []string
	)
	r.fwMgr = firewall.NewManagerWithExec(
		func(file string) (string, error) {
			if file == "iptables" || file == "ip6tables" {
				return "/usr/sbin/" + file, nil
			}
			return "", errors.New("not found")
		},
		func(stdin string, name string, args ...string) (string, error) {
			fwMu.Lock()
			defer fwMu.Unlock()
			joined := name + " " + strings.Join(args, " ")
			if strings.Contains(joined, "REDIRECT") {
				if name == "ip6tables" && failIP6 {
					return "ip6tables error", errors.New("exit status 1")
				}
				syncCalls++
				lastApplied = append(lastApplied, joined)
			}
			return "", nil
		},
	)

	// Allocate free UDP ports for Hy2 + TCP port to occupy for reload failure test.
	allocUDP := func() int {
		pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		p := pc.LocalAddr().(*net.UDPAddr).Port
		_ = pc.Close()
		return p
	}
	p1 := allocUDP()
	p3 := allocUDP()

	busyPC, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busyPC.Close() }()
	busyUDP := busyPC.LocalAddr().(*net.UDPAddr).Port

	sendAndAck := func(id string, cfg protocol.ConfigSyncPayload) protocol.ConfigAckPayload {
		var ack protocol.ConfigAckPayload
		env, err := protocol.NewEnvelope(protocol.MsgConfigSync, id, cfg)
		if err != nil {
			t.Fatal(err)
		}
		r.handleMasterFrame(ctx, env, func(reply *protocol.Envelope) error {
			return json.Unmarshal(reply.Payload, &ack)
		})
		return ack
	}

	makeHy2Cfg := func(ver int64, port int, hopRange string) protocol.ConfigSyncPayload {
		return protocol.ConfigSyncPayload{
			Version: ver,
			NodeID:  1,
			Inbounds: []protocol.InboundRuntimeSpec{
				{
					InboundID:    1,
					Tag:          "hy2-hop",
					Protocol:     "hysteria2",
					ListenPort:   port,
					PortHopRange: hopRange,
					TLSMode:      "tls",
					SNIOrDomain:  "www.bing.com",
					EntryIPMode:  protocol.IPModeDualPreferV4,
					ExitIPMode:   protocol.IPModeV4Only,
					SettingsJSON: json.RawMessage(`{"listen":"127.0.0.1","autoTlsCert":true}`),
					UserIDs:      []uint{1},
				},
			},
			Users: []protocol.UserPolicy{{UserID: 1, Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Enabled: true}},
		}
	}

	// 1. Initial Hy2 config succeeds and syncs firewall rules to p1.
	ack1 := sendAndAck("v1", makeHy2Cfg(1, p1, "20000-20010"))
	if !ack1.OK {
		t.Fatalf("v1 hy2 sync failed: %+v", ack1)
	}
	fwMu.Lock()
	callsAfterV1 := syncCalls
	fwMu.Unlock()
	if callsAfterV1 == 0 {
		t.Fatal("expected firewall sync on v1")
	}

	// 2. Switching to occupied busyUDP fails core reload -> firewall MUST NOT be updated to busyUDP!
	ack2 := sendAndAck("v2-busy", makeHy2Cfg(2, busyUDP, "21000-21010"))
	if ack2.OK {
		t.Fatalf("expected v2 busy UDP reload failure, got OK")
	}
	fwMu.Lock()
	callsAfterV2 := syncCalls
	fwMu.Unlock()
	if callsAfterV2 != callsAfterV1 {
		t.Fatalf("firewall must NOT be modified when core reload fails: before=%d after=%d", callsAfterV1, callsAfterV2)
	}

	// 3. Valid core update to p3 with ip6tables failing -> core succeeds, ACK reports error, hadPortHopRules stays true.
	fwMu.Lock()
	failIP6 = true
	fwMu.Unlock()
	cfg3 := makeHy2Cfg(3, p3, "22000-22010")
	ack3 := sendAndAck("v3-ip6fail", cfg3)
	if ack3.OK || !strings.Contains(ack3.Error, "ip6tables") {
		t.Fatalf("expected ip6tables error in ConfigAck, got %+v", ack3)
	}

	// 4. Re-sending the IDENTICAL config (sameProxyCfg == true) after ip6tables recovers retries firewall and succeeds!
	fwMu.Lock()
	failIP6 = false
	fwMu.Unlock()
	ack3Retry := sendAndAck("v3-retry", cfg3)
	if !ack3Retry.OK {
		t.Fatalf("expected retry of same config to retry port-hopping and succeed, got %+v", ack3Retry)
	}

	// 5. Invalid port hop range returns error naming the inbound tag.
	ackBadRange := sendAndAck("v4-badrange", makeHy2Cfg(4, p3, "30000-20000"))
	if ackBadRange.OK || !strings.Contains(ackBadRange.Error, "hy2-hop") {
		t.Fatalf("expected invalid range error mentioning hy2-hop, got %+v", ackBadRange)
	}
}

func TestPerformAgentSelfUpdateRejectsOversizeBeforeReplacing(t *testing.T) {
	// Stream 128 MiB + 1 byte ELF response without allocating 128 MiB in memory.
	h := sha256.New()
	_, _ = h.Write([]byte{0x7f, 'E', 'L', 'F'})
	dummySHA := hex.EncodeToString(h.Sum(nil))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0x7f, 'E', 'L', 'F'})
		chunk := make([]byte, 64<<10)
		rem := int64(protocol.MaxUpdateBinaryBytes) + 1 - 4
		for rem > 0 {
			n := int64(len(chunk))
			if rem < n {
				n = rem
			}
			if _, err := w.Write(chunk[:n]); err != nil {
				return
			}
			rem -= n
		}
	}))
	defer srv.Close()

	_, _, err := performAgentSelfUpdate(context.Background(), srv.URL, dummySHA)
	if err == nil || !strings.Contains(err.Error(), "128 MiB") {
		t.Fatalf("expected 128 MiB rejection error from performAgentSelfUpdate, got %v", err)
	}
}
