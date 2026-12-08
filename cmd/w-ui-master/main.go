package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"w-ui/internal/agent/checker"
	agentclient "w-ui/internal/agent/client"
	"w-ui/internal/master/alert"
	"w-ui/internal/master/api"
	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/scheduler"
	"w-ui/internal/master/skin"
	"w-ui/internal/master/store"
	"w-ui/internal/master/webui"
	"w-ui/pkg/memlimit"
	"w-ui/pkg/protocol"
	"w-ui/pkg/sysenv"
	"w-ui/pkg/version"
	"w-ui/scripts"
)

func main() {
	sysenv.EnsureSystemPath()
	// Apply adaptive GC defaults (40 MiB on 256MB micro VPS, 64 MiB on 512MB VPS, scaling up to 512 MiB on larger hosts)
	// unless operator explicitly overrides GOMEMLIMIT / GOGC.
	memlimit.ApplyAuto()

	dataDir := flag.String("data-dir", "./data", "directory for SQLite WAL database, certs, and custom probe skins")
	listenAddr := flag.String("listen", ":12889", "HTTP bootstrap & internal loopback listen address")
	enableTLS := flag.Bool("enable-tls", false, "enable Mode A CertMagic HTTPS (:80/:443) or Mode C 443 TLS SNI demuxing")
	httpsAddr := flag.String("https-addr", ":443", "HTTPS / Mode C 443 SNI Demuxer listen address")
	httpAddr := flag.String("http-addr", ":80", "HTTP-01 ACME challenge and HTTPS redirect listen address")
	standalone := flag.Bool("standalone", false, "enable single-machine all-in-one mode (Mode C: Master + local embedded Xray Agent)")
	telemetrySec := flag.Int("telemetry-sec", 2, "standalone local agent telemetry interval in seconds")
	billingSec := flag.Int("billing-sec", 30, "standalone local agent billing report interval in seconds")
	trustedHTTPSProxyList := flag.String("trusted-https-proxies",
		os.Getenv("WUI_TRUSTED_HTTPS_PROXIES"),
		"comma-separated direct HTTPS reverse proxy peer IPs")
	setProbe := flag.String("set-probe", "", "one-shot: set optional public probe module 'on' or 'off' in SQLite and exit")
	purgeProbe := flag.Bool("purge-probe", false, "one-shot: disable probe module and purge all probe latency/metrics history & custom skins, then exit")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("w-ui-master %s (%s)\n", version.Version, version.BuildTime)
		return
	}

	trustedHTTPSProxies := make(map[netip.Addr]struct{})
	if raw := strings.TrimSpace(*trustedHTTPSProxyList); raw != "" {
		for _, item := range strings.Split(raw, ",") {
			addr, err := netip.ParseAddr(strings.TrimSpace(item))
			if err != nil {
				log.Fatalf("无效的 HTTPS 反代 IP %q: %v", item, err)
			}
			trustedHTTPSProxies[addr.Unmap()] = struct{}{}
		}
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancelRun := context.WithCancel(sigCtx)
	defer cancelRun()

	hotRestartCh := make(chan string, 1)

	dbPath := filepath.Join(*dataDir, "w-ui.db")
	st, err := store.Open(dbPath)
	if err != nil {
		log.Fatalf("failed to open SQLite WAL store: %v", err)
	}
	dbClosed := false
	closeDBOnce := func() {
		if !dbClosed {
			dbClosed = true
			_ = st.Close()
		}
	}
	defer closeDBOnce()

	skinMgr, err := skin.NewManager(filepath.Join(*dataDir, "probe-skins"))
	if err != nil {
		log.Fatalf("failed to initialize probe skin manager: %v", err)
	}

	if *purgeProbe {
		var skins []store.ProbeSkin
		_ = st.DB().WithContext(ctx).Find(&skins).Error
		removedSkins := 0
		for _, sk := range skins {
			if err := skinMgr.Remove(sk.ID, sk.Kind); err != nil {
				log.Printf("[probe-purge] skip deleting skin record %s: %v", sk.ID, err)
				continue
			}
			if err := st.DB().WithContext(ctx).Delete(&store.ProbeSkin{}, "id = ?", sk.ID).Error; err == nil {
				removedSkins++
			}
		}
		latRes := st.DB().WithContext(ctx).Where("1=1").Delete(&store.NodeLatencyLog{})
		metRes := st.DB().WithContext(ctx).Where("1=1").Delete(&store.NodeMetricsHistory{})
		_ = st.SetSetting(ctx, store.SettingActiveProbeSkin, "")
		_ = st.SetSetting(ctx, store.SettingProbeEnabled, "false")
		fmt.Printf("Probe module disabled and purged (latency_rows=%d, metrics_rows=%d, skins=%d/%d)\n", latRes.RowsAffected, metRes.RowsAffected, removedSkins, len(skins))
		return
	}
	if mode := strings.ToLower(strings.TrimSpace(*setProbe)); mode != "" {
		switch mode {
		case "on", "true", "1", "enable", "enabled":
			if err := st.SetSetting(ctx, store.SettingProbeEnabled, "true"); err != nil {
				log.Fatalf("failed to enable probe: %v", err)
			}
			fmt.Println("Probe module set to ENABLED")
		case "off", "false", "0", "disable", "disabled":
			if err := st.SetSetting(ctx, store.SettingProbeEnabled, "false"); err != nil {
				log.Fatalf("failed to disable probe: %v", err)
			}
			fmt.Println("Probe module set to DISABLED (Pure Proxy Panel mode)")
		default:
			log.Fatalf("invalid --set-probe value %q (expected 'on' or 'off')", mode)
		}
		return
	}

	restoreActiveSkin(ctx, st, skinMgr)

	authSvc, err := api.NewAuthService(st)
	if err != nil {
		log.Fatalf("failed to initialize auth service: %v", err)
	}

	tlsMgr, err := gateway.NewTLSManager(filepath.Join(*dataDir, "certs"))
	if err != nil {
		log.Fatalf("failed to initialize CertMagic TLS manager: %v", err)
	}
	api.SyncCustomCertsToTLS(ctx, st, tlsMgr)

	probeEnabled := st.IsProbeEnabled(ctx)
	probeDom := st.GetSetting(ctx, store.SettingProbeDomain, "")
	panelDom := st.GetSetting(ctx, store.SettingPanelDomain, "")
	adminPath := st.GetSetting(ctx, store.SettingAdminPath, "/w-admin")
	userPath := st.GetSetting(ctx, store.SettingUserPath, "/u-box")
	cfToken := st.GetSetting(ctx, store.SettingCFToken, "")

	gw := gateway.NewGateway(&gateway.DomainConfig{
		ProbeDomain:   probeDom,
		PanelDomain:   panelDom,
		AdminPath:     adminPath,
		UserPath:      userPath,
		ProbeDisabled: !probeEnabled,
	}, gateway.Handlers{})

	h := hub.NewHub(st)
	alertEng := alert.NewEngine(st, h)
	httpsRT := gateway.NewHTTPSRuntime(
		gw,
		tlsMgr,
		func(sni string) string { return lookupLocalRealityTarget(st, sni) },
		*httpsAddr,
		*httpAddr,
		*listenAddr,
	)

	// Bind primary TCP socket early so SubIPHTTPSDemux can transparently multiplex plain HTTP panel traffic
	// and subscription-only Let's Encrypt IP-HTTPS (/s/*) on the exact same port with zero extra firewall rules.
	rawLn, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		log.Fatalf("failed to listen on %s: %v", *listenAddr, err)
	}
	subHandler := api.NewSubHandler(st, authSvc)
	subIPDemux := gateway.NewSubIPHTTPSDemux(rawLn, gw)
	subIPDemux.Start()
	subIPMgr := api.NewSubIPCertManager(st, tlsMgr, httpsRT, subIPDemux)
	subHandler.SetSubIPCert(httpsRT, subIPMgr)

	adminAPI := api.NewAdminRouter(api.AdminDeps{
		Store:        st,
		Hub:          h,
		Auth:         authSvc,
		Gateway:      gw,
		TLS:          tlsMgr,
		HTTPSRuntime: httpsRT,
		SubIPCert:    subIPMgr,
		Skins:        skinMgr,
		AlertEngine:  alertEng,
		DataDir:      *dataDir,
		RequestHotRestart: func(execPath string) {
			select {
			case hotRestartCh <- execPath:
			default:
			}
		},
	})
	userAPI := api.NewUserRouterWithSubIP(st, h, authSvc, httpsRT, subIPMgr)

	gw.SetHandlers(gateway.Handlers{
		ProbeStatic:     skinMgr.WrapStaticHandler(webui.ProbeHandler(), gw.IsIsolatedProbeHost),
		ProbeSnapshot:   http.HandlerFunc(h.HandleProbeSnapshot),
		ProbeHistory:    http.HandlerFunc(h.HandleProbeHistory),
		ProbeBadge:      http.HandlerFunc(h.HandleProbeBadgeSVG),
		ProbeSummary:    http.HandlerFunc(h.HandleProbeSummary),
		ProbeManifest:   http.HandlerFunc(h.HandleProbeManifest),
		ProbeAuthStatus: http.HandlerFunc(h.HandleProbeAuthStatus),
		ProbeAuth:       http.HandlerFunc(h.HandleProbeAuth),
		ProbeWS:         http.HandlerFunc(h.HandleProbeWS),
		UserStatic:      webui.UserHandler(),
		UserAPI:         userAPI,
		AdminStatic:     webui.AdminHandler(),
		AdminAPI:        adminAPI,
		SubHandler:      subHandler,
		AgentWS: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ws/agent/update-bin" {
				api.ServeHostedAgentBinary(w, r)
				return
			}
			h.ServeAgentHTTP(w, r)
		}),
		ScriptsHandler: scripts.InstallAgentHandler(),
	})

	// Start periodic monthly traffic reset, SQLite retention, expired-user & cert renewal scheduler, and alert engine.
	sched := scheduler.New(st, h)
	sched.SetCertRenewalHook(func(rctx context.Context) {
		api.AutoRenewExpiringCerts(rctx, st, tlsMgr, h)
	})
	sched.SetSubIPCertHook(func(rctx context.Context) {
		subIPMgr.CheckAndProvision(rctx, false)
	})
	go sched.Run(ctx)
	go alertEng.Run(ctx)

	httpSrv := &http.Server{
		Handler: gateway.WithTrustedHTTPSProxies(
			subIPDemux.WrapHTTPWithRedirect(gw, func(r *http.Request) bool {
				// When sub_force_https is enabled, let SubHandler hard-reject plaintext /s/* with Silent404 instead of redirecting.
				return strings.HasPrefix(r.URL.Path, "/s/") &&
					strings.EqualFold(st.GetSetting(r.Context(), store.SettingSubForceHTTPS, "false"), "true")
			}),
			trustedHTTPSProxies,
		),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := httpSrv.Serve(subIPDemux.HTTPListener()); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			log.Printf("[master] HTTP listener stopped: %v", err)
		}
	}()

	// Optional Mode A (Auto-HTTPS) or Mode C (443 TLS SNI Demuxer) listener:
	// auto-starts when --enable-tls is passed OR when the operator previously enabled built-in HTTPS in UI.
	autoHTTPS := *enableTLS || st.GetSetting(ctx, store.SettingHTTPSAutoStart, "false") == "true"
	ingressMode := strings.TrimSpace(st.GetSetting(ctx, store.SettingIngressMode, ""))
	if ingressMode == "" {
		if *standalone {
			ingressMode = "mode_c"
		} else {
			ingressMode = "mode_a"
		}
	}
	if autoHTTPS && ingressMode != "mode_b_external_nginx" {
		if probeDom != "" || panelDom != "" {
			if err := tlsMgr.ApplyDomains(ctx, probeDom, panelDom, cfToken); err != nil {
				log.Printf("[master] CertMagic domain setup warning: %v", err)
			}
		}
		targetAddr := st.GetSetting(ctx, store.SettingHTTPSListenAddr, *httpsAddr)
		if targetAddr == "" {
			targetAddr = *httpsAddr
		}
		if err := httpsRT.Start(ingressMode, targetAddr, *httpAddr); err != nil {
			log.Printf("[master] built-in HTTPS startup warning (HTTP %s stays reachable): %v", *listenAddr, err)
		}
	}

	// Automatically restore or provision Let's Encrypt shortlived public-IP certificate for /s/* subscriptions
	// unless already superseded by a formal domain HTTPS setup.
	subIPMgr.Bootstrap(ctx)
	subIPMgr.StartBackground(ctx)

	// Mode C / --standalone: auto-provision local standalone Node + launch in-process Agent Runner.
	var agentDone chan struct{}
	if *standalone {
		localNode, err := ensureStandaloneNode(ctx, st)
		if err != nil {
			log.Fatalf("failed to provision standalone local node: %v", err)
		}
		localTCP := rawLn.Addr().(*net.TCPAddr)
		localHost := "127.0.0.1"
		if localTCP.IP != nil && !localTCP.IP.IsUnspecified() {
			localHost = localTCP.IP.String()
		}
		localWS := fmt.Sprintf("ws://%s/ws/agent", net.JoinHostPort(localHost, fmt.Sprintf("%d", localTCP.Port)))
		runner, err := agentclient.NewRunner(agentclient.RunnerConfig{
			DataDir:      filepath.Join(*dataDir, "local-agent"),
			MasterWSURL:  localWS,
			NodeID:       localNode.ID,
			NodeSecret:   localNode.Secret,
			AgentVersion: version.Version + "-standalone",
			TelemetrySec: *telemetrySec,
			BillingSec:   *billingSec,
			Embedded:     true,
		})
		if err != nil {
			log.Fatalf("failed to init standalone local agent: %v", err)
		}
		agentDone = make(chan struct{})
		go func() {
			defer close(agentDone)
			if err := runner.Run(ctx); err != nil && ctx.Err() == nil {
				log.Printf("[standalone-agent] stopped: %v", err)
			}
		}()
		log.Printf("[master] Standalone local Agent enabled (node_id=%d, ws=%s)", localNode.ID, localWS)
	}

	pubIPs := checker.DetectPublicIPs(ctx)
	displayHost := pubIPs.IPv4
	if displayHost == "" {
		displayHost = pubIPs.IPv6
	}
	actualAddr := rawLn.Addr().String()
	if displayHost != "" {
		if tcpAddr, ok := rawLn.Addr().(*net.TCPAddr); ok {
			if tcpAddr.IP == nil || tcpAddr.IP.IsUnspecified() {
				actualAddr = net.JoinHostPort(displayHost, fmt.Sprintf("%d", tcpAddr.Port))
			}
		}
	}
	log.Printf("================================================================")
	log.Printf("W-UI Master %s is running! (standalone=%v, tls=%v, probe=%v)", version.Version, *standalone, *enableTLS, probeEnabled)
	if probeEnabled {
		log.Printf("  Public Probe : http://%s/", actualAddr)
	} else {
		log.Printf("  Public Probe : DISABLED (Pure Proxy Mode; enable anytime in Settings or --set-probe on)")
	}
	log.Printf("  Admin Console: http://%s%s/", actualAddr, adminPath)
	log.Printf("  Friend Portal: http://%s%s/", actualAddr, userPath)
	log.Printf("================================================================")

	var hotRestartExec string
	select {
	case <-ctx.Done():
		log.Println("w-ui-master shutting down cleanly...")
	case execPath := <-hotRestartCh:
		hotRestartExec = execPath
		log.Printf("[updater] hot-restarting w-ui-master in-place: %s", execPath)
		cancelRun()
	}

	shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shCtx)
	subIPDemux.Shutdown(shCtx)
	httpsRT.Stop()
	if agentDone != nil {
		select {
		case <-agentDone:
		case <-time.After(5 * time.Second):
			log.Printf("[standalone-agent] graceful shutdown timed out after 5s")
		}
	}
	closeDBOnce()

	if hotRestartExec != "" {
		time.Sleep(250 * time.Millisecond)
		if err := syscall.Exec(hotRestartExec, os.Args, os.Environ()); err != nil {
			log.Fatalf("[updater] syscall.Exec failed: %v", err)
		}
	}
}

func restoreActiveSkin(ctx context.Context, st *store.Store, mgr *skin.Manager) {
	activeID := st.GetSetting(ctx, store.SettingActiveProbeSkin, "")
	if activeID == "" {
		return
	}
	var rec store.ProbeSkin
	if err := st.ReadDB().WithContext(ctx).First(&rec, "id = ?", activeID).Error; err != nil {
		return
	}
	act, err := mgr.Load(rec.ID, rec.Kind)
	if err != nil {
		log.Printf("[master] skip unavailable active probe skin %s: %v", rec.ID, err)
		return
	}
	mgr.Activate(act)
	log.Printf("[master] restored active custom probe skin: %s (%s)", rec.Name, rec.Kind)
}

func ensureStandaloneNode(ctx context.Context, st *store.Store) (*store.Node, error) {
	pubIPs := checker.DetectPublicIPs(ctx)
	var node store.Node
	err := st.DB().WithContext(ctx).First(&node, "is_standalone = ?", true).Error
	if err == nil {
		patch := map[string]any{}
		if node.Secret == "" {
			sec, _ := protocol.GenerateSecureToken(24)
			node.Secret = sec
			node.SecretHash = protocol.HashToken(sec)
			patch["secret"] = node.Secret
			patch["secret_hash"] = node.SecretHash
		}
		if pubIPs.IPv4 != "" && (node.PublicIPv4 == "" || node.PublicIPv4 == "127.0.0.1") {
			node.PublicIPv4 = pubIPs.IPv4
			patch["public_ipv4"] = pubIPs.IPv4
			patch["has_ipv4"] = true
		}
		if pubIPs.IPv6 != "" && (node.PublicIPv6 == "" || node.PublicIPv6 == "::1") {
			node.PublicIPv6 = pubIPs.IPv6
			patch["public_ipv6"] = pubIPs.IPv6
			patch["has_ipv6"] = true
		}
		if len(patch) > 0 {
			_ = st.DB().WithContext(ctx).Model(&node).Updates(patch).Error
		}
		return &node, nil
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "Local-VPS"
	}
	sec, err := protocol.GenerateSecureToken(24)
	if err != nil {
		return nil, err
	}
	ipv4 := pubIPs.IPv4
	if ipv4 == "" && pubIPs.IPv6 == "" {
		ipv4 = "127.0.0.1"
	}
	region := checker.DetectCountryCode(ctx)
	if region == "" {
		region = "AUTO"
	}
	node = store.Node{
		Name:              host,
		GroupName:         "Default",
		RegionCode:        region,
		Secret:            sec,
		SecretHash:        protocol.HashToken(sec),
		PublicIPv4:        ipv4,
		PublicIPv6:        pubIPs.IPv6,
		HasIPv4:           ipv4 != "",
		HasIPv6:           pubIPs.IPv6 != "",
		TrafficMultiplier: 1.0,
		QuotaResetDay:     1,
		BillingCurrency:   "USD",
		BillingCycle:      "monthly",
		PublicVisible:     true,
		IsStandalone:      true,
	}
	if err := st.DB().WithContext(ctx).Create(&node).Error; err != nil {
		return nil, err
	}
	return &node, nil
}

var (
	realityCacheMu     sync.RWMutex
	realityCacheExpiry time.Time
	realityCacheMap    map[string]string
)

func lookupLocalRealityTarget(st *store.Store, sni string) string {
	key := strings.ToLower(strings.TrimSpace(sni))
	if key == "" {
		return ""
	}
	now := time.Now()
	realityCacheMu.RLock()
	if now.Before(realityCacheExpiry) && realityCacheMap != nil {
		target := realityCacheMap[key]
		realityCacheMu.RUnlock()
		return target
	}
	realityCacheMu.RUnlock()

	// Double-checked write lock prevents thundering-herd SQLite queries on public :443.
	realityCacheMu.Lock()
	defer realityCacheMu.Unlock()
	now = time.Now()
	if now.Before(realityCacheExpiry) && realityCacheMap != nil {
		return realityCacheMap[key]
	}

	fresh := make(map[string]string)
	var localNode store.Node
	if err := st.ReadDB().First(&localNode, "is_standalone = ?", true).Error; err == nil {
		var inbs []store.Inbound
		if err := st.ReadDB().Where("node_id = ? AND enabled = ? AND tls_mode = ?", localNode.ID, true, "reality").Find(&inbs).Error; err == nil {
			for _, inb := range inbs {
				if inb.ListenPort == 443 || inb.ListenPort <= 0 {
					continue
				}
				dom := strings.ToLower(strings.TrimSpace(inb.SNIOrDomain))
				if h, _, err := net.SplitHostPort(dom); err == nil {
					dom = h
				}
				if dom != "" {
					fresh[dom] = fmt.Sprintf("127.0.0.1:%d", inb.ListenPort)
				}
			}
		}
	}

	realityCacheMap = fresh
	realityCacheExpiry = now.Add(5 * time.Second)
	return fresh[key]
}
