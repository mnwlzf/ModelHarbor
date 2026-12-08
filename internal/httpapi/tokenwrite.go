package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
)

// pushTokenChange mirrors an explicit operator action onto the upstream key.
// It reports false when the key has no writable upstream counterpart, so the
// caller can still apply the change locally and say so.
func (s *Server) pushTokenChange(ctx context.Context, tokenID int64, patch platform.KeyPatch) (bool, error) {
	site, account, err := s.Store.TokenOwner(ctx, tokenID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err != nil {
		return false, err
	}
	if site.Platform != "sub2api" || !account.HasManagementToken {
		return false, nil
	}
	upstreamID, err := s.Store.TokenUpstreamID(ctx, tokenID)
	if err != nil {
		return false, err
	}
	if upstreamID <= 0 {
		return false, nil
	}
	if s.Auth == nil {
		s.Auth = managementauth.New(s.Store)
	}
	err = s.Auth.Do(ctx, account.ID, func(managementSite domain.Site, access string) error {
		currentID, e := s.Store.TokenUpstreamID(ctx, tokenID)
		if e != nil {
			return e
		}
		if currentID != upstreamID {
			return persistence.ErrManagementChanged
		}
		secret, e := s.Store.TokenSecret(ctx, tokenID)
		if e != nil {
			return e
		}
		if e = platform.VerifySub2APIKeyIdentity(ctx, managementSite, access, upstreamID, secret); e != nil {
			return e
		}
		return platform.UpdateSub2APIKey(ctx, managementSite, access, upstreamID, patch)
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Server) pushTokenDelete(ctx context.Context, tokenID int64) (bool, error) {
	site, account, err := s.Store.TokenOwner(ctx, tokenID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err != nil {
		return false, err
	}
	if site.Platform != "sub2api" || !account.HasManagementToken {
		return false, nil
	}
	upstreamID, err := s.Store.TokenUpstreamID(ctx, tokenID)
	if err != nil || upstreamID <= 0 {
		return false, err
	}
	if s.Auth == nil {
		s.Auth = managementauth.New(s.Store)
	}
	err = s.Auth.Do(ctx, account.ID, func(managementSite domain.Site, access string) error {
		currentID, e := s.Store.TokenUpstreamID(ctx, tokenID)
		if e != nil {
			return e
		}
		if currentID != upstreamID {
			return persistence.ErrManagementChanged
		}
		secret, e := s.Store.TokenSecret(ctx, tokenID)
		if e != nil {
			return e
		}
		if e = platform.VerifySub2APIKeyIdentity(ctx, managementSite, access, upstreamID, secret); e != nil {
			return e
		}
		return platform.DeleteSub2APIKey(ctx, managementSite, access, upstreamID)
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// refreshSnapshotAsync keeps the displayed group/quota metadata close to the
// upstream after a write. It never blocks the operator request.
func (s *Server) refreshSnapshotAsync(ctx context.Context, tokenID int64) {
	_, account, err := s.Store.TokenOwner(ctx, tokenID)
	if err != nil {
		return
	}
	s.refreshAccountAsync(ctx, account.ID)
}

func (s *Server) refreshAccountAsync(ctx context.Context, accountID int64) {
	base := context.WithoutCancel(ctx)
	go func() {
		syncCtx, cancel := context.WithTimeout(base, 60*time.Second)
		defer cancel()
		_ = s.SyncManagement(syncCtx, accountID)
	}()
}

func tokenWriteResult(upstreamSynced bool) map[string]any {
	out := map[string]any{"ok": true, "upstreamSynced": upstreamSynced}
	if upstreamSynced {
		out["message"] = "上游与本地均已更新"
	} else {
		out["message"] = "仅更新本地；该 Key 未绑定上游或未配置管理凭证"
	}
	return out
}

func (s *Server) tokenWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		problem(w, 404, "account_token_not_found", "账号 Key 不存在")
	case errors.Is(err, managementauth.ErrReauthRequired), errors.Is(err, managementauth.ErrDisabled):
		problem(w, 409, "management_session_required", "上游会话不可用，请先在账号中续期或更新管理凭证")
	case errors.Is(err, platform.ErrManagementUnauthorized):
		problem(w, 409, "management_session_required", "上游拒绝管理凭证，请更新认证后重试")
	case errors.Is(err, platform.ErrManagementForbidden):
		// The credential is valid but lacks the upstream permission for this action;
		// telling the operator to renew the credential only wasted a verification.
		problem(w, 409, "upstream_forbidden", "上游拒绝此操作（权限不足），请检查该管理凭证的上游权限")
	case errors.Is(err, managementauth.ErrRefreshBackoff):
		problem(w, 409, "management_backoff", "上游会话续期正在退避，请稍后重试")
	case errors.Is(err, managementauth.ErrUnsupported):
		problem(w, 400, "unsupported_platform", "当前平台不支持上游写操作")
	case errors.Is(err, platform.ErrKeyGone):
		// The local key still exists; the upstream copy is gone. Saying so lets the
		// operator delete or re-import it instead of reading a generic 502.
		problem(w, 404, "upstream_key_gone", "该 Key 在上游已不存在，请删除本地记录或重新导入")
	case errors.Is(err, persistence.ErrTokenRouted):
		problem(w, 409, "token_in_use", "该 Key 仍被路由引用，请先移除相关路由候选")
	default:
		problem(w, 502, "upstream_write_failed", "上游操作未完成，本地未变更；请检查凭证与上游权限")
	}
}

func (s *Server) editAccountToken(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Name      *string  `json:"name"`
		Quota     *float64 `json:"quota"`
		ExpiresAt *string  `json:"expiresAt"`
	}
	if !decode(w, r, &in) {
		return
	}
	patch := platform.KeyPatch{Quota: in.Quota, ExpiresAt: in.ExpiresAt}
	if in.Name == nil && in.Quota == nil && in.ExpiresAt == nil {
		// An empty edit used to answer 200 "上游与本地均已更新" for a change that
		// never existed, after spending an upstream write on it.
		problem(w, 400, "invalid_token_edit", "请提供要修改的名称、额度或到期时间")
		return
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || len(name) > 200 {
			problem(w, 400, "invalid_token_name", "Key 名称应为 1–200 个字符")
			return
		}
		patch.Name = &name
	}
	if in.ExpiresAt != nil && *in.ExpiresAt != "" {
		// Accept only absolute RFC3339; an empty value clears the upstream expiry.
		if _, err := time.Parse(time.RFC3339, *in.ExpiresAt); err != nil {
			problem(w, 400, "invalid_expiry", "到期时间需为 RFC3339，留空表示不限")
			return
		}
	}
	// A rename is a local column; quota and expiry exist only upstream. Keeping that
	// distinction explicit is what lets a name-only edit survive a disabled site or
	// an upstream session that needs renewal, which the key editor already promises.
	nameOnly := patch.Quota == nil && patch.ExpiresAt == nil
	synced, err := s.pushTokenChange(r.Context(), id, patch)
	if err != nil {
		// A disabled site/account (or a lapsed management session) must not refuse a
		// rename: the local label is authoritative and the upstream mirror simply
		// stays stale, which the response reports as upstreamSynced=false. A write
		// that has to reach the upstream is still refused below.
		if !nameOnly || !localRenameAllowed(err) {
			s.tokenWriteError(w, err)
			return
		}
		synced = false
	}
	// Quota and expiry live only upstream. Returning 200 while silently dropping
	// them claimed a change that never happened; only the name has a local copy.
	if !synced && (patch.Quota != nil || patch.ExpiresAt != nil) {
		problem(w, 409, "upstream_sync_required", "额度与到期时间只能同步到上游；该 Key 未绑定上游或未配置管理凭证，未做任何修改")
		return
	}
	if patch.Name != nil {
		if err = s.Store.UpdateAccountTokenName(r.Context(), id, *patch.Name); err != nil {
			s.tokenWriteError(w, err)
			return
		}
	}
	// The snapshot only has to follow a write that reached the upstream. A local
	// rename changed nothing there, and refreshing anyway spent another management
	// call — on an account whose session needs renewal that call fails and
	// overwrites the real last_error with sync_failed.
	if synced {
		s.refreshSnapshotAsync(r.Context(), id)
	}
	s.bumpCatalog()
	write(w, 200, tokenWriteResult(synced))
}

// localRenameAllowed reports whether a name-only edit may still be applied locally
// when the upstream mirror failed. Only states in which no upstream write could even
// start qualify: the credential or session is unusable, or the account is disabled.
// A rejected or forbidden upstream answer stays an error, because the operator then
// has something to fix before the mirror can ever catch up.
func localRenameAllowed(err error) bool {
	switch {
	case errors.Is(err, managementauth.ErrDisabled),
		errors.Is(err, managementauth.ErrReauthRequired),
		errors.Is(err, managementauth.ErrRefreshBackoff):
		return true
	}
	return false
}

// deleteAccountToken removes one key, locally and (when it has an upstream
// counterpart) upstream. It deliberately does not take the "sync + confirm billing"
// pair gate: it never reads or writes billing evidence, and the confirmation side
// already refuses to store evidence for a key that disappeared while its upstream
// inspection was in flight (persistence.ApplyBillingInspection re-checks the key
// inside its write transaction and returns ErrBillingTokenGone). The account-level
// deletes do need that gate, because they remove the target of the whole pair.
func (s *Server) deleteAccountToken(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	routed, err := s.Store.TokenRouted(r.Context(), id)
	if err != nil {
		s.internal(w, err)
		return
	}
	if routed {
		s.tokenWriteError(w, persistence.ErrTokenRouted)
		return
	}
	_, account, err := s.Store.TokenOwner(r.Context(), id)
	if err != nil {
		s.tokenWriteError(w, err)
		return
	}
	// Disable locally before touching the upstream: if the upstream delete then
	// fails, the key stays quarantined instead of silently serving traffic.
	if err = s.Store.ToggleAccountToken(r.Context(), id, false); err != nil {
		s.tokenWriteError(w, err)
		return
	}
	// Retire this key's auto channels now: the upstream delete may take a while
	// or fail, and the local key must stop being a schedulable candidate at once.
	if err = s.Store.ReconcileModelPools(r.Context(), time.Now()); err != nil {
		s.internal(w, err)
		return
	}
	synced, err := s.pushTokenDelete(r.Context(), id)
	if err != nil && !errors.Is(err, platform.ErrKeyGone) {
		// Keep the local key disabled and let the operator retry; re-enabling is an
		// explicit decision. An upstream 404/409 means the row is already gone, so
		// that case falls through to the local deletion below.
		s.tokenWriteError(w, err)
		return
	}
	if errors.Is(err, platform.ErrKeyGone) {
		// Nothing left to delete upstream; the local removal is the whole job.
		synced = true
	}
	if err = s.Store.DeleteAccountToken(r.Context(), id); err != nil {
		s.tokenWriteError(w, err)
		return
	}
	s.refreshAccountAsync(r.Context(), account.ID)
	s.bumpCatalog()
	write(w, 200, tokenWriteResult(synced))
}
