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
var ErrReauthRequired = errors.New("management reauthentication required")
var ErrRefreshBackoff = errors.New("management refresh is in backoff")

const RefreshLead = 120 * time.Second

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
func (m *Manager) load(ctx context.Context, id int64) (domain.Site, string, persistence.AccountSession, error) {
	site, account, access, err := m.Store.AccountConnection(ctx, id)
	if err != nil {
		return site, "", persistence.AccountSession{}, err
	}
	if site.Platform != "sub2api" {
		return site, "", persistence.AccountSession{}, ErrUnsupported
	}
	if !site.Enabled || !account.Enabled || access == "" {
		return site, "", persistence.AccountSession{}, ErrDisabled
	}
	site.SiteOptions, err = m.Store.SiteOptions(ctx, site.ID)
	if err != nil {
		return site, "", persistence.AccountSession{}, err
	}
	state, err := m.Store.AccountSession(ctx, id)
	return site, access, state, err
}
func due(s persistence.AccountSession, now time.Time) bool {
	return s.HasRefreshToken && s.UpstreamUserID != nil && (s.TokenExpiresAt == nil || *s.TokenExpiresAt <= now.Add(RefreshLead).UnixMilli())
}
func backingOff(s persistence.AccountSession) bool {
	return s.RefreshRetryAt != nil && *s.RefreshRetryAt > time.Now().UnixMilli()
}
func (m *Manager) Do(ctx context.Context, id int64, fn func(domain.Site, string) error) error {
	return m.do(ctx, id, fn, true)
}
func (m *Manager) DoOnce(ctx context.Context, id int64, fn func(domain.Site, string) error) error {
	return m.do(ctx, id, fn, false)
}
func (m *Manager) do(ctx context.Context, id int64, fn func(domain.Site, string) error, retry bool) error {
	unlock, err := m.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	site, access, state, err := m.load(ctx, id)
	if err != nil {
		return err
	}
	attempted := false
	if due(state, time.Now()) && !backingOff(state) {
		attempted = true
		next, e := m.refresh(ctx, id, site, access, state)
		if e == nil {
			access = next
			state, _ = m.Store.AccountSession(ctx, id)
		} else if errors.Is(e, persistence.ErrManagementChanged) || errors.Is(e, persistence.ErrManagementIdentity) {
			return e
		}
	}
	// A failed preventive refresh is not proof that the still-current access died.
	err = fn(site, access)
	if !errors.Is(err, platform.ErrManagementUnauthorized) {
		if err == nil {
			state, _ = m.Store.AccountSession(ctx, id)
			state.AccessState = "usable"
			if e := m.Store.SaveSessionLifecycleCAS(ctx, id, access, state.RefreshToken, state.SessionLifecycle); e != nil {
				return e
			}
		}
		return err
	}
	state, _ = m.Store.AccountSession(ctx, id)
	if !state.HasRefreshToken || state.UpstreamUserID == nil || attempted || backingOff(state) {
		state.AccessState = "rejected"
		if !state.HasRefreshToken {
			state.LastRefreshError = "reauth_required"
		}
		if e := m.Store.SaveSessionLifecycleCAS(ctx, id, access, state.RefreshToken, state.SessionLifecycle); e != nil {
			return e
		}
		return ErrReauthRequired
	}
	next, e := m.refresh(ctx, id, site, access, state)
	if e != nil {
		state, _ = m.Store.AccountSession(ctx, id)
		state.AccessState = "rejected"
		_ = m.Store.SaveSessionLifecycleCAS(ctx, id, access, state.RefreshToken, state.SessionLifecycle)
		return ErrReauthRequired
	}
	if !retry {
		return ErrRefreshedDeferred
	}
	err = fn(site, next)
	state, _ = m.Store.AccountSession(ctx, id)
	if err == nil {
		state.AccessState = "usable"
	} else if errors.Is(err, platform.ErrManagementUnauthorized) {
		state.AccessState = "rejected"
		err = ErrReauthRequired
	} else {
		return err
	}
	if e := m.Store.SaveSessionLifecycleCAS(ctx, id, next, state.RefreshToken, state.SessionLifecycle); e != nil {
		return e
	}
	return err
}
func (m *Manager) refresh(ctx context.Context, id int64, site domain.Site, access string, state persistence.AccountSession) (string, error) {
	if !state.HasRefreshToken || state.UpstreamUserID == nil {
		return "", ErrReauthRequired
	}
	if backingOff(state) {
		return "", ErrRefreshBackoff
	}
	now := time.Now()
	state.LastRefreshAttemptAt = now.UTC().Format(time.RFC3339Nano)
	if err := m.Store.SaveSessionLifecycleCAS(ctx, id, access, state.RefreshToken, state.SessionLifecycle); err != nil {
		return "", err
	}
	fail := func(code string) error {
		state.RefreshFailCount++
		if state.RefreshFailCount > 1000 {
			state.RefreshFailCount = 1000
		}
		n := state.RefreshFailCount - 1
		if n > 7 {
			n = 7
		}
		delay := 5 * time.Minute * time.Duration(1<<n)
		if delay > 6*time.Hour {
			delay = 6 * time.Hour
		}
		at := now.Add(delay).UnixMilli()
		state.RefreshRetryAt = &at
		state.LastRefreshError = code
		if err := m.Store.SaveSessionLifecycleCAS(ctx, id, access, state.RefreshToken, state.SessionLifecycle); err != nil {
			return err
		}
		return errors.New("management refresh failed")
	}
	next, err := platform.RefreshSub2APISession(ctx, site, state.RefreshToken)
	if err != nil {
		return "", fail("refresh_failed")
	}
	profile, err := platform.VerifySub2APISession(ctx, site, next.AccessToken)
	if err != nil {
		return "", fail("refresh_failed")
	}
	if profile.ID != *state.UpstreamUserID {
		return "", fail("refresh_identity_changed")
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

// Refresh explicitly requests one refresh, with the same persisted backoff as background work.
func (m *Manager) Refresh(ctx context.Context, id int64) error {
	unlock, err := m.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	site, access, state, err := m.load(ctx, id)
	if err != nil {
		return err
	}
	_, err = m.refresh(ctx, id, site, access, state)
	return err
}

// PatchSession verifies the existing access token before binding supplemental refresh data.
func (m *Manager) PatchSession(ctx context.Context, id int64, refresh *string, expiry *int64, clear bool) error {
	unlock, err := m.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	site, access, state, err := m.load(ctx, id)
	if err != nil {
		return err
	}
	profile, err := platform.VerifySub2APISession(ctx, site, access)
	if err != nil {
		if errors.Is(err, platform.ErrManagementUnauthorized) {
			state.AccessState = "rejected"
			_ = m.Store.SaveSessionLifecycleCAS(ctx, id, access, state.RefreshToken, state.SessionLifecycle)
			return ErrReauthRequired
		}
		return errors.New("management identity verification failed")
	}
	return m.Store.PatchSessionCAS(ctx, id, access, state.RefreshToken, profile.ID, refresh, expiry, clear)
}
func (m *Manager) Run(ctx context.Context) {
	m.RefreshDue(ctx)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.RefreshDue(ctx)
		}
	}
}
func (m *Manager) RefreshDue(ctx context.Context) {
	sites, err := m.Store.Sites(ctx)
	if err != nil {
		return
	}
	for _, site := range sites {
		if ctx.Err() != nil {
			return
		}
		if !site.Enabled || site.Platform != "sub2api" {
			continue
		}
		accounts, e := m.Store.Accounts(ctx, site.ID)
		if e != nil {
			continue
		}
		for _, a := range accounts {
			if ctx.Err() != nil {
				return
			}
			if !a.Enabled || !a.HasManagementToken {
				continue
			}
			state, e := m.Store.AccountSession(ctx, a.ID)
			if e != nil || !due(state, time.Now()) || backingOff(state) {
				continue
			}
			_ = m.refreshDueAccount(ctx, a.ID)
		}
	}
}
