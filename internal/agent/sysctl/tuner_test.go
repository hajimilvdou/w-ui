package sysctl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTunerDetectBackupApplyRollback(t *testing.T) {
	tmp := t.TempDir()
	origConf := filepath.Join(tmp, "sysctl.conf")
	dropIn := filepath.Join(tmp, "sysctl.d", "99-w-ui-tuning.conf")
	backupDir := filepath.Join(tmp, "backups")

	if err := os.WriteFile(origConf, []byte("net.ipv4.ip_forward = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	reloads := 0
	tuner := &Tuner{
		dropInPath:   dropIn,
		sysctlConf:   origConf,
		backupDir:    backupDir,
		dryRunSystem: true,
		runApply: func() (string, error) {
			reloads++
			return "reloaded ok", nil
		},
		readParam: func(key string) string { return "cubic" },
	}

	if st := tuner.Detect(); st.Applied || st.BackupExists {
		t.Fatalf("expected clean initial status, got %+v", st)
	}

	if _, err := tuner.Apply(); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	st := tuner.Detect()
	if !st.Applied || !st.BackupExists || reloads != 1 {
		t.Fatalf("expected Applied & BackupExists after Apply, got %+v reloads=%d", st, reloads)
	}

	raw, err := os.ReadFile(dropIn)
	if err != nil || !strings.Contains(string(raw), "tcp_congestion_control = bbr") {
		t.Fatalf("expected BBR param in drop-in file, got %q err=%v", string(raw), err)
	}
	if !strings.Contains(string(raw), "net.ipv4.tcp_slow_start_after_idle = 0") {
		t.Fatalf("expected TCPFit 31-key params in drop-in file, got %q", string(raw))
	}

	if _, err := tuner.Rollback(); err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}
	if st2 := tuner.Detect(); st2.Applied || reloads != 2 {
		t.Fatalf("expected Applied=false after Rollback, got %+v reloads=%d", st2, reloads)
	}
}

func TestTCPFitFormulas(t *testing.T) {
	// 1000 Mbps * 150 ms -> 18,750,000 bytes (~17.88 MB)
	if got := CalcBDP(1000, 150); got != 18_750_000 {
		t.Fatalf("CalcBDP(1000, 150) = %d, want 18750000", got)
	}

	// 1024 MB RAM -> 262144 pages -> low=16384, press=32768, max=65536
	low, press, max := CalcTCPMem(1024)
	if low != 16384 || press != 32768 || max != 65536 {
		t.Fatalf("CalcTCPMem(1024) = (%d,%d,%d), want (16384,32768,65536)", low, press, max)
	}

	// 1024 MB RAM cap = RAM/32 = 32 MB = 33554432; 2*BDP+2MB = 39.5MB -> capped at 32MB
	bdp := CalcBDP(1000, 150)
	if got := CalcBufMax(bdp, 1024); got != 33_554_432 {
		t.Fatalf("CalcBufMax(1000M/150ms, 1024MB) = %d, want 33554432", got)
	}
	if reason := BufMaxReason(bdp, 1024); !strings.Contains(reason, "RAM/32") {
		t.Fatalf("unexpected BufMaxReason: %q", reason)
	}

	// 4096 MB RAM cap = 128 MB -> 2*BDP+2MB = 39597152 not capped
	if got := CalcBufMax(bdp, 4096); got != bdp*2+2_097_152 {
		t.Fatalf("CalcBufMax(1000M/150ms, 4096MB) = %d, want %d", got, bdp*2+2_097_152)
	}

	// Tiny BDP floors at 4MB
	if got := CalcBufMax(CalcBDP(10, 20), 4096); got != 4_194_304 {
		t.Fatalf("CalcBufMax floor = %d, want 4194304", got)
	}

	// Role defaults
	if CalcBufDefault("proxy", bdp) != 1_048_576 {
		t.Fatalf("proxy default should be 1MB")
	}
	if CalcBufDefault("mixed", bdp) != 2_097_152 {
		t.Fatalf("mixed default should be 2MB")
	}
	if CalcBufDefault("bulk", bdp) != 8_388_608 {
		t.Fatalf("bulk default should cap at 8MB")
	}

	// Margin & Burst
	if CalcMargin(30) != 1 || CalcMargin(100) != 5 || CalcMargin(500) != 15 || CalcMargin(1000) != 25 || CalcMargin(2000) != 40 {
		t.Fatalf("CalcMargin mismatch")
	}
	if CalcBurst(50) != 32768 || CalcBurst(500) != 250000 {
		t.Fatalf("CalcBurst mismatch: 50=%d 500=%d", CalcBurst(50), CalcBurst(500))
	}

	// tc rate parsing including Gbit/Mbit/Kbit
	cases := map[string]int{
		"500Mbit":   500,
		"1Gbit":     1000,
		"2.5Gbit":   2500,
		"10Gbit":    10000,
		"10000Kbit": 10,
		"1Tbit":     1000000,
		"bad":       0,
	}
	for tok, want := range cases {
		if got := ParseTCRateMbit(tok); got != want {
			t.Fatalf("ParseTCRateMbit(%q) = %d, want %d", tok, got, want)
		}
	}

	// Full DerivedPlan has 31 keys
	plan := DeriveParams(TuneOptions{Role: "proxy", BWMbps: 500, RTTMs: 120}, 2048, true)
	if len(plan.Params) != 31 {
		t.Fatalf("expected 31 derived params, got %d", len(plan.Params))
	}
	if plan.CongestionControl != "bbr" {
		t.Fatalf("expected bbr, got %s", plan.CongestionControl)
	}
}

func TestArchiveLifecycleAndFactoryProtection(t *testing.T) {
	tmp := t.TempDir()
	tuner := &Tuner{
		dropInPath:   filepath.Join(tmp, "99-w-ui-tuning.conf"),
		sysctlConf:   filepath.Join(tmp, "sysctl.conf"),
		backupDir:    filepath.Join(tmp, "backups"),
		dryRunSystem: true,
		runApply:     func() (string, error) { return "ok", nil },
		readParam: func(key string) string {
			if key == "net.ipv4.tcp_congestion_control" {
				return "bbr"
			}
			if key == "net.core.rmem_max" {
				return "16777216"
			}
			return "1"
		},
	}

	if _, _, err := tuner.Tune(TuneOptions{Role: "proxy", BWMbps: 500, RTTMs: 150, SaveName: "proxy-500M"}); err != nil {
		t.Fatalf("Tune failed: %v", err)
	}
	list := tuner.ListArchives()
	if len(list) != 2 || list[0].ID != "0000" || !list[0].IsFactory || list[1].ID != "0001" || list[1].Name != "proxy-500M" {
		t.Fatalf("unexpected archives: %+v", list)
	}

	// 0000 cannot be renamed or deleted
	if err := tuner.RenameArchive("0000", "hack"); err == nil {
		t.Fatalf("expected error renaming 0000")
	}
	if err := tuner.DeleteArchive("0000"); err == nil {
		t.Fatalf("expected error deleting 0000")
	}

	// Rename 0001
	if err := tuner.RenameArchive("0001", "night-peak"); err != nil {
		t.Fatalf("RenameArchive failed: %v", err)
	}
	// Restore 0001
	if _, err := tuner.RestoreArchive("0001"); err != nil {
		t.Fatalf("RestoreArchive failed: %v", err)
	}
	// Delete 0001
	if err := tuner.DeleteArchive("0001"); err != nil {
		t.Fatalf("DeleteArchive failed: %v", err)
	}
	if list2 := tuner.ListArchives(); len(list2) != 1 || list2[0].ID != "0000" {
		t.Fatalf("expected only 0000 left, got %+v", list2)
	}
}

func TestNativeTCPBenchAndAsyncVerifyLoopback(t *testing.T) {
	tmp := t.TempDir()
	tuner := &Tuner{
		dropInPath:   filepath.Join(tmp, "99-w-ui-tuning.conf"),
		sysctlConf:   filepath.Join(tmp, "sysctl.conf"),
		backupDir:    filepath.Join(tmp, "backups"),
		dryRunSystem: true,
		runApply:     func() (string, error) { return "ok", nil },
		readParam:    func(key string) string { return "bbr" },
	}

	sinkInfo, err := tuner.StartSink(0, "testsecret123456", 30)
	if err != nil {
		t.Fatalf("StartSink failed: %v", err)
	}
	defer tuner.StopSink()

	res, err := runNativeTCPBench(context.Background(), "127.0.0.1", sinkInfo.Port, sinkInfo.Token, 2, 2)
	if err != nil {
		t.Fatalf("runNativeTCPBench failed: %v", err)
	}
	if res.BytesSent <= 0 || res.GoodputMbps <= 0 || res.Engine != "native_tcp_info" {
		t.Fatalf("unexpected bench result: %+v", res)
	}

	// Async verify task test
	st, err := tuner.StartTask(TaskRequest{
		Mode:        "verify",
		PeerKind:    "wui_node",
		PeerHost:    "127.0.0.1",
		PeerPort:    sinkInfo.Port,
		PeerToken:   sinkInfo.Token,
		PeerLabel:   "loopback-node",
		DurationSec: 2,
	})
	if err != nil || st.Status != "running" {
		t.Fatalf("StartTask verify failed: st=%+v err=%v", st, err)
	}
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		cur := tuner.GetTaskStatus()
		if cur.Status == "done" {
			if cur.VerifySingle == nil || cur.VerifyMulti == nil || cur.TrafficMB <= 0 {
				t.Fatalf("expected complete verify results, got %+v", cur)
			}
			return
		}
		if cur.Status == "error" || cur.Status == "canceled" {
			t.Fatalf("task failed unexpectedly: %+v", cur)
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("async verify task timed out")
}
