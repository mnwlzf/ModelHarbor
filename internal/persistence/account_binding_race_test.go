package persistence

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// Two concurrent creations of the same upstream user used to both pass the
// out-of-transaction uniqueness check and produce two local accounts for one
// credential, forking concurrency, cooldowns and billing. The binding now shares
// the account transaction, so exactly one creation wins and the rest report
// ErrSessionAccountDuplicate.
func TestConcurrentIdentityBindingCreatesOneAccount(t *testing.T) {
	s, account, _, _ := managementStore(t)
	ctx := context.Background()
	var site int64
	require.NoError(t, s.DB.QueryRow(`SELECT site_id FROM accounts WHERE id=?`, account).Scan(&site))

	const attempts = 8
	const upstreamUser = int64(4242)
	var wg sync.WaitGroup
	results := make(chan error, attempts)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Distinct names: the accounts table also enforces one name per site,
			// so a shared name would mask the binding race behind that constraint.
			name := fmt.Sprintf("race-%d", i)
			_, err := s.CreateAccountWithIdentity(ctx, domain.Account{SiteID: site, Name: name, Enabled: true}, "management-credential", upstreamUser)
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)

	created, conflicts := 0, 0
	for err := range results {
		switch {
		case err == nil:
			created++
		case errors.Is(err, ErrSessionAccountDuplicate):
			conflicts++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	require.EqualValues(t, 1, created, "concurrent binding created %d accounts", created)
	require.EqualValues(t, attempts-1, conflicts)

	var bound, rows int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM account_sessions WHERE upstream_user_id=?`, upstreamUser).Scan(&bound))
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM accounts WHERE site_id=? AND name LIKE 'race-%'`, site).Scan(&rows))
	require.EqualValues(t, 1, bound, "upstream user bound %d times", bound)
	require.EqualValues(t, 1, rows, "duplicate accounts left behind: %d", rows)
}
