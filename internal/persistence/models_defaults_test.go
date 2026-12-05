package persistence

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestModelRefreshAlwaysEnablesUnlessManuallyDenied(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	for _, names := range [][]string{{"legacy", "denied"}, {"legacy", "denied", "new"}} {
		_, err := s.RefreshTokenModels(ctx, token, names, false)
		require.NoError(t, err)
		if len(names) == 2 {
			_, err := s.DB.Exec(`UPDATE token_models SET enabled=0 WHERE token_id=? AND name='legacy'`, token)
			require.NoError(t, err)
			err = s.SetTokenModelsEnabled(ctx, token, []string{"denied"}, false)
			require.NoError(t, err)
		}
	}
	for _, name := range []string{"legacy", "new", "denied"} {
		m, err := s.ModelSetting(ctx, token, name)
		if err != nil || m.Enabled != (name != "denied") || !m.Available {
			t.Fatalf("%s: %+v %v", name, m, err)
		}
	}
}
