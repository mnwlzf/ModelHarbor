package persistence

import (
	"context"
	"errors"
	"testing"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// The database index is the last line of defence for a binding race between two
// requests that both passed the explicit pre-checks. Losing that race must
// surface as the same operator-facing error, not as an opaque storage failure.
func TestSessionWriteErrorMapsUniqueViolation(t *testing.T) {
	s, _, _, _ := managementStore(t)
	ctx := context.Background()
	uid := int64(4242)
	_, err := s.CreateSessionAccount(ctx, 1, "first", "access", "refresh", nil, &uid)
	require.NoError(t, err)
	second, err := s.CreateAccount(ctx, domain.Account{SiteID: 1, Name: "second", Enabled: true}, "")
	require.NoError(t, err)
	_, raw := s.DB.Exec(`INSERT INTO account_sessions(account_id,site_id,upstream_user_id) VALUES(?,?,?)`, second, 1, uid)
	require.NotNil(t, raw, "duplicate identity accepted by the database")
	mapped := sessionWriteError(raw)
	require.True(t, errors.Is(mapped, ErrSessionAccountDuplicate), "constraint violation mapped to %v, want ErrSessionAccountDuplicate (raw: %v)", mapped, raw)
	// Unrelated failures stay visible instead of being disguised as duplicates.
	mapped = sessionWriteError(errors.New("disk I/O error"))
	require.False(t, errors.Is(mapped, ErrSessionAccountDuplicate), "unrelated error disguised as a duplicate")
}
