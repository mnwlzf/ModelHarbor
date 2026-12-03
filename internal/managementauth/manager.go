// Package managementauth coordinates rotating upstream management sessions.
package managementauth

import (
	"context"
	"errors"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"sync"
	"time"
)

var ErrDisabled = errors.New("management account disabled or missing credentials")
var ErrUnsupported = errors.New("management platform unsupported")
var ErrRefreshedDeferred = errors.New("management session refreshed; budgeted read deferred")

type Manager struct {
	Store *persistence.Store
	mu    sync.Mutex
	locks map[int64]chan struct{}
}

func New(store *persistence.Store) *Manager {
	return &Manager{Store: store, locks: map[int64]chan struct{}{}}
}
func (m *Manager) lock(ctx context.Context, id int64) (func(), error) {
	m.mu.Lock()
	ch := m.locks[id]
	if ch == nil {
		ch = make(chan struct{}, 1)
		m.locks[id] = ch
	}
	m.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Do serializes both session refresh and the authenticated operation. A second
// caller reloads the rotated credentials only after the previous caller commits.
func (m *Manager) Do(ctx context.Context, id int64, fn func(domain.Site, string) error) error {
	return m.do(ctx, id, fn, true)
}

// DoOnce never repeats the callback: billing readers must reserve a new persisted
// budget slot before another provider read, even after a successful 401 refresh.
func (m *Manager) DoOnce(ctx context.Context, id int64, fn func(domain.Site, string) error) error {
	return m.do(ctx, id, fn, false)
}
func (m *Manager) do(ctx context.Context, id int64, fn func(domain.Site, string) error, retry bool) error {
	unlock, err := m.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	site, account, access, err := m.Store.AccountConnection(ctx, id)
	if err != nil {
		return err
	}
	if site.Platform != "sub2api" {
		return ErrUnsupported
	}
	if !site.Enabled || !account.Enabled || access == "" {
		return ErrDisabled
	}
	site.SiteOptions, err = m.Store.SiteOptions(ctx, site.ID)
	if err != nil {
		return err
	}
	state, err := m.Store.AccountSession(ctx, id)
	if err != nil {
		return err
	}
	refreshed := false
	if state.HasRefreshToken && state.TokenExpiresAt != nil && *state.TokenExpiresAt <= time.Now().Add(30*time.Second).UnixMilli() {
		access, err = m.refresh(ctx, id, site, access)
		if err != nil {
			return err
		}
		refreshed = true
	}
	err = fn(site, access)
	if !errors.Is(err, platform.ErrManagementUnauthorized) || !state.HasRefreshToken || refreshed {
		return err
	}
	access, refreshErr := m.refresh(ctx, id, site, access)
	if refreshErr != nil {
		return refreshErr
	}
	if !retry {
		return ErrRefreshedDeferred
	}
	return fn(site, access)
}
func (m *Manager) refresh(ctx context.Context, id int64, site domain.Site, access string) (string, error) {
	state, err := m.Store.AccountSession(ctx, id)
	if err != nil {
		return "", err
	}
	if !state.HasRefreshToken || state.UpstreamUserID == nil {
		return "", errors.New("management refresh unavailable")
	}
	next, err := platform.RefreshSub2APISession(ctx, site, state.RefreshToken)
	if err != nil {
		return "", errors.New("management refresh failed")
	}
	profile, err := platform.VerifySub2APISession(ctx, site, next.AccessToken)
	if err != nil {
		return "", errors.New("refreshed management identity unavailable")
	}
	if profile.ID != *state.UpstreamUserID {
		return "", persistence.ErrManagementIdentity
	}
	expiry := time.Now().Add(time.Duration(next.ExpiresIn) * time.Second).UnixMilli()
	if err = m.Store.RefreshSessionCAS(ctx, id, access, state.RefreshToken, next.AccessToken, next.RefreshToken, expiry, profile.ID); err != nil {
		return "", err
	}
	if err = m.Store.ResumeBillingAuthentication(ctx, id); err != nil {
		return "", err
	}
	return next.AccessToken, nil
}
