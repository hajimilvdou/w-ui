package api

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/agent/checker"
	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// AutoRenewExpiringCerts scans ACME-managed certificates with AutoRenew=true expiring within 30 days,
// renews them using their configured challenge/DNS provider, refreshes TLSManager, and re-deploys
// to matching TLS inbounds when AutoDeploy=true.
func AutoRenewExpiringCerts(ctx context.Context, st *store.Store, tlsMgr *gateway.TLSManager, h *hub.Hub) {
	if st == nil || tlsMgr == nil {
		return
	}
	var rows []store.ManagedCertificate
	if err := st.DB().WithContext(ctx).
		Where("auto_renew = ? AND challenge_type <> ?", true, "upload").
		Find(&rows).Error; err != nil {
		return
	}
	now := time.Now().UTC()
	for i := range rows {
		cert := rows[i]
		if cert.NotAfter != nil && cert.NotAfter.Sub(now) > 30*24*time.Hour {
			continue
		}
		var sans []string
		_ = json.Unmarshal([]byte(cert.SANsJSON), &sans)
		if len(sans) == 0 {
			sans = []string{cert.Domain}
		}
		var provType string
		creds := map[string]string{}
		if cert.ChallengeType == "dns01" {
			if cert.DNSProviderID > 0 {
				var prov store.DNSProvider
				if err := st.DB().WithContext(ctx).First(&prov, cert.DNSProviderID).Error; err == nil {
					provType = prov.ProviderType
					_ = json.Unmarshal([]byte(prov.CredentialsJSON), &creds)
				}
			}
			if provType == "" {
				if cf := strings.TrimSpace(st.GetSetting(ctx, store.SettingCFToken, "")); cf != "" {
					provType = "cloudflare"
					creds["api_token"] = cf
				}
			}
		}

		issueCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		certPEM, keyPEM, shaHex, _, err := tlsMgr.IssueCertWithOptions(issueCtx, gateway.IssueCertOptions{
			Domains:         sans,
			Email:           cert.Email,
			CAProvider:      cert.CAProvider,
			ChallengeType:   cert.ChallengeType,
			DNSProviderType: provType,
			DNSCredentials:  creds,
		})
		cancel()
		if err != nil {
			log.Printf("[certs] auto-renew failed for %s: %v", cert.Domain, err)
			cert.LastError = err.Error()
			_ = st.DB().WithContext(ctx).Save(&cert).Error
			continue
		}
		_, issuer, _, nextSans, nb, na, _, _ := gateway.ParseCertFullMeta([]byte(certPEM))
		if len(nextSans) > 0 {
			if b, merr := json.Marshal(nextSans); merr == nil {
				cert.SANsJSON = string(b)
			}
		}
		nbCopy, naCopy := nb, na
		cert.CertPEM = certPEM
		cert.KeyPEM = keyPEM
		cert.Issuer = issuer
		cert.SHA256 = shaHex
		cert.NotBefore = &nbCopy
		cert.NotAfter = &naCopy
		cert.Status = "active"
		cert.LastError = ""
		_ = st.DB().WithContext(ctx).Save(&cert).Error
		SyncCustomCertsToTLS(ctx, st, tlsMgr)
		if cert.AutoDeploy {
			deployCertToMatchingInbounds(ctx, st, h, &cert)
		}
		log.Printf("[certs] auto-renewed certificate for %s (valid until %s)", cert.Domain, na.Format("2006-01-02"))
	}
}

// SyncCustomCertsToTLS loads all persisted ManagedCertificate rows from SQLite into TLSManager's in-memory SNI map.
func SyncCustomCertsToTLS(ctx context.Context, st *store.Store, tlsMgr *gateway.TLSManager) {
	if st == nil || tlsMgr == nil {
		return
	}
	var rows []store.ManagedCertificate
	if err := st.ReadDB().WithContext(ctx).Order("id asc").Find(&rows).Error; err != nil {
		return
	}
	entries := make([]gateway.CustomCertEntry, 0, len(rows))
	for _, r := range rows {
		if strings.TrimSpace(r.CertPEM) == "" || strings.TrimSpace(r.KeyPEM) == "" {
			continue
		}
		var sans []string
		_ = json.Unmarshal([]byte(r.SANsJSON), &sans)
		doms := append([]string{r.Domain}, sans...)
		entries = append(entries, gateway.CustomCertEntry{
			Domains: doms,
			CertPEM: r.CertPEM,
			KeyPEM:  r.KeyPEM,
		})
	}
	tlsMgr.LoadCustomCerts(entries)
}

func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 4 {
		if s == "" {
			return ""
		}
		return "****"
	}
	if len(s) <= 8 {
		return s[:2] + "****" + s[len(s)-2:]
	}
	return s[:4] + "****" + s[len(s)-4:]
}

func certCoversDomain(certDomain string, sans []string, target string) bool {
	target = strings.ToLower(strings.TrimSpace(target))
	if target == "" {
		return false
	}
	all := append([]string{certDomain}, sans...)
	for _, d := range all {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" {
			continue
		}
		if d == target {
			return true
		}
		if strings.HasPrefix(d, "*.") {
			suffix := d[1:] // ".example.com"
			if strings.HasSuffix(target, suffix) && !strings.Contains(strings.TrimSuffix(target, suffix), ".") {
				return true
			}
		}
	}
	return false
}

func decodeMaybeBase64PEM(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "-----BEGIN ") {
		return s
	}
	if decoded, err := base64.StdEncoding.DecodeString(s); err == nil && strings.Contains(string(decoded), "-----BEGIN ") {
		return strings.TrimSpace(string(decoded))
	}
	return s
}

func deployCertToMatchingInbounds(ctx context.Context, st *store.Store, h *hub.Hub, cert *store.ManagedCertificate) int {
	if cert == nil || strings.TrimSpace(cert.CertPEM) == "" || strings.TrimSpace(cert.KeyPEM) == "" {
		return 0
	}
	var sans []string
	_ = json.Unmarshal([]byte(cert.SANsJSON), &sans)

	var inbounds []store.Inbound
	if err := st.ReadDB().WithContext(ctx).Find(&inbounds).Error; err != nil {
		return 0
	}
	updatedNodeIDs := make(map[uint]bool)
	updatedCount := 0
	for _, inb := range inbounds {
		proto := strings.ToLower(strings.TrimSpace(inb.Protocol))
		isTLS := proto == "hysteria2" || proto == "anytls" || strings.EqualFold(inb.TLSMode, "tls")
		if !isTLS || !certCoversDomain(cert.Domain, sans, inb.SNIOrDomain) {
			continue
		}
		settings := map[string]any{}
		if strings.TrimSpace(inb.SettingsJSON) != "" {
			_ = json.Unmarshal([]byte(inb.SettingsJSON), &settings)
		}
		src := "acme"
		if cert.ChallengeType == "upload" {
			src = "custom"
		}
		settings["tlsCertSource"] = src
		settings["autoTlsCert"] = false
		settings["tlsCertPem"] = cert.CertPEM
		settings["tlsKeyPem"] = cert.KeyPEM
		settings["certSha256"] = cert.SHA256
		delete(settings, "certFile")
		delete(settings, "keyFile")
		b, err := json.Marshal(settings)
		if err != nil {
			continue
		}
		if err := st.DB().WithContext(ctx).Model(&store.Inbound{}).Where("id = ?", inb.ID).Update("settings_json", string(b)).Error; err == nil {
			updatedNodeIDs[inb.NodeID] = true
			updatedCount++
		}
	}
	for nodeID := range updatedNodeIDs {
		bumpNodeVersionAndSync(ctx, st, h, nodeID)
	}
	return updatedCount
}

func upsertManagedCert(ctx context.Context, st *store.Store, tlsMgr *gateway.TLSManager, cert *store.ManagedCertificate) error {
	wantAutoRenew := cert.AutoRenew
	wantAutoDeploy := cert.AutoDeploy
	var existing store.ManagedCertificate
	err := st.DB().WithContext(ctx).Where("domain = ?", cert.Domain).First(&existing).Error
	if err == nil {
		cert.ID = existing.ID
		cert.CreatedAt = existing.CreatedAt
		if err := st.DB().WithContext(ctx).Save(cert).Error; err != nil {
			return err
		}
	} else {
		if err := st.DB().WithContext(ctx).Create(cert).Error; err != nil {
			return err
		}
		// GORM populates default:true back onto zero-value bool struct fields during Create();
		// restore and persist the caller's exact boolean flags.
		cert.AutoRenew = wantAutoRenew
		cert.AutoDeploy = wantAutoDeploy
		_ = st.DB().WithContext(ctx).Model(cert).Updates(map[string]any{
			"auto_renew":  wantAutoRenew,
			"auto_deploy": wantAutoDeploy,
		}).Error
	}
	SyncCustomCertsToTLS(ctx, st, tlsMgr)
	return nil
}

func reloadGatewayAndTLS(ctx context.Context, deps AdminDeps) {
	if deps.Store == nil {
		return
	}
	probeDom := deps.Store.GetSetting(ctx, store.SettingProbeDomain, "")
	panelDom := deps.Store.GetSetting(ctx, store.SettingPanelDomain, "")
	adminPath := deps.Store.GetSetting(ctx, store.SettingAdminPath, "/w-admin")
	userPath := deps.Store.GetSetting(ctx, store.SettingUserPath, "/u-box")
	cfToken := deps.Store.GetSetting(ctx, store.SettingCFToken, "")
	if deps.Gateway != nil {
		deps.Gateway.UpdateConfig(&gateway.DomainConfig{
			ProbeDomain:   probeDom,
			PanelDomain:   panelDom,
			AdminPath:     adminPath,
			UserPath:      userPath,
			ProbeDisabled: !deps.Store.IsProbeEnabled(ctx),
		})
	}
	if deps.TLS != nil {
		SyncCustomCertsToTLS(ctx, deps.Store, deps.TLS)
		if deps.Store.GetSetting(ctx, store.SettingExternalHTTPS, "false") != "true" &&
			deps.Store.GetSetting(ctx, store.SettingIngressMode, "mode_a") != "mode_b_external_nginx" {
			go func() {
				_ = deps.TLS.ApplyDomains(context.Background(), probeDom, panelDom, cfToken)
			}()
		}
	}
	if deps.SubIPCert != nil {
		deps.SubIPCert.Reevaluate(ctx)
	}
}

func buildHTTPSStatus(ctx context.Context, deps AdminDeps, rows []store.ManagedCertificate) gateway.HTTPSRuntimeStatus {
	st := deps.Store
	mode := st.GetSetting(ctx, store.SettingIngressMode, "mode_a")
	if mode == "mode_c_sni_mux" {
		mode = "mode_c"
	}
	httpsAddr := st.GetSetting(ctx, store.SettingHTTPSListenAddr, ":443")
	probeDom := strings.ToLower(strings.TrimSpace(st.GetSetting(ctx, store.SettingProbeDomain, "")))
	panelDom := strings.ToLower(strings.TrimSpace(st.GetSetting(ctx, store.SettingPanelDomain, "")))
	bound := make([]string, 0, 2)
	if probeDom != "" {
		bound = append(bound, probeDom)
	}
	if panelDom != "" && panelDom != probeDom {
		bound = append(bound, panelDom)
	}
	certReady := false
	matchedDom := ""
	if len(bound) > 0 {
		allCovered := true
		for _, target := range bound {
			covered := false
			for _, row := range rows {
				if row.NotAfter != nil && time.Until(*row.NotAfter) <= 0 {
					continue
				}
				var sans []string
				_ = json.Unmarshal([]byte(row.SANsJSON), &sans)
				if certCoversDomain(row.Domain, sans, target) {
					covered = true
					if matchedDom == "" {
						matchedDom = row.Domain
					}
					break
				}
			}
			if !covered {
				allCovered = false
				break
			}
		}
		certReady = allCovered
	}
	if deps.HTTPSRuntime != nil {
		return deps.HTTPSRuntime.Status(mode, httpsAddr, bound, certReady, matchedDom)
	}
	return gateway.HTTPSRuntimeStatus{
		Active:         false,
		Mode:           mode,
		HTTPSAddr:      httpsAddr,
		HTTPAddr:       ":80",
		BoundDomains:   bound,
		CertReady:      certReady,
		MatchedCertDom: matchedDom,
	}
}

func registerCertAndDNSRoutes(r chi.Router, pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub

	// Optional API-Token-authenticated certificate upload endpoint (supports external acme.sh / CI hooks matching reference).
	r.Post("/api/certs/upload-api", func(w http.ResponseWriter, req *http.Request) {
		ctx := req.Context()
		if deps.Auth != nil {
			if err := deps.Auth.CheckLoginAllowed(ctx, req); err != nil {
				writeErr(w, http.StatusTooManyRequests, err.Error())
				return
			}
		}
		wantTok := strings.TrimSpace(st.GetSetting(ctx, store.SettingCertAPIToken, ""))
		authHdr := strings.TrimSpace(req.Header.Get("Authorization"))
		gotTok := strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
		if wantTok == "" || gotTok == "" || subtle.ConstantTimeCompare([]byte(gotTok), []byte(wantTok)) != 1 {
			if deps.Auth != nil {
				deps.Auth.RecordLoginFailure(ctx, req)
			}
			writeErr(w, http.StatusUnauthorized, "invalid API token")
			return
		}
		if deps.Auth != nil {
			deps.Auth.ClearLoginFailures(req)
		}
		handleCertUpload(w, req, deps)
	})

	// ---- Certificates Listing & Summary ----
	pr.Get("/api/certs", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		rdb := st.ReadDB().WithContext(ctx)
		var rows []store.ManagedCertificate
		_ = rdb.Omit("CertPEM", "KeyPEM").Order("id desc").Find(&rows).Error

		// Merge any CertMagic disk-cached certs that haven't been indexed into SQLite yet.
		byDomain := make(map[string]bool, len(rows))
		for _, row := range rows {
			byDomain[strings.ToLower(row.Domain)] = true
		}
		if deps.TLS != nil {
			for _, disk := range deps.TLS.ListManagedCerts() {
				dlow := strings.ToLower(disk.Domain)
				if byDomain[dlow] {
					continue
				}
				if cpem, kpem, sha, _, err := deps.TLS.ExportManagedCertPEM(disk.Domain); err == nil {
					_, issuer, _, sans, nb, na, _, _ := gateway.ParseCertFullMeta([]byte(cpem))
					sansB, _ := json.Marshal(sans)
					nbCopy, naCopy := nb, na
					rec := store.ManagedCertificate{
						Domain:        disk.Domain,
						SANsJSON:      string(sansB),
						CAProvider:    "letsencrypt",
						ChallengeType: "http01",
						AutoRenew:     true,
						CertPEM:       cpem,
						KeyPEM:        kpem,
						Issuer:        issuer,
						SHA256:        sha,
						NotBefore:     &nbCopy,
						NotAfter:      &naCopy,
						Status:        "active",
					}
					_ = upsertManagedCert(ctx, st, deps.TLS, &rec)
					rec.CertPEM = ""
					rec.KeyPEM = ""
					rows = append(rows, rec)
					byDomain[dlow] = true
				}
			}
		}

		// Load provider name map + inbound bindings + panel domains
		var provs []store.DNSProvider
		_ = rdb.Select("id, name, provider_type").Order("id asc").Find(&provs).Error
		provName := make(map[uint]string, len(provs))
		hasCFProv := false
		for _, p := range provs {
			provName[p.ID] = p.Name
			if p.ProviderType == "cloudflare" {
				hasCFProv = true
			}
		}
		var inbounds []store.Inbound
		_ = rdb.Select("id, protocol, tls_mode, sni_or_domain").Find(&inbounds).Error
		probeDom := strings.ToLower(strings.TrimSpace(st.GetSetting(ctx, store.SettingProbeDomain, "")))
		panelDom := strings.ToLower(strings.TrimSpace(st.GetSetting(ctx, store.SettingPanelDomain, "")))

		out := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			var sans []string
			_ = json.Unmarshal([]byte(row.SANsJSON), &sans)
			daysLeft := 0
			notAfterStr := ""
			if row.NotAfter != nil {
				daysLeft = int(time.Until(*row.NotAfter).Hours() / 24)
				notAfterStr = row.NotAfter.Format("2006-01-02")
			}
			status := row.Status
			if row.NotAfter != nil {
				if daysLeft <= 0 {
					status = "expired"
				} else if daysLeft <= 15 {
					status = "expiring"
				} else if status == "" {
					status = "active"
				}
			}
			boundNodes := 0
			for _, inb := range inbounds {
				p := strings.ToLower(inb.Protocol)
				if (p == "hysteria2" || p == "anytls" || strings.EqualFold(inb.TLSMode, "tls")) &&
					certCoversDomain(row.Domain, sans, inb.SNIOrDomain) {
					boundNodes++
				}
			}
			boundPanel := (probeDom != "" && certCoversDomain(row.Domain, sans, probeDom)) ||
				(panelDom != "" && certCoversDomain(row.Domain, sans, panelDom))

			out = append(out, map[string]any{
				"id":                row.ID,
				"domain":            row.Domain,
				"sans":              sans,
				"email":             row.Email,
				"ca_provider":       row.CAProvider,
				"challenge_type":    row.ChallengeType,
				"dns_provider_id":   row.DNSProviderID,
				"dns_provider_name": provName[row.DNSProviderID],
				"include_wildcard":  row.IncludeWildcard,
				"auto_renew":        row.AutoRenew,
				"auto_deploy":       row.AutoDeploy,
				"issuer":            row.Issuer,
				"sha256":            row.SHA256,
				"not_after":         notAfterStr,
				"days_left":         daysLeft,
				"status":            status,
				"last_error":        row.LastError,
				"bound_nodes":       boundNodes,
				"bound_panel":       boundPanel,
				"created_at":        row.CreatedAt,
			})
		}

		extHTTPS := st.GetSetting(ctx, store.SettingExternalHTTPS, "false") == "true" ||
			st.GetSetting(ctx, store.SettingIngressMode, "mode_a") == "mode_b_external_nginx"

		writeJSON(w, http.StatusOK, map[string]any{
			"certs":                out,
			"external_https_proxy": extHTTPS,
			"cert_api_token":       st.GetSetting(ctx, store.SettingCertAPIToken, ""),
			"has_cf_token":         hasCFProv || strings.TrimSpace(st.GetSetting(ctx, store.SettingCFToken, "")) != "",
			"dns_provider_count":   len(provs),
			"https_status":         buildHTTPSStatus(ctx, deps, rows),
		})
	})

	// ---- Live Built-In HTTPS Runtime Status / Dynamic Enable / Disable ----
	pr.Get("/api/certs/https-status", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var rows []store.ManagedCertificate
		_ = st.ReadDB().WithContext(ctx).Omit("CertPEM", "KeyPEM").Find(&rows).Error
		writeJSON(w, http.StatusOK, buildHTTPSStatus(ctx, deps, rows))
	})

	pr.Post("/api/certs/https/enable", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req struct {
			Mode      string `json:"mode"`
			HTTPSAddr string `json:"https_addr"`
		}
		_ = readJSON(r, &req)

		probeDom := strings.ToLower(strings.TrimSpace(st.GetSetting(ctx, store.SettingProbeDomain, "")))
		panelDom := strings.ToLower(strings.TrimSpace(st.GetSetting(ctx, store.SettingPanelDomain, "")))
		if probeDom == "" && panelDom == "" {
			writeErr(w, http.StatusBadRequest, "请先在「第二步」填写并保存至少一个域名，再开启内置 HTTPS 服务")
			return
		}

		mode := strings.ToLower(strings.TrimSpace(req.Mode))
		if mode == "" {
			mode = st.GetSetting(ctx, store.SettingIngressMode, "mode_a")
		}
		if mode == "mode_c_sni_mux" {
			mode = "mode_c"
		}
		if mode == "mode_b_external_nginx" {
			if err := st.SetSettings(ctx, map[string]string{
				store.SettingIngressMode:    "mode_b_external_nginx",
				store.SettingExternalHTTPS:  "true",
				store.SettingHTTPSAutoStart: "false",
			}); err != nil {
				writeErr(w, http.StatusInternalServerError, "保存反代模式设置失败: "+err.Error())
				return
			}
			if deps.HTTPSRuntime != nil {
				deps.HTTPSRuntime.Stop()
			}
			if deps.SubIPCert != nil {
				deps.SubIPCert.Reevaluate(ctx)
			}
			var rows []store.ManagedCertificate
			_ = st.ReadDB().WithContext(ctx).Omit("CertPEM", "KeyPEM").Find(&rows).Error
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":           true,
				"message":      "已切换为外部反代模式（内置 HTTPS 已停用，请由 Nginx/宝塔/Caddy 接管 443）",
				"https_status": buildHTTPSStatus(ctx, deps, rows),
			})
			return
		}

		addr := strings.TrimSpace(req.HTTPSAddr)
		if addr == "" {
			addr = st.GetSetting(ctx, store.SettingHTTPSListenAddr, ":443")
		}
		if addr == "" {
			addr = ":443"
		}
		if !strings.Contains(addr, ":") {
			addr = ":" + addr
		}

		SyncCustomCertsToTLS(ctx, st, deps.TLS)
		reloadGatewayAndTLS(ctx, deps)

		if deps.HTTPSRuntime == nil {
			writeErr(w, http.StatusServiceUnavailable, "内置 HTTPS 运行时未初始化")
			return
		}
		if err := deps.HTTPSRuntime.StartAndPersist(mode, addr, "", func() error {
			return st.SetSettings(ctx, map[string]string{
				store.SettingIngressMode:     mode,
				store.SettingExternalHTTPS:   "false",
				store.SettingHTTPSAutoStart:  "true",
				store.SettingHTTPSListenAddr: addr,
			})
		}); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if deps.SubIPCert != nil {
			deps.SubIPCert.Reevaluate(ctx)
		}

		var rows []store.ManagedCertificate
		_ = st.ReadDB().WithContext(ctx).Omit("CertPEM", "KeyPEM").Find(&rows).Error
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           true,
			"message":      fmt.Sprintf("内置 HTTPS 服务已热启动（监听 %s），现在可直接用 https:// 域名登录", addr),
			"https_status": buildHTTPSStatus(ctx, deps, rows),
		})
	})

	pr.Post("/api/certs/https/disable", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if err := st.SetSetting(ctx, store.SettingHTTPSAutoStart, "false"); err != nil {
			writeErr(w, http.StatusInternalServerError, "保存 HTTPS 停用状态失败: "+err.Error())
			return
		}
		if deps.HTTPSRuntime != nil {
			deps.HTTPSRuntime.Stop()
		}
		if deps.SubIPCert != nil {
			deps.SubIPCert.Reevaluate(ctx)
		}
		var rows []store.ManagedCertificate
		_ = st.ReadDB().WithContext(ctx).Omit("CertPEM", "KeyPEM").Find(&rows).Error
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           true,
			"message":      "已停止内置 HTTPS 监听（原 HTTP 管理端口仍正常可用）",
			"https_status": buildHTTPSStatus(ctx, deps, rows),
		})
	})

	// ---- Apply / Issue Full ACME Certificate (Wildcard / DNS-01 / HTTP-01 / Multi-CA) ----
	pr.Post("/api/certs/apply", func(w http.ResponseWriter, r *http.Request) {
		if deps.TLS == nil {
			writeErr(w, http.StatusServiceUnavailable, "TLS 证书引擎未初始化")
			return
		}
		var req struct {
			Domain          string `json:"domain"`
			Email           string `json:"email"`
			CAProvider      string `json:"ca_provider"`
			ChallengeType   string `json:"challenge_type"`
			DNSProviderID   uint   `json:"dns_provider_id"`
			IncludeWildcard bool   `json:"include_wildcard"`
			AutoRenew       bool   `json:"auto_renew"`
			AutoDeploy      bool   `json:"auto_deploy"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		dom := strings.ToLower(strings.TrimSpace(req.Domain))
		if dom == "" || !strings.Contains(dom, ".") {
			writeErr(w, http.StatusBadRequest, "请填写有效的自有域名（如 example.com 或 *.example.com）")
			return
		}
		challenge := strings.ToLower(strings.TrimSpace(req.ChallengeType))
		if challenge == "" {
			challenge = "dns01"
		}
		domains := []string{dom}
		if req.IncludeWildcard && !strings.HasPrefix(dom, "*.") {
			domains = append(domains, "*."+dom)
		}
		for _, d := range domains {
			if strings.HasPrefix(d, "*.") && challenge != "dns01" {
				writeErr(w, http.StatusBadRequest, "泛域名通配符证书（*.domain）只能使用 DNS-01 验证方式")
				return
			}
		}

		ctx := r.Context()
		var provType string
		creds := map[string]string{}
		if challenge == "dns01" {
			if req.DNSProviderID > 0 {
				var prov store.DNSProvider
				if err := st.DB().WithContext(ctx).First(&prov, req.DNSProviderID).Error; err != nil {
					writeErr(w, http.StatusBadRequest, "所选 DNS 提供商不存在")
					return
				}
				provType = prov.ProviderType
				_ = json.Unmarshal([]byte(prov.CredentialsJSON), &creds)
			} else if cf := strings.TrimSpace(st.GetSetting(ctx, store.SettingCFToken, "")); cf != "" {
				provType = "cloudflare"
				creds["api_token"] = cf
			} else {
				writeErr(w, http.StatusBadRequest, "DNS-01 验证需要先选择或新增一个 DNS 提供商凭证")
				return
			}
		}

		issueCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
		certPEM, keyPEM, shaHex, sum, err := deps.TLS.IssueCertWithOptions(issueCtx, gateway.IssueCertOptions{
			Domains:         domains,
			Email:           strings.TrimSpace(req.Email),
			CAProvider:      req.CAProvider,
			ChallengeType:   challenge,
			DNSProviderType: provType,
			DNSCredentials:  creds,
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}

		_, issuer, _, sans, nb, na, daysLeft, _ := gateway.ParseCertFullMeta([]byte(certPEM))
		if len(sans) == 0 {
			sans = domains
		}
		sansB, _ := json.Marshal(sans)
		nbCopy, naCopy := nb, na
		caName := strings.TrimSpace(req.CAProvider)
		if caName == "" {
			caName = "letsencrypt"
		}
		rec := store.ManagedCertificate{
			Domain:          dom,
			SANsJSON:        string(sansB),
			Email:           strings.TrimSpace(req.Email),
			CAProvider:      caName,
			ChallengeType:   challenge,
			DNSProviderID:   req.DNSProviderID,
			IncludeWildcard: req.IncludeWildcard || strings.HasPrefix(dom, "*."),
			AutoRenew:       req.AutoRenew,
			AutoDeploy:      req.AutoDeploy,
			CertPEM:         certPEM,
			KeyPEM:          keyPEM,
			Issuer:          issuer,
			SHA256:          shaHex,
			NotBefore:       &nbCopy,
			NotAfter:        &naCopy,
			Status:          "active",
		}
		if err := upsertManagedCert(ctx, st, deps.TLS, &rec); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if deps.SubIPCert != nil {
			deps.SubIPCert.Reevaluate(ctx)
		}

		deployedNodes := 0
		if req.AutoDeploy {
			deployedNodes = deployCertToMatchingInbounds(ctx, st, h, &rec)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"id":             rec.ID,
			"domain":         rec.Domain,
			"sans":           sans,
			"issuer":         issuer,
			"sha256":         shaHex,
			"not_after":      na.Format("2006-01-02"),
			"days_left":      daysLeft,
			"deployed_nodes": deployedNodes,
			"summary":        sum,
		})
	})

	// ---- Quick Issue / Reuse for NodesPage & DroolMode (backwards-compatible) ----
	pr.Post("/api/certs/issue", func(w http.ResponseWriter, r *http.Request) {
		if deps.TLS == nil {
			writeErr(w, http.StatusServiceUnavailable, "TLS 证书引擎未初始化")
			return
		}
		var req struct {
			Domain string `json:"domain"`
		}
		if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Domain) == "" {
			writeErr(w, http.StatusBadRequest, "请填写要申请正规证书的自有域名")
			return
		}
		ctx := r.Context()
		dom := strings.ToLower(strings.TrimSpace(req.Domain))

		// First check if SQLite already has a valid certificate covering this domain (exact or wildcard!).
		var savedCerts []store.ManagedCertificate
		_ = st.DB().WithContext(ctx).Order("id desc").Find(&savedCerts).Error
		for _, c := range savedCerts {
			if strings.TrimSpace(c.CertPEM) == "" || strings.TrimSpace(c.KeyPEM) == "" {
				continue
			}
			var sans []string
			_ = json.Unmarshal([]byte(c.SANsJSON), &sans)
			if certCoversDomain(c.Domain, sans, dom) {
				daysLeft := 0
				notAfterStr := ""
				if c.NotAfter != nil {
					daysLeft = int(time.Until(*c.NotAfter).Hours() / 24)
					notAfterStr = c.NotAfter.Format("2006-01-02")
				}
				if daysLeft > 7 || c.NotAfter == nil {
					writeJSON(w, http.StatusOK, map[string]any{
						"ok":       true,
						"domain":   dom,
						"cert_pem": c.CertPEM,
						"key_pem":  c.KeyPEM,
						"sha256":   c.SHA256,
						"reused":   true,
						"summary": gateway.ManagedCertSummary{
							Domain:   c.Domain,
							SANs:     sans,
							Issuer:   c.Issuer,
							NotAfter: notAfterStr,
							DaysLeft: daysLeft,
							SHA256:   c.SHA256,
						},
					})
					return
				}
			}
		}

		// Otherwise issue via configured DNS provider (Cloudflare or saved DNSProvider) or HTTP-01.
		cfToken := strings.TrimSpace(st.GetSetting(ctx, store.SettingCFToken, ""))
		var firstProv store.DNSProvider
		hasProv := st.DB().WithContext(ctx).Order("id asc").First(&firstProv).Error == nil

		issueCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()

		var certPEM, keyPEM, shaHex string
		var summary gateway.ManagedCertSummary
		var err error
		if hasProv {
			creds := map[string]string{}
			_ = json.Unmarshal([]byte(firstProv.CredentialsJSON), &creds)
			certPEM, keyPEM, shaHex, summary, err = deps.TLS.IssueCertWithOptions(issueCtx, gateway.IssueCertOptions{
				Domains:         []string{dom},
				CAProvider:      "letsencrypt",
				ChallengeType:   "dns01",
				DNSProviderType: firstProv.ProviderType,
				DNSCredentials:  creds,
			})
		} else {
			certPEM, keyPEM, shaHex, summary, err = deps.TLS.IssueDomainCertPEM(issueCtx, dom, cfToken)
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}

		_, issuer, _, sans, nb, na, _, _ := gateway.ParseCertFullMeta([]byte(certPEM))
		sansB, _ := json.Marshal(sans)
		nbCopy, naCopy := nb, na
		rec := store.ManagedCertificate{
			Domain:     dom,
			SANsJSON:   string(sansB),
			CAProvider: "letsencrypt",
			ChallengeType: func() string {
				if hasProv || cfToken != "" {
					return "dns01"
				}
				return "http01"
			}(),
			DNSProviderID: firstProv.ID,
			AutoRenew:     true,
			CertPEM:       certPEM,
			KeyPEM:        keyPEM,
			Issuer:        issuer,
			SHA256:        shaHex,
			NotBefore:     &nbCopy,
			NotAfter:      &naCopy,
			Status:        "active",
		}
		_ = upsertManagedCert(ctx, st, deps.TLS, &rec)

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"domain":   summary.Domain,
			"cert_pem": certPEM,
			"key_pem":  keyPEM,
			"sha256":   shaHex,
			"summary":  summary,
		})
	})

	// ---- Manual PEM / API Certificate Upload ----
	pr.Post("/api/certs/upload", func(w http.ResponseWriter, r *http.Request) {
		handleCertUpload(w, r, deps)
	})

	// ---- Validate PEM Certificate & Private Key ----
	pr.Post("/api/certs/validate", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			CertPEM  string `json:"cert_pem"`
			KeyPEM   string `json:"key_pem"`
			CertFile string `json:"cert_file"`
			KeyFile  string `json:"key_file"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		if strings.TrimSpace(req.CertPEM) == "" && strings.TrimSpace(req.KeyPEM) == "" &&
			(strings.TrimSpace(req.CertFile) != "" || strings.TrimSpace(req.KeyFile) != "") {
			writeErr(w, http.StatusBadRequest, "出于安全考虑已禁用读取服务器本地路径，请直接粘贴 PEM 证书与私钥内容")
			return
		}
		cb := []byte(decodeMaybeBase64PEM(req.CertPEM))
		kb := []byte(decodeMaybeBase64PEM(req.KeyPEM))
		if len(cb) == 0 || len(kb) == 0 {
			writeErr(w, http.StatusBadRequest, "请提供完整的 PEM 证书与私钥内容")
			return
		}
		if _, err := tls.X509KeyPair(cb, kb); err != nil {
			writeErr(w, http.StatusBadRequest, "证书与私钥不匹配或格式有误: "+err.Error())
			return
		}
		shaHex, issuer, cn, sans, _, notAfter, daysLeft, err := gateway.ParseCertFullMeta(cb)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"sha256":      shaHex,
			"issuer":      issuer,
			"common_name": cn,
			"sans":        sans,
			"not_after":   notAfter.Format("2006-01-02"),
			"days_left":   daysLeft,
		})
	})

	// ---- Single Certificate Actions: Get PEM / Renew / Deploy / Delete ----
	pr.Get("/api/certs/{id}/pem", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var cert store.ManagedCertificate
		if err := st.ReadDB().WithContext(r.Context()).First(&cert, id).Error; err != nil {
			writeErr(w, http.StatusNotFound, "证书不存在")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":       cert.ID,
			"domain":   cert.Domain,
			"cert_pem": cert.CertPEM,
			"key_pem":  cert.KeyPEM,
			"sha256":   cert.SHA256,
		})
	})

	pr.Post("/api/certs/{id}/deploy", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := parseID(chi.URLParam(r, "id"))
		var cert store.ManagedCertificate
		if err := st.ReadDB().WithContext(ctx).First(&cert, id).Error; err != nil {
			writeErr(w, http.StatusNotFound, "证书不存在")
			return
		}
		var req struct {
			DeployNodes bool `json:"deploy_nodes"`
			BindPanel   bool `json:"bind_panel"`
		}
		_ = readJSON(r, &req)
		if !req.DeployNodes && !req.BindPanel {
			req.DeployNodes = true
		}
		if req.BindPanel && strings.HasPrefix(strings.TrimSpace(cert.Domain), "*.") {
			writeErr(w, http.StatusBadRequest, "通配符证书（*.domain）无法直接作为面板访问域名，请先在设置中填写具体子域名")
			return
		}

		SyncCustomCertsToTLS(ctx, st, deps.TLS)
		nodesUpdated := 0
		if req.DeployNodes {
			nodesUpdated = deployCertToMatchingInbounds(ctx, st, h, &cert)
		}
		panelBoundDomain := ""
		if req.BindPanel {
			targetDom := strings.TrimSpace(cert.Domain)
			if targetDom != "" {
				_ = st.SetSetting(ctx, store.SettingProbeDomain, targetDom)
				panelBoundDomain = targetDom
				reloadGatewayAndTLS(ctx, deps)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                 true,
			"deployed_nodes":     nodesUpdated,
			"panel_bound_domain": panelBoundDomain,
		})
	})

	pr.Post("/api/certs/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
		if deps.TLS == nil {
			writeErr(w, http.StatusServiceUnavailable, "TLS 证书引擎未初始化")
			return
		}
		ctx := r.Context()
		id := parseID(chi.URLParam(r, "id"))
		var cert store.ManagedCertificate
		if err := st.DB().WithContext(ctx).First(&cert, id).Error; err != nil {
			writeErr(w, http.StatusNotFound, "证书不存在")
			return
		}
		if cert.ChallengeType == "upload" {
			writeErr(w, http.StatusBadRequest, "手动上传的证书不支持 ACME 自动续期，请重新上传新版 PEM")
			return
		}
		var sans []string
		_ = json.Unmarshal([]byte(cert.SANsJSON), &sans)
		if len(sans) == 0 {
			sans = []string{cert.Domain}
		}
		var provType string
		creds := map[string]string{}
		if cert.ChallengeType == "dns01" {
			if cert.DNSProviderID > 0 {
				var prov store.DNSProvider
				if err := st.ReadDB().WithContext(ctx).First(&prov, cert.DNSProviderID).Error; err == nil {
					provType = prov.ProviderType
					_ = json.Unmarshal([]byte(prov.CredentialsJSON), &creds)
				}
			}
			if provType == "" {
				if cf := strings.TrimSpace(st.GetSetting(ctx, store.SettingCFToken, "")); cf != "" {
					provType = "cloudflare"
					creds["api_token"] = cf
				}
			}
		}

		issueCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
		certPEM, keyPEM, shaHex, _, err := deps.TLS.IssueCertWithOptions(issueCtx, gateway.IssueCertOptions{
			Domains:         sans,
			Email:           cert.Email,
			CAProvider:      cert.CAProvider,
			ChallengeType:   cert.ChallengeType,
			DNSProviderType: provType,
			DNSCredentials:  creds,
		})
		if err != nil {
			cert.LastError = err.Error()
			_ = st.DB().WithContext(ctx).Save(&cert).Error
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		_, issuer, _, nextSans, nb, na, daysLeft, _ := gateway.ParseCertFullMeta([]byte(certPEM))
		if len(nextSans) > 0 {
			b, _ := json.Marshal(nextSans)
			cert.SANsJSON = string(b)
		}
		nbCopy, naCopy := nb, na
		cert.CertPEM = certPEM
		cert.KeyPEM = keyPEM
		cert.Issuer = issuer
		cert.SHA256 = shaHex
		cert.NotBefore = &nbCopy
		cert.NotAfter = &naCopy
		cert.Status = "active"
		cert.LastError = ""
		_ = st.DB().WithContext(ctx).Save(&cert).Error
		SyncCustomCertsToTLS(ctx, st, deps.TLS)

		deployed := 0
		if cert.AutoDeploy {
			deployed = deployCertToMatchingInbounds(ctx, st, h, &cert)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"not_after":      na.Format("2006-01-02"),
			"days_left":      daysLeft,
			"deployed_nodes": deployed,
		})
	})

	pr.Delete("/api/certs/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := parseID(chi.URLParam(r, "id"))
		if err := st.DB().WithContext(ctx).Delete(&store.ManagedCertificate{}, id).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		SyncCustomCertsToTLS(ctx, st, deps.TLS)
		if deps.SubIPCert != nil {
			deps.SubIPCert.Reevaluate(ctx)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// ---- External HTTPS / Reverse Proxy Switch & API Token Rotation ----
	pr.Put("/api/certs/external-https", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req struct {
			Enabled bool `json:"enabled"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		if req.Enabled {
			_ = st.SetSettings(ctx, map[string]string{
				store.SettingIngressMode:    "mode_b_external_nginx",
				store.SettingHTTPSAutoStart: "false",
				store.SettingExternalHTTPS:  "true",
			})
			if deps.HTTPSRuntime != nil {
				deps.HTTPSRuntime.Stop()
			}
		} else {
			patch := map[string]string{store.SettingExternalHTTPS: "false"}
			if st.GetSetting(ctx, store.SettingIngressMode, "mode_a") == "mode_b_external_nginx" {
				patch[store.SettingIngressMode] = "mode_a"
			}
			_ = st.SetSettings(ctx, patch)
		}
		reloadGatewayAndTLS(ctx, deps)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                   true,
			"external_https_proxy": req.Enabled,
			"ingress_mode":         st.GetSetting(ctx, store.SettingIngressMode, "mode_a"),
		})
	})

	pr.Post("/api/certs/rotate-api-token", func(w http.ResponseWriter, r *http.Request) {
		tok, err := protocol.GenerateSecureToken(18)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		full := "wui_cert_" + tok
		_ = st.SetSetting(r.Context(), store.SettingCertAPIToken, full)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cert_api_token": full})
	})

	// ---- DNS Providers CRUD (Cloudflare / Aliyun / TencentCloud / DNSPod / NameSilo / GoDaddy) ----
	pr.Get("/api/dns-providers", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var list []store.DNSProvider
		_ = st.ReadDB().WithContext(ctx).Order("id asc").Find(&list).Error
		out := make([]map[string]any, 0, len(list))
		for _, p := range list {
			rawCreds := map[string]string{}
			_ = json.Unmarshal([]byte(p.CredentialsJSON), &rawCreds)
			masked := make(map[string]string, len(rawCreds))
			for k, v := range rawCreds {
				masked[k] = maskSecret(v)
			}
			out = append(out, map[string]any{
				"id":                 p.ID,
				"name":               p.Name,
				"provider_type":      p.ProviderType,
				"masked_credentials": masked,
				"created_at":         p.CreatedAt,
				"updated_at":         p.UpdatedAt,
			})
		}
		writeJSON(w, http.StatusOK, out)
	})

	pr.Post("/api/dns-providers", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req struct {
			Name         string            `json:"name"`
			ProviderType string            `json:"provider_type"`
			Credentials  map[string]string `json:"credentials"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		name := strings.TrimSpace(req.Name)
		ptype := strings.ToLower(strings.TrimSpace(req.ProviderType))
		if name == "" {
			writeErr(w, http.StatusBadRequest, "请填写 DNS 提供商名称")
			return
		}
		// Validate required credential fields via BuildDNSProvider
		if _, err := gateway.BuildDNSProvider(ptype, req.Credentials); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		cb, _ := json.Marshal(req.Credentials)
		row := store.DNSProvider{
			Name:            name,
			ProviderType:    ptype,
			CredentialsJSON: string(cb),
		}
		if err := st.DB().WithContext(ctx).Create(&row).Error; err != nil {
			writeErr(w, http.StatusBadRequest, "保存失败（名称可能重复）: "+err.Error())
			return
		}
		// Keep legacy cf_api_token setting synchronized for seamless CertMagic compatibility.
		if ptype == "cloudflare" && strings.TrimSpace(req.Credentials["api_token"]) != "" {
			_ = st.SetSetting(ctx, store.SettingCFToken, strings.TrimSpace(req.Credentials["api_token"]))
			reloadGatewayAndTLS(ctx, deps)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"id":            row.ID,
			"name":          row.Name,
			"provider_type": row.ProviderType,
		})
	})

	pr.Put("/api/dns-providers/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := parseID(chi.URLParam(r, "id"))
		var existing store.DNSProvider
		if err := st.DB().WithContext(ctx).First(&existing, id).Error; err != nil {
			writeErr(w, http.StatusNotFound, "DNS 提供商不存在")
			return
		}
		var req struct {
			Name         string            `json:"name"`
			ProviderType string            `json:"provider_type"`
			Credentials  map[string]string `json:"credentials"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		if strings.TrimSpace(req.Name) != "" {
			existing.Name = strings.TrimSpace(req.Name)
		}
		if strings.TrimSpace(req.ProviderType) != "" {
			existing.ProviderType = strings.ToLower(strings.TrimSpace(req.ProviderType))
		}
		var updatedCFToken string
		if len(req.Credentials) > 0 {
			merged := map[string]string{}
			_ = json.Unmarshal([]byte(existing.CredentialsJSON), &merged)
			for k, v := range req.Credentials {
				if strings.TrimSpace(v) != "" && !strings.Contains(v, "****") {
					merged[k] = strings.TrimSpace(v)
				}
			}
			if _, err := gateway.BuildDNSProvider(existing.ProviderType, merged); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			cb, _ := json.Marshal(merged)
			existing.CredentialsJSON = string(cb)
			if existing.ProviderType == "cloudflare" && merged["api_token"] != "" {
				updatedCFToken = merged["api_token"]
			}
		}
		if err := st.DB().WithContext(ctx).Save(&existing).Error; err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if updatedCFToken != "" {
			_ = st.SetSetting(ctx, store.SettingCFToken, updatedCFToken)
			reloadGatewayAndTLS(ctx, deps)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": existing.ID})
	})

	pr.Delete("/api/dns-providers/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := parseID(chi.URLParam(r, "id"))
		var refCnt int64
		_ = st.ReadDB().WithContext(ctx).Model(&store.ManagedCertificate{}).Where("dns_provider_id = ?", id).Count(&refCnt).Error
		if refCnt > 0 {
			writeErr(w, http.StatusConflict, fmt.Sprintf("仍有 %d 张证书关联此 DNS 提供商，请先删除或修改相关证书后再删除", refCnt))
			return
		}
		_ = st.DB().WithContext(ctx).Delete(&store.DNSProvider{}, id).Error
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// ---- Live Domain DNS Verification (for guided IP -> Domain HTTPS switch) ----
	pr.Post("/api/domains/check-dns", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req struct {
			Domain string `json:"domain"`
		}
		if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Domain) == "" {
			writeErr(w, http.StatusBadRequest, "请填写需要检测的域名")
			return
		}
		dom := strings.ToLower(strings.TrimSpace(req.Domain))
		dom = strings.TrimPrefix(dom, "https://")
		dom = strings.TrimPrefix(dom, "http://")
		dom = strings.Split(dom, "/")[0]
		dom = strings.Split(dom, ":")[0]

		// Fetch Master's known public IPv4 / IPv6 from standalone node
		var masterNode store.Node
		_ = st.ReadDB().WithContext(ctx).Order("is_standalone desc, id asc").First(&masterNode).Error
		masterV4 := strings.TrimSpace(masterNode.PublicIPv4)
		masterV6 := strings.TrimSpace(masterNode.PublicIPv6)

		lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ips, err := net.DefaultResolver.LookupIPAddr(lookupCtx, dom)
		resolved := make([]string, 0, len(ips))
		matched := false
		for _, ip := range ips {
			s := ip.IP.String()
			resolved = append(resolved, s)
			if (masterV4 != "" && s == masterV4) || (masterV6 != "" && s == masterV6) {
				matched = true
			}
		}

		risk := checker.CheckDomainCDNRisk(lookupCtx, dom)
		msg := ""
		if err != nil || len(resolved) == 0 {
			msg = fmt.Sprintf("暂未解析到 %s 的 A/AAAA 记录，请先在域名服务商添加解析指向本机 IP（%s）", dom, masterV4)
		} else if risk.IsCloudflare {
			msg = fmt.Sprintf("检测到 %s 当前经过 Cloudflare 代理（橙云 %s）：模式 A/C 需关闭橙云（灰云直连）或使用 DNS-01 签发证书", dom, strings.Join(resolved, ", "))
		} else if matched {
			msg = fmt.Sprintf("解析匹配成功！%s 已正确指向主控公网 IP（%s），可以安心切换域名访问。", dom, strings.Join(resolved, ", "))
		} else if masterV4 != "" || masterV6 != "" {
			msg = fmt.Sprintf("%s 当前解析到 %s，与主控公网 IP（%s）不一致。若本机前方另有反代/中转可忽略，否则请检查 DNS A 记录。", dom, strings.Join(resolved, ", "), masterV4)
		} else {
			msg = fmt.Sprintf("%s 已解析到 %s", dom, strings.Join(resolved, ", "))
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"domain":         dom,
			"resolved_ips":   resolved,
			"matched_master": matched,
			"is_cloudflare":  risk.IsCloudflare,
			"master_ipv4":    masterV4,
			"master_ipv6":    masterV6,
			"message":        msg,
		})
	})
}

func handleCertUpload(w http.ResponseWriter, r *http.Request, deps AdminDeps) {
	ctx := r.Context()
	var req struct {
		Domain     string `json:"domain"`
		CertPEM    string `json:"cert_pem"`
		KeyPEM     string `json:"key_pem"`
		AutoDeploy bool   `json:"auto_deploy"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	certPEM := decodeMaybeBase64PEM(req.CertPEM)
	keyPEM := decodeMaybeBase64PEM(req.KeyPEM)
	if certPEM == "" || keyPEM == "" {
		writeErr(w, http.StatusBadRequest, "请填写完整的证书内容 (PEM) 与私钥内容 (PEM)")
		return
	}
	if _, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM)); err != nil {
		writeErr(w, http.StatusBadRequest, "证书与私钥不匹配或格式有误: "+err.Error())
		return
	}
	shaHex, issuer, cn, sans, nb, na, daysLeft, err := gateway.ParseCertFullMeta([]byte(certPEM))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	dom := strings.ToLower(strings.TrimSpace(req.Domain))
	if dom == "" {
		if len(sans) > 0 {
			dom = strings.ToLower(sans[0])
		} else {
			dom = strings.ToLower(cn)
		}
	} else if (len(sans) > 0 || strings.TrimSpace(cn) != "") && !certCoversDomain(cn, sans, dom) {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("上传的证书不包含所填域名「%s」（证书包含: %s）", dom, strings.Join(sans, ", ")))
		return
	}
	if dom == "" {
		writeErr(w, http.StatusBadRequest, "无法从证书识别域名，请手动填写域名")
		return
	}
	if len(sans) == 0 {
		sans = []string{dom}
	}
	sansB, _ := json.Marshal(sans)
	nbCopy, naCopy := nb, na
	rec := store.ManagedCertificate{
		Domain:          dom,
		SANsJSON:        string(sansB),
		CAProvider:      "custom_upload",
		ChallengeType:   "upload",
		IncludeWildcard: strings.HasPrefix(dom, "*."),
		AutoRenew:       false,
		AutoDeploy:      req.AutoDeploy,
		CertPEM:         certPEM,
		KeyPEM:          keyPEM,
		Issuer:          issuer,
		SHA256:          shaHex,
		NotBefore:       &nbCopy,
		NotAfter:        &naCopy,
		Status:          "active",
	}
	if err := upsertManagedCert(ctx, deps.Store, deps.TLS, &rec); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if deps.SubIPCert != nil {
		deps.SubIPCert.Reevaluate(ctx)
	}
	deployed := 0
	if req.AutoDeploy {
		deployed = deployCertToMatchingInbounds(ctx, deps.Store, deps.Hub, &rec)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"id":             rec.ID,
		"domain":         rec.Domain,
		"sans":           sans,
		"issuer":         issuer,
		"sha256":         shaHex,
		"not_after":      na.Format("2006-01-02"),
		"days_left":      daysLeft,
		"deployed_nodes": deployed,
	})
}
