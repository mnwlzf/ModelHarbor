package managementauth

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/mockupstream"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
)

// authEnv 是 managementauth 测试环境：临时 dataDir + 真实 SQLite + 主密钥 + mock 上游。
// 时间口径使用真实时钟（bizclock 无注入点），用例通过相对当前时刻构造到期/退避时间。
type authEnv struct {
	t     *testing.T
	store *persistence.Store
	vault *secure.Vault
	mgr   *Manager
	cfg   *mockupstream.ManagementConfig
	mock  *mockupstream.Server
}

func newAuthEnv(t *testing.T, cfg *mockupstream.ManagementConfig) *authEnv {
	t.Helper()
	if cfg == nil {
		cfg = &mockupstream.ManagementConfig{}
	}
	if cfg.AccessToken == "" {
		cfg.AccessToken = "access-1"
	}
	if cfg.RefreshToken == "" {
		cfg.RefreshToken = "refresh-1"
	}
	if cfg.UserID <= 0 {
		cfg.UserID = 7
	}
	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	vault, err := secure.Open(dir)
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	store.SetVault(vault)
	mock := mockupstream.New(mockupstream.Options{Models: []string{"m1"}, Management: cfg})
	t.Cleanup(func() {
		mock.Close()
		_ = store.Close()
	})
	mgr := New(store, bizclock.New(time.UTC), slog.New(slog.NewTextHandler(io.Discard, nil)))
	return &authEnv{t: t, store: store, vault: vault, mgr: mgr, cfg: cfg, mock: mock}
}

func (e *authEnv) createSite(name, platform string, enabled bool) domain.Site {
	e.t.Helper()
	site, err := e.store.CreateSite(context.Background(), domain.Site{
		Name: name, Platform: platform, BaseURL: e.mock.URL(), Enabled: enabled,
	})
	if err != nil {
		e.t.Fatalf("create site: %v", err)
	}
	return site
}

func (e *authEnv) sub2apiSite(name string) domain.Site {
	return e.createSite(name, domain.PlatformSub2API, true)
}

// createSessionAccount 通过 CreateSessionAccount 建"会话式"账号（加密 access/refresh + 绑定身份）。
func (e *authEnv) createSessionAccount(siteID int64, name, access, refresh string, expiresAt *int64, userID int64) int64 {
	e.t.Helper()
	now := time.Now().UTC()
	id, err := e.store.CreateSessionAccount(context.Background(), siteID, name, access, refresh, expiresAt, &userID, now)
	if err != nil {
		e.t.Fatalf("create session account: %v", err)
	}
	return id
}

// createPlainAccount 建本地账号（加密 access），不建会话行（用于验证首次身份绑定）。
func (e *authEnv) createPlainAccount(siteID int64, name, access string, enabled bool) int64 {
	e.t.Helper()
	cipher, err := e.vault.Encrypt(access)
	if err != nil {
		e.t.Fatalf("encrypt access: %v", err)
	}
	account, err := e.store.CreateAccount(context.Background(), domain.Account{
		SiteID: siteID, Name: name, Credential: cipher, Enabled: enabled,
	})
	if err != nil {
		e.t.Fatalf("create account: %v", err)
	}
	return account.ID
}

func (e *authEnv) session(id int64) domain.AccountSession {
	e.t.Helper()
	state, err := e.store.AccountSession(context.Background(), id)
	if err != nil {
		e.t.Fatalf("account session: %v", err)
	}
	return state
}

// access 返回账号当前解密后的管理 Access Token。
func (e *authEnv) access(id int64) string {
	e.t.Helper()
	_, _, access, err := e.store.AccountConnection(context.Background(), id)
	if err != nil {
		e.t.Fatalf("account connection: %v", err)
	}
	return access
}

// patchLifecycle 以当前 access/refresh 做 CAS，改写会话生命周期元数据（模拟历史状态/退避）。
func (e *authEnv) patchLifecycle(id int64, mutate func(*domain.SessionLifecycle)) {
	e.t.Helper()
	state := e.session(id)
	mutate(&state.SessionLifecycle)
	if err := e.store.SaveSessionLifecycle(context.Background(), id, e.access(id), state.RefreshToken, state.SessionLifecycle); err != nil {
		e.t.Fatalf("save session lifecycle: %v", err)
	}
}

func unixMillisPtr(millis int64) *int64 { return &millis }

func requireErrIs(t *testing.T, err, target error, msg string) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("%s: err = %v, want %v", msg, err, target)
	}
}

func requireWithin(t *testing.T, got, want time.Time, slack time.Duration, msg string) {
	t.Helper()
	if diff := got.Sub(want); diff > slack || diff < -slack {
		t.Fatalf("%s: got %v, want ~%v (diff %v)", msg, got, want, diff)
	}
}

// FR-UP-021/023：Do 成功时调用 fn 并在 SaveSessionLifecycle 中标记 AccessState=usable。
func TestDoSuccessMarksUsable(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-ok")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)

	var calls int
	var gotSite domain.Site
	var gotAccess string
	err := env.mgr.Do(context.Background(), id, func(s domain.Site, access string) error {
		calls++
		gotSite = s
		gotAccess = access
		return nil
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if calls != 1 || gotSite.ID != site.ID || gotAccess != "access-1" {
		t.Fatalf("fn = %d calls, site=%d, access=%q", calls, gotSite.ID, gotAccess)
	}
	state := env.session(id)
	if state.AccessState != "usable" {
		t.Fatalf("AccessState = %q, want usable", state.AccessState)
	}
	if state.RefreshRecoveryRequired || state.RefreshFailCount != 0 || state.LastRefreshAt != "" {
		t.Fatalf("unexpected lifecycle after plain success: %+v", state.SessionLifecycle)
	}
	if env.access(id) != "access-1" {
		t.Fatalf("access changed unexpectedly: %q", env.access(id))
	}
}

// FR-UP-025：Do 遇到 401 后续期并只重试一次；成功后用新 access 并保存新 refresh/到期。
func TestDoRetriesOnceAfterUnauthorized(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-retry")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "stale-access", "refresh-1", &expiry, 7)

	var seen []string
	err := env.mgr.Do(context.Background(), id, func(_ domain.Site, access string) error {
		seen = append(seen, access)
		if access != "mock-access-1" {
			return platform.ErrManagementUnauthorized
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if len(seen) != 2 || seen[0] != "stale-access" || seen[1] != "mock-access-1" {
		t.Fatalf("fn saw %v, want [stale-access mock-access-1]", seen)
	}
	state := env.session(id)
	if state.AccessState != "usable" {
		t.Fatalf("AccessState = %q", state.AccessState)
	}
	if !state.HasRefreshToken || state.RefreshToken != "mock-refresh-1" {
		t.Fatalf("refresh token not rotated: %+v", state)
	}
	if state.LastRefreshAt == "" || state.RefreshRecoveryRequired || state.RefreshFailCount != 0 {
		t.Fatalf("unexpected lifecycle: %+v", state.SessionLifecycle)
	}
	if env.access(id) != "mock-access-1" {
		t.Fatalf("stored access = %q", env.access(id))
	}
	if state.TokenExpiresAt == nil {
		t.Fatal("token expiry not stored")
	}
	requireWithin(t, time.UnixMilli(*state.TokenExpiresAt), time.Now().Add(3600*time.Second), 2*time.Minute, "token expiry")
}

// FR-UP-023/025：没有 Refresh Token 的会话遇 401 → 标记 rejected 并返回 ErrReauthRequired。
func TestDoUnauthorizedWithoutRefreshRequiresReauth(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-no-refresh")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "stale-access", "", &expiry, 7)

	calls := 0
	err := env.mgr.Do(context.Background(), id, func(_ domain.Site, _ string) error {
		calls++
		return platform.ErrManagementUnauthorized
	})
	requireErrIs(t, err, ErrReauthRequired, "Do")
	if calls != 1 {
		t.Fatalf("fn called %d times, want 1", calls)
	}
	state := env.session(id)
	if state.AccessState != "rejected" || state.LastRefreshError != "reauth_required" {
		t.Fatalf("lifecycle = %+v", state.SessionLifecycle)
	}
	if state.HasRefreshToken {
		t.Fatal("session unexpectedly has refresh token")
	}
	if env.access(id) != "stale-access" {
		t.Fatalf("access changed: %q", env.access(id))
	}
}

// FR-UP-025：续期后重试仍 401 → 不再二次续期，标记 rejected 并返回 ErrReauthRequired。
func TestDoUnauthorizedAfterRefreshRetry(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-still-401")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "stale-access", "refresh-1", &expiry, 7)

	var seen []string
	err := env.mgr.Do(context.Background(), id, func(_ domain.Site, access string) error {
		seen = append(seen, access)
		return platform.ErrManagementUnauthorized
	})
	requireErrIs(t, err, ErrReauthRequired, "Do")
	if len(seen) != 2 || seen[1] != "mock-access-1" {
		t.Fatalf("fn saw %v, want two attempts with rotated access", seen)
	}
	state := env.session(id)
	if state.AccessState != "rejected" {
		t.Fatalf("AccessState = %q, want rejected", state.AccessState)
	}
	if env.access(id) != "mock-access-1" {
		t.Fatalf("stored access = %q, want rotated token", env.access(id))
	}
	if state.LastRefreshAt == "" {
		t.Fatal("refresh was not recorded")
	}
}

// FR-UP-022：会话临期（剩余 ≤ RefreshLead，或未记录到期）时先续期，fn 收到新 access。
func TestDoPreventiveRefreshWhenExpiring(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		expiry  func() *int64
		wantNew bool
	}{
		{name: "within-lead", expiry: func() *int64 { return unixMillisPtr(time.Now().Add(30 * time.Second).UnixMilli()) }},
		{name: "no-expiry", expiry: func() *int64 { return nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newAuthEnv(t, nil)
			site := env.sub2apiSite("site-preventive")
			id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", tc.expiry(), 7)

			var seen string
			calls := 0
			err := env.mgr.Do(context.Background(), id, func(_ domain.Site, access string) error {
				calls++
				seen = access
				return nil
			})
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			if calls != 1 || seen != "mock-access-1" {
				t.Fatalf("fn calls=%d access=%q, want rotated access", calls, seen)
			}
			state := env.session(id)
			if state.LastRefreshAt == "" || state.RefreshRecoveryRequired {
				t.Fatalf("lifecycle = %+v", state.SessionLifecycle)
			}
			if state.TokenExpiresAt == nil {
				t.Fatal("refreshed expiry not stored")
			}
			requireWithin(t, time.UnixMilli(*state.TokenExpiresAt), time.Now().Add(3600*time.Second), 2*time.Minute, "refreshed expiry")
			if env.access(id) != "mock-access-1" {
				t.Fatalf("stored access = %q", env.access(id))
			}
		})
	}
}

// 会话未临期（剩余 > RefreshLead）时不做预防性续期。
func TestDoSkipsPreventiveRefreshWhenFresh(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-fresh")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)

	var seen string
	if err := env.mgr.Do(context.Background(), id, func(_ domain.Site, access string) error {
		seen = access
		return nil
	}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if seen != "access-1" {
		t.Fatalf("fn access = %q, want original access (no refresh)", seen)
	}
	state := env.session(id)
	if state.LastRefreshAt != "" || state.RefreshFailCount != 0 {
		t.Fatalf("unexpected refresh attempt: %+v", state.SessionLifecycle)
	}
}

// 续期退避期内即使已临期也不续期，仍用当前 access 尝试本次操作。
func TestDoSkipsPreventiveRefreshInBackoff(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-backoff-skip")
	expiry := time.Now().Add(30 * time.Second).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)
	env.patchLifecycle(id, func(l *domain.SessionLifecycle) {
		future := time.Now().Add(10 * time.Minute).UnixMilli()
		l.RefreshRetryAt = &future
		l.RefreshFailCount = 1
		l.LastRefreshError = "refresh_failed"
	})

	var seen string
	if err := env.mgr.Do(context.Background(), id, func(_ domain.Site, access string) error {
		seen = access
		return nil
	}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if seen != "access-1" {
		t.Fatalf("fn access = %q, want old access", seen)
	}
	state := env.session(id)
	if state.LastRefreshAt != "" || state.RefreshFailCount != 1 {
		t.Fatalf("backoff session was refreshed: %+v", state.SessionLifecycle)
	}
	if env.access(id) != "access-1" {
		t.Fatalf("access changed during backoff: %q", env.access(id))
	}
}

// 非 401 的业务错误原样返回，不误标 usable/rejected，也不清退避状态。
func TestDoReturnsBusinessErrorUnchanged(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-business-error")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)

	businessErr := errors.New("upstream business rejected")
	err := env.mgr.Do(context.Background(), id, func(_ domain.Site, _ string) error {
		return businessErr
	})
	if !errors.Is(err, businessErr) {
		t.Fatalf("err = %v, want wrapped business error", err)
	}
	state := env.session(id)
	if state.AccessState == "usable" || state.AccessState == "rejected" {
		t.Fatalf("business error changed access state: %+v", state.SessionLifecycle)
	}
	if state.LastRefreshAt != "" {
		t.Fatalf("business error triggered a refresh: %+v", state.SessionLifecycle)
	}
}

// FR-UP-025：预防性续期明确失败（Refresh Token 被拒）→ 清 recovery、写 5 分钟退避、
// 仍用旧 access 完成本次操作；退避期内返回 ErrRefreshBackoff；第二次失败退避翻倍。
func TestRefreshFailureBackoffAndOldAccessFallback(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, &mockupstream.ManagementConfig{RefreshToken: "different"})
	site := env.sub2apiSite("site-backoff")
	expiry := time.Now().Add(30 * time.Second).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)

	var usedAccess string
	err := env.mgr.Do(context.Background(), id, func(s domain.Site, access string) error {
		usedAccess = access
		// 旧 access 仍然有效：能通过上游身份校验。
		if _, verifyErr := platform.VerifySub2APISession(context.Background(), s, access); verifyErr != nil {
			return verifyErr
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Do should continue with old access after failed preventive refresh: %v", err)
	}
	if usedAccess != "access-1" {
		t.Fatalf("fn access = %q, want old access", usedAccess)
	}
	state := env.session(id)
	if state.RefreshRecoveryRequired {
		t.Fatal("recovery flag must be cleared after a definite refresh failure")
	}
	if state.RefreshFailCount != 1 || state.LastRefreshError != "refresh_failed" {
		t.Fatalf("lifecycle = %+v", state.SessionLifecycle)
	}
	if state.RefreshRetryAt == nil {
		t.Fatal("refresh retry-at not stored")
	}
	requireWithin(t, time.UnixMilli(*state.RefreshRetryAt), time.Now().Add(5*time.Minute), 30*time.Second, "first backoff")
	if state.AccessState != "usable" {
		t.Fatalf("AccessState = %q, want usable after fn succeeded with old access", state.AccessState)
	}
	if env.access(id) != "access-1" {
		t.Fatalf("access changed: %q", env.access(id))
	}

	// 退避期内直接 ErrRefreshBackoff，不触达上游、不改变计数。
	err = env.mgr.Refresh(context.Background(), id)
	requireErrIs(t, err, ErrRefreshBackoff, "Refresh during backoff")
	if got := env.session(id); got.RefreshFailCount != 1 {
		t.Fatalf("fail count changed during backoff: %d", got.RefreshFailCount)
	}

	// 退避窗口结束后再次失败：退避从 5m 翻倍到 10m。
	env.patchLifecycle(id, func(l *domain.SessionLifecycle) {
		past := time.Now().Add(-time.Second).UnixMilli()
		l.RefreshRetryAt = &past
		l.RefreshRecoveryRequired = false
		l.AccessState = "usable"
	})
	err = env.mgr.Refresh(context.Background(), id)
	if err == nil {
		t.Fatal("Refresh should fail with a mismatched refresh token")
	}
	if errors.Is(err, ErrReauthRequired) || errors.Is(err, ErrRefreshBackoff) || errors.Is(err, ErrDisabled) || errors.Is(err, ErrUnsupported) {
		t.Fatalf("definite refresh failure should return a generic error, got %v", err)
	}
	state = env.session(id)
	if state.RefreshFailCount != 2 || state.LastRefreshError != "refresh_failed" {
		t.Fatalf("lifecycle after second failure = %+v", state.SessionLifecycle)
	}
	requireWithin(t, time.UnixMilli(*state.RefreshRetryAt), time.Now().Add(10*time.Minute), 30*time.Second, "second backoff")
}

// FR-UP-025：退避上限 6 小时（失败计数很大时不再增长）。
func TestRefreshBackoffCapsAtSixHours(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, &mockupstream.ManagementConfig{RefreshToken: "different"})
	site := env.sub2apiSite("site-backoff-cap")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)
	env.patchLifecycle(id, func(l *domain.SessionLifecycle) {
		past := time.Now().Add(-time.Second).UnixMilli()
		l.RefreshRetryAt = &past
		l.RefreshFailCount = 100
		l.AccessState = "usable"
	})

	if err := env.mgr.Refresh(context.Background(), id); err == nil {
		t.Fatal("Refresh should fail with a mismatched refresh token")
	}
	state := env.session(id)
	if state.RefreshFailCount != 101 {
		t.Fatalf("RefreshFailCount = %d, want 101", state.RefreshFailCount)
	}
	if state.RefreshRetryAt == nil {
		t.Fatal("RefreshRetryAt not stored")
	}
	requireWithin(t, time.UnixMilli(*state.RefreshRetryAt), time.Now().Add(6*time.Hour), time.Minute, "capped backoff")
}

// FR-025：续期结果未知（5xx）→ 保留 recovery 并返回 ErrReauthRequired；之后不再复用旧 Refresh Token。
func TestRefreshUnknownOutcomeKeepsRecovery(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-unknown")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)
	env.cfg.FailPaths = map[string]int{"POST /api/v1/auth/refresh": 500}

	err := env.mgr.Refresh(context.Background(), id)
	requireErrIs(t, err, ErrReauthRequired, "Refresh unknown outcome")
	state := env.session(id)
	if !state.RefreshRecoveryRequired {
		t.Fatal("refreshRecoveryRequired must stay set after an unknown refresh outcome")
	}
	if state.RefreshFailCount != 0 || state.RefreshRetryAt != nil {
		t.Fatalf("unknown outcome must not count as a definite failure: %+v", state.SessionLifecycle)
	}
	if state.LastRefreshAt != "" || env.access(id) != "access-1" {
		t.Fatalf("session rotated despite unknown outcome: access=%q", env.access(id))
	}

	// 上游恢复后也不能复用旧 Refresh Token：recovery 意图阻止再次续期。
	env.cfg.FailPaths = nil
	err = env.mgr.Refresh(context.Background(), id)
	requireErrIs(t, err, ErrReauthRequired, "Refresh after recovery")
	state = env.session(id)
	if state.LastRefreshAt != "" || env.access(id) != "access-1" {
		t.Fatalf("old refresh token was reused after an unknown outcome: %+v", state.SessionLifecycle)
	}

	// recovery 状态下 Do 仍可用现有 access 完成读取并标记 usable，但不得清除 recovery。
	err = env.mgr.Do(context.Background(), id, func(_ domain.Site, _ string) error { return nil })
	if err != nil {
		t.Fatalf("Do with recovery: %v", err)
	}
	state = env.session(id)
	if !state.RefreshRecoveryRequired {
		t.Fatal("Do cleared recovery flag")
	}
	if state.AccessState != "usable" {
		t.Fatalf("AccessState = %q, want usable", state.AccessState)
	}

	// 当前 access 失效时（401）必须转重认证，而不是再次续期。
	err = env.mgr.Do(context.Background(), id, func(_ domain.Site, _ string) error {
		return platform.ErrManagementUnauthorized
	})
	requireErrIs(t, err, ErrReauthRequired, "Do unauthorized with recovery")
	state = env.session(id)
	if state.AccessState != "rejected" || !state.RefreshRecoveryRequired {
		t.Fatalf("lifecycle = %+v", state.SessionLifecycle)
	}
}

// T1 偏差：3xx（不跟随重定向）同样归为 ErrSessionOutcomeUnknown；续期不得视为失败回退，
// 必须保留 recovery 意图并转重认证。
func TestRefreshRedirectKeepsRecovery(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-redirect")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)
	env.cfg.FailPaths = map[string]int{"POST /api/v1/auth/refresh": http.StatusFound}

	err := env.mgr.Refresh(context.Background(), id)
	requireErrIs(t, err, ErrReauthRequired, "Refresh 3xx")
	state := env.session(id)
	if !state.RefreshRecoveryRequired {
		t.Fatal("3xx refresh response must keep recovery intent")
	}
	if state.RefreshFailCount != 0 || state.RefreshRetryAt != nil || env.access(id) != "access-1" {
		t.Fatalf("3xx response treated as definite failure: %+v", state.SessionLifecycle)
	}
}

// FR-UP-022/024：续期后的上游用户与绑定身份不符 → 拒绝并保留 recovery；Do 预防性续期遇身份
// 变化直接中止，不再调用 fn。
func TestRefreshIdentityMismatch(t *testing.T) {
	t.Parallel()
	t.Run("manual-refresh", func(t *testing.T) {
		t.Parallel()
		// mock 返回的上游用户是 8，而账号绑定的是 7。
		env := newAuthEnv(t, &mockupstream.ManagementConfig{UserID: 8})
		site := env.sub2apiSite("site-identity")
		expiry := time.Now().Add(time.Hour).UnixMilli()
		id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)

		err := env.mgr.Refresh(context.Background(), id)
		requireErrIs(t, err, ErrReauthRequired, "Refresh identity mismatch")
		requireErrIs(t, err, persistence.ErrManagementIdentity, "Refresh identity mismatch")
		state := env.session(id)
		if !state.RefreshRecoveryRequired {
			t.Fatal("recovery flag must stay set when refresh identity differs")
		}
		if state.LastRefreshAt != "" || env.access(id) != "access-1" {
			t.Fatalf("session was rotated to another identity: access=%q state=%+v", env.access(id), state.SessionLifecycle)
		}
	})
	t.Run("preventive-aborts-before-fn", func(t *testing.T) {
		t.Parallel()
		env := newAuthEnv(t, &mockupstream.ManagementConfig{UserID: 8})
		site := env.sub2apiSite("site-identity-preventive")
		expiry := time.Now().Add(30 * time.Second).UnixMilli()
		id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)

		calls := 0
		err := env.mgr.Do(context.Background(), id, func(_ domain.Site, _ string) error {
			calls++
			return nil
		})
		requireErrIs(t, err, ErrReauthRequired, "Do preventive identity mismatch")
		requireErrIs(t, err, persistence.ErrManagementIdentity, "Do preventive identity mismatch")
		if calls != 0 {
			t.Fatalf("fn called %d times after identity mismatch; want 0", calls)
		}
		state := env.session(id)
		if !state.RefreshRecoveryRequired || env.access(id) != "access-1" {
			t.Fatalf("state = %+v access=%q", state.SessionLifecycle, env.access(id))
		}
	})
}

// FR-UP-022：Refresh 忽略"未到期"直接执行（可连续轮换），且仍受 recovery/退避约束。
func TestRefreshManualIgnoresExpiry(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-manual-refresh")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc", "access-1", "refresh-1", &expiry, 7)

	if err := env.mgr.Refresh(context.Background(), id); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	state := env.session(id)
	if env.access(id) != "mock-access-1" || state.RefreshToken != "mock-refresh-1" {
		t.Fatalf("first rotation not stored: access=%q", env.access(id))
	}
	if state.LastRefreshAt == "" || state.AccessState != "usable" || state.RefreshRecoveryRequired {
		t.Fatalf("lifecycle = %+v", state.SessionLifecycle)
	}

	// 未到期也允许再次手动续期。
	if err := env.mgr.Refresh(context.Background(), id); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	state = env.session(id)
	if env.access(id) != "mock-access-2" || state.RefreshToken != "mock-refresh-2" {
		t.Fatalf("second rotation not stored: access=%q refresh=%q", env.access(id), state.RefreshToken)
	}

	// 未托管 Refresh Token 的账号：Refresh → ErrReauthRequired，不触达上游。
	otherExpiry := time.Now().Add(time.Hour).UnixMilli()
	other := env.createSessionAccount(site.ID, "no-refresh", "access-1", "", &otherExpiry, 8)
	err := env.mgr.Refresh(context.Background(), other)
	requireErrIs(t, err, ErrReauthRequired, "Refresh without refresh token")

	// recovery 状态：Refresh → ErrReauthRequired。
	env.patchLifecycle(id, func(l *domain.SessionLifecycle) {
		l.RefreshRecoveryRequired = true
	})
	err = env.mgr.Refresh(context.Background(), id)
	requireErrIs(t, err, ErrReauthRequired, "Refresh with recovery")
}

// 平台不支持、停用、无凭证与账号不存在的前置错误。
func TestPlatformAndDisabledChecks(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	expiry := time.Now().Add(time.Hour).UnixMilli()

	newAPISite := env.createSite("site-newapi", "new-api", true)
	unmanaged := env.createSessionAccount(newAPISite.ID, "acc-newapi", "access-1", "refresh-1", &expiry, 7)

	disabledSite := env.createSite("site-disabled", domain.PlatformSub2API, false)
	onDisabledSite := env.createSessionAccount(disabledSite.ID, "acc-disabled-site", "access-1", "refresh-1", &expiry, 8)

	site := env.sub2apiSite("site-checks")
	disabledAccount := env.createSessionAccount(site.ID, "acc-disabled", "access-1", "refresh-1", &expiry, 9)
	if err := env.store.SetAccountEnabled(context.Background(), disabledAccount, false); err != nil {
		t.Fatalf("disable account: %v", err)
	}
	noCredential := env.createPlainAccount(site.ID, "acc-no-credential", "", true)

	fn := func(_ domain.Site, _ string) error {
		t.Fatal("fn must not be called when prechecks fail")
		return nil
	}
	cases := []struct {
		name string
		id   int64
		want error
	}{
		{name: "unsupported-platform", id: unmanaged, want: ErrUnsupported},
		{name: "disabled-site", id: onDisabledSite, want: ErrDisabled},
		{name: "disabled-account", id: disabledAccount, want: ErrDisabled},
		{name: "missing-credential", id: noCredential, want: ErrDisabled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireErrIs(t, env.mgr.Do(context.Background(), tc.id, fn), tc.want, "Do")
			requireErrIs(t, env.mgr.Refresh(context.Background(), tc.id), tc.want, "Refresh")
		})
	}
	requireErrIs(t, env.mgr.Do(context.Background(), 404404, fn), persistence.ErrNotFound, "Do missing account")
}

// FR-UP-023：PatchSession 先验证当前 access，再以 CAS 写入 Refresh/到期并绑定身份。
func TestPatchSessionValidation(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-patch")
	expiry := time.Now().Add(time.Hour).UnixMilli()

	// 没有会话行的账号：验证后绑定身份并写入 Refresh/到期。
	id := env.createPlainAccount(site.ID, "acc-patch", "access-1", true)
	newRefresh := "new-refresh-1"
	newExpiry := time.Now().Add(2 * time.Hour).UnixMilli()
	if err := env.mgr.PatchSession(context.Background(), id, &newRefresh, &newExpiry, false); err != nil {
		t.Fatalf("PatchSession: %v", err)
	}
	state := env.session(id)
	if !state.HasRefreshToken || state.RefreshToken != "new-refresh-1" {
		t.Fatalf("refresh not stored: %+v", state)
	}
	if state.TokenExpiresAt == nil || *state.TokenExpiresAt != newExpiry {
		t.Fatalf("expiry = %v, want %d", state.TokenExpiresAt, newExpiry)
	}
	if state.UpstreamUserID == nil || *state.UpstreamUserID != 7 {
		t.Fatalf("identity not bound: %v", state.UpstreamUserID)
	}
	if state.AccessState != "usable" {
		t.Fatalf("AccessState = %q", state.AccessState)
	}

	// 清除 Refresh Token。
	if err := env.mgr.PatchSession(context.Background(), id, nil, nil, true); err != nil {
		t.Fatalf("PatchSession clear: %v", err)
	}
	if got := env.session(id); got.HasRefreshToken || got.RefreshToken != "" {
		t.Fatalf("refresh not cleared: %+v", got)
	}
	if got := env.session(id); got.UpstreamUserID == nil || *got.UpstreamUserID != 7 {
		t.Fatalf("identity lost after clear: %v", got.UpstreamUserID)
	}

	// 输入校验：非法 Refresh Token、到期毫秒、清除与写入冲突 → invalid_session_settings。
	assertInvalid := func(name string, refresh *string, expiresAt *int64, clear bool) {
		t.Helper()
		err := env.mgr.PatchSession(context.Background(), id, refresh, expiresAt, clear)
		var ve *domain.ValidationError
		if !errors.As(err, &ve) || ve.Code != domain.CodeInvalidSessionSettings {
			t.Fatalf("%s: err = %v, want invalid_session_settings", name, err)
		}
	}
	badToken := "bad token\n"
	assertInvalid("bad refresh", &badToken, nil, false)
	assertInvalid("clear+refresh", &newRefresh, nil, true)
	zero := int64(0)
	assertInvalid("zero expiry", nil, &zero, false)
	tooFar := int64(253402300799001)
	assertInvalid("overflow expiry", nil, &tooFar, false)

	// 当前 access 被上游拒绝（401）→ 标记 rejected 并返回 ErrReauthRequired。
	wrongID := env.createSessionAccount(site.ID, "wrong-access", "wrong-access", "refresh-1", &expiry, 8)
	err := env.mgr.PatchSession(context.Background(), wrongID, &newRefresh, nil, false)
	requireErrIs(t, err, ErrReauthRequired, "PatchSession 401")
	if got := env.session(wrongID); got.AccessState != "rejected" {
		t.Fatalf("AccessState = %q, want rejected", got.AccessState)
	}

	// 非 401 的验证失败 → 一般错误，不误标 rejected。
	verifyFailID := env.createSessionAccount(site.ID, "verify-fail", "access-1", "refresh-1", &expiry, 9)
	env.cfg.FailPaths = map[string]int{"GET /api/v1/auth/me": 500}
	err = env.mgr.PatchSession(context.Background(), verifyFailID, &newRefresh, nil, false)
	if err == nil {
		t.Fatal("PatchSession should fail when identity verification fails")
	}
	if errors.Is(err, ErrReauthRequired) || errors.Is(err, ErrRefreshBackoff) {
		t.Fatalf("non-401 verification failure mapped to sentinel: %v", err)
	}
	if got := env.session(verifyFailID); got.AccessState == "rejected" {
		t.Fatalf("non-401 verification failure marked rejected: %+v", got.SessionLifecycle)
	}
	env.cfg.FailPaths = nil

	// 已绑定其他上游用户的账号：验证通过但身份不一致 → Store.PatchSession 拒绝。
	mismatchID := env.createSessionAccount(site.ID, "identity-mismatch", "access-1", "refresh-1", &expiry, 10)
	err = env.mgr.PatchSession(context.Background(), mismatchID, &newRefresh, nil, false)
	requireErrIs(t, err, persistence.ErrManagementIdentity, "PatchSession identity mismatch")
	if got := env.session(mismatchID); got.UpstreamUserID == nil || *got.UpstreamUserID != 10 {
		t.Fatalf("identity changed on rejected patch: %v", got.UpstreamUserID)
	}
}

// FR-UP-022：RefreshDue 只续期"已到期窗口、可续期、非退避、启用站点/账号"的会话。
func TestRefreshDueScansDueSessions(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-due")
	soon := func() *int64 { return unixMillisPtr(time.Now().Add(30 * time.Second).UnixMilli()) }
	later := func() *int64 { return unixMillisPtr(time.Now().Add(time.Hour).UnixMilli()) }

	due := env.createSessionAccount(site.ID, "due", "access-1", "refresh-1", soon(), 7)
	notDue := env.createSessionAccount(site.ID, "not-due", "access-1", "refresh-1", later(), 8)
	noRefresh := env.createSessionAccount(site.ID, "no-refresh", "access-1", "", soon(), 9)
	recovery := env.createSessionAccount(site.ID, "recovery", "access-1", "refresh-1", soon(), 10)
	env.patchLifecycle(recovery, func(l *domain.SessionLifecycle) { l.RefreshRecoveryRequired = true })
	disabled := env.createSessionAccount(site.ID, "disabled", "access-1", "refresh-1", soon(), 11)
	if err := env.store.SetAccountEnabled(context.Background(), disabled, false); err != nil {
		t.Fatalf("disable account: %v", err)
	}
	backoff := env.createSessionAccount(site.ID, "backoff", "access-1", "refresh-1", soon(), 12)
	env.patchLifecycle(backoff, func(l *domain.SessionLifecycle) {
		future := time.Now().Add(10 * time.Minute).UnixMilli()
		l.RefreshRetryAt = &future
	})
	disabledSite := env.createSite("site-due-disabled", domain.PlatformSub2API, false)
	onDisabledSite := env.createSessionAccount(disabledSite.ID, "on-disabled-site", "access-1", "refresh-1", soon(), 13)
	newAPISite := env.createSite("site-due-newapi", "new-api", true)
	onNewAPI := env.createSessionAccount(newAPISite.ID, "on-newapi", "access-1", "refresh-1", soon(), 14)

	env.mgr.RefreshDue(context.Background())

	// 唯一被续期的是 due。
	state := env.session(due)
	if env.access(due) != "mock-access-1" || state.LastRefreshAt == "" {
		t.Fatalf("due session was not refreshed: access=%q lifecycle=%+v", env.access(due), state.SessionLifecycle)
	}
	if state.RefreshRecoveryRequired {
		t.Fatalf("due session lifecycle = %+v", state.SessionLifecycle)
	}
	if state.TokenExpiresAt == nil {
		t.Fatal("due session expiry not updated")
	}
	requireWithin(t, time.UnixMilli(*state.TokenExpiresAt), time.Now().Add(3600*time.Second), 2*time.Minute, "due expiry")

	for name, id := range map[string]int64{
		"not-due": notDue, "no-refresh": noRefresh, "recovery": recovery,
		"disabled": disabled, "backoff": backoff,
		"disabled-site": onDisabledSite, "newapi-site": onNewAPI,
	} {
		if got := env.access(id); got != "access-1" {
			t.Fatalf("%s session access = %q, want untouched", name, got)
		}
		if got := env.session(id); got.LastRefreshAt != "" {
			t.Fatalf("%s session was refreshed: %+v", name, got.SessionLifecycle)
		}
	}
	if got := env.session(recovery); !got.RefreshRecoveryRequired {
		t.Fatal("recovery session lost its recovery flag")
	}
}

// FR-UP-022：Run 启动先扫描一次，之后按周期扫描；ctx 取消后退出。
func TestRunRefreshesDueAndStopsOnCancel(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-run")
	expiry := time.Now().Add(30 * time.Second).UnixMilli()
	id := env.createSessionAccount(site.ID, "due-run", "access-1", "refresh-1", &expiry, 7)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		env.mgr.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		if env.access(id) == "mock-access-1" {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("Run did not refresh the due session on startup")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if state := env.session(id); state.LastRefreshAt == "" {
		t.Fatal("refresh not recorded by Run")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after context cancellation")
	}
}

// 每账号互斥：同一账号的两次 Do 不得并发进入 fn；两次调用都会执行。
func TestDoSerializesPerAccount(t *testing.T) {
	t.Parallel()
	env := newAuthEnv(t, nil)
	site := env.sub2apiSite("site-serial")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	id := env.createSessionAccount(site.ID, "acc-serial", "access-1", "refresh-1", &expiry, 7)

	var active, maxActive, calls int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			errs[idx] = env.mgr.Do(context.Background(), id, func(_ domain.Site, _ string) error {
				cur := atomic.AddInt32(&active, 1)
				for {
					prev := atomic.LoadInt32(&maxActive)
					if cur <= prev || atomic.CompareAndSwapInt32(&maxActive, prev, cur) {
						break
					}
				}
				atomic.AddInt32(&calls, 1)
				time.Sleep(40 * time.Millisecond)
				atomic.AddInt32(&active, -1)
				return nil
			})
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("Do[%d]: %v", i, err)
		}
	}
	if calls != 2 {
		t.Fatalf("fn calls = %d, want 2", calls)
	}
	if maxActive != 1 {
		t.Fatalf("fn ran %d times concurrently for one account; want 1 (mutex)", maxActive)
	}
	if state := env.session(id); state.AccessState != "usable" {
		t.Fatalf("AccessState = %q", state.AccessState)
	}
}

// 错误分类只输出稳定词，不包含凭证/URL/原文（NFR-SEC-010）。
func TestErrorClassNeverLeaksSecrets(t *testing.T) {
	t.Parallel()
	secret := "sk-super-secret-token"
	cases := []struct {
		err  error
		want string
	}{
		{err: nil, want: ""},
		{err: ErrDisabled, want: "disabled"},
		{err: ErrUnsupported, want: "unsupported"},
		{err: ErrRefreshBackoff, want: "refresh_backoff"},
		{err: ErrReauthRequired, want: "reauth_required"},
		{err: platform.ErrManagementUnauthorized, want: "management_unauthorized"},
		{err: platform.ErrSessionOutcomeUnknown, want: "session_outcome_unknown"},
		{err: persistence.ErrManagementChanged, want: "management_changed"},
		{err: persistence.ErrManagementIdentity, want: "management_identity"},
		{err: context.DeadlineExceeded, want: "timeout"},
		{err: context.Canceled, want: "cancelled"},
		{err: errors.New(secret), want: "failed"},
	}
	for _, tc := range cases {
		if got := managementErrorClass(tc.err); got != tc.want {
			t.Fatalf("managementErrorClass(%v) = %q, want %q", tc.err, got, tc.want)
		}
		if strings.Contains(managementErrorClass(tc.err), secret) {
			t.Fatal("error class leaked secret")
		}
	}
}
