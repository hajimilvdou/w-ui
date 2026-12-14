package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"w-ui/internal/master/store"
)

// --- 用户限额的空值表示继承，零表示不限，正数使用独立额度 ---
func TestOfflineUserLimits(t *testing.T) {
	st, send := offlinePlanRouter(t)
	db := st.DB()
	plans := []store.Plan{
		{Name: "first", TrafficLimitBytes: 1234, SpeedLimitKbps: 128},
		{Name: "second", TrafficLimitBytes: 5678, SpeedLimitKbps: 512, OverLimitAction: "warn_only"},
	}
	if err := db.Create(&plans).Error; err != nil {
		t.Fatal(err)
	}
	u := store.User{PlanID: plans[0].ID, Username: "local", UUID: "local"}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("users/%d", u.ID)
	read := func() store.User {
		t.Helper()
		var user store.User
		if err := db.Preload("Plan").First(&user, u.ID).Error; err != nil {
			t.Fatal(err)
		}
		return user
	}
	send(http.MethodPut, path, `{"traffic_limit_override":9007199254740993,"SpeedLimitOverride":0}`, 200)
	got := read()
	if got.EffectiveTrafficLimit() != 9007199254740993 || got.EffectiveSpeedLimitKbps() != 0 {
		t.Fatalf("limits %d, %d", got.EffectiveTrafficLimit(), got.EffectiveSpeedLimitKbps())
	}
	for _, body := range []string{
		`{"speed_limit_override":-1}`, `{"TrafficLimitOverride":-1}`, `{"speed_limit_override":0.5}`,
		`{"traffic_limit_override":1,"TrafficLimitOverride":2}`, `{"traffic_limit_override":"3"}`, `{"traffic_used_bytes":1.25}`,
	} {
		send(http.MethodPut, path, body, 400)
	}
	send(http.MethodPut, path, fmt.Sprintf(`{"plan_id":%d,"nickname":"new"}`, plans[1].ID), 200)
	got = read()
	if got.EffectiveTrafficLimit() != 9007199254740993 || got.EffectiveSpeedLimitKbps() != 0 || got.Nickname != "new" || got.PlanID != plans[1].ID {
		t.Fatal("unrelated edit lost overrides")
	}
	checkList := func(traffic, speed string, bytes int64, kbps int) {
		t.Helper()
		res := send(http.MethodGet, "users", "", 200)
		var rows []struct {
			Traffic json.RawMessage `json:"traffic_limit_override"`
			Speed   json.RawMessage `json:"speed_limit_override"`
			Bytes   int64           `json:"traffic_limit_bytes"`
			Kbps    int             `json:"speed_limit_kbps"`
			Action  string          `json:"over_limit_action"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &rows); err != nil || len(rows) != 1 {
			t.Fatalf("user list: %v", err)
		}
		row := rows[0]
		if string(row.Traffic) != traffic || string(row.Speed) != speed || row.Bytes != bytes || row.Kbps != kbps || row.Action != "warn_only" {
			t.Fatal("incorrect override or effective limit")
		}
	}
	checkList("9007199254740993", "0", 9007199254740993, 0)
	send(http.MethodPut, path, `{"traffic_limit_override":null,"speed_limit_override":256}`, 200)
	checkList("null", "256", 5678, 256)
	send(http.MethodPut, path, `{"TrafficLimitOverride":0,"SpeedLimitOverride":null}`, 200)
	checkList("0", "null", 0, 512)
	send(http.MethodPut, path, `{"traffic_limit_override":null}`, 200)
	checkList("null", "null", 5678, 512)
}

func TestOfflineUserLimitsListFailure(t *testing.T) {
	st, send := offlinePlanRouter(t)
	if err := st.DB().Exec("ALTER TABLE users RENAME TO unavailable_users").Error; err != nil {
		t.Fatal(err)
	}
	send(http.MethodGet, "users", "", http.StatusInternalServerError)
}
