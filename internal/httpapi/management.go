package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/scheduler"
)

var errSyncBusy = errors.New("account sync already running")
var errSyncDisabled = managementauth.ErrDisabled
var errSyncUnsupported = managementauth.ErrUnsupported

// SyncManagement performs read-only upstream collection and atomically commits a
// sanitized snapshot. Per-account exclusion also covers manual/automatic overlap.
func (s *Server) SyncManagement(ctx context.Context, id int64) (resultErr error) {
	ctx, operationID, idErr := diagnostics.EnsureRequest(ctx)
	if idErr != nil {
		return idErr
	}
	ctx = diagnostics.WithLogger(ctx, s.Logger, "request_id", operationID, "account_id", id)
	start, stage := time.Now(), "account_lock"
	diagnostics.Log(ctx, slog.LevelInfo, "management.sync_started")
	defer func() {
		level := slog.LevelInfo
		if resultErr != nil {
			level = slog.LevelWarn
		}
		diagnostics.Log(ctx, level, "management.sync_finished", "stage", stage, "succeeded", resultErr == nil, "error_class", diagnostics.ErrorClass(resultErr), "duration_ms", time.Since(start).Milliseconds())
	}()
	if _, loaded := s.syncing.LoadOrStore(id, true); loaded {
		return errSyncBusy
	}
	defer s.syncing.Delete(id)
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if s.Auth == nil {
		return errors.New("management authentication service unavailable")
	}
	err := s.Auth.Do(ctx, id, func(site domain.Site, credential string) error {
		stage = "fetch_snapshot"
		snapshot, err := platform.SyncSub2APIForSite(ctx, site, credential)
		if err != nil {
			return err
		}
		stage = "bind_identity"
		if err = s.Store.BindSessionIdentity(ctx, id, snapshot.Profile.ID); err != nil {
			return err
		}
		stage = "commit_snapshot"
		return s.Store.SaveManagementSnapshot(ctx, id, snapshot, credential)
	})
	if err != nil {
		// "Not supported" and "disabled" are states, not failures: recording them
		// painted every New API and every disabled account with a permanent
		// last_error='sync_failed' after one "sync all".
		if !errors.Is(err, managementauth.ErrUnsupported) && !errors.Is(err, managementauth.ErrDisabled) {
			failureCtx, failureCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer failureCancel()
			_ = s.Store.RecordManagementFailure(failureCtx, id, "sync_failed")
		}
		return err
	}
	// A committed snapshot can add or retire keys, flip their upstream state and
	// move billing evidence, all of which the catalog caches. This is the single
	// invalidation point for every sync entry (manual, scheduled and async).
	s.bumpCatalog()
	return nil
}

// RunManagementSync starts no hidden goroutines. Call it once from the process
// lifecycle; cancellation stops the timer and cancels an in-flight request.
func (s *Server) RunManagementSync(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// 只做观测：Track 记录这一次 tick 的结果；tick 内部单账号失败仍各自处理。
			if err := scheduler.Track("management.sync", time.Minute, func() error { return s.syncDue(ctx) }); err != nil && ctx.Err() != nil {
				return
			}
		}
	}
}

// syncJitterWindow 是自动同步的抖动上限。账号共用同一个站点时，固定间隔会让它们
// 在同一秒一起打上游；抖动把到期时间摊开，又不会把间隔拉长太多。
const syncJitterWindow = 5 * time.Minute

// syncJitter 给出某个账号的确定性抖动（0–5 分钟）。
// 必须是确定性的：每次 tick 重新随机会让到期时间来回跳，账号可能永远轮不到。
func syncJitter(accountID int64) time.Duration {
	if accountID <= 0 {
		return 0
	}
	seed := uint64(accountID) * 1099511628211
	seed ^= seed >> 33
	return time.Duration(seed%uint64(syncJitterWindow/time.Second)) * time.Second
}

// syncDue 是一次 tick 的扫描体：找出已到期（间隔 + 抖动）的账号并逐个同步。
// 自动同步始终开启，没有「关掉自动同步」这个状态；只有平台、启停与凭证决定它跑不跑。
// 只有「列站点」这类整体失败才作为错误返回，单个账号的失败不影响其它账号。
func (s *Server) syncDue(ctx context.Context) error {
	sites, err := s.Store.Sites(ctx)
	if err != nil {
		return err
	}
	for _, site := range sites {
		if !site.Enabled || site.Platform != "sub2api" {
			continue
		}
		accounts, err := s.Store.Accounts(ctx, site.ID)
		if err != nil {
			continue
		}
		for _, account := range accounts {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !account.Enabled || !account.HasManagementToken {
				continue
			}
			state, err := s.Store.ManagementState(ctx, account.ID)
			if err != nil {
				continue
			}
			last, _ := time.Parse(time.RFC3339Nano, state.LastAttemptAt)
			interval := time.Duration(state.Settings.IntervalMinutes) * time.Minute
			if !last.IsZero() && time.Since(last) < interval+syncJitter(account.ID) {
				continue
			}
			_ = s.SyncManagement(ctx, account.ID)
		}
	}
	s.syncRateDrift(ctx)
	return nil
}

// syncRateDrift refreshes the snapshots that a disagreement between the provider
// ledger and the snapshot asked for.
//
// It refreshes the management snapshot only. A per-key billing inspection
// answers a different question — what does this key cost right now — and the
// ledger row that raised the alarm already answered it; re-inspecting every key
// of the account would spend upstream calls on a fact already in hand.
func (s *Server) syncRateDrift(ctx context.Context) {
	due, err := s.Store.DueRateDriftSyncs(ctx, time.Now())
	if err != nil {
		return
	}
	for _, accountID := range due {
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		syncErr := s.SyncManagement(ctx, accountID)
		resolved, resolveErr := s.Store.RateDriftResolved(ctx, accountID)
		switch {
		case syncErr != nil && (errors.Is(syncErr, managementauth.ErrDisabled) || errors.Is(syncErr, managementauth.ErrUnsupported)):
			// No refresh can resolve this while the account is disabled or its
			// platform has no management API: treat it like an unresolved drift
			// instead of retrying every cooldown forever.
			_ = s.Store.BackoffRateDriftSync(ctx, accountID, now)
		case syncErr != nil || resolveErr != nil:
			// The refresh never ran (or the comparison could not be read): retry
			// after the cooldown without escalating. A transient upstream error
			// is not evidence that the disagreement persists.
			_ = s.Store.RetryRateDriftSync(ctx, accountID, now)
		case resolved:
			_ = s.Store.ResolveRateDriftSync(ctx, accountID, now)
		default:
			_ = s.Store.BackoffRateDriftSync(ctx, accountID, now)
		}
		s.Logger.Info("billing.rate_drift_sync", "account_id", accountID, "resolved", syncErr == nil && resolveErr == nil && resolved, "error_class", diagnostics.ErrorClass(syncErr))
	}
}

func (s *Server) managementState(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPut {
		var settings domain.ManagementSettings
		if !decode(w, r, &settings) {
			return
		}
		if settings.IntervalMinutes < 5 || settings.IntervalMinutes > 1440 || len(settings.Notes) > 2000 {
			problem(w, 400, "invalid_sync_settings", "同步间隔应为 5–1440 分钟，备注不超过 2000 字节")
			return
		}
		if _, _, _, err := s.Store.AccountConnection(r.Context(), id); err != nil {
			s.managementError(w, err)
			return
		}
		// 自动同步始终开启，PUT 只保存间隔与备注；不再有「打开/关闭自动同步」这个动作。
		if err := s.Store.SetManagementSettings(r.Context(), id, settings); err != nil {
			s.managementError(w, err)
			return
		}
		s.bumpCatalog()
	}
	state, err := s.Store.ManagementState(r.Context(), id)
	if err != nil {
		s.managementError(w, err)
		return
	}
	write(w, 200, state)
}
func (s *Server) syncManagement(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if err := s.SyncManagement(r.Context(), id); err != nil {
		s.managementError(w, err)
		return
	}
	state, err := s.Store.ManagementState(r.Context(), id)
	if err != nil {
		s.managementError(w, err)
		return
	}
	write(w, 200, state)
}
func (s *Server) managementError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		problem(w, 404, "account_not_found", "账号不存在")
	case errors.Is(err, errSyncBusy):
		problem(w, 409, "sync_busy", "此账号正在同步，请稍后刷新")
	case errors.Is(err, errSyncDisabled):
		problem(w, 409, "sync_disabled", "请启用站点和账号并填写管理 Access Token")
	case errors.Is(err, errSyncUnsupported):
		problem(w, 400, "sync_unsupported", "当前管理同步仅适配 Sub2API，New API 尚未接入")
	case errors.Is(err, persistence.ErrSiteAddressBound):
		problem(w, 409, "site_address_bound", "站点已有账号，不能直接修改根地址；请先迁移账号或仅修改名称")
	case errors.Is(err, persistence.ErrManagementChanged), errors.Is(err, persistence.ErrManagementIdentity):
		problem(w, 409, "sync_identity_changed", "同步期间凭证或上游账号身份发生变化，请检查管理凭证后重试")
	case errors.Is(err, persistence.ErrSessionAccountDuplicate):
		problem(w, 409, "duplicate_session_account", "同站点已存在绑定此上游用户的账号，不能重复接入")
	default:
		problem(w, 502, "management_sync_failed", "同步未完成，已保留上次有效数据。请检查管理凭证、接口版本和权限")
	}
}

// deletionGuards holds the two exclusion layers a cascade delete needs and
// releases them in reverse acquisition order.
//
// Lock order: the per-account "sync + confirm billing" gate is taken before
// s.syncing, because syncAccounts holds the gate and SyncManagement (called from
// inside it) is what LoadOrStores s.syncing. A delete is part of the same unit: it
// must not slip into the window between a sync and its confirmation, or the
// confirmation would write billing evidence onto an account and keys that are gone.
type deletionGuards struct {
	server  *Server
	gates   []func()
	syncing []int64
}

func (g *deletionGuards) release() {
	for i := len(g.syncing) - 1; i >= 0; i-- {
		g.server.syncing.Delete(g.syncing[i])
	}
	for i := len(g.gates) - 1; i >= 0; i-- {
		g.gates[i]()
	}
}

// lockDeletion takes both layers for every account, in ascending account order, and
// never blocks: an operator request must get a definite 409 instead of waiting
// behind a long sync. On the first account it cannot take, everything already
// acquired is released, so a refused delete leaves no partial hold behind — neither
// in s.syncing nor in the pair-gate table.
func (s *Server) lockDeletion(accountIDs []int64) (*deletionGuards, bool) {
	ids := append([]int64(nil), accountIDs...)
	// Ascending order: two overlapping deletes (or a delete racing a site delete)
	// must never acquire the same two gates in opposite orders.
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	guards := &deletionGuards{server: s}
	for _, accountID := range ids {
		release, ok := tryLockSyncConfirm(s.Store, accountID)
		if !ok {
			guards.release()
			return nil, false
		}
		guards.gates = append(guards.gates, release)
	}
	// s.syncing is taken only after every gate is held, which keeps the documented
	// gate -> s.syncing order. LoadOrStore never blocks, so this step cannot
	// deadlock with a concurrent delete either.
	for _, accountID := range ids {
		if _, loaded := s.syncing.LoadOrStore(accountID, true); loaded {
			guards.release()
			return nil, false
		}
		guards.syncing = append(guards.syncing, accountID)
	}
	return guards, true
}

// deleteAccount reserves the same guards as manual/scheduled management sync and
// as the "sync + confirm billing" pair, preventing either operation from running
// while the other owns the account. The guards are tried, not waited for: a busy
// account is a 409 instead of a request that hangs behind a slow upstream.
// It also removes the account's keys and rebuilds the affected routes.
func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	guards, ok := s.lockDeletion([]int64{id})
	if !ok {
		problem(w, http.StatusConflict, "busy", "此账号正在同步或确认计费中，请稍后重试")
		return
	}
	defer guards.release()
	summary, err := s.Store.DeleteAccountCascade(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			problem(w, http.StatusNotFound, "account_not_found", "账号不存在")
			return
		}
		s.internal(w, err)
		return
	}
	s.bumpCatalog()
	write(w, http.StatusOK, map[string]any{"ok": true, "deleted": summary})
}

// deleteSite removes a site with all accounts and keys, then rebuilds routes.
// Every account of the site is guarded the same way deleteAccount guards one, so a
// site delete cannot interleave with a sync-and-confirm pair either. All guards are
// taken before the cascade starts and released if any account is busy: a partial
// hold would both leak and block the accounts it did not get to delete.
func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	accounts, err := s.Store.Accounts(r.Context(), id)
	if err != nil {
		s.internal(w, err)
		return
	}
	ids := make([]int64, 0, len(accounts))
	for _, account := range accounts {
		ids = append(ids, account.ID)
	}
	guards, ok := s.lockDeletion(ids)
	if !ok {
		problem(w, http.StatusConflict, "busy", "该站点下有账号正在同步或确认计费中，请稍后重试")
		return
	}
	defer guards.release()
	summary, err := s.Store.DeleteSiteCascade(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			problem(w, http.StatusNotFound, "site_not_found", "站点不存在")
			return
		}
		s.internal(w, err)
		return
	}
	s.bumpCatalog()
	write(w, http.StatusOK, map[string]any{"ok": true, "deleted": summary})
}

func (s *Server) editAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Name           string  `json:"name"`
		AccessToken    *string `json:"accessToken"`
		RefreshToken   *string `json:"refreshToken"`
		TokenExpiresAt *int64  `json:"tokenExpiresAt"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 200 {
		problem(w, 400, "invalid_account", "名称或管理凭证无效")
		return
	}
	if in.AccessToken != nil {
		// Validate, verify and store the trimmed value. Passing the raw pointer
		// through let a whitespace-only credential bypass both the length check
		// and the identity comparison.
		credential := strings.TrimSpace(*in.AccessToken)
		// Upstream issues the access token and its refresh token together, so the
		// page submits them together; a refresh token alone belongs to the session
		// endpoint, which verifies the stored credential before binding it.
		refresh := ""
		if in.RefreshToken != nil {
			refresh = strings.TrimSpace(*in.RefreshToken)
		}
		if credential == "" || len(credential) > 8192 || strings.ContainsAny(credential, "\r\n") || refresh != "" && !platform.ValidSessionSecret(refresh) || in.TokenExpiresAt != nil && (*in.TokenExpiresAt <= 0 || *in.TokenExpiresAt > 253402300799000) {
			problem(w, 400, "invalid_account", "名称、管理凭证、Refresh Token 或毫秒过期时间无效")
			return
		}
		outcome, err := s.replaceAccountCredential(r.Context(), id, in.Name, credential, refresh, in.TokenExpiresAt)
		if err != nil {
			s.credentialEditError(w, err)
			return
		}
		s.bumpCatalog()
		write(w, 200, map[string]any{"ok": true, "refreshToken": outcome})
		return
	}
	if in.RefreshToken != nil && strings.TrimSpace(*in.RefreshToken) != "" {
		problem(w, 400, "invalid_account", "整套凭证需同时提供 Access Token；仅补录 Refresh Token 请在「托管续期」中保存")
		return
	}
	if err := s.Store.UpdateAccountDetails(r.Context(), id, in.Name, nil); err != nil {
		s.accountEditError(w, err)
		return
	}
	s.bumpCatalog()
	write(w, 200, map[string]bool{"ok": true})
}

// accountEditError maps the write-side identity rules onto HTTP. An account that
// already owns upstream keys cannot silently adopt an unproven credential: the
// keys, their upstream ids and their bills belong to the bound user.
func (s *Server) accountEditError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, persistence.ErrAccountHasKeys):
		problem(w, http.StatusConflict, "account_has_keys", "账号下已有调用 Key，不能直接更换上游身份；请用原身份凭证续期，或先删除该账号下的调用 Key")
	case errors.Is(err, persistence.ErrManagementChanged):
		// Verification and write are separated by the account lock: a credential
		// replaced in between is a conflict for the operator to retry, not a
		// server fault.
		s.managementError(w, err)
	case errors.Is(err, sql.ErrNoRows):
		s.managementError(w, err)
	default:
		s.internal(w, err)
	}
}
func (s *Server) editSite(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Name     string `json:"name"`
		BaseURL  string `json:"baseUrl"`
		Platform string `json:"platform"`
		*domain.SiteOptions
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	base, err := platform.NormalizeURL(in.BaseURL)
	if err != nil || in.Name == "" || len(in.Name) > 300 {
		problem(w, 400, "invalid_site", "站点名称或根地址无效")
		return
	}
	var supplied domain.SiteOptions
	if in.SiteOptions == nil {
		var loadErr error
		supplied, loadErr = s.Store.SiteOptions(r.Context(), id)
		if loadErr != nil {
			s.managementError(w, loadErr)
			return
		}
	} else {
		supplied = *in.SiteOptions
	}
	options, optionsErr := platform.ValidateSiteOptions(supplied)
	if optionsErr != nil {
		problem(w, 400, "invalid_site_options", optionsErr.Error())
		return
	}
	if in.Platform != "" {
		sites, e := s.Store.Sites(r.Context())
		if e != nil {
			s.internal(w, e)
			return
		}
		for _, site := range sites {
			if site.ID == id && site.Platform != in.Platform {
				problem(w, 400, "platform_immutable", "已有站点的平台不能修改")
				return
			}
		}
	}
	if err = s.Store.UpdateSiteConfiguration(r.Context(), id, in.Name, base, options); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			problem(w, 404, "site_not_found", "站点不存在")
		} else if errors.Is(err, persistence.ErrSiteAddressBound) {
			s.managementError(w, err)
		} else {
			s.internal(w, err)
		}
		return
	}
	s.bumpCatalog()
	write(w, 200, map[string]bool{"ok": true})
}
