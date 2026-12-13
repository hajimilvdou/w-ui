package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// --- 续期期间证书可能已被替换或删除，旧结果不能覆盖新记录 ---
func saveCertRenewal(db *gorm.DB, cert *store.ManagedCertificate) error {
	return requireSingleWrite(db.Where("updated_at = ?", cert.UpdatedAt).
		Select("SANsJSON", "CertPEM", "KeyPEM", "Issuer", "SHA256", "NotBefore", "NotAfter", "Status", "LastError", "UpdatedAt").Updates(cert))
}

func recordRenewalFailure(ctx context.Context, st *store.Store, cert *store.ManagedCertificate, cause error) {
	result := st.DB().WithContext(ctx).Model(cert).Where("updated_at = ?", cert.UpdatedAt).Update("last_error", cause.Error())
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
	if strings.TrimSpace(cert.CertPEM) == "" || strings.TrimSpace(cert.KeyPEM) == "" {
		return nil, nodeEditError{errors.New("证书内容不完整，请重新上传")}
	}
	src := "acme"
	if cert.ChallengeType == "upload" {
		src = "custom"
	}
	patch := map[string]json.RawMessage{"autoTlsCert": json.RawMessage("false")}
	for key, value := range map[string]string{
		"tlsCertSource": src, "tlsCertPem": cert.CertPEM, "tlsKeyPem": cert.KeyPEM, "certSha256": cert.SHA256,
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
		for _, row := range rows {
			if !matchesCertInbound(row, cert.Domain, sans) {
				continue
			}
			fields, err := readInboundSettings(row)
			if err != nil {
				return err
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
		}
		ids, err = bumpAffectedNodeVersions(tx, affected)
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
	pushAffectedNodeConfigs(h, ids)
	return len(ids), nil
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
