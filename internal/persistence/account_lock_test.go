package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCredentialMutationWaitsForAccountWorkAndCancelsWithoutMutation(t *testing.T) {
	s, account, _, _ := managementStore(t)
	unlock, err := s.LockAccount(context.Background(), account)
	require.NoError(t, err)
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	go func() { next := "replacement"; done <- s.UpdateAccountDetails(ctx, account, "changed", &next) }()
	err = <-done
	require.True(t, errors.Is(err, context.DeadlineExceeded), "credential mutation bypassed busy management lock", err)
	unlock()
	unlock()
	_, a, access, err := s.AccountConnection(context.Background(), account)
	if err != nil || access != "management-secret-1" || a.Name != "account" {
		t.Fatal("cancelled credential update mutated account", a, err)
	}
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	require.EqualValues(t, 0, len(s.accountLocks), "unused account lock retained", len(s.accountLocks))
}
