package probe

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func nicLine(name string, rx, tx int64) string {
	return fmt.Sprintf("%s: %d 0 0 0 0 0 0 0 %d 0 0 0 0 0 0 0\n", name, rx, tx)
}

func simulatedNIC(data *string) *nicMeter {
	return &nicMeter{read: func() ([]byte, error) {
		if *data == "" {
			return nil, errors.New("模拟读取中断")
		}
		return []byte(*data), nil
	}}
}

func checkDrain(t *testing.T, m *nicMeter, wantRX, wantTX int64) int64 {
	t.Helper()
	rx, tx, peak := m.DrainNICBilling()
	if rx != wantRX || tx != wantTX {
		t.Fatalf("计费收到 %d/%d，期望 %d/%d", rx, tx, wantRX, wantTX)
	}
	return peak
}

func TestNICOfflineBillingAndReconnect(t *testing.T) {
	data := nicLine("test0", 100, 200)
	m := simulatedNIC(&data)
	m.SetNICFilter("")
	// --- 未连接主控时已经有流量，计费不依赖遥测首次上线 ---
	data = nicLine("test0", 110, 230)
	checkDrain(t, m, 10, 30)
	if first := m.sampleNIC(); first.rx != 0 || first.tx != 0 {
		t.Fatal("首次遥测应当只建立实时速率基线")
	}
	data = nicLine("test0", 140, 235)
	checkDrain(t, m, 30, 5)
	data = nicLine("test0", 145, 250)
	checkDrain(t, m, 5, 15)
	data = nicLine("test0", 150, 260)
	m.liveAt = time.Now().Add(-time.Second)
	if live := m.sampleNIC(); live.rx != 40 || live.tx != 30 || live.downBps <= 0 || live.upBps <= 0 {
		t.Fatalf("计费截断了遥测窗口: %+v", live)
	}
	if checkDrain(t, m, 5, 10) <= 0 || checkDrain(t, m, 0, 0) != 0 {
		t.Fatal("峰值没有按计费周期重置")
	}
}

func TestNICReadFailure(t *testing.T) {
	data := nicLine("test0", 200, 400)
	m := simulatedNIC(&data)
	initial := m.sampleNIC()
	data = nicLine("test0", 210, 420)
	m.sampleNIC()
	at := m.liveAt
	for _, bad := range []string{"", "test0: 20 0 0 0 0 0 0 0 bad 0 0 0 0 0 0 0", nicLine("test0", 2000, 4000) + "test1: 100"} {
		data = bad
		live := m.sampleNIC()
		if live.total != (nicBytes{210, 420}) || live.rx != 0 || live.tx != 0 || !m.liveAt.Equal(at) {
			t.Fatalf("读取失败覆盖了有效基线: %+v", live)
		}
	}
	checkDrain(t, m, 10, 20)
	data = nicLine("test0", 260, 490)
	live := m.sampleNIC()
	if initial.total != (nicBytes{200, 400}) || live.rx != 50 || live.tx != 70 {
		t.Fatalf("读取恢复后的方向增量异常: %+v", live)
	}
	checkDrain(t, m, 50, 70)
}

func TestNICFilterChangesAndResets(t *testing.T) {
	data := nicLine("a", 100, 80) + nicLine("b", 200, 300) + nicLine("lo", 900, 900)
	m := simulatedNIC(&data)
	if v := m.sampleNIC(); v.total != (nicBytes{300, 380}) {
		t.Fatal("自动模式未排除回环网卡")
	}
	// --- 一张网卡收方向重置，另一张正常增加，新网卡的历史计数不收费 ---
	data = nicLine("a", 2, 90) + nicLine("b", 220, 305) + nicLine("c", 9000, 8000)
	checkDrain(t, m, 20, 15)
	data = nicLine("a", 6, 100) + nicLine("b", 230, 310)
	m.SetNICFilter(" b, a ")
	m.SetNICFilter("a,b,b")
	data = nicLine("a", 9, 101) + nicLine("b", 240, 320) + nicLine("c", 9999, 9999)
	m.SetNICFilter("c")
	data = nicLine("a", 55, 200) + nicLine("c", 10001, 10003)
	checkDrain(t, m, 14+13+2, 15+11+4)
	data = nicLine("a", 100, 100)
	checkDrain(t, m, 0, 0)
	data = nicLine("c", 99999, 99999)
	checkDrain(t, m, 0, 0)
}

func TestNICOverflowAndFailedFilterSwitch(t *testing.T) {
	data := nicLine("a", 10, 20) + nicLine("b", 100, 200)
	m := simulatedNIC(&data)
	m.SetNICFilter("a")
	data = nicLine("a", 30, 50) + nicLine("b", 110, 210)
	m.sampleNIC()
	data = nicLine("a", 1<<62, 1<<62+100)
	checkDrain(t, m, 20, 30)
	data = ""
	m.SetNICFilter("a,b")
	data = nicLine("a", 35, 60) + nicLine("b", 5000, 6000)
	checkDrain(t, m, 5, 10)
}

func TestNICConcurrentDrainAndTelemetry(t *testing.T) {
	var reads int64
	m := &nicMeter{read: func() ([]byte, error) {
		reads++
		return []byte(nicLine("test0", reads, reads*3)), nil
	}}
	m.SetNICFilter("test0")
	var wg sync.WaitGroup
	var rx, tx int64
	wg.Go(func() {
		for range 100 {
			m.sampleNIC()
		}
	})
	wg.Go(func() {
		for range 100 {
			r, w, _ := m.DrainNICBilling()
			rx, tx = rx+r, tx+w
		}
	})
	wg.Wait()
	checkDrain(t, m, 201-rx, 603-tx)
}
