package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"w-ui/internal/master/store"
)

func TestOfflineOrderConflicts(t *testing.T) {
	for _, base := range []string{"nodes", "probe-targets"} {
		t.Run(base, func(t *testing.T) {
			st, send := offlineNodeRouter(t, base)
			var model any = &store.ProbeTarget{}
			if base == "nodes" {
				model = &store.Node{}
				if err := st.DB().Create(&[]store.Node{{Name: "one"}, {Name: "two"}, {Name: "three"}}).Error; err != nil {
					t.Fatal(err)
				}
			}
			read := func() []uint {
				t.Helper()
				var ids []uint
				if err := st.DB().Model(model).Order("sort_order, id").Pluck("id", &ids).Error; err != nil || len(ids) < 2 {
					t.Fatalf("读取顺序失败 %v", err)
				}
				return ids
			}
			check := func(ids, previous []uint, want int) {
				t.Helper()
				body, err := json.Marshal(map[string][]uint{"ids": ids, "previous_ids": previous})
				if err != nil {
					t.Fatal(err)
				}
				if got := send(http.MethodPost, "reorder", string(body)); got != want {
					t.Errorf("排序返回 %d，预期 %d", got, want)
				}
			}
			old := read()
			next := slices.Clone(old)
			next[0], next[1] = next[1], next[0]
			check([]uint{0}, nil, http.StatusBadRequest)
			check([]uint{old[0], old[0]}, nil, http.StatusBadRequest)
			check([]uint{old[1], 999999}, nil, http.StatusNotFound)
			check(next[1:], old, http.StatusBadRequest)
			if !slices.Equal(old, read()) {
				t.Fatal("无效请求改变了原始顺序")
			}
			check(next, old, http.StatusOK)
			check(old, old, http.StatusConflict)
			check(old[1:], next[1:], http.StatusConflict)
			if !slices.Equal(next, read()) {
				t.Fatal("过期页面覆盖了新顺序")
			}
			check(old, nil, http.StatusOK)
			if !slices.Equal(old, read()) {
				t.Fatal("旧版客户端未能恢复顺序")
			}
			// --- 未改变位置的行不应被重写 ---
			table := "nodes"
			if base == "probe-targets" {
				table = "probe_targets"
			}
			if err := st.DB().Exec("CREATE TRIGGER block_rewrite BEFORE UPDATE OF sort_order ON " + table + " WHEN NEW.sort_order = OLD.sort_order BEGIN SELECT RAISE(ABORT, 'test'); END").Error; err != nil {
				t.Fatal(err)
			}
			check(old, old, http.StatusOK)
			check(next, old, http.StatusOK)
		})
	}
}

func TestOfflineOrderRollback(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	nodes := make([]store.Node, 204)
	for i := range nodes {
		nodes[i] = store.Node{Name: fmt.Sprintf("item-%d", i), SortOrder: i + 1}
	}
	if err := st.DB().CreateInBatches(nodes, 10).Error; err != nil {
		t.Fatal(err)
	}
	ids := make([]uint, len(nodes))
	for i, n := range nodes {
		ids[len(nodes)-1-i] = n.ID
	}
	body, err := json.Marshal(map[string][]uint{"ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	// --- 故意让靠后的批次失败，先前的更新也必须撤销 ---
	if err := st.DB().Exec(fmt.Sprintf("CREATE TRIGGER reject_sort BEFORE UPDATE OF sort_order ON nodes WHEN OLD.id = %d BEGIN SELECT RAISE(ABORT, 'test'); END", nodes[0].ID)).Error; err != nil {
		t.Fatal(err)
	}
	if got := send(http.MethodPost, "reorder", string(body)); got != http.StatusInternalServerError {
		t.Errorf("排序回滚后返回 %d", got)
	}
	var current []store.Node
	if err := st.DB().Order("id").Find(&current).Error; err != nil || len(current) != len(nodes) {
		t.Fatalf("读取服务器失败 %v", err)
	}
	for i, n := range current {
		if n.SortOrder != nodes[i].SortOrder {
			t.Fatal("跨批次回滚不完整")
		}
	}
	if err := st.DB().Exec("DROP TRIGGER reject_sort").Error; err != nil {
		t.Fatal(err)
	}
	if got := send(http.MethodPost, "reorder", string(body)); got != http.StatusOK {
		t.Fatalf("重试失败 %d", got)
	}
	var actual []uint
	if err := st.DB().Model(&store.Node{}).Order("sort_order, id").Pluck("id", &actual).Error; err != nil || !slices.Equal(actual, ids) {
		t.Fatalf("批量排序结果不符 %v", err)
	}
}
