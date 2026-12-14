package sub

import (
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v2"
)

var clashListKey = regexp.MustCompile(`(?m)^[ \t]*(proxies|"proxies"|'proxies')[ \t]*:`)

func looksLikeClash(raw string) bool {
	if !strings.Contains(raw, "proxies") {
		return false
	}
	return clashListKey.MatchString(raw) || strings.HasPrefix(raw, "{")
}

// --- 只读取节点字段。其他配置允许存在，既不展开到节点，也不参与订阅下发 ---
type ignoredClashValue struct{}

func (*ignoredClashValue) UnmarshalYAML(func(any) error) error { return nil }

type clashExtras map[string]ignoredClashValue

type clashProxy struct {
	Name, Type, Server, Port                       string
	UUID, Password, Username, Cipher, Method, Flow string
	TLS, UDP, Network, SNI, ServerName             string
	Path, Host, Ports, Obfs, Up, Down              string
	ALPN                                           []string
	AlterID                                        string `yaml:"alterId"`
	SkipVerify                                     string `yaml:"skip-cert-verify"`
	Dialer                                         string `yaml:"dialer-proxy"`
	ClientFingerprint                              string `yaml:"client-fingerprint"`
	Fingerprint                                    string
	ObfsPassword                                   string `yaml:"obfs-password"`
	PublicKey                                      string `yaml:"public-key"`
	ShortID                                        string `yaml:"short-id"`
	Service                                        string `yaml:"grpc-service-name"`
	Reality                                        struct {
		PublicKey string      `yaml:"public-key"`
		ShortID   string      `yaml:"short-id"`
		Extra     clashExtras `yaml:",inline"`
	} `yaml:"reality-opts"`
	WS struct {
		Path    string
		Upgrade string `yaml:"v2ray-http-upgrade"`
		Headers struct {
			Host      string      `yaml:"Host"`
			LowerHost string      `yaml:"host"`
			Extra     clashExtras `yaml:",inline"`
		}
		Extra clashExtras `yaml:",inline"`
	} `yaml:"ws-opts"`
	XHTTP struct {
		Path, Host string
		Extra      clashExtras `yaml:",inline"`
	} `yaml:"xhttp-opts"`
	GRPC struct {
		Service string      `yaml:"grpc-service-name"`
		Extra   clashExtras `yaml:",inline"`
	} `yaml:"grpc-opts"`
	Extra clashExtras `yaml:",inline"`
}

// --- 严格拒绝重复键、多个文档和损坏的节点，解析错误可能含凭据，不向调用方返回原文 ---
func readClashProxies(raw io.Reader, add func(ProxyNodeIR)) bool {
	var doc struct {
		Proxies []*clashProxy
		Extra   clashExtras `yaml:",inline"`
	}
	decoder := yaml.NewDecoder(raw)
	decoder.SetStrict(true)
	if decoder.Decode(&doc) != nil || decoder.Decode(&ignoredClashValue{}) != io.EOF {
		return false
	}
	for i, proxy := range doc.Proxies {
		if proxy == nil {
			return false
		}
		proto := strings.ToLower(strings.TrimSpace(proxy.Type))
		if proto == "" {
			return false
		}
		// --- 跳过非代理出站（如 direct / reject / dns）及未支持协议，不让它们混入代理节点目录 ---
		if !isProxyProtocol(proto) {
			continue
		}
		node, ok := proxy.node(i + 1)
		if !ok {
			return false
		}
		add(node)
	}
	return true
}

func clashMbps(s string) int {
	text := strings.TrimSpace(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), "mbps"))
	if value, err := strconv.Atoi(text); err == nil && value > 0 {
		return value
	}
	return 0
}

func (p *clashProxy) node(index int) (ProxyNodeIR, bool) {
	port, err := strconv.Atoi(strings.TrimSpace(p.Port))
	protocol := strings.ToLower(strings.TrimSpace(p.Type))
	server := strings.TrimSpace(p.Server)
	if err != nil || port <= 0 || port > 65535 || server == "" || protocol == "" {
		return ProxyNodeIR{}, false
	}
	tls, validTLS := subscriptionFlag(p.TLS)
	udp, validUDP := subscriptionFlag(p.UDP)
	skip, validSkip := subscriptionFlag(p.SkipVerify)
	upgrade, validUpgrade := subscriptionFlag(p.WS.Upgrade)
	if !validTLS || !validUDP || !validSkip || !validUpgrade {
		return ProxyNodeIR{}, false
	}
	n := ProxyNodeIR{
		ID:             fmt.Sprintf("ext-%d", index),
		Name:           firstNonEmpty(p.Name, fmt.Sprintf("ext-%s-%d", protocol, index)),
		Protocol:       protocol,
		Server:         server,
		Port:           port,
		DialerProxy:    strings.TrimSpace(p.Dialer),
		UUID:           p.UUID,
		Password:       p.Password,
		Username:       p.Username,
		Method:         firstNonEmpty(p.Cipher, p.Method),
		Security:       firstNonEmpty(p.Cipher, "auto"),
		Flow:           p.Flow,
		Network:        strings.ToLower(firstNonEmpty(p.Network, "tcp")),
		SNI:            firstNonEmpty(p.SNI, p.ServerName),
		Fingerprint:    firstNonEmpty(p.ClientFingerprint, "chrome"),
		RealityPubKey:  firstNonEmpty(p.Reality.PublicKey, p.PublicKey),
		RealityShortID: firstNonEmpty(p.Reality.ShortID, p.ShortID),
		Path:           p.Path,
		Host:           p.Host,
		ServiceName:    firstNonEmpty(p.GRPC.Service, p.Service),
		PortHopRange:   p.Ports,
		Obfs:           p.Obfs,
		ObfsPassword:   p.ObfsPassword,
		ALPN:           p.ALPN,
		TLS:            tls || protocol == "trojan" || protocol == "hysteria2" || protocol == "anytls",
		SkipCertVerify: skip,
		DisableUDP:     strings.TrimSpace(p.UDP) != "" && !udp,
	}
	switch n.Network {
	case "ws", "httpupgrade":
		n.Path = firstNonEmpty(p.WS.Path, p.Path)
		n.Host = firstNonEmpty(p.WS.Headers.Host, p.WS.Headers.LowerHost, p.Host)
		if upgrade {
			n.Network = "httpupgrade"
		}
	case "xhttp":
		n.Path = firstNonEmpty(p.XHTTP.Path, p.Path)
		n.Host = firstNonEmpty(p.XHTTP.Host, p.Host)
	}
	switch protocol {
	case "vmess":
		n.AlterID, err = strconv.Atoi(firstNonEmpty(p.AlterID, "0"))
		if err != nil || n.AlterID < 0 {
			return ProxyNodeIR{}, false
		}
	case "ss":
		if strings.HasPrefix(strings.ToLower(n.Method), "2022-") {
			n.Protocol = "ss2022"
		}
	case "hysteria2":
		n.PinSHA256 = p.Fingerprint
		n.UpMbps, n.DownMbps = clashMbps(p.Up), clashMbps(p.Down)
	}
	// --- 解码后的多行值不能进入按行输出的客户端配置 ---
	for _, value := range []string{
		n.Protocol, n.Server, n.UUID, n.Username, n.Password, n.Method, n.Security,
		n.Network, n.Path, n.Host, n.ServiceName, n.SNI, n.Fingerprint, n.PinSHA256,
		n.Obfs, n.ObfsPassword, n.PortHopRange, n.RealityPubKey, n.RealityShortID, n.Flow,
	} {
		if strings.ContainsAny(value, "\r\n\x00") {
			return ProxyNodeIR{}, false
		}
	}
	return n, true
}
