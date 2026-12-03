package client

import (
	"testing"

	"w-ui/pkg/protocol"
)

func TestSnapshotStoreConfigAndTrafficReplay(t *testing.T) {
	st, err := NewSnapshotStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	cfg := &protocol.ConfigSyncPayload{
		Version:      42,
		NodeID:       3,
		BlockedUsers: []string{"uuid-banned"},
		Users: []protocol.UserPolicy{
			{UserID: 1, Username: "alice", UUID: "uuid-alice", SpeedLimitKbps: 50000, Enabled: true},
		},
	}
	if err := st.SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	loaded, err := st.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if loaded.Version != 42 || len(loaded.Users) != 1 || loaded.Users[0].UUID != "uuid-alice" {
		t.Fatalf("unexpected loaded snapshot: %+v", loaded)
	}

	// Enqueue 2 offline traffic batches while Master is unreachable, then ACK first.
	if err := st.EnqueueTrafficBatch(protocol.TrafficReportPayload{BatchID: "b-1", Seq: 1, ProxyBytes: 100}); err != nil {
		t.Fatal(err)
	}
	if err := st.EnqueueTrafficBatch(protocol.TrafficReportPayload{BatchID: "b-2", Seq: 2, ProxyBytes: 200}); err != nil {
		t.Fatal(err)
	}
	if err := st.AckTrafficBatch("b-1"); err != nil {
		t.Fatal(err)
	}

	rem, err := st.PendingTrafficBatches()
	if err != nil {
		t.Fatal(err)
	}
	if len(rem) != 1 || rem[0].BatchID != "b-2" {
		t.Fatalf("expected only b-2 remaining, got %+v", rem)
	}
}
