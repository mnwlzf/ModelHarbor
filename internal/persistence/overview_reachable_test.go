package persistence

import (
	"context"
	"testing"
)

// "0 / 2 Key 可用" must count the keys that really carry the model. A key whose
// catalog never listed it, dropped it upstream or excluded it is not a candidate
// and must not inflate the denominator.
func TestOverviewCountsOnlyKeysThatCarryTheModel(t *testing.T) {
	s, _, account, one, two := modelStore(t)
	ctx := context.Background()
	for _, id := range []int64{one, two} {
		if _, err := s.RefreshTokenModels(ctx, id, []string{"shared"}, true); err != nil {
			t.Fatal(err)
		}
	}
	// A third key that offers a different model must not appear as a source.
	third, err := s.CreateAccountToken(ctx, account, "three", "secret-3", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.RefreshTokenModels(ctx, third, []string{"other"}, true); err != nil {
		t.Fatal(err)
	}
	shared := func() *PoolModelSummary {
		t.Helper()
		v, err := s.ModelPoolOverview(ctx, 1, 20, "")
		if err != nil {
			t.Fatal(err)
		}
		for i := range v.Models {
			if v.Models[i].Name == "shared" {
				return &v.Models[i]
			}
		}
		t.Fatalf("shared model missing: %+v", v.Models)
		return nil
	}
	holds := func(m *PoolModelSummary) map[int64]bool {
		out := map[int64]bool{}
		for _, src := range m.Sources {
			if src.Holds != (src.Available && src.Enabled) {
				t.Fatalf("holds flag disagrees with catalog state: %+v", src)
			}
			if src.TokenID == third {
				t.Fatalf("key without the model listed as a source: %+v", src)
			}
			out[src.TokenID] = src.Holds
		}
		return out
	}
	m := shared()
	if m.HolderSources != 2 || m.ReadySources != 0 || len(m.Sources) != 2 {
		t.Fatalf("two keys carry the model: %+v", m)
	}
	if h := holds(m); !h[one] || !h[two] {
		t.Fatalf("both keys should hold the model: %+v", h)
	}

	// The upstream catalog dropped the model for key one: it stays visible as an
	// explanation, but it is no longer one of the keys that has the model.
	if _, err = s.DB.ExecContext(ctx, `UPDATE token_models SET available=0 WHERE token_id=? AND name='shared'`, one); err != nil {
		t.Fatal(err)
	}
	m = shared()
	if m.HolderSources != 1 || len(m.Sources) != 2 {
		t.Fatalf("dropped model still counted as a holder: %+v", m)
	}
	if h := holds(m); h[one] || !h[two] {
		t.Fatalf("wrong holder after catalog drop: %+v", h)
	}
	if _, err = s.DB.ExecContext(ctx, `UPDATE token_models SET available=1 WHERE token_id=? AND name='shared'`, one); err != nil {
		t.Fatal(err)
	}

	// Excluding the model on key two is also "this key does not offer it".
	if err = s.SetTokenModelsEnabled(ctx, two, []string{"shared"}, false); err != nil {
		t.Fatal(err)
	}
	m = shared()
	if m.HolderSources != 1 || len(m.Sources) != 2 {
		t.Fatalf("excluded key still counted as a holder: %+v", m)
	}
	if h := holds(m); !h[one] || h[two] {
		t.Fatalf("wrong holder after manual exclusion: %+v", h)
	}
	for _, src := range m.Sources {
		if src.TokenID == two && src.Protocols[0].RouteState != "model_disabled" {
			t.Fatalf("exclusion reason lost: %+v", src)
		}
	}
}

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
