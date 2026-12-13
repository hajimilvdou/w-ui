package scheduler

import (
	"context"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 在 UTC 23:37 或整点启动调度循环，按虚拟时间推进，避免依赖主机时区和实际日期 ---
func TestQuotaClockMidnight(t *testing.T) {
	for _, scenario := range []string{"normal", "busyHook", "retry", "hourlyOverlap"} {
		t.Run(scenario, func(t *testing.T) {
			st := openRetentionStore(t, ":memory:")
			synctest.Test(t, func(t *testing.T) {
				untilDue := 23 * time.Minute
				if scenario == "hourlyOverlap" {
					untilDue = time.Hour
				}
				time.Sleep(24*time.Hour - untilDue)
				start := time.Now().UTC()
				due := start.Add(untilDue)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				plan := store.Plan{Name: "monthly", MonthlyResetEnabled: true, ResetDay: due.Day(), TrafficLimitBytes: 100}
				node := store.Node{Name: "offline", TrafficMultiplier: 1}
				db := st.DB()
				for _, row := range []any{&plan, &node} {
					if err := db.Create(row).Error; err != nil {
						t.Fatal(err)
					}
				}
				user := store.User{Username: "cycle", PlanID: plan.ID, Enabled: true, CreatedAt: start.AddDate(0, -1, 0)}
				if err := db.Create(&user).Error; err != nil {
					t.Fatal(err)
				}
				ingest := func(seq, up int64, at time.Time, duplicate bool) {
					t.Helper()
					report := protocol.TrafficReportPayload{
						NodeID: node.ID, XrayBootID: "offline", Seq: seq, BatchID: strconv.FormatInt(seq, 10),
						StatDate: at.Format(time.DateOnly), CapturedAtUnixMS: at.UnixMilli(),
						UserDeltas: []protocol.UserTrafficDelta{{UserID: user.ID, InboundID: 1, UpBytes: up}},
					}
					got, err := st.IngestTrafficReport(ctx, report, time.Now().UTC())
					if err != nil || got.Duplicate != duplicate {
						t.Fatalf("第 %d 批入账异常: %v", seq, err)
					}
				}
				check := func(used int64, reset bool) {
					t.Helper()
					synctest.Wait()
					var got store.User
					if err := st.ReadDB().Preload("Plan").First(&got, user.ID).Error; err != nil {
						t.Fatal(err)
					}
					if got.TrafficUsedBytes != used || got.IsBlockedAt(time.Now()) != (used >= plan.TrafficLimitBytes) {
						t.Fatalf("当前时间 %v，已用 %d，期望 %d", time.Now().UTC(), got.TrafficUsedBytes, used)
					}
					if reset && (got.QuotaResetUTCAt == nil || !got.QuotaResetUTCAt.Equal(due)) {
						t.Fatalf("重置时间 %v，期望 %v", got.QuotaResetUTCAt, due)
					}
				}
				ingest(1, 100, start, false)
				job := New(st, nil)
				if scenario == "busyHook" {
					// --- 模拟耗时的证书检查，只等待取消，不进行网络调用 ---
					job.SetSubIPCertHook(func(ctx context.Context) { <-ctx.Done() })
				}
				go job.Run(ctx)
				synctest.Wait()
				time.Sleep(time.Until(due) - time.Second)
				check(100, false)
				if scenario == "retry" {
					if err := db.Exec(`CREATE TRIGGER reject_reset BEFORE UPDATE OF traffic_used_bytes ON users
						BEGIN SELECT RAISE(ABORT, 'reset failed'); END`).Error; err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(time.Second)
				if scenario == "retry" {
					check(100, false)
					if marker := st.GetSetting(ctx, store.SettingLastTrafficResetDate, ""); marker != start.Format(time.DateOnly) {
						t.Fatalf("失败后日期标记被推进: %s", marker)
					}
					if err := db.Exec("DROP TRIGGER reject_reset").Error; err != nil {
						t.Fatal(err)
					}
				} else {
					check(0, true)
				}
				ingest(2, 17, due, false)
				if scenario == "retry" {
					time.Sleep(5 * time.Minute)
				}
				check(17, true)
				// --- 上一日迟到批次只进历史账，同一批重发仍只计一次 ---
				ingest(3, 60, due.Add(-time.Second), false)
				ingest(3, 60, due.Add(-time.Second), true)
				check(17, true)
				var history store.TrafficDaily
				if err := st.ReadDB().Where("stat_date = ? AND user_id = ?", start.Format(time.DateOnly), user.ID).First(&history).Error; err != nil || history.BilledBytes != 160 {
					t.Fatalf("上一日账单 %d，期望 160: %v", history.BilledBytes, err)
				}
				if scenario == "busyHook" {
					// --- 下一天仍要按时推进日期，但同一套餐周期不能重复归零 ---
					time.Sleep(24 * time.Hour)
					check(17, true)
					if marker := st.GetSetting(ctx, store.SettingLastTrafficResetDate, ""); marker != due.AddDate(0, 0, 1).Format(time.DateOnly) {
						t.Fatalf("第二个零点未执行: %s", marker)
					}
				}
			})
		})
	}
}
