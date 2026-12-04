package persistence

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCredentialMutationWaitsForAccountWorkAndCancelsWithoutMutation(t *testing.T) {
	s, account, _, _ := managementStore(t)
	unlock, err := s.LockAccount(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	go func() { next := "replacement"; done <- s.UpdateAccountDetails(ctx, account, "changed", &next) }()
	if err = <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("credential mutation bypassed busy management lock", err)
	}
	unlock()
	unlock()
	_, a, access, err := s.AccountConnection(context.Background(), account)
	if err != nil || access != "management-secret-1" || a.Name != "account" {
		t.Fatal("cancelled credential update mutated account", a, err)
	}
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	if len(s.accountLocks) != 0 {
		t.Fatal("unused account lock retained", len(s.accountLocks))
	}
}
