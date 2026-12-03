package protocol

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"time"
)

// DefaultAnyTLSPaddingScheme is the official AnyTLS v2 padding scheme recommended by anytls-go / sing-anytls.
const DefaultAnyTLSPaddingScheme = `stop=8
0=30-30
1=100-400
2=400-500,c,500-1000,c,500-1000,c,500-1000,c,500-1000
3=9-9,500-1000
4=500-1000
5=500-1000
6=500-1000
7=500-1000`

// GenerateSelfSignedCertPEM generates a 5-year ECDSA P-256 self-signed TLS certificate, private key PEM,
// and the leaf certificate's lowercase hex SHA-256 digest (compatible with Xray pinnedPeerCertSha256 & Hysteria2 pinSHA256).
func GenerateSelfSignedCertPEM(domain string) (certPEM, keyPEM, sha256Hex string, err error) {
	dom := strings.TrimSpace(domain)
	if dom == "" {
		dom = "www.bing.com"
	}
	if h, _, splitErr := net.SplitHostPort(dom); splitErr == nil && h != "" {
		dom = h
	}
	dom = strings.Trim(dom, "[]")

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return "", "", "", err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: dom},
		NotBefore:    time.Now().Add(-1 * time.Hour),
		NotAfter:     time.Now().Add(5 * 365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(dom); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{dom}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return "", "", "", err
	}
	certBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return "", "", "", err
	}
	keyBytes := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	sum := sha256.Sum256(der)
	return strings.TrimSpace(string(certBytes)), strings.TrimSpace(string(keyBytes)), hex.EncodeToString(sum[:]), nil
}
