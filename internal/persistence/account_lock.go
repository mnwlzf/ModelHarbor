package persistence

import (
	"context"
	"sync"
)

type accountLock struct {
	gate chan struct{}
	refs int
}

// LockAccount serializes credential rotation, management writes and deletion.
// Locks belong to the store so separate management managers share the guard.
// Entries disappear after their last holder/waiter, including cancellation.
func (s *Store) LockAccount(ctx context.Context, id int64) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.accountMu.Lock()
	if s.accountLocks == nil {
		s.accountLocks = map[int64]*accountLock{}
	}
	l := s.accountLocks[id]
	if l == nil {
		l = &accountLock{gate: make(chan struct{}, 1)}
		s.accountLocks[id] = l
	}
	l.refs++
	s.accountMu.Unlock()
	drop := func() {
		s.accountMu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(s.accountLocks, id)
		}
		s.accountMu.Unlock()
	}
	select {
	case l.gate <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-l.gate; drop() }) }, nil
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
}
