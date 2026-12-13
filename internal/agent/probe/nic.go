package probe

import (
	"maps"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type nicBytes struct{ rx, tx uint64 }

type nicSample struct {
	total                  nicBytes
	rx, tx, downBps, upBps int64
}

// --- 遥测和计费共用一份网卡读数，各自结算自己的时间窗口 ---
type nicMeter struct {
	mu                   sync.Mutex
	read                 func() ([]byte, error)
	filter               map[string]bool
	prev                 map[string]nicBytes
	total                nicBytes
	liveAt               time.Time
	liveRX, liveTX       int64
	billRX, billTX, peak int64
}

// SetNICFilter 设置网卡白名单。切换前先收齐旧网卡的增量，再用同一次读数建立新基线。
func (m *nicMeter) SetNICFilter(filter string) {
	next := make(map[string]bool)
	for part := range strings.SplitSeq(filter, ",") {
		if name := strings.TrimSpace(part); name != "" {
			next[name] = true
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.prev != nil && maps.Equal(next, m.filter) {
		return
	}
	if !m.refresh() {
		// --- 无法读取切换时刻的计数时，只有新旧名单共有的网卡能延续基线 ---
		maps.DeleteFunc(m.prev, func(name string, _ nicBytes) bool { return !m.selected(name) })
	}
	m.filter = next
	m.liveAt = time.Time{}
	m.liveRX, m.liveTX = 0, 0
	m.total = m.selectedTotals()
}

func (m *nicMeter) selected(name string) bool {
	if len(m.filter) != 0 {
		return m.filter[name]
	}
	return !isExcludedVirtualNIC(name)
}

func (m *nicMeter) selectedTotals() (total nicBytes) {
	for name, v := range m.prev {
		if m.selected(name) {
			total.rx += v.rx
			total.tx += v.tx
		}
	}
	return total
}

// --- 仅在整次读取成功后推进基线。按网卡、按方向分别计算，避免热插拔产生历史流量尖峰 ---
func (m *nicMeter) refresh() bool {
	var data []byte
	var err error
	if m.read == nil {
		data, err = os.ReadFile("/proc/net/dev")
	} else {
		data, err = m.read()
	}
	if err != nil {
		return false
	}
	current := parseNIC(data)
	if len(current) == 0 {
		return false
	}
	// --- 报文中的收、发及合计均为 int64。先验证全部增量，再同时推进两个窗口 ---
	room := uint64(math.MaxInt64 - max(m.liveRX+m.liveTX, m.billRX+m.billTX))
	var rx, tx int64
	for name, v := range current {
		old, known := m.prev[name]
		if !known || !m.selected(name) {
			continue
		}
		dr := max(v.rx, old.rx) - old.rx
		dt := max(v.tx, old.tx) - old.tx
		if dr > room || dt > room-dr {
			return false
		}
		room -= dr + dt
		rx += int64(dr)
		tx += int64(dt)
	}
	m.liveRX += rx
	m.liveTX += tx
	m.billRX += rx
	m.billTX += tx
	m.prev = current
	m.total = m.selectedTotals()
	return true
}

func (m *nicMeter) sampleNIC() nicSample {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.refresh() {
		return nicSample{total: m.total}
	}
	now := time.Now()
	s := nicSample{total: m.total}
	if !m.liveAt.IsZero() {
		s.rx, s.tx = m.liveRX, m.liveTX
		if elapsed := now.Sub(m.liveAt).Seconds(); elapsed > 0 {
			s.downBps = int64(float64(s.rx) / elapsed)
			s.upBps = int64(float64(s.tx) / elapsed)
			m.peak = max(m.peak, s.downBps+s.upBps)
		}
	}
	m.liveRX, m.liveTX, m.liveAt = 0, 0, now
	return s
}

// DrainNICBilling 即使控制连接断开也采集一次，仅取走尚未入队的网卡流量与峰值。
func (m *nicMeter) DrainNICBilling() (rx, tx, peak int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refresh()
	rx, tx, peak = m.billRX, m.billTX, m.peak
	m.billRX, m.billTX, m.peak = 0, 0, 0
	return
}

func isExcludedVirtualNIC(iface string) bool {
	if iface == "lo" {
		return true
	}
	for _, p := range []string{
		"docker", "veth", "br-", "virbr", "tun", "tap", "wg",
		"warp", "tailscale", "zt", "cni", "flannel", "cali", "podman", "bond",
	} {
		if strings.HasPrefix(iface, p) {
			return true
		}
	}
	return false
}

func parseNIC(data []byte) map[string]nicBytes {
	counters := make(map[string]nicBytes)
	for line := range strings.SplitSeq(string(data), "\n") {
		name, values, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(values)
		if len(fields) < 16 {
			return nil
		}
		rx, rxErr := strconv.ParseUint(fields[0], 10, 64)
		tx, txErr := strconv.ParseUint(fields[8], 10, 64)
		if rxErr != nil || txErr != nil {
			return nil
		}
		counters[strings.TrimSpace(name)] = nicBytes{rx, tx}
	}
	return counters
}
