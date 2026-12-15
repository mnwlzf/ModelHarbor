// Package managementauth 协调上游管理会话的托管、续期与 401 重试
// （MH-SPEC-02 §3.3；docs/plan-m4.md §6.1）。
//
// 职责：
//   - 通过 persistence.Store.AccountConnection 加载站点、账号与解密后的管理凭证，
//     并做平台/启停/凭证前置校验（ErrUnsupported/ErrDisabled）；
//   - 会话临期前（RefreshLead）自动续期；续期前先持久化 refreshRecoveryRequired 意图；
//   - 续期结果未知（platform.ErrSessionOutcomeUnknown）时保留 recovery 意图并返回
//     ErrReauthRequired，绝不重复使用可能已被轮换的旧 Refresh Token；
//   - 明确失败按 5 分钟起、上限 6 小时的阶梯退避，退避期内返回 ErrRefreshBackoff；
//   - 管理请求返回 401 时最多续期并重试一次；仍失败或无可用 Refresh Token 时标记
//     AccessState=rejected 并返回 ErrReauthRequired；
//   - 每账号进程内互斥（NFR-REL-005 单进程约定），Do/Refresh/PatchSession/RefreshDue 共用。
//
// 不负责：快照拉取/导入/计费核验（internal/upstreamsync 的 ManagementService）、
// 上游管理接口的 HTTP 细节（internal/platform）。
//
// 日志事件：management.refresh_started / management.refresh_finished /
// management.reauth_required；只记录账号、站点、阶段与错误分类，不记录凭证、URL 或正文
// （NFR-SEC-010）。
package managementauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
)

var (
	// ErrDisabled 表示账号或站点已停用，或账号未配置管理凭证（不是失败，不应写 last_error）。
	ErrDisabled = errors.New("management account disabled or missing credentials")
	// ErrUnsupported 表示站点平台不提供管理面（当前仅 Sub2API）。
	ErrUnsupported = errors.New("management platform unsupported")
	// ErrReauthRequired 表示会话无法安全续期/当前凭证被拒绝，需要操作员重新验证并补录凭证。
	ErrReauthRequired = errors.New("management reauthentication required")
	// ErrRefreshBackoff 表示上次续期失败后的退避窗口尚未结束。
	ErrRefreshBackoff = errors.New("management refresh is in backoff")
)

const (
	// RefreshLead 是"到期前续期"的提前量（FR-UP-022）：Access Token 剩余寿命不超过该值即续期。
	RefreshLead = 120 * time.Second

	// refreshBackoffBase / refreshBackoffMax 是失败退避的起点与上限（FR-UP-025）。
	refreshBackoffBase = 5 * time.Minute
	refreshBackoffMax  = 6 * time.Hour
	// refreshBackoffMaxShift 限制退避指数的位移：5m×2^7=640m 已超过 6h 上限。
	refreshBackoffMaxShift = 7
	// refreshMaxFailCount 防止失败计数无限增长（只用于日志与退避计算）。
	refreshMaxFailCount = 1000
	// refreshInterval 是 Run 的扫描周期（每 60 秒）。
	refreshInterval = time.Minute
	// maxSessionExpiryMs 是会话到期毫秒的上限（9999-12-31T23:59:59Z），防异常输入撑爆存储。
	maxSessionExpiryMs int64 = 253402300799000
)

// Manager 是管理会话的进程内协调器。零值不可用，请用 New 构造。
type Manager struct {
	Store  *persistence.Store
	Clock  *bizclock.Clock
	Logger *slog.Logger

	mu    sync.Mutex
	locks map[int64]*accountLock
}

// accountLock 是某账号的互斥锁与等待者引用计数；引用归零后从 map 移除，
// 避免长生命周期进程按账号累积（也让测试中的 Store 可以被回收）。
type accountLock struct {
	mu   sync.Mutex
	refs int
}

// New 构造 Manager；clock 为空时使用 UTC 真实时钟，logger 为空时使用 slog.Default()。
func New(store *persistence.Store, clock *bizclock.Clock, logger *slog.Logger) *Manager {
	if clock == nil {
		clock = bizclock.New(time.UTC)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{Store: store, Clock: clock, Logger: logger}
}

func (m *Manager) now() time.Time {
	if m != nil && m.Clock != nil {
		return m.Clock.Now()
	}
	return time.Now().UTC()
}

func (m *Manager) logger() *slog.Logger {
	if m != nil && m.Logger != nil {
		return m.Logger
	}
	return slog.Default()
}

// lockAccount 取得账号的进程内互斥；返回值必须调用恰好一次。Do/Refresh/PatchSession
// 与 RefreshDue 内的刷新都通过它串行（NFR-REL-005 单进程约定）。
func (m *Manager) lockAccount(accountID int64) func() {
	m.mu.Lock()
	if m.locks == nil {
		m.locks = make(map[int64]*accountLock)
	}
	lock := m.locks[accountID]
	if lock == nil {
		lock = &accountLock{}
		m.locks[accountID] = lock
	}
	lock.refs++
	m.mu.Unlock()

	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		m.mu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(m.locks, accountID)
		}
		m.mu.Unlock()
	}
}

// load 加载一次管理操作所需的站点、明文 Access Token 与会话状态，并做前置校验：
// 平台非 sub2api → ErrUnsupported；站点/账号停用或无凭证 → ErrDisabled。
func (m *Manager) load(ctx context.Context, accountID int64) (domain.Site, string, domain.AccountSession, error) {
	if m == nil || m.Store == nil {
		return domain.Site{}, "", domain.AccountSession{}, errors.New("managementauth: store is not configured")
	}
	site, account, access, err := m.Store.AccountConnection(ctx, accountID)
	if err != nil {
		return site, "", domain.AccountSession{}, err
	}
	if site.Platform != domain.PlatformSub2API {
		return site, "", domain.AccountSession{}, ErrUnsupported
	}
	if !site.Enabled || !account.Enabled || access == "" {
		return site, "", domain.AccountSession{}, ErrDisabled
	}
	state, err := m.Store.AccountSession(ctx, accountID)
	if err != nil {
		return site, "", domain.AccountSession{}, err
	}
	return site, access, state, nil
}

// hasBoundIdentity 报告会话是否已绑定到某个上游用户（只有已绑定的会话才允许续期，
// 避免把未知身份的 Refresh Token 续成别的用户；FR-UP-022/023）。
func hasBoundIdentity(state domain.AccountSession) bool {
	return state.UpstreamUserID != nil && *state.UpstreamUserID > 0
}

// canRefresh 报告会话是否具备续期条件：非 recovery、已托管 Refresh Token、已绑定身份。
func canRefresh(state domain.AccountSession) bool {
	return !state.RefreshRecoveryRequired && state.HasRefreshToken && hasBoundIdentity(state)
}

// sessionRefreshDue 报告会话是否已进入续期窗口：可续期且（没有到期时间或剩余寿命 ≤ RefreshLead）。
// 到期时间缺失视为"可能已过期"，按到期处理（未知不放行，AGENTS.md §3 不变量 1）。
func sessionRefreshDue(state domain.AccountSession, now time.Time) bool {
	if !canRefresh(state) {
		return false
	}
	return state.TokenExpiresAt == nil || *state.TokenExpiresAt <= now.Add(RefreshLead).UnixMilli()
}

// sessionBackingOff 报告是否处于失败退避窗口内。
func sessionBackingOff(state domain.AccountSession, now time.Time) bool {
	return state.RefreshRetryAt != nil && *state.RefreshRetryAt > now.UnixMilli()
}

// Do 在账号有效的管理会话下执行一次上游操作 fn。
//
// 行为（docs/plan-m4.md §6.1）：
//  1. 每账号互斥；加载站点/access/会话状态并校验平台、启停与凭证；
//  2. 会话临期且可续期（有 Refresh、已绑定、非 recovery、非退避）时先续期：
//     成功用新 access；失败若不是身份/凭证变更（persistence.ErrManagementIdentity /
//     ErrManagementChanged）则继续用旧 access 尝试本次操作；
//  3. 调 fn；成功时把 AccessState 标记为 usable（SaveSessionLifecycle）；
//  4. fn 返回 platform.ErrManagementUnauthorized 时：若尚未尝试续期且可续期且不在退避，
//     续期后重试一次；仍 401、无 Refresh、recovery 或退避中 → 标记 rejected 并返回
//     ErrReauthRequired（FR-UP-025：不重复使用可能已轮换的 Refresh Token）。
func (m *Manager) Do(ctx context.Context, accountID int64, fn func(site domain.Site, access string) error) error {
	if fn == nil {
		return errors.New("managementauth: operation is required")
	}
	defer m.lockAccount(accountID)()

	site, access, state, err := m.load(ctx, accountID)
	if err != nil {
		return err
	}

	attempted := false
	if sessionRefreshDue(state, m.now()) && !sessionBackingOff(state, m.now()) {
		attempted = true
		next, refreshErr := m.refresh(ctx, accountID, site, access, state)
		if refreshErr == nil {
			access = next
			state = m.reloadState(ctx, accountID, state)
		} else if errors.Is(refreshErr, persistence.ErrManagementChanged) || errors.Is(refreshErr, persistence.ErrManagementIdentity) {
			// 身份/凭证在操作期间发生变化：继续用旧凭证可能作用到错误的上游用户，直接中止。
			return refreshErr
		}
		// 其它续期失败（未知结果、退避、明确失败）不代表当前 access 已失效：
		// 仍用旧 access 尝试本次操作（与参考实现一致）；若旧 access 也 401，则下方统一转重认证。
	}

	err = fn(site, access)
	if !errors.Is(err, platform.ErrManagementUnauthorized) {
		if err == nil {
			state = m.reloadState(ctx, accountID, state)
			state.AccessState = "usable"
			if saveErr := m.Store.SaveSessionLifecycle(ctx, accountID, access, state.RefreshToken, state.SessionLifecycle); saveErr != nil {
				return saveErr
			}
		}
		return err
	}

	// fn 返回 401：最多续期并重试一次。
	state = m.reloadState(ctx, accountID, state)
	now := m.now()
	if state.RefreshRecoveryRequired || !state.HasRefreshToken || !hasBoundIdentity(state) || attempted || sessionBackingOff(state, now) {
		m.logger().Warn("management.reauth_required",
			"accountId", accountID,
			"siteId", site.ID,
			"hasRefreshToken", state.HasRefreshToken,
			"refreshAttempted", attempted,
			"backoff", sessionBackingOff(state, now))
		state.AccessState = "rejected"
		if !state.HasRefreshToken {
			state.LastRefreshError = "reauth_required"
		}
		if saveErr := m.Store.SaveSessionLifecycle(ctx, accountID, access, state.RefreshToken, state.SessionLifecycle); saveErr != nil {
			return saveErr
		}
		return ErrReauthRequired
	}

	next, refreshErr := m.refresh(ctx, accountID, site, access, state)
	if refreshErr != nil {
		state = m.reloadState(ctx, accountID, state)
		state.AccessState = "rejected"
		_ = m.Store.SaveSessionLifecycle(ctx, accountID, access, state.RefreshToken, state.SessionLifecycle)
		return ErrReauthRequired
	}

	err = fn(site, next)
	state = m.reloadState(ctx, accountID, state)
	switch {
	case err == nil:
		state.AccessState = "usable"
	case errors.Is(err, platform.ErrManagementUnauthorized):
		// 续期后仍是 401：不再二次续期，标记拒绝并要求重新认证。
		state.AccessState = "rejected"
		err = ErrReauthRequired
	default:
		// 非 401 失败（上游业务错误/网络/取消）：保持已持久化的会话状态，不误标 rejected。
		return err
	}
	if saveErr := m.Store.SaveSessionLifecycle(ctx, accountID, next, state.RefreshToken, state.SessionLifecycle); saveErr != nil {
		return saveErr
	}
	return err
}

// reloadState 重新读取会话状态（续期或 fn 执行后 refresh/access/元数据都可能已变化）。
// 读取失败时退回传入的旧状态，由后续 CAS 决定是否写入（不掩盖存储错误）。
func (m *Manager) reloadState(ctx context.Context, accountID int64, fallback domain.AccountSession) domain.AccountSession {
	state, err := m.Store.AccountSession(ctx, accountID)
	if err != nil {
		return fallback
	}
	return state
}

// Refresh 显式续期（手动"续期"动作）：忽略"未到期"直接执行，但仍受
// refreshRecoveryRequired 与失败退避约束（docs/plan-m4.md §6.1）。
func (m *Manager) Refresh(ctx context.Context, accountID int64) error {
	defer m.lockAccount(accountID)()
	site, access, state, err := m.load(ctx, accountID)
	if err != nil {
		return err
	}
	_, err = m.refresh(ctx, accountID, site, access, state)
	return err
}

// refresh 执行一次续期（调用方必须已持有账号锁并完成 load）。
//
//  1. 前置：可续期（非 recovery、有 Refresh、已绑定）且不在退避；否则 ErrReauthRequired/
//     ErrRefreshBackoff；
//  2. 先持久化"续期意图"（RefreshRecoveryRequired=true + LastRefreshAttemptAt）——若进程在
//     上游消费 Refresh Token 后崩溃，重启后不会复用可能已失效的旧 Refresh Token；
//  3. platform.RefreshSub2APISession 轮换令牌；结果未知（ErrSessionOutcomeUnknown）保留
//     recovery 并返回 ErrReauthRequired；明确失败清 recovery、失败计数 +1 并写入阶梯退避；
//  4. platform.VerifySub2APISession 校验新 access 的上游用户必须等于已绑定身份（身份不符 →
//     ErrReauthRequired 且保留 recovery，绝不让续期改变归属）；
//  5. Store.RefreshSessionCAS 原子落库（旧 access/refresh CAS + 新 expiry），清 recovery；
//     成功返回新 access。
func (m *Manager) refresh(ctx context.Context, accountID int64, site domain.Site, access string, state domain.AccountSession) (nextAccess string, resultErr error) {
	start := time.Now()
	stage := "precheck"
	m.logger().Info("management.refresh_started", "accountId", accountID, "siteId", site.ID)
	defer func() {
		if resultErr == nil {
			m.logger().Info("management.refresh_finished",
				"accountId", accountID, "siteId", site.ID, "stage", stage,
				"succeeded", true, "durationMs", time.Since(start).Milliseconds())
			return
		}
		m.logger().Warn("management.refresh_finished",
			"accountId", accountID, "siteId", site.ID, "stage", stage,
			"succeeded", false, "errorClass", managementErrorClass(resultErr),
			"durationMs", time.Since(start).Milliseconds())
	}()

	if !canRefresh(state) {
		return "", ErrReauthRequired
	}
	now := m.now()
	if sessionBackingOff(state, now) {
		return "", ErrRefreshBackoff
	}

	// 持久化续期意图：在向上游发出续期请求之前落库。
	state.LastRefreshAttemptAt = persistence.FormatTime(now)
	state.RefreshRecoveryRequired = true
	if err := m.Store.SaveSessionLifecycle(ctx, accountID, access, state.RefreshToken, state.SessionLifecycle); err != nil {
		return "", err
	}

	// fail 记录一次"明确失败"：清 recovery、失败计数 +1、按 5m×2^(n-1) 计算退避（上限 6h），
	// LastRefreshError 归一为 refresh_failed（不写上游原文）。
	fail := func(code string) error {
		state.RefreshRecoveryRequired = false
		state.RefreshFailCount++
		if state.RefreshFailCount > refreshMaxFailCount {
			state.RefreshFailCount = refreshMaxFailCount
		}
		shift := state.RefreshFailCount - 1
		if shift < 0 {
			shift = 0
		}
		if shift > refreshBackoffMaxShift {
			shift = refreshBackoffMaxShift
		}
		delay := refreshBackoffBase * time.Duration(1<<shift)
		if delay > refreshBackoffMax {
			delay = refreshBackoffMax
		}
		retryAt := now.Add(delay).UnixMilli()
		state.RefreshRetryAt = &retryAt
		state.LastRefreshError = code
		if err := m.Store.SaveSessionLifecycle(ctx, accountID, access, state.RefreshToken, state.SessionLifecycle); err != nil {
			return err
		}
		return errors.New("management refresh failed")
	}

	stage = "refresh_access"
	next, err := platform.RefreshSub2APISession(ctx, site, state.RefreshToken)
	if err != nil {
		if errors.Is(err, platform.ErrSessionOutcomeUnknown) {
			// 网络/5xx/3xx/畸形响应：上游可能已经消费并轮换了 Refresh Token。
			// 保留 recovery 意图并返回 ErrReauthRequired，禁止复用旧 Refresh Token（FR-UP-025）。
			return "", ErrReauthRequired
		}
		// 明确失败（如 401  Refresh Token 失效）：清 recovery 并按阶梯退避。
		return "", fail("refresh_failed")
	}

	stage = "verify_identity"
	profile, err := platform.VerifySub2APISession(ctx, site, next.AccessToken)
	if err != nil {
		// 新令牌已签发但无法验证归属：旧 Refresh Token 可能已被消费，保留 recovery。
		return "", fmt.Errorf("%w: session verification after refresh failed", ErrReauthRequired)
	}
	bound := int64(0)
	if state.UpstreamUserID != nil {
		bound = *state.UpstreamUserID
	}
	if profile.ID != bound {
		// 续期不得改变归属：保留 recovery，要求操作员重新验证（FR-UP-022/024）。
		return "", fmt.Errorf("%w: %w", ErrReauthRequired, persistence.ErrManagementIdentity)
	}

	expiry := m.now().Add(time.Duration(next.ExpiresIn) * time.Second).UnixMilli()
	stage = "commit_session"
	if err := m.Store.RefreshSessionCAS(ctx, accountID, access, state.RefreshToken,
		next.AccessToken, next.RefreshToken, expiry, profile.ID, m.now()); err != nil {
		return "", err
	}
	return next.AccessToken, nil
}

// PatchSession 由操作员补录/更新会话托管设置（FR-UP-023）：
//  1. 校验输入（Refresh Token 形态、到期毫秒、清除与写入互斥）→ *domain.ValidationError
//     （invalid_session_settings）；
//  2. 先 VerifySub2APISession 校验当前 access 归属；401 → 标记 rejected + ErrReauthRequired，
//     其它验证失败 → 一般错误（含"上游用户与已绑定身份不一致"，由 Store.PatchSession 判定）；
//  3. Store.PatchSession 以旧 access/refresh 做 CAS 写入，仅在已验证且身份一致时绑定归属。
func (m *Manager) PatchSession(ctx context.Context, accountID int64, refresh *string, expiresAt *int64, clear bool) error {
	if err := validateSessionPatch(refresh, expiresAt, clear); err != nil {
		return err
	}
	defer m.lockAccount(accountID)()

	site, access, state, err := m.load(ctx, accountID)
	if err != nil {
		return err
	}
	profile, err := platform.VerifySub2APISession(ctx, site, access)
	if err != nil {
		if errors.Is(err, platform.ErrManagementUnauthorized) {
			state.AccessState = "rejected"
			_ = m.Store.SaveSessionLifecycle(ctx, accountID, access, state.RefreshToken, state.SessionLifecycle)
			return ErrReauthRequired
		}
		return errors.New("management identity verification failed")
	}
	return m.Store.PatchSession(ctx, accountID, access, state.RefreshToken, refresh, expiresAt, clear, profile.ID, m.now())
}

// validateSessionPatch 校验手动会话设置的输入形态（与参考实现一致）：
//   - 非空 Refresh Token 必须是合法管理令牌（非空、无首尾空白/控制字符、≤8192 字节）；
//   - 到期毫秒必须为正且不晚于 9999-12-31；
//   - clear 与 refresh 同时给出是冲突输入。
func validateSessionPatch(refresh *string, expiresAt *int64, clear bool) error {
	if refresh != nil && *refresh != "" && !platform.ValidSessionSecret(*refresh) {
		return domain.Invalid(domain.CodeInvalidSessionSettings, "Refresh Token 非法")
	}
	if expiresAt != nil && (*expiresAt <= 0 || *expiresAt > maxSessionExpiryMs) {
		return domain.Invalid(domain.CodeInvalidSessionSettings, "会话到期时间非法")
	}
	if clear && refresh != nil {
		return domain.Invalid(domain.CodeInvalidSessionSettings, "清除与写入 Refresh Token 不能同时请求")
	}
	return nil
}

// RefreshDue 扫描全部启用站点下的启用账号，对已进入续期窗口且不在退避的会话执行续期
// （FR-UP-022：后台每 60 秒调用一次）。单账号失败不影响其它账号；不记录失败原文。
func (m *Manager) RefreshDue(ctx context.Context) {
	if m == nil || m.Store == nil {
		return
	}
	sites, err := m.Store.ListSites(ctx)
	if err != nil {
		return
	}
	for _, site := range sites {
		if ctx.Err() != nil {
			return
		}
		if !site.Enabled || site.Platform != domain.PlatformSub2API {
			continue
		}
		accounts, err := m.Store.ListAccounts(ctx, site.ID)
		if err != nil {
			continue
		}
		for _, account := range accounts {
			if ctx.Err() != nil {
				return
			}
			if !account.Enabled || !account.HasManagementCredential {
				continue
			}
			state, err := m.Store.AccountSession(ctx, account.ID)
			if err != nil {
				continue
			}
			now := m.now()
			if !sessionRefreshDue(state, now) || sessionBackingOff(state, now) {
				continue
			}
			_ = m.refreshDueAccount(ctx, account.ID)
		}
	}
}

// refreshDueAccount 在账号锁内再次确认到期后执行续期（避免扫描与加锁之间被其它
// Do/Refresh 抢先续期造成重复轮换）。
func (m *Manager) refreshDueAccount(ctx context.Context, accountID int64) error {
	defer m.lockAccount(accountID)()
	site, access, state, err := m.load(ctx, accountID)
	if err != nil {
		return err
	}
	now := m.now()
	if !sessionRefreshDue(state, now) || sessionBackingOff(state, now) {
		return nil
	}
	_, err = m.refresh(ctx, accountID, site, access, state)
	return err
}

// Run 启动会话续期循环：启动先扫描一次（避免等满一个周期），之后每 60 秒一次；
// ctx 取消后退出。不做隐藏 goroutine，由调用方（app.StartWorkers）负责启动。
func (m *Manager) Run(ctx context.Context) {
	m.RefreshDue(ctx)
	ticker := time.NewTicker(refreshInterval)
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

// managementErrorClass 返回稳定错误分类，供日志使用；绝不输出凭证、URL、正文或原始错误文本
// （NFR-SEC-010）。
func managementErrorClass(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrDisabled):
		return "disabled"
	case errors.Is(err, ErrUnsupported):
		return "unsupported"
	case errors.Is(err, ErrRefreshBackoff):
		return "refresh_backoff"
	case errors.Is(err, ErrReauthRequired):
		return "reauth_required"
	case errors.Is(err, platform.ErrManagementUnauthorized):
		return "management_unauthorized"
	case errors.Is(err, platform.ErrSessionOutcomeUnknown):
		return "session_outcome_unknown"
	case errors.Is(err, persistence.ErrManagementChanged):
		return "management_changed"
	case errors.Is(err, persistence.ErrManagementIdentity):
		return "management_identity"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		return "failed"
	}
}

// 编译期断言：Manager 的导出契约与 docs/plan-m4.md §6.1 一致（供 T4 的 Deps.Auth 依赖）。
var (
	_ func(*persistence.Store, *bizclock.Clock, *slog.Logger) *Manager              = New
	_ func(*Manager, context.Context, int64, func(domain.Site, string) error) error = (*Manager).Do
	_ func(*Manager, context.Context, int64) error                                  = (*Manager).Refresh
	_ func(*Manager, context.Context, int64, *string, *int64, bool) error           = (*Manager).PatchSession
	_ func(*Manager, context.Context)                                               = (*Manager).RefreshDue
	_ func(*Manager, context.Context)                                               = (*Manager).Run
)
