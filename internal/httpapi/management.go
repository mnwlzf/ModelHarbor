package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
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
	}
	return err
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
			sites, err := s.Store.Sites(ctx)
			if err != nil {
				continue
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
						return
					}
					if !account.Enabled || !account.HasManagementToken {
						continue
					}
					state, err := s.Store.ManagementState(ctx, account.ID)
					if err != nil || !state.Settings.AutoSync {
						continue
					}
					last, _ := time.Parse(time.RFC3339Nano, state.LastAttemptAt)
					if !last.IsZero() && time.Since(last) < time.Duration(state.Settings.IntervalMinutes)*time.Minute {
						continue
					}
					_ = s.SyncManagement(ctx, account.ID)
				}
			}
		}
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
		site, _, _, err := s.Store.AccountConnection(r.Context(), id)
		if err != nil {
			s.managementError(w, err)
			return
		}
		if settings.AutoSync && site.Platform != "sub2api" {
			s.managementError(w, errSyncUnsupported)
			return
		}
		if err = s.Store.SetManagementSettings(r.Context(), id, settings); err != nil {
			s.managementError(w, err)
			return
		}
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

// deleteAccount reserves the same guard as manual/scheduled management sync,
// preventing either operation from starting while the other owns the account.
// It also removes the account's keys and rebuilds the affected routes.
func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if _, loaded := s.syncing.LoadOrStore(id, true); loaded {
		problem(w, http.StatusConflict, "busy", "此账号正在同步或处理中，请稍后重试")
		return
	}
	defer s.syncing.Delete(id)
	summary, err := s.Store.DeleteAccountCascade(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			problem(w, http.StatusNotFound, "account_not_found", "账号不存在")
			return
		}
		s.internal(w, err)
		return
	}
	write(w, http.StatusOK, map[string]any{"ok": true, "deleted": summary})
}

// deleteSite removes a site with all accounts and keys, then rebuilds routes.
func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	// Refuse while any account of this site is being synced.
	accounts, err := s.Store.Accounts(r.Context(), id)
	if err != nil {
		s.internal(w, err)
		return
	}
	busy := []int64{}
	for _, account := range accounts {
		if _, loaded := s.syncing.LoadOrStore(account.ID, true); loaded {
			busy = append(busy, account.ID)
			continue
		}
		defer s.syncing.Delete(account.ID)
	}
	if len(busy) > 0 {
		problem(w, http.StatusConflict, "busy", "该站点下有账号正在同步或处理中，请稍后重试")
		return
	}
	summary, err := s.Store.DeleteSiteCascade(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			problem(w, http.StatusNotFound, "site_not_found", "站点不存在")
			return
		}
		s.internal(w, err)
		return
	}
	write(w, http.StatusOK, map[string]any{"ok": true, "deleted": summary})
}

func (s *Server) editAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Name        string  `json:"name"`
		AccessToken *string `json:"accessToken"`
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
		if credential == "" || len(credential) > 8192 || strings.ContainsAny(credential, "\r\n") {
			problem(w, 400, "invalid_account", "名称或管理凭证无效")
			return
		}
		rotation, verified, err := s.ensureCredentialIdentity(r.Context(), id, credential)
		if err != nil {
			if errors.Is(err, persistence.ErrManagementIdentity) {
				problem(w, http.StatusConflict, "management_identity_mismatch", "新凭证属于另一个上游用户，请先删除该账号下已有的调用 Key 或改用原账号凭证")
				return
			}
			if errors.Is(err, persistence.ErrSessionAccountDuplicate) {
				problem(w, http.StatusConflict, "duplicate_session_account", "同站点已存在绑定此上游用户的账号，不能重复接入")
				return
			}
			s.managementError(w, err)
			return
		}
		switch rotation {
		case rotationRenew:
			// Verified same upstream user: a renewed credential keeps the
			// snapshot, sessions, upstream ids and billing metadata intact. The
			// verified credential is the CAS baseline, so a rotation that raced
			// this check is reported as a conflict instead of being overwritten.
			if err = s.Store.RenewAccountCredential(r.Context(), id, in.Name, credential, verified, nil); err != nil {
				s.accountEditError(w, err)
				return
			}
			write(w, 200, map[string]bool{"ok": true})
			return
		case rotationUnproven:
			// The credential could not be tied to the bound user, so it may only
			// replace an account that has no upstream keys to inherit.
			if err = s.Store.UpdateAccountDetails(r.Context(), id, in.Name, &credential); err != nil {
				s.accountEditError(w, err)
				return
			}
			write(w, 200, map[string]bool{"ok": true})
			return
		case rotationLegacy:
			// A platform without an upstream identity: keep the historical
			// reset path, in one transaction with the rename.
			if err = s.Store.ResetAccountCredential(r.Context(), id, in.Name, credential); err != nil {
				s.accountEditError(w, err)
				return
			}
			write(w, 200, map[string]bool{"ok": true})
			return
		default:
			// The same secret is being written back: only the name may change.
			if err = s.Store.UpdateAccountDetails(r.Context(), id, in.Name, nil); err != nil {
				s.accountEditError(w, err)
				return
			}
			write(w, 200, map[string]bool{"ok": true})
			return
		}
	}
	if err := s.Store.UpdateAccountDetails(r.Context(), id, in.Name, nil); err != nil {
		s.accountEditError(w, err)
		return
	}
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
	write(w, 200, map[string]bool{"ok": true})
}
