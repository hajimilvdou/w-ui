package xray

import (
	"context"
	"net/netip"
	"strings"
	"time"

	"github.com/sagernet/sing/common/cache"
	"golang.org/x/sync/singleflight"

	"w-ui/pkg/protocol"
)

// --- 同一内核的多目标 UDP 共享解析结果，切换配置后不沿用旧实例的缓存 ---
type uotLookup func(context.Context, string, string) ([]netip.Addr, error)

type uotDNS struct {
	owner   context.Context
	lookup  uotLookup
	answers *cache.LruCache[string, uotAddresses]
	pending singleflight.Group
}

type uotAddresses struct{ v4, v6 netip.Addr }

func newUoTDNS(owner context.Context, lookup uotLookup) *uotDNS {
	return &uotDNS{
		owner:   owner,
		lookup:  lookup,
		answers: cache.New(cache.WithSize[string, uotAddresses](256), cache.WithAge[string, uotAddresses](60)),
	}
}

func (a uotAddresses) choose(mode protocol.IPStackMode) netip.Addr {
	switch mode {
	case protocol.IPModeV4Only:
		return a.v4
	case protocol.IPModeV6Only:
		return a.v6
	case protocol.IPModeDualPreferV6:
		if a.v6.IsValid() {
			return a.v6
		}
		return a.v4
	default:
		if a.v4.IsValid() {
			return a.v4
		}
		return a.v6
	}
}

func (d *uotDNS) resolve(ctx context.Context, name string, mode protocol.IPStackMode) netip.Addr {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || ctx.Err() != nil || d.owner.Err() != nil {
		return netip.Addr{}
	}
	network := "ip"
	switch mode {
	case protocol.IPModeV4Only:
		network = "ip4"
	case protocol.IPModeV6Only:
		network = "ip6"
	}
	key := network + "|" + name
	if hit, ok := d.answers.Load(key); ok {
		return hit.choose(mode)
	}

	// --- 两种双栈偏好共用一次查询，单个会话取消不影响其他等待者 ---
	result := d.pending.DoChan(key, func() (any, error) {
		if hit, ok := d.answers.Load(key); ok {
			return hit, nil
		}
		query, cancel := context.WithTimeout(d.owner, 3*time.Second)
		defer cancel()
		ips, err := d.lookup(query, network, name)
		if err != nil {
			return nil, err
		}
		if err := query.Err(); err != nil {
			return nil, err
		}
		var answer uotAddresses
		for _, ip := range ips {
			ip = ip.Unmap()
			if ip.Is4() && !answer.v4.IsValid() && network != "ip6" {
				answer.v4 = ip
			} else if ip.Is6() && !answer.v6.IsValid() && network != "ip4" {
				answer.v6 = ip
			}
		}
		if answer.v4.IsValid() || answer.v6.IsValid() {
			d.answers.Store(key, answer)
		}
		return answer, nil
	})
	select {
	case <-ctx.Done():
	case <-d.owner.Done():
	case r := <-result:
		if r.Err == nil && ctx.Err() == nil && d.owner.Err() == nil {
			return r.Val.(uotAddresses).choose(mode)
		}
	}
	return netip.Addr{}
}
