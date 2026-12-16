package core

import (
	"errors"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func TestPlanScopeLimits(t *testing.T) {
	e := NewPolicyEnforcer(NewTrafficTracker())
	u := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true, Limits: &protocol.PlanLimits{
		Lines: map[uint]protocol.LineLimit{
			1: {ConnectionLimit: protocol.ConnectionLimit{SpeedKbps: 2500, MaxConns: 1}, QuotaBytes: 100, Forward: true},
			2: {Forward: true},
		},
		Forward: protocol.ConnectionLimit{MaxConns: 2, SpeedKbps: 8000},
	}, QuotaRule: &protocol.QuotaRule{Mode: "down_only", Multiplier: 2}}
	e.SyncUsers([]protocol.UserPolicy{u}, nil)
	open := func(id uint, want error) *SessionHandle {
		t.Helper()
		h, err := e.AcquireSession(u.UUID, id, "", false, nil)
		if !errors.Is(err, want) {
			t.Fatalf("入口 %d 收到 %v，预期 %v", id, err, want)
		}
		if h != nil {
			t.Cleanup(h.Release)
		}
		return h
	}
	a := open(1, nil)
	open(1, ErrMaxConnectionsExceed)
	b := open(2, nil)
	open(2, ErrMaxConnectionsExceed)
	c := open(3, nil)
	if a.bucket(lineSpeed).up.Limit() != 312500 || a.bucket(forwardSpeed) != b.bucket(forwardSpeed) || c.bucket(forwardSpeed) != nil {
		t.Fatal("各级速度预算未正确分组")
	}
	a.RecordUp(300)
	a.RecordDown(40)
	if e.ShouldFlushQuotaEarly() {
		t.Fatal("上行不应扣量")
	}
	batch, _, _ := e.tracker.SnapshotBillingDelta()
	a.RecordDown(10)
	if !e.ShouldFlushQuotaWithPending([][]protocol.UserTrafficDelta{{protocol.UserTrafficDelta(batch[0])}}) {
		t.Fatal("漏算等待确认的批次")
	}
	cfg := &protocol.ConfigSyncPayload{Users: []protocol.UserPolicy{u}}
	ack := &protocol.TrafficAckPayload{LineUsed: map[uint]*protocol.LineUsage{1: {1: 100}}}
	changed, closeOld := e.ApplyQuotaAck(ack, cfg)
	closeOld()
	if !changed || a.Err() == nil || b.Err() != nil || c.Err() != nil {
		t.Fatal("超额应只断开该入口")
	}
	open(1, ErrUserBlocked)
	changed, closeOld = e.ApplyQuotaAck(&protocol.TrafficAckPayload{}, cfg)
	closeOld()
	if !changed {
		t.Fatal("重置后未解除线路阻断")
	}
	d := open(1, nil)
	next := protocol.CloneUserPolicies(cfg.Users)[0]
	next.Limits.Forward.MaxConns = 1
	e.UpsertUser(next)
	if d.Err() == nil || b.Err() != nil {
		t.Fatal("热更新没有保留最早连接")
	}
	b.Release()
	open(1, nil)
	e.UpsertUser(protocol.UserPolicy{UserID: 1, UUID: u.UUID, Enabled: true})
	if e.lineMetered != 0 {
		t.Fatal("删除额度仍在预判流量")
	}
}

func TestAutomaticThrottleClock(t *testing.T) {
	e := NewPolicyEnforcer(NewTrafficTracker())
	now := time.Unix(100, 0)
	e.nowFn = func() time.Time { return now }
	u := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true, Limits: &protocol.PlanLimits{
		Throttle: []protocol.ThrottleRule{{ThresholdMbps: 8, DurationSec: 5, LimitMbps: 2, PenaltyMin: 1}},
	}}
	e.UpsertUser(u)
	a, err := e.AcquireSession(u.UUID, 1, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	b, err := e.AcquireSession(u.UUID, 2, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Release()
	a.RecordDown(50000000)
	now = now.Add(10 * time.Second)
	for i := 0; i < 5; i++ {
		if a.bucket(penaltySpeed) != nil {
			t.Fatal("短时突发不应触发降速")
		}
		a.RecordDown(600000)
		b.RecordUp(400000)
		now = now.Add(time.Second)
	}
	speed := b.bucket(penaltySpeed)
	if speed == nil || speed.up.Limit() != 250000 || speed.up != speed.down {
		t.Fatal("没有按个人总速降速")
	}
	e.UpsertUser(protocol.CloneUserPolicies([]protocol.UserPolicy{u})[0])
	if a.bucket(penaltySpeed) != speed {
		t.Fatal("重新同步不应刷新降速时间")
	}
	// --- 只改线路时仍沿用旧计时器，删除降速规则则必须唤醒已在排队的连接 ---
	next := protocol.CloneUserPolicies([]protocol.UserPolicy{u})[0]
	next.Limits.Lines = map[uint]protocol.LineLimit{1: {Forward: true}}
	e.UpsertUser(next)
	if a.bucket(penaltySpeed) != speed {
		t.Fatal("修改线路覆盖了已有降速")
	}
	now = now.Add(time.Minute)
	if a.bucket(penaltySpeed) != nil {
		t.Fatal("降速未按时解除")
	}
	for i := 0; i < 5; i++ {
		a.RecordDown(1000000)
		now = now.Add(time.Second)
	}
	waiting := a.bucket(penaltySpeed)
	if waiting == nil {
		t.Fatal("持续达到阈值后没有再次降速")
	}
	u.Limits = nil
	e.UpsertUser(u)
	select {
	case <-waiting.changed:
	default:
		t.Fatal("删除规则未唤醒限速等待")
	}
}

func TestPlanRecountExcludesRetiringLines(t *testing.T) {
	e := NewPolicyEnforcer(NewTrafficTracker())
	u := protocol.UserPolicy{UserID: 1, UUID: t.Name(), Enabled: true}
	e.UpsertUser(u)
	open := func(id uint) *SessionHandle {
		t.Helper()
		h, err := e.AcquireSession(u.UUID, id, "", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.Release)
		return h
	}
	first, second := open(1), open(2)
	// --- 换套餐后第一条线已用尽，剩下的转发名额应留给仍有权限的连接 ---
	u.Limits = &protocol.PlanLimits{
		Lines:   map[uint]protocol.LineLimit{1: {Forward: true, QuotaBytes: 50}, 2: {Forward: true}},
		Forward: protocol.ConnectionLimit{MaxConns: 1},
	}
	u.LineUsed = &protocol.LineUsage{1: 50}
	e.UpsertUser(u)
	if first.Err() == nil || second.Err() != nil {
		t.Fatal("已耗尽的线路占用了其他连接的转发名额")
	}
	if _, err := e.AcquireSession(u.UUID, 2, "", false, nil); !errors.Is(err, ErrMaxConnectionsExceed) {
		t.Fatal("撤回线路后共享连接计数错误")
	}
	second.Release()
	open(2)
}
