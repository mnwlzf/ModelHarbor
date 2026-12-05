package persistence

import (
	"context"
	"testing"
)

// The model pool page must only list models that at least one key can still
// reach. A model whose every key is disabled, missing from the catalog or
// manually disabled cannot be served at all.
func TestOverviewHidesModelsNoKeyCanReach(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx := context.Background()
	if _, err := s.RefreshTokenModels(ctx, token, []string{"reachable", "unavailable", "disabled-model"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE token_models SET available=0 WHERE token_id=? AND name='unavailable'`, token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE token_models SET manual_disabled=1,enabled=0 WHERE token_id=? AND name='disabled-model'`, token); err != nil {
		t.Fatal(err)
	}
	// A second key whose only model cannot be served because the key is disabled.
	other, err := s.CreateAccountToken(ctx, account, "disabled-key", "secret-x", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.RefreshTokenModels(ctx, other, []string{"orphan-model"}, true); err != nil {
		t.Fatal(err)
	}
	if err = s.ToggleAccountToken(ctx, other, false); err != nil {
		t.Fatal(err)
	}

	overview, err := s.ModelPoolOverview(ctx, 1, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, m := range overview.Models {
		names[m.Name] = true
	}
	if !names["reachable"] {
		t.Fatalf("reachable model hidden: %+v", names)
	}
	for _, hidden := range []string{"unavailable", "disabled-model", "orphan-model"} {
		if names[hidden] {
			t.Fatalf("%s listed although no key can reach it: %+v", hidden, names)
		}
	}
	if overview.Total != 1 {
		t.Fatalf("total=%d, want 1", overview.Total)
	}

	// Re-enabling the key makes its model reachable again.
	if err = s.ToggleAccountToken(ctx, other, true); err != nil {
		t.Fatal(err)
	}
	overview, err = s.ModelPoolOverview(ctx, 1, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range overview.Models {
		if m.Name == "orphan-model" {
			found = true
		}
	}
	if !found {
		t.Fatal("model did not return after its key was re-enabled")
	}
}
