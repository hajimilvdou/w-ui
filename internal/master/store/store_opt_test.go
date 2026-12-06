package store

import (
	"context"
	"testing"
)

func TestAllSettingsCacheCoherencyAndAtomicSetSettings(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// Initial AllSettings should return seeded defaults from RAM cache.
	all := st.AllSettings()
	if all[SettingProbeSiteTitle] != "Server Monitor" {
		t.Fatalf("expected cached default title, got %q", all[SettingProbeSiteTitle])
	}

	// Mutating the returned map MUST NOT corrupt the internal cache.
	all[SettingProbeSiteTitle] = "TAMPERED"
	if got := st.GetSetting(ctx, SettingProbeSiteTitle, ""); got != "Server Monitor" {
		t.Fatalf("cache was mutated by caller map edit: %q", got)
	}

	// Batch atomic SetSettings updates both DB and RAM cache coherently.
	if err := st.SetSettings(ctx, map[string]string{
		SettingProbeSiteTitle: "Edge Status",
		SettingProbeEnabled:   "true",
		SettingPanelTheme:     "classic",
	}); err != nil {
		t.Fatalf("SetSettings failed: %v", err)
	}

	all2 := st.AllSettings()
	if all2[SettingProbeSiteTitle] != "Edge Status" || all2[SettingProbeEnabled] != "true" || all2[SettingPanelTheme] != "classic" {
		t.Fatalf("AllSettings mismatch after SetSettings: %+v", all2)
	}
	if !st.IsProbeEnabled(ctx) {
		t.Fatal("expected IsProbeEnabled=true after SetSettings")
	}

	// Verify DB persistence matches RAM cache.
	var row SystemSetting
	if err := st.ReadDB().WithContext(ctx).First(&row, "key = ?", SettingProbeSiteTitle).Error; err != nil {
		t.Fatalf("ReadDB setting query failed: %v", err)
	}
	if row.Value != "Edge Status" {
		t.Fatalf("expected persisted value 'Edge Status', got %q", row.Value)
	}
}
