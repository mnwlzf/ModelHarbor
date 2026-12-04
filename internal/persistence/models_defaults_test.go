package persistence

import (
	"context"
	"testing"
)

func TestModelRefreshAlwaysEnablesUnlessManuallyDenied(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	for _, names := range [][]string{{"legacy", "denied"}, {"legacy", "denied", "new"}} {
		if _, err := s.RefreshTokenModels(ctx, token, names, false); err != nil {
			t.Fatal(err)
		}
		if len(names) == 2 {
			if _, err := s.DB.Exec(`UPDATE token_models SET enabled=0 WHERE token_id=? AND name='legacy'`, token); err != nil {
				t.Fatal(err)
			}
			if err := s.SetTokenModelsEnabled(ctx, token, []string{"denied"}, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, name := range []string{"legacy", "new", "denied"} {
		m, err := s.ModelSetting(ctx, token, name)
		if err != nil || m.Enabled != (name != "denied") || !m.Available {
			t.Fatalf("%s: %+v %v", name, m, err)
		}
	}
}
