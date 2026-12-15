package api

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"w-ui/internal/master/store"
)

// --- 只在内存中切换套餐，覆盖永久、默认期限、切回及错套餐续期 ---
func TestOfflinePlanTerms(t *testing.T) {
	st, send := offlinePlanRouter(t)
	db := st.DB()
	plans := []store.Plan{{Name: "A"}, {Name: "B", DefaultExpireDays: 7}, {Name: "C"}}
	if err := db.Create(&plans).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&plans[2]).Update("default_expire_days", 0).Error; err != nil {
		t.Fatal(err)
	}
	a, b, c := plans[0].ID, plans[1].ID, plans[2].ID
	users := []store.User{
		{Username: "first", UUID: "first", SubToken: "first", PlanID: a, TrafficUsedBytes: 51},
		{Username: "other", UUID: "other", SubToken: "other", PlanID: a},
	}
	if err := db.Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	id := users[0].ID
	path := fmt.Sprintf("users/%d", id)
	get := func(plan uint) store.User {
		t.Helper()
		var u store.User
		if err := db.First(&u, id).Error; err != nil || u.PlanID != plan || u.TrafficUsedBytes != 51 {
			t.Fatalf("套餐或用量不符 %d %v", u.PlanID, err)
		}
		return u
	}
	move := func(plan uint) {
		t.Helper()
		send("PUT", path, fmt.Sprintf(`{"plan_id":%d}`, plan), 200)
	}
	send("PUT", path, fmt.Sprintf(`{"plan_id":%d,"expected_default_expire_days":30}`, b), 409)
	// --- 批量换套餐沿用确认时的默认天数，变化后整批回滚 ---
	send("POST", "users/batch-action", fmt.Sprintf(`{"action":"set_plan","plan_id":%d,"expected_default_expire_days":0,"user_ids":[%d,%d]}`, b, id, users[1].ID), 409)
	get(a)
	before := time.Now().UTC()
	move(b)
	first := get(b)
	if first.ExpireAt == nil || first.ExpireAt.Before(before.AddDate(0, 0, 7)) || first.ExpireAt.After(time.Now().UTC().AddDate(0, 0, 7)) {
		t.Fatal("首次绑定没有继承默认天数")
	}
	move(b)
	if at := get(b).ExpireAt; at == nil || !at.Equal(*first.ExpireAt) {
		t.Fatal("同套餐重复保存改变期限")
	}
	send("POST", path+"/renew", `{"days":30}`, 200)
	end := first.ExpireAt.AddDate(0, 0, 30)
	move(c)
	if get(c).ExpireAt != nil {
		t.Fatal("未继承永久套餐")
	}
	stale := fmt.Sprintf(`{"days":30,"expected_renewals":{"%d":{"enabled":true,"plan_id":%d,"expire_at":null}}}`, id, a)
	send("POST", path+"/renew", stale, 409)
	move(a)
	if get(a).ExpireAt != nil {
		t.Fatal("切回时永久期限丢失")
	}
	var list []struct {
		ID    uint
		Saved map[uint]*time.Time `json:"plan_expiries"`
	}
	if err := json.Unmarshal(send("GET", "users", "", 200).Body.Bytes(), &list); err != nil || len(list) != 2 {
		t.Fatal("用户列表异常", err)
	}
	if list[0].Saved[b] == nil || !list[0].Saved[b].Equal(end) || len(list[1].Saved) != 0 {
		t.Fatal("套餐期限跨用户或列表不一致")
	}
	if at, ok := list[0].Saved[c]; !ok || at != nil {
		t.Fatal("历史永久套餐被当作未绑定")
	}
	send("POST", "users/batch-action", fmt.Sprintf(`{"action":"set_plan","plan_id":%d,"user_ids":[%d,%d]}`, b, id, users[1].ID), 200)
	if at := get(b).ExpireAt; at == nil || !at.Equal(end) {
		t.Fatal("批量切回丢失原套餐续期结果")
	}
	var other store.User
	if err := db.First(&other, users[1].ID).Error; err != nil || other.ExpireAt == nil || !other.ExpireAt.Before(end) {
		t.Fatal("同套餐不同用户期限未隔离")
	}
	send("DELETE", fmt.Sprintf("plans/%d", c), "", 200)
	var count int64
	if err := db.Model(&store.UserPlanTerm{}).Where("plan_id = ?", c).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("删除套餐后仍有 %d 条历史记录: %v", count, err)
	}
	send("POST", "users/batch-action", fmt.Sprintf(`{"action":"set_plan","plan_id":%d,"user_ids":[%d,%d]}`, a, id, users[1].ID), 200)
	if get(a).ExpireAt != nil {
		t.Fatal("批量切回未恢复永久期限")
	}
	send("DELETE", path, "", 200)
	if err := db.Model(&store.UserPlanTerm{}).Where("user_id = ? OR plan_id = ?", id, c).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("删除后仍有 %d 条历史记录: %v", count, err)
	}
}

func TestOfflinePlanTermStart(t *testing.T) {
	st, send := offlinePlanRouter(t)
	db := st.DB()
	plans := []store.Plan{{Name: "A"}, {Name: "B"}}
	if err := db.Create(&plans).Error; err != nil {
		t.Fatal(err)
	}
	u := store.User{Username: "date", UUID: "date", PlanID: plans[0].ID, TrafficUsedBytes: 13}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("users/%d", u.ID)
	edit := func(term string, status int) {
		t.Helper()
		body := fmt.Sprintf(`{"plan_id":%d,"plan_term":%s,"expected_renewals":{"%d":{"enabled":true,"plan_id":%d,"expire_at":null}}}`, plans[1].ID, term, u.ID, u.PlanID)
		send("PUT", path, body, status)
	}
	for _, bad := range []string{`{"days":0}`, `{"days":-1}`, `{"days":30,"start_at":"invalid"}`, `{"days":30,"start_at":"2000-01-01T00:00:00Z"}`, `{"days":30,"permanent":true}`, `{"days":30,"start_at":"9999-12-31T00:00:00Z"}`} {
		edit(bad, 400)
	}
	var saved int64
	if err := db.Model(&store.UserPlanTerm{}).Count(&saved).Error; err != nil || saved != 0 {
		t.Fatal("无效提交留下了历史期限")
	}
	const term = `{"days":30,"start_at":"2040-02-01T00:00:00+08:00"}`
	edit(term, 200)
	edit(term, 409)
	var got store.User
	expected := time.Date(2040, 3, 1, 16, 0, 0, 0, time.UTC)
	if err := db.First(&got, u.ID).Error; err != nil || got.ExpireAt == nil || !got.ExpireAt.Equal(expected) || got.PlanID != plans[1].ID || !got.ProxyEnabledAt(time.Now()) || got.TrafficUsedBytes != 13 {
		t.Fatalf("指定日期续期错误 %v %v", got.ExpireAt, err)
	}
	snapshot := func(at time.Time) string {
		return fmt.Sprintf(`{"%d":{"enabled":true,"plan_id":%d,"expire_at":%q}}`, u.ID, got.PlanID, at.Format(time.RFC3339Nano))
	}
	send("PUT", path, fmt.Sprintf(`{"plan_term":{"days":60},"expected_renewals":%s}`, snapshot(expected)), 200)
	send("PUT", path, fmt.Sprintf(`{"plan_term":{"permanent":true},"expected_renewals":%s}`, snapshot(expected.AddDate(0, 0, 60))), 200)
	var permanent store.User
	if err := db.First(&permanent, u.ID).Error; err != nil || permanent.ExpireAt != nil || permanent.TrafficUsedBytes != 13 {
		t.Fatalf("延长后设置永久失败 %v", err)
	}
}
