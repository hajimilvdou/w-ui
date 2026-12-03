package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/libdns/cloudflare"
	"github.com/libdns/libdns"
)

// BuildDNSProvider constructs a CertMagic-compatible DNS-01 provider from saved credentials.
func BuildDNSProvider(providerType string, creds map[string]string) (certmagic.DNSProvider, error) {
	switch strings.ToLower(strings.TrimSpace(providerType)) {
	case "cloudflare":
		tok := strings.TrimSpace(creds["api_token"])
		if tok == "" {
			return nil, fmt.Errorf("Cloudflare API Token 不能为空")
		}
		return &cloudflare.Provider{APIToken: tok}, nil
	case "alidns":
		ak := strings.TrimSpace(creds["access_key_id"])
		sk := strings.TrimSpace(creds["access_key_secret"])
		if ak == "" || sk == "" {
			return nil, fmt.Errorf("阿里云 DNS AccessKey ID / AccessKey Secret 不能为空")
		}
		return &aliDNSProvider{accessKeyID: ak, accessKeySecret: sk, records: make(map[string]string)}, nil
	case "tencentcloud":
		sid := strings.TrimSpace(creds["secret_id"])
		skey := strings.TrimSpace(creds["secret_key"])
		if sid == "" || skey == "" {
			return nil, fmt.Errorf("腾讯云 DNS SecretId / SecretKey 不能为空")
		}
		return &tencentCloudDNSProvider{secretID: sid, secretKey: skey, records: make(map[string]uint64)}, nil
	case "dnspod":
		id := strings.TrimSpace(creds["token_id"])
		tok := strings.TrimSpace(creds["token_key"])
		if id == "" || tok == "" {
			return nil, fmt.Errorf("DNSPod Token ID / Token Key 不能为空")
		}
		return &dnsPodProvider{loginToken: id + "," + tok, records: make(map[string]string)}, nil
	case "namesilo":
		key := strings.TrimSpace(creds["api_key"])
		if key == "" {
			return nil, fmt.Errorf("NameSilo API Key 不能为空")
		}
		return &nameSiloProvider{apiKey: key, records: make(map[string]string)}, nil
	case "godaddy":
		key := strings.TrimSpace(creds["api_key"])
		sec := strings.TrimSpace(creds["api_secret"])
		if key == "" || sec == "" {
			return nil, fmt.Errorf("GoDaddy API Key / API Secret 不能为空")
		}
		return &goDaddyProvider{apiKey: key, apiSecret: sec}, nil
	default:
		return nil, fmt.Errorf("不支持的 DNS 提供商类型: %s", providerType)
	}
}

func cleanZone(zone string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(zone)), ".")
}

func rrKey(zone string, rr libdns.RR) string {
	return cleanZone(zone) + "|" + strings.ToLower(rr.Name) + "|" + strings.ToUpper(rr.Type) + "|" + rr.Data
}

func toTypedRecord(rr libdns.RR) libdns.Record {
	if strings.EqualFold(rr.Type, "TXT") {
		return libdns.TXT{Name: rr.Name, TTL: rr.TTL, Text: rr.Data}
	}
	return rr
}

// ---- 1. Aliyun DNS (alidns.aliyuncs.com RPC v2 HMAC-SHA1) ----

type aliDNSProvider struct {
	accessKeyID     string
	accessKeySecret string
	mu              sync.Mutex
	records         map[string]string
}

func aliPercentEncode(s string) string {
	enc := url.QueryEscape(s)
	enc = strings.ReplaceAll(enc, "+", "%20")
	enc = strings.ReplaceAll(enc, "*", "%2A")
	enc = strings.ReplaceAll(enc, "%7E", "~")
	return enc
}

func (p *aliDNSProvider) call(ctx context.Context, action string, extra map[string]string) ([]byte, error) {
	var nonceBytes [12]byte
	_, _ = rand.Read(nonceBytes[:])
	params := map[string]string{
		"Action":           action,
		"Format":           "JSON",
		"Version":          "2015-01-09",
		"AccessKeyId":      p.accessKeyID,
		"SignatureMethod":  "HMAC-SHA1",
		"Timestamp":        time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"SignatureVersion": "1.0",
		"SignatureNonce":   hex.EncodeToString(nonceBytes[:]),
	}
	for k, v := range extra {
		params[k] = v
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, aliPercentEncode(k)+"="+aliPercentEncode(params[k]))
	}
	canonical := strings.Join(parts, "&")
	stringToSign := "GET&%2F&" + aliPercentEncode(canonical)
	mac := hmac.New(sha1.New, []byte(p.accessKeySecret+"&"))
	_, _ = mac.Write([]byte(stringToSign))
	sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	fullURL := "https://alidns.aliyuncs.com/?" + canonical + "&Signature=" + aliPercentEncode(sig)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("AliDNS %s failed (HTTP %d): %s", action, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func (p *aliDNSProvider) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	z := cleanZone(zone)
	out := make([]libdns.Record, 0, len(recs))
	for _, rec := range recs {
		rr := rec.RR()
		ttl := int(rr.TTL.Seconds())
		if ttl < 600 {
			ttl = 600
		}
		raw, err := p.call(ctx, "AddDomainRecord", map[string]string{
			"DomainName": z,
			"RR":         rr.Name,
			"Type":       strings.ToUpper(rr.Type),
			"Value":      rr.Data,
			"TTL":        strconv.Itoa(ttl),
		})
		if err != nil {
			return out, err
		}
		var parsed struct {
			RecordId string `json:"RecordId"`
		}
		_ = json.Unmarshal(raw, &parsed)
		if parsed.RecordId != "" {
			p.mu.Lock()
			p.records[rrKey(z, rr)] = parsed.RecordId
			p.mu.Unlock()
		}
		out = append(out, toTypedRecord(rr))
	}
	return out, nil
}

func (p *aliDNSProvider) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	z := cleanZone(zone)
	out := make([]libdns.Record, 0, len(recs))
	for _, rec := range recs {
		rr := rec.RR()
		key := rrKey(z, rr)
		p.mu.Lock()
		recID := p.records[key]
		delete(p.records, key)
		p.mu.Unlock()
		if recID != "" {
			_, _ = p.call(ctx, "DeleteDomainRecord", map[string]string{"RecordId": recID})
			out = append(out, toTypedRecord(rr))
		}
	}
	return out, nil
}

// ---- 2. TencentCloud DNSPod API 3.0 (TC3-HMAC-SHA256) ----

type tencentCloudDNSProvider struct {
	secretID  string
	secretKey string
	mu        sync.Mutex
	records   map[string]uint64
}

func hmacSHA256Bytes(key, msg []byte) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write(msg)
	return m.Sum(nil)
}

func (p *tencentCloudDNSProvider) call(ctx context.Context, action string, payload any) ([]byte, error) {
	const host = "dnspod.tencentcloudapi.com"
	const service = "dnspod"
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	ts := strconv.FormatInt(now.Unix(), 10)
	date := now.Format("2006-01-02")

	hashPayload := sha256.Sum256(bodyBytes)
	canonicalHeaders := fmt.Sprintf("content-type:application/json; charset=utf-8\nhost:%s\nx-tc-action:%s\n", host, strings.ToLower(action))
	signedHeaders := "content-type;host;x-tc-action"
	canonicalReq := "POST\n/\n\n" + canonicalHeaders + "\n" + signedHeaders + "\n" + hex.EncodeToString(hashPayload[:])
	hashCanon := sha256.Sum256([]byte(canonicalReq))

	credentialScope := fmt.Sprintf("%s/%s/tc3_request", date, service)
	stringToSign := fmt.Sprintf("TC3-HMAC-SHA256\n%s\n%s\n%s", ts, credentialScope, hex.EncodeToString(hashCanon[:]))

	secretDate := hmacSHA256Bytes([]byte("TC3"+p.secretKey), []byte(date))
	secretService := hmacSHA256Bytes(secretDate, []byte(service))
	secretSigning := hmacSHA256Bytes(secretService, []byte("tc3_request"))
	signature := hex.EncodeToString(hmacSHA256Bytes(secretSigning, []byte(stringToSign)))

	auth := fmt.Sprintf("TC3-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", p.secretID, credentialScope, signedHeaders, signature)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Host", host)
	req.Header.Set("X-TC-Action", action)
	req.Header.Set("X-TC-Version", "2021-03-23")
	req.Header.Set("X-TC-Timestamp", ts)
	req.Header.Set("Authorization", auth)

	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 || bytes.Contains(raw, []byte(`"Error":`)) {
		return nil, fmt.Errorf("TencentCloud DNS %s failed: %s", action, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func (p *tencentCloudDNSProvider) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	z := cleanZone(zone)
	out := make([]libdns.Record, 0, len(recs))
	for _, rec := range recs {
		rr := rec.RR()
		ttl := int(rr.TTL.Seconds())
		if ttl < 600 {
			ttl = 600
		}
		raw, err := p.call(ctx, "CreateRecord", map[string]any{
			"Domain":     z,
			"SubDomain":  rr.Name,
			"RecordType": strings.ToUpper(rr.Type),
			"RecordLine": "默认",
			"Value":      rr.Data,
			"TTL":        ttl,
		})
		if err != nil {
			return out, err
		}
		var parsed struct {
			Response struct {
				RecordId uint64 `json:"RecordId"`
			} `json:"Response"`
		}
		_ = json.Unmarshal(raw, &parsed)
		if parsed.Response.RecordId > 0 {
			p.mu.Lock()
			p.records[rrKey(z, rr)] = parsed.Response.RecordId
			p.mu.Unlock()
		}
		out = append(out, toTypedRecord(rr))
	}
	return out, nil
}

func (p *tencentCloudDNSProvider) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	z := cleanZone(zone)
	out := make([]libdns.Record, 0, len(recs))
	for _, rec := range recs {
		rr := rec.RR()
		key := rrKey(z, rr)
		p.mu.Lock()
		recID := p.records[key]
		delete(p.records, key)
		p.mu.Unlock()
		if recID > 0 {
			_, _ = p.call(ctx, "DeleteRecord", map[string]any{"Domain": z, "RecordId": recID})
			out = append(out, toTypedRecord(rr))
		}
	}
	return out, nil
}

// ---- 3. DNSPod Legacy API (dnsapi.cn) ----

type dnsPodProvider struct {
	loginToken string
	mu         sync.Mutex
	records    map[string]string
}

func (p *dnsPodProvider) call(ctx context.Context, endpoint string, form url.Values) ([]byte, error) {
	form.Set("login_token", p.loginToken)
	form.Set("format", "json")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://dnsapi.cn/"+endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "w-ui-acme/1.5")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var st struct {
		Status struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"status"`
	}
	_ = json.Unmarshal(raw, &st)
	if st.Status.Code != "1" {
		return nil, fmt.Errorf("DNSPod %s failed (code=%s): %s", endpoint, st.Status.Code, st.Status.Message)
	}
	return raw, nil
}

func (p *dnsPodProvider) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	z := cleanZone(zone)
	out := make([]libdns.Record, 0, len(recs))
	for _, rec := range recs {
		rr := rec.RR()
		form := url.Values{
			"domain":      {z},
			"sub_domain":  {rr.Name},
			"record_type": {strings.ToUpper(rr.Type)},
			"record_line": {"默认"},
			"value":       {rr.Data},
		}
		raw, err := p.call(ctx, "Record.Create", form)
		if err != nil {
			return out, err
		}
		var parsed struct {
			Record struct {
				ID string `json:"id"`
			} `json:"record"`
		}
		_ = json.Unmarshal(raw, &parsed)
		if parsed.Record.ID != "" {
			p.mu.Lock()
			p.records[rrKey(z, rr)] = parsed.Record.ID
			p.mu.Unlock()
		}
		out = append(out, toTypedRecord(rr))
	}
	return out, nil
}

func (p *dnsPodProvider) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	z := cleanZone(zone)
	out := make([]libdns.Record, 0, len(recs))
	for _, rec := range recs {
		rr := rec.RR()
		key := rrKey(z, rr)
		p.mu.Lock()
		recID := p.records[key]
		delete(p.records, key)
		p.mu.Unlock()
		if recID != "" {
			_, _ = p.call(ctx, "Record.Remove", url.Values{"domain": {z}, "record_id": {recID}})
			out = append(out, toTypedRecord(rr))
		}
	}
	return out, nil
}

// ---- 4. NameSilo API ----

type nameSiloProvider struct {
	apiKey  string
	mu      sync.Mutex
	records map[string]string
}

func (p *nameSiloProvider) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	z := cleanZone(zone)
	out := make([]libdns.Record, 0, len(recs))
	for _, rec := range recs {
		rr := rec.RR()
		q := url.Values{
			"version": {"1"},
			"type":    {"xml"},
			"key":     {p.apiKey},
			"domain":  {z},
			"rrtype":  {strings.ToUpper(rr.Type)},
			"rrhost":  {rr.Name},
			"rrvalue": {rr.Data},
			"rrttl":   {"3600"},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.namesilo.com/api/dnsAddRecord?"+q.Encode(), nil)
		if err != nil {
			return out, err
		}
		resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
		if err != nil {
			return out, err
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var parsed struct {
			Reply struct {
				Code     int    `xml:"code"`
				Detail   string `xml:"detail"`
				RecordID string `xml:"record_id"`
			} `xml:"reply"`
		}
		_ = xml.Unmarshal(raw, &parsed)
		if parsed.Reply.Code != 300 {
			return out, fmt.Errorf("NameSilo dnsAddRecord failed (%d): %s", parsed.Reply.Code, parsed.Reply.Detail)
		}
		if parsed.Reply.RecordID != "" {
			p.mu.Lock()
			p.records[rrKey(z, rr)] = parsed.Reply.RecordID
			p.mu.Unlock()
		}
		out = append(out, toTypedRecord(rr))
	}
	return out, nil
}

func (p *nameSiloProvider) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	z := cleanZone(zone)
	out := make([]libdns.Record, 0, len(recs))
	for _, rec := range recs {
		rr := rec.RR()
		key := rrKey(z, rr)
		p.mu.Lock()
		recID := p.records[key]
		delete(p.records, key)
		p.mu.Unlock()
		if recID != "" {
			q := url.Values{"version": {"1"}, "type": {"xml"}, "key": {p.apiKey}, "domain": {z}, "rrid": {recID}}
			if req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.namesilo.com/api/dnsDeleteRecord?"+q.Encode(), nil); err == nil {
				if resp, derr := (&http.Client{Timeout: 20 * time.Second}).Do(req); derr == nil {
					_ = resp.Body.Close()
				}
			}
			out = append(out, toTypedRecord(rr))
		}
	}
	return out, nil
}

// ---- 5. GoDaddy REST v1 API ----

type goDaddyProvider struct {
	apiKey    string
	apiSecret string
}

func (p *goDaddyProvider) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	z := cleanZone(zone)
	out := make([]libdns.Record, 0, len(recs))
	for _, rec := range recs {
		rr := rec.RR()
		ttl := int(rr.TTL.Seconds())
		if ttl < 600 {
			ttl = 600
		}
		payload, _ := json.Marshal([]map[string]any{{
			"type": strings.ToUpper(rr.Type),
			"name": rr.Name,
			"data": rr.Data,
			"ttl":  ttl,
		}})
		req, err := http.NewRequestWithContext(ctx, http.MethodPatch, fmt.Sprintf("https://api.godaddy.com/v1/domains/%s/records", z), bytes.NewReader(payload))
		if err != nil {
			return out, err
		}
		req.Header.Set("Authorization", "sso-key "+p.apiKey+":"+p.apiSecret)
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
		if err != nil {
			return out, err
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode >= 400 {
			return out, fmt.Errorf("GoDaddy append record failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		out = append(out, toTypedRecord(rr))
	}
	return out, nil
}

func (p *goDaddyProvider) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	z := cleanZone(zone)
	out := make([]libdns.Record, 0, len(recs))
	for _, rec := range recs {
		rr := rec.RR()
		u := fmt.Sprintf("https://api.godaddy.com/v1/domains/%s/records/%s/%s", z, strings.ToUpper(rr.Type), url.PathEscape(rr.Name))
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
		if err != nil {
			return out, err
		}
		req.Header.Set("Authorization", "sso-key "+p.apiKey+":"+p.apiSecret)
		if resp, derr := (&http.Client{Timeout: 20 * time.Second}).Do(req); derr == nil {
			_ = resp.Body.Close()
		}
		out = append(out, toTypedRecord(rr))
	}
	return out, nil
}
