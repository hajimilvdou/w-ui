package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os/signal"
	"syscall"

	"w-ui/internal/agent/client"
	"w-ui/internal/agent/firewall"
	"w-ui/pkg/memlimit"
	"w-ui/pkg/sysenv"
	"w-ui/pkg/version"
)

func main() {
	sysenv.EnsureSystemPath()
	// Apply adaptive memory limit: 40 MiB on 256MB micro VPS, 64 MiB on 512MB VPS, scaling smoothly on larger hosts.
	memlimit.ApplyAuto()

	dataDir := flag.String("data-dir", "./data-agent", "directory for local offline config snapshot, auth credentials, and sysctl backups")
	masterURL := flag.String("master", "", "Master WSS endpoint (e.g. wss://panel.example.com/ws/agent)")
	installToken := flag.String("token", "", "one-time install token from Master for initial registration")
	bootstrap := flag.Bool("bootstrap-token", false, "read the installer's private token in data-dir until registration succeeds")
	telemetrySec := flag.Int("telemetry-sec", 2, "hardware telemetry reporting interval in seconds")
	billingSec := flag.Int("billing-sec", 30, "traffic billing reporting interval in seconds")
	monitorOnly := flag.Bool("monitor-only", false, "pure lightweight monitoring mode (skips embedded proxy core)")
	showVersion := flag.Bool("version", false, "print version and exit")
	cleanup := flag.Bool("cleanup-firewall", false, "清理已停止的节点托管规则并退出")
	flag.Parse()
	if *cleanup {
		if err := firewall.Cleanup(*dataDir); err != nil {
			log.Fatal(err)
		}
		return
	}

	if *showVersion {
		fmt.Printf("w-ui-agent %s (%s, embedded Xray-core)\n", version.Version, version.BuildTime)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	runner, err := client.NewRunner(client.RunnerConfig{
		DataDir:        *dataDir,
		MasterWSURL:    *masterURL,
		InstallToken:   *installToken,
		BootstrapToken: *bootstrap,
		AgentVersion:   version.Version,
		TelemetrySec:   *telemetrySec,
		BillingSec:     *billingSec,
		MonitorOnly:    *monitorOnly,
	})
	if err != nil {
		log.Fatalf("failed to initialize w-ui-agent: %v", err)
	}

	// --- 主控地址可能包含访问凭据，启动日志只记录版本和运行模式 ---
	log.Printf("w-ui-agent %s starting (monitor_only=%v)", version.Version, *monitorOnly)
	// --- 正常取消可以退出，停机落盘错误仍须报告 ---
	if err := runner.Run(ctx); err != nil && err != ctx.Err() {
		log.Fatalf("w-ui-agent exited with error: %v", err)
	}
	log.Println("w-ui-agent shutting down cleanly")
}
