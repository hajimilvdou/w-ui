package protocol

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"strings"
)

// ErrInboundCertificate 不包含原始证书、私钥或节点路径，可以直接返回管理接口。
var ErrInboundCertificate = errors.New("入站证书与私钥缺失、不匹配或来源冲突，请检查 PEM 或文件路径")

// InboundCertificate 描述实际使用的证书。文件路径只由节点读取，面板仅校验是否成对。
type InboundCertificate struct {
	CertFile, KeyFile string
	CertPEM, KeyPEM   string
	Pair              tls.Certificate
	SHA256            string
	Nested            bool
}

// ParseInboundPEM 同时验证密钥对并计算叶证书指纹，避免沿用上一次部署的指纹。
func ParseInboundPEM(cert, key string) (InboundCertificate, error) {
	pair, err := tls.X509KeyPair([]byte(cert), []byte(key))
	if err != nil {
		return InboundCertificate{}, ErrInboundCertificate
	}
	sum := sha256.Sum256(pair.Certificate[0])
	return InboundCertificate{CertPEM: cert, KeyPEM: key, Pair: pair, SHA256: hex.EncodeToString(sum[:])}, nil
}

// NestedTLSCertificates 读取优先于面板简写字段的原生证书列表。
func NestedTLSCertificates(stream map[string]any) ([]any, error) {
	settings, ok := stream["tlsSettings"].(map[string]any)
	if !ok && stream["tlsSettings"] != nil {
		return nil, ErrInboundCertificate
	}
	certs, ok := settings["certificates"].([]any)
	if !ok && settings["certificates"] != nil {
		return nil, ErrInboundCertificate
	}
	return certs, nil
}

// ResolveInboundCertificate 统一面板和节点的证书选择，只有未指定证书时才允许自动生成。
func ResolveInboundCertificate(proto string, extra map[string]any) (InboundCertificate, error) {
	stream, _ := extra["streamSettings"].(map[string]any)
	certs, err := NestedTLSCertificates(stream)
	if err != nil {
		return InboundCertificate{}, err
	}
	source, ok := extra["tlsCertSource"].(string)
	if !ok && extra["tlsCertSource"] != nil {
		return InboundCertificate{}, ErrInboundCertificate
	}
	source = strings.ToLower(strings.TrimSpace(source))
	manual := source == "custom" || source == "acme"
	if len(certs) == 0 {
		auto, specified := extra["autoTlsCert"].(bool)
		required := manual || (specified && !auto && source != "self_signed")
		return resolveCertFields(extra, "certFile", "tlsCertPem", "tlsKeyPem", required)
	}

	// --- 面板证书不会覆盖优先级更高的原生列表，不能让部署看似成功 ---
	if manual && (extra["tlsCertPem"] != nil || extra["certFile"] != nil || extra["keyFile"] != nil || extra["tlsKeyPem"] != nil) {
		return InboundCertificate{}, ErrInboundCertificate
	}
	item, ok := certs[0].(map[string]any)
	if !ok {
		return InboundCertificate{}, ErrInboundCertificate
	}
	// --- AnyTLS 沿用首张证书，原生多证书、混合路径和 CA 设置交给 Xray ---
	if !strings.EqualFold(strings.TrimSpace(proto), "anytls") {
		usage, _ := item["usage"].(string)
		mixed := item["certificateFile"] != nil && item["key"] != nil || item["certificate"] != nil && item["keyFile"] != nil
		if len(certs) > 1 || mixed || (usage != "" && !strings.EqualFold(usage, "encipherment")) {
			return InboundCertificate{Nested: true}, nil
		}
	}
	cert, err := resolveCertFields(item, "certificateFile", "certificate", "key", true)
	cert.Nested = true
	return cert, err
}

// --- 文件路径只接受字符串，原生内嵌证书和密钥使用行数组 ---
func certificateText(value any, lines bool) (string, bool) {
	if !lines {
		s, ok := value.(string)
		return strings.TrimSpace(s), ok
	}
	list, ok := value.([]any)
	if !ok {
		return "", false
	}
	parts := make([]string, len(list))
	for i, line := range list {
		s, ok := line.(string)
		if !ok {
			return "", false
		}
		parts[i] = s
	}
	return strings.TrimSpace(strings.Join(parts, "\n")), true
}

func resolveCertFields(fields map[string]any, fileName, certName, keyName string, required bool) (InboundCertificate, error) {
	cf, hasCertFile := fields[fileName]
	kf, hasKeyFile := fields["keyFile"]
	pem, hasCert := fields[certName]
	key, hasKey := fields[keyName]
	if hasCertFile || hasKeyFile {
		certFile, okCert := certificateText(cf, false)
		keyFile, okKey := certificateText(kf, false)
		if !okCert || !okKey || certFile == "" || keyFile == "" || hasCert || hasKey {
			return InboundCertificate{}, ErrInboundCertificate
		}
		return InboundCertificate{CertFile: certFile, KeyFile: keyFile}, nil
	}
	if !required && !hasCert && !hasKey {
		return InboundCertificate{}, nil
	}
	lines := certName == "certificate"
	certPEM, okCert := certificateText(pem, lines)
	keyPEM, okKey := certificateText(key, lines)
	if !okCert || !okKey {
		return InboundCertificate{}, ErrInboundCertificate
	}
	return ParseInboundPEM(certPEM, keyPEM)
}
