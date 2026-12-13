package hub

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"w-ui/pkg/protocol"
)

func TestOfflineCommandQueueDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(nil)
		ac := &agentConn{nodeID: 1, done: make(chan struct{}), writeGate: make(chan struct{}, 1)}
		ac.writeGate <- struct{}{}
		h.agents[1] = ac
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		start := time.Now()
		_, err := h.SendCommand(ctx, 1, "check_env", nil)
		if err == nil || time.Since(start) != 30*time.Second || len(h.pendingCmds) != 0 {
			t.Fatalf("排队耗时 %v，残留 %d，错误 %v", time.Since(start), len(h.pendingCmds), err)
		}
	})
}

func TestOfflineCommandReplyIdentity(t *testing.T) {
	h := NewHub(nil)
	ac := &agentConn{nodeID: 1}
	h.agents[1] = ac
	replies := make(chan protocol.CmdResultPayload, 1)
	h.pendingCmds["one"] = pendingAgentCommand{owner: ac, result: replies}
	env, err := protocol.NewEnvelope(protocol.MsgCmdResult, "two", protocol.CmdResultPayload{CmdID: "one", OK: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"two", ""} {
		env.ID = id
		if err := h.handleAgentFrame(t.Context(), ac, env); err != nil {
			t.Fatal(err)
		}
		if (len(replies) == 1) != (id == "") {
			t.Fatalf("错误的回执匹配 %q", id)
		}
	}
}
