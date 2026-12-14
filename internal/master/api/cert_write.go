package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

type certIssuer interface {
	IssueCertWithOptions(ctx context.Context, opts gateway.IssueCertOptions) (certPEM, keyPEM, shaHex string, summary gateway.ManagedCertSummary, err error)
}

// --- 本机参数校验或数据库配置错误不含上游凭据与响应正文，可直接反馈给管理员 ---
type certConfigError struct {
	msg string
}

func (e certConfigError) Error() string { return e.msg }

type dnsProviderInUseError struct {
	count int64
}

func (e dnsProviderInUseError) Error() string {
	return fmt.Sprintf("仍有 %d 张证书关联此 DNS 提供商，请先删除或修改相关证书后再删除", e.count)
}

var errDNSProviderMissing = certConfigError{msg: "所选 DNS 提供商不存在或已被删除"}

// --- 签发和续期错误对外仅输出操作类别与状态码，屏蔽请求地址、DNS 凭据及对端响应正文 ---
func safeCertIssueError(err error) string {
	if err == nil {
		return ""
	}
	var cfgErr certConfigError
	if errors.As(err, &cfgErr) {
		return cfgErr.msg
	}
	var statusCoder interface{ StatusCode() int }
	if errors.As(err, &statusCoder) && statusCoder.StatusCode() > 0 {
		return fmt.Sprintf("证书签发被上游拒绝（HTTP %d）", statusCoder.StatusCode())
	}
	var tlsErr *tls.CertificateVerificationError
	var dnsErr *net.DNSError
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "证书签发已取消"
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		return "证书签发超时，请检查网络连通性、80 端口或 DNS 解析传播"
	case errors.As(err, &tlsErr):
		return "连接证书签发服务时 TLS 校验失败"
	case errors.As(err, &dnsErr):
		return "证书签发失败：域名解析失败"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "证书签发失败：连接上游服务被拒绝"
	default:
		return "证书签发或续期失败，请检查域名解析、CA 服务连通性与 DNS 提供商凭据"
	}
}

// --- 区分未指定提供商与指定提供商读取失败，避免读取异常时静默回退到全局凭据 ---
func buildCertRenewOptions(ctx context.Context, db *gorm.DB, st *store.Store, cert *store.ManagedCertificate) (gateway.IssueCertOptions, error) {
	var sans []string
	if strings.TrimSpace(cert.SANsJSON) != "" {
		if err := json.Unmarshal([]byte(cert.SANsJSON), &sans); err != nil {
			return gateway.IssueCertOptions{}, certConfigError{msg: "证书 SAN 域名列表格式无效"}
		}
	}
	if len(sans) == 0 {
		sans = []string{cert.Domain}
	}
	var provType string
	creds := map[string]string{}
	if cert.ChallengeType == "dns01" {
		if cert.DNSProviderID > 0 {
			var prov store.DNSProvider
			err := db.WithContext(ctx).First(&prov, cert.DNSProviderID).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gateway.IssueCertOptions{}, errDNSProviderMissing
			}
			if err != nil {
				return gateway.IssueCertOptions{}, certConfigError{msg: "读取证书关联的 DNS 提供商失败"}
			}
			if strings.TrimSpace(prov.CredentialsJSON) != "" {
				if err := json.Unmarshal([]byte(prov.CredentialsJSON), &creds); err != nil {
					return gateway.IssueCertOptions{}, certConfigError{msg: "DNS 提供商凭据格式无效"}
				}
			}
			provType = prov.ProviderType
		} else if cf := strings.TrimSpace(st.GetSetting(ctx, store.SettingCFToken, "")); cf != "" {
			provType = "cloudflare"
			creds["api_token"] = cf
		}
	}
	return gateway.IssueCertOptions{
		Domains:         sans,
		Email:           cert.Email,
		CAProvider:      cert.CAProvider,
		ChallengeType:   cert.ChallengeType,
		DNSProviderType: provType,
		DNSCredentials:  creds,
	}, nil
}

// --- 自动和手动续期共用元数据提取，解析失败时中止写回 ---
func applyRenewedCertMeta(cert *store.ManagedCertificate, certPEM, keyPEM, shaHex string) (time.Time, int, error) {
	_, issuer, _, nextSans, nb, na, daysLeft, err := gateway.ParseCertFullMeta([]byte(certPEM))
	if err != nil {
		return time.Time{}, 0, certConfigError{msg: "解析续期后的证书内容失败"}
	}
	if len(nextSans) > 0 {
		b, merr := json.Marshal(nextSans)
		if merr != nil {
			return time.Time{}, 0, certConfigError{msg: "编码续期后的证书域名列表失败"}
		}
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
	return na, daysLeft, nil
}

// --- 使用统一时刻与精确到期时间判定状态，剩余不足一天仍属有效即将过期 ---
func certExpiryState(notAfter *time.Time, currentStatus string, now time.Time) (status string, daysLeft int, notAfterStr string) {
	status = currentStatus
	if notAfter == nil {
		if status == "" || status == "active" || status == "expired" || status == "expiring" {
			status = "unknown"
		}
		return status, 0, ""
	}
	notAfterStr = notAfter.Format("2006-01-02")
	remaining := notAfter.Sub(now)
	daysLeft = int(remaining / (24 * time.Hour))
	switch {
	case remaining <= 0:
		status = "expired"
	case remaining <= 15*24*time.Hour:
		status = "expiring"
	default:
		if status == "" || status == "expired" || status == "expiring" || status == "unknown" {
			status = "active"
		}
	}
	return status, daysLeft, notAfterStr
}

// --- 在写事务内核对存在性、证书引用与删除行数，防止并发关联或静默忽略 ---
func deleteDNSProviderTx(db *gorm.DB, id uint) error {
	if id == 0 {
		return gorm.ErrRecordNotFound
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var prov store.DNSProvider
		if err := tx.Select("id").First(&prov, id).Error; err != nil {
			return err
		}
		var refCnt int64
		if err := tx.Model(&store.ManagedCertificate{}).Where("dns_provider_id = ?", id).Count(&refCnt).Error; err != nil {
			return err
		}
		if refCnt > 0 {
			return dnsProviderInUseError{count: refCnt}
		}
		return requireSingleWrite(tx.Delete(&store.DNSProvider{}, id))
	})
}

// --- 预索引支持 TLS 的入站域名与单层通配父域，避免证书列表内层 O(N*M) 重复规范化 ---
type certNodeIndex struct {
	exact    map[string][]uint
	wildcard map[string][]uint
}

func buildCertNodeIndex(inbounds []store.Inbound) certNodeIndex {
	idx := certNodeIndex{
		exact:    make(map[string][]uint, len(inbounds)),
		wildcard: make(map[string][]uint, len(inbounds)),
	}
	exactSeen := make(map[string]map[uint]struct{}, len(inbounds))
	wildSeen := make(map[string]map[uint]struct{}, len(inbounds))
	addUnique := func(buckets map[string][]uint, seen map[string]map[uint]struct{}, key string, nodeID uint) {
		set := seen[key]
		if set == nil {
			set = make(map[uint]struct{}, 2)
			seen[key] = set
		}
		if _, dup := set[nodeID]; dup {
			return
		}
		set[nodeID] = struct{}{}
		buckets[key] = append(buckets[key], nodeID)
	}
	for _, row := range inbounds {
		proto := strings.ToLower(strings.TrimSpace(row.Protocol))
		if proto != "hysteria2" && proto != "anytls" && !strings.EqualFold(row.TLSMode, "tls") {
			continue
		}
		sni := strings.ToLower(strings.TrimSpace(row.SNIOrDomain))
		if sni == "" {
			continue
		}
		addUnique(idx.exact, exactSeen, sni, row.NodeID)
		if dot := strings.IndexByte(sni, '.'); dot >= 0 {
			addUnique(idx.wildcard, wildSeen, sni[dot:], row.NodeID)
		}
	}
	return idx
}

func (idx certNodeIndex) countBoundNodes(domain string, sans []string) int {
	var single uint
	var hasSingle bool
	var multi map[uint]struct{}
	addNode := func(nodeID uint) {
		if !hasSingle {
			single, hasSingle = nodeID, true
			return
		}
		if multi == nil {
			if nodeID == single {
				return
			}
			multi = map[uint]struct{}{single: {}, nodeID: {}}
			return
		}
		multi[nodeID] = struct{}{}
	}
	addPattern := func(raw string) {
		d := strings.ToLower(strings.TrimSpace(raw))
		if d == "" {
			return
		}
		for _, nodeID := range idx.exact[d] {
			addNode(nodeID)
		}
		if strings.HasPrefix(d, "*.") {
			for _, nodeID := range idx.wildcard[d[1:]] {
				addNode(nodeID)
			}
		}
	}
	addPattern(domain)
	for _, san := range sans {
		addPattern(san)
	}
	if multi != nil {
		return len(multi)
	}
	if hasSingle {
		return 1
	}
	return 0
}

// --- 续期期间证书可能已被替换或删除，旧结果不能覆盖新记录 ---
func saveCertRenewal(db *gorm.DB, cert *store.ManagedCertificate) error {
	return requireSingleWrite(db.Where("updated_at = ?", cert.UpdatedAt).
		Select("SANsJSON", "CertPEM", "KeyPEM", "Issuer", "SHA256", "NotBefore", "NotAfter", "Status", "LastError", "UpdatedAt").Updates(cert))
}

func recordRenewalFailure(ctx context.Context, st *store.Store, cert *store.ManagedCertificate, cause error) {
	safeMsg := safeCertIssueError(cause)
	result := st.DB().WithContext(ctx).Model(cert).Where("updated_at = ?", cert.UpdatedAt).Update("last_error", safeMsg)
	if err := requireSingleWrite(result); err != nil {
		log.Printf("[certs] 证书 %d 续期失败状态未保存", cert.ID)
	}
}

// --- 列表统计与部署共用同一套匹配规则 ---
func matchesCertInbound(row store.Inbound, domain string, sans []string) bool {
	proto := strings.ToLower(strings.TrimSpace(row.Protocol))
	return (proto == "hysteria2" || proto == "anytls" || strings.EqualFold(row.TLSMode, "tls")) && certCoversDomain(domain, sans, row.SNIOrDomain)
}

// --- 证书只编码一次，避免为每条入站反复处理相同的 PEM 字符串 ---
func certSettingsPatch(cert *store.ManagedCertificate) (map[string]json.RawMessage, error) {
	parsed, err := protocol.ParseInboundPEM(cert.CertPEM, cert.KeyPEM)
	if err != nil {
		return nil, nodeEditError{err}
	}
	src := "acme"
	if cert.ChallengeType == "upload" {
		src = "custom"
	}
	patch := map[string]json.RawMessage{"autoTlsCert": json.RawMessage("false")}
	for key, value := range map[string]string{
		"tlsCertSource": src, "tlsCertPem": cert.CertPEM, "tlsKeyPem": cert.KeyPEM, "certSha256": parsed.SHA256,
	} {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		patch[key] = raw
	}
	return patch, nil
}

// --- 使用事务内最新证书，版本和所有入站一起提交，提交后才下发 ---
func deployCertToMatchingInbounds(ctx context.Context, st *store.Store, h *hub.Hub, id uint) (int, error) {
	var ids []uint
	var deployed int
	err := st.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var cert store.ManagedCertificate
		if err := tx.First(&cert, id).Error; err != nil {
			return err
		}
		var sans []string
		if strings.TrimSpace(cert.SANsJSON) != "" && json.Unmarshal([]byte(cert.SANsJSON), &sans) != nil {
			return nodeEditError{errors.New("证书域名列表无效，请检查证书")}
		}
		patch, err := certSettingsPatch(&cert)
		if err != nil {
			return err
		}
		var rows []store.Inbound
		if err := tx.Select("id, node_id, protocol, tls_mode, sni_or_domain, settings_json").Order("id").Find(&rows).Error; err != nil {
			return err
		}
		affected := make(map[uint]struct{})
		var landingIDs []uint
		for _, row := range rows {
			if !matchesCertInbound(row, cert.Domain, sans) {
				continue
			}
			fields, err := readInboundSettings(row)
			if err != nil {
				return err
			}
			// --- 原生证书列表优先于面板字段，保留手动配置并撤销整批无效部署 ---
			if raw := fields["streamSettings"]; raw != nil {
				var stream map[string]any
				if json.Unmarshal(raw, &stream) != nil {
					return invalidInboundSettings(row.ID)
				}
				certs, err := protocol.NestedTLSCertificates(stream)
				if err != nil {
					return invalidInboundSettings(row.ID)
				}
				if len(certs) != 0 {
					return nodeEditError{fmt.Errorf("入站 %d 使用原生证书列表，请先核对证书来源", row.ID)}
				}
			}
			for key, value := range patch {
				fields[key] = value
			}
			delete(fields, "certFile")
			delete(fields, "keyFile")
			data, err := json.Marshal(fields)
			if err != nil {
				return err
			}
			if err := writeInboundSettings(tx, row, string(data)); err != nil {
				return err
			}
			affected[row.NodeID] = struct{}{}
			landingIDs = append(landingIDs, row.ID)
		}
		// --- 中转只更新指纹，不计入实际部署证书的服务器数量 ---
		deployed = len(affected)
		if err := store.AddLandingTransits(tx, affected, landingIDs); err != nil {
			return err
		}
		ids, err = store.BumpNodeVersions(tx, affected)
		if err != nil {
			return err
		}
		if len(ids) != len(affected) {
			return nodeEditError{errors.New("匹配入站的服务器不存在，请检查入站归属")}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	h.PushNodeConfigsAsync(ids)
	return deployed, nil
}

// --- 签发和部署分开处理。部署失败时已保存的证书仍可重试 ---
func deployCertForRequest(w http.ResponseWriter, r *http.Request, deps AdminDeps, id uint, enabled bool) (int, bool) {
	if !enabled {
		return 0, true
	}
	count, err := deployCertToMatchingInbounds(r.Context(), deps.Store, deps.Hub, id)
	if err == nil {
		return count, true
	}
	var invalid nodeEditError
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeErr(w, http.StatusNotFound, "证书不存在")
	case errors.As(err, &invalid):
		writeErr(w, http.StatusBadRequest, "证书已保存，部署失败："+invalid.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "证书已保存，入站更新失败，请重试部署")
	}
	return 0, false
}
