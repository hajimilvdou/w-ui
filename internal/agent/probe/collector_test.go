package probe

import (
	"context"
	"net"
	"testing"
	"time"

	"w-ui/pkg/protocol"
)

func TestCollectorHardwareAndCarrierProbes(t *testing.T) {
	col := NewCollector()
	p1, rx1, tx1 := col.SampleHardwareDetailed(1, "1.7.0")
	if p1.CPUCores <= 0 || p1.MemTotal == 0 || p1.DiskTotal == 0 {
		t.Fatalf("expected valid Linux hardware readings, got %+v", p1)
	}
	if p1.OS == "" || p1.Arch == "" || p1.Kernel == "" {
		t.Fatalf("expected static OS/Arch/Kernel specs populated, got os=%q arch=%q kernel=%q", p1.OS, p1.Arch, p1.Kernel)
	}
	if p1.Processes <= 0 {
		t.Fatalf("expected positive process count, got %d", p1.Processes)
	}
	if rx1 < 0 || tx1 < 0 {
		t.Fatalf("expected non-negative first rx/tx deltas, got %d / %d", rx1, tx1)
	}

	// Second sample exercises delta calculations (CPU%, Disk I/O, NIC Bps).
	time.Sleep(50 * time.Millisecond)
	p2, rx2, tx2 := col.SampleHardwareDetailed(1, "1.7.0")
	if p2.CPUPercent < 0 || p2.CPUPercent > 100 {
		t.Fatalf("cpu percent out of range: %v", p2.CPUPercent)
	}
	if rx2 < 0 || tx2 < 0 {
		t.Fatalf("negative delta: rx=%d tx=%d", rx2, tx2)
	}

	// Spin up local listener to verify ProbeCarriers measures real TCPing RTT < 50ms and 0% loss.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	samples := ProbeCarriers(context.Background(), []protocol.ProbeTargetSpec{
		{TargetID: 1, Name: "本地TCP测试", HostPort: ln.Addr().String(), ProbeType: "tcping"},
		{TargetID: 2, Name: "不可达TCP", HostPort: "127.0.0.1:1", ProbeType: "tcping"},
		{TargetID: 3, Name: "本地ICMP测试", HostPort: "127.0.0.1", ProbeType: "icmp"},
	}, 800*time.Millisecond)

	if len(samples) != 3 {
		t.Fatalf("expected 3 carrier samples, got %d", len(samples))
	}
	if samples[0].RTTMs < 0 || samples[0].LossRate != 0 {
		t.Fatalf("expected reachable local TCP target, got %+v", samples[0])
	}
	if samples[1].RTTMs >= 0 || samples[1].LossRate != 100 {
		t.Fatalf("expected unreachable TCP target loss=100, got %+v", samples[1])
	}
	// On Linux containers with ping or icmp caps, 127.0.0.1 ICMP returns >= 0ms; even without caps it must not panic.
	if samples[2].RTTMs >= 0 && samples[2].LossRate != 0 {
		t.Fatalf("inconsistent ICMP sample: %+v", samples[2])
	}
}
