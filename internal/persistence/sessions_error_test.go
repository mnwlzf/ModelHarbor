package persistence

import (
	"context"
	"errors"
	"testing"

	"modelharbor/internal/domain"
)

// The database index is the last line of defence for a binding race between two
// requests that both passed the explicit pre-checks. Losing that race must
// surface as the same operator-facing error, not as an opaque storage failure.
func TestSessionWriteErrorMapsUniqueViolation(t *testing.T) {
	s, _, _, _ := managementStore(t)
	ctx := context.Background()
	uid := int64(4242)
	if _, err := s.CreateSessionAccount(ctx, 1, "first", "access", "refresh", nil, &uid); err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateAccount(ctx, domain.Account{SiteID: 1, Name: "second", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, raw := s.DB.Exec(`INSERT INTO account_sessions(account_id,site_id,upstream_user_id) VALUES(?,?,?)`, second, 1, uid)
	if raw == nil {
		t.Fatal("duplicate identity accepted by the database")
	}
	if mapped := sessionWriteError(raw); !errors.Is(mapped, ErrSessionAccountDuplicate) {
		t.Fatalf("constraint violation mapped to %v, want ErrSessionAccountDuplicate (raw: %v)", mapped, raw)
	}
	// Unrelated failures stay visible instead of being disguised as duplicates.
	if mapped := sessionWriteError(errors.New("disk I/O error")); errors.Is(mapped, ErrSessionAccountDuplicate) {
		t.Fatal("unrelated error disguised as a duplicate")
	}
}
