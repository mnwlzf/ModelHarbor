package persistence

import (
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// T2 会话契约测试（docs/plan-m4.md §5.2）：建号、状态机、CAS、退避 metadata、身份唯一。

// TestCreateSessionAccount 覆盖 CreateSessionAccount：加密建号+会话行、重复身份/重名/非法身份。
func TestCreateSessionAccount(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	userID := int64(42)
	exp := *mgmtExp(2 * time.Hour)

	id, err := f.store.CreateSessionAccount(ctx, f.site.ID, "sess", "access-1", "refresh-1", &exp, &userID, f.now)
	if err != nil {
		t.Fatalf("create session account: %v", err)
	}
	acc, err := f.store.GetAccount(ctx, id)
	if err != nil {
		t.Fatalf("get account: %v", err)
	}
	if acc.Name != "sess" || !acc.Enabled || !acc.HasManagementCredential || acc.ManagementEpoch != 0 {
		t.Fatalf("account = %+v", acc)
	}
	_, _, plain, err := f.store.AccountConnection(ctx, id)
	if err != nil || plain != "access-1" {
		t.Fatalf("access = %q, %v", plain, err)
	}
	session, err := f.store.AccountSession(ctx, id)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if !session.HasRefreshToken || session.RefreshToken != "refresh-1" || session.TokenExpiresAt == nil || *session.TokenExpiresAt != exp {
		t.Fatalf("session = %+v", session)
	}
	if session.UpstreamUserID == nil || *session.UpstreamUserID != 42 || session.Status != "ready" || session.AccessState != "unknown" {
		t.Fatalf("session identity/status = %+v", session)
	}

	// 同站点同上游用户重复 → ErrSessionAccountDuplicate（即使名称不同）。
	if _, err := f.store.CreateSessionAccount(ctx, f.site.ID, "sess-2", "a", "", nil, &userID, f.now); !errors.Is(err, ErrSessionAccountDuplicate) {
		t.Fatalf("duplicate upstream user err = %v, want ErrSessionAccountDuplicate", err)
	}
	// 名称重复 → ErrDuplicate。
	otherUser := int64(43)
	if _, err := f.store.CreateSessionAccount(ctx, f.site.ID, "sess", "a", "", nil, &otherUser, f.now); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate name err = %v, want ErrDuplicate", err)
	}
	// 非法身份/名称。
	if _, err := f.store.CreateSessionAccount(ctx, f.site.ID, "bad", "a", "", nil, nil, f.now); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("nil user err = %v, want ErrManagementIdentity", err)
	}
	zero := int64(0)
	if _, err := f.store.CreateSessionAccount(ctx, f.site.ID, "bad", "a", "", nil, &zero, f.now); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("zero user err = %v, want ErrManagementIdentity", err)
	}
	if _, err := f.store.CreateSessionAccount(ctx, f.site.ID, "   ", "a", "", nil, &otherUser, f.now); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("blank name err = %v, want ErrManagementIdentity", err)
	}
	if _, err := f.store.CreateSessionAccount(ctx, 9999, "ghost", "a", "", nil, &otherUser, f.now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing site err = %v, want ErrNotFound", err)
	}

	// 另一站点可绑定同一上游用户。
	otherSite, err := f.store.CreateSite(ctx, domain.Site{
		Name: "other-site", Platform: domain.PlatformSub2API, BaseURL: "https://other.example.com", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create other site: %v", err)
	}
	if _, err := f.store.CreateSessionAccount(ctx, otherSite.ID, "sess", "a2", "", nil, &userID, f.now); err != nil {
		t.Fatalf("same user on other site: %v", err)
	}

	// 无 Refresh：unmanaged；临期（≤120s）：refresh_due。
	user44 := int64(44)
	noRefresh, err := f.store.CreateSessionAccount(ctx, f.site.ID, "no-refresh", "a3", "", nil, &user44, f.now)
	if err != nil {
		t.Fatalf("create no-refresh: %v", err)
	}
	session, _ = f.store.AccountSession(ctx, noRefresh)
	if session.HasRefreshToken || session.Status != "unmanaged" {
		t.Fatalf("no-refresh session = %+v", session)
	}
	user45 := int64(45)
	soon := *mgmtExp(60 * time.Second)
	dueID, err := f.store.CreateSessionAccount(ctx, f.site.ID, "due", "a4", "refresh-due", &soon, &user45, f.now)
	if err != nil {
		t.Fatalf("create due: %v", err)
	}
	session, _ = f.store.AccountSession(ctx, dueID)
	if session.Status != "refresh_due" {
		t.Fatalf("expiring session status = %q, want refresh_due", session.Status)
	}
}

// TestAccountSessionLifecycleStates 覆盖 AccountSession 读取与 Describe 状态机。
func TestAccountSessionLifecycleStates(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	// 无会话行：零值 + unmanaged。
	local := f.newAccount(t, "local", "access-local")
	session, err := f.store.AccountSession(ctx, local.ID)
	if err != nil {
		t.Fatalf("account session: %v", err)
	}
	if session.HasRefreshToken || session.RefreshToken != "" || session.TokenExpiresAt != nil || session.UpstreamUserID != nil {
		t.Fatalf("zero session = %+v", session)
	}
	if session.Status != "unmanaged" || session.AccessState != "unknown" || session.ManagementEpoch != 0 {
		t.Fatalf("zero session status = %+v", session)
	}
	if _, err := f.store.AccountSession(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing account session err = %v, want ErrNotFound", err)
	}

	userID := int64(42)
	far := *mgmtExp(2 * time.Hour)
	id, err := f.store.CreateSessionAccount(ctx, f.site.ID, "sess", "access-1", "refresh-1", &far, &userID, f.now)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	// 用 SaveSessionLifecycle 驱动状态机。
	setState := func(t *testing.T, state domain.SessionLifecycle) domain.AccountSession {
		t.Helper()
		if err := f.store.SaveSessionLifecycle(ctx, id, "access-1", "refresh-1", state); err != nil {
			t.Fatalf("save lifecycle: %v", err)
		}
		got, err := f.store.AccountSession(ctx, id)
		if err != nil {
			t.Fatalf("account session: %v", err)
		}
		return got
	}
	// recovery > rejected > unmanaged > unbound > backoff > due > ready。
	got := setState(t, domain.SessionLifecycle{RefreshRecoveryRequired: true, AccessState: "usable"})
	if got.Status != "reauth_required" || got.AccessState != "usable" {
		t.Fatalf("recovery state = %+v", got)
	}
	got = setState(t, domain.SessionLifecycle{AccessState: "rejected"})
	if got.Status != "reauth_required" {
		t.Fatalf("rejected state = %+v", got)
	}
	future := time.Now().Add(5 * time.Minute).UnixMilli()
	got = setState(t, domain.SessionLifecycle{RefreshRetryAt: &future, AccessState: "usable"})
	if got.Status != "refresh_backoff" {
		t.Fatalf("backoff state = %+v", got)
	}
	got = setState(t, domain.SessionLifecycle{AccessState: "usable"})
	if got.Status != "ready" {
		t.Fatalf("ready state = %+v", got)
	}
}

// TestPatchSession 覆盖 §5.2 PatchSession：CAS、身份一致才可写 Refresh、到期更新、恢复 usable。
func TestPatchSession(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	userID := int64(42)
	exp := *mgmtExp(2 * time.Hour)
	id, err := f.store.CreateSessionAccount(ctx, f.site.ID, "sess", "access-1", "refresh-1", &exp, &userID, f.now)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// 先标记为 rejected/recovery，验证补录成功后恢复 usable。
	if err := f.store.SaveSessionLifecycle(ctx, id, "access-1", "refresh-1", domain.SessionLifecycle{
		RefreshRecoveryRequired: true, AccessState: "usable", RefreshFailCount: 2,
	}); err != nil {
		t.Fatalf("mark recovery: %v", err)
	}
	nextRefresh := "refresh-2"
	newExp := *mgmtExp(3 * time.Hour)
	patchAt := f.now.Add(time.Minute)
	if err := f.store.PatchSession(ctx, id, "access-1", "refresh-1", &nextRefresh, &newExp, false, 42, patchAt); err != nil {
		t.Fatalf("patch session: %v", err)
	}
	session, err := f.store.AccountSession(ctx, id)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if !session.HasRefreshToken || session.RefreshToken != "refresh-2" || session.TokenExpiresAt == nil || *session.TokenExpiresAt != newExp {
		t.Fatalf("session after patch = %+v", session)
	}
	if session.RefreshRecoveryRequired || session.RefreshFailCount != 0 || session.AccessState != "usable" || session.LastRefreshAt != FormatTime(patchAt) {
		t.Fatalf("lifecycle after patch = %+v", session)
	}
	if session.Status != "ready" || session.UpstreamUserID == nil || *session.UpstreamUserID != 42 {
		t.Fatalf("session status/identity = %+v", session)
	}

	// clearRefresh 清除 Refresh，保留未指定的到期。
	ignored := "should-not-be-stored"
	if err := f.store.PatchSession(ctx, id, "access-1", "refresh-2", &ignored, nil, true, 42, patchAt.Add(time.Minute)); err != nil {
		t.Fatalf("clear refresh: %v", err)
	}
	session, _ = f.store.AccountSession(ctx, id)
	if session.HasRefreshToken || session.RefreshToken != "" {
		t.Fatalf("clearRefresh failed: %+v", session)
	}
	if session.TokenExpiresAt == nil || *session.TokenExpiresAt != newExp {
		t.Fatalf("clearRefresh changed expiry: %+v", session)
	}

	// CAS：旧 access / 旧 refresh 任一不符都拒绝。
	if err := f.store.PatchSession(ctx, id, "wrong-access", "", nil, nil, false, 42, patchAt); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("wrong access err = %v, want ErrManagementChanged", err)
	}
	if err := f.store.PatchSession(ctx, id, "access-1", "refresh-2", nil, nil, false, 42, patchAt); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("wrong old refresh err = %v, want ErrManagementChanged", err)
	}
	// 旧 refresh 为空时不比对 refresh（"若提供"）。
	exp2 := *mgmtExp(4 * time.Hour)
	if err := f.store.PatchSession(ctx, id, "access-1", "", nil, &exp2, false, 42, patchAt); err != nil {
		t.Fatalf("patch with empty old refresh: %v", err)
	}
	session, _ = f.store.AccountSession(ctx, id)
	if session.TokenExpiresAt == nil || *session.TokenExpiresAt != exp2 {
		t.Fatalf("expiry patch = %+v", session)
	}

	// 身份校验：userID<=0 / 与已绑定身份不一致 → ErrManagementIdentity。
	if err := f.store.PatchSession(ctx, id, "access-1", "", nil, nil, false, 0, patchAt); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("zero user err = %v, want ErrManagementIdentity", err)
	}
	if err := f.store.PatchSession(ctx, id, "access-1", "", nil, nil, false, 43, patchAt); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("different user err = %v, want ErrManagementIdentity", err)
	}

	// 同站点他账号已绑定目标用户 → ErrSessionAccountDuplicate。
	other := int64(55)
	otherID, err := f.store.CreateSessionAccount(ctx, f.site.ID, "other", "access-2", "refresh-other", &exp, &other, f.now)
	if err != nil {
		t.Fatalf("create other session: %v", err)
	}
	local := f.newAccount(t, "local", "access-local")
	patchRefresh := "refresh-local"
	if err := f.store.PatchSession(ctx, local.ID, "access-local", "", &patchRefresh, nil, false, 55, patchAt); !errors.Is(err, ErrSessionAccountDuplicate) {
		t.Fatalf("duplicate binding err = %v, want ErrSessionAccountDuplicate", err)
	}
	// 失败不得创建半绑定会话行。
	session, _ = f.store.AccountSession(ctx, local.ID)
	if session.UpstreamUserID != nil || session.HasRefreshToken {
		t.Fatalf("failed patch left session state: %+v", session)
	}

	// 未绑定账号补录：绑定成功；无会话行也能写入。
	user77 := int64(77)
	if err := f.store.PatchSession(ctx, local.ID, "access-local", "", &patchRefresh, &exp, false, user77, patchAt); err != nil {
		t.Fatalf("patch unbound account: %v", err)
	}
	session, _ = f.store.AccountSession(ctx, local.ID)
	if session.UpstreamUserID == nil || *session.UpstreamUserID != 77 || !session.HasRefreshToken || session.RefreshToken != "refresh-local" {
		t.Fatalf("patched local session = %+v", session)
	}
	if session.TokenExpiresAt == nil || *session.TokenExpiresAt != exp {
		t.Fatalf("patched local expiry = %+v", session)
	}
	_ = otherID
}

// TestRefreshSessionCAS 覆盖 §5.2 RefreshSessionCAS：旧 access+refresh 双 CAS、身份一致、
// 写新凭证/到期、清 recovery、重置失败计数、lastRefreshAt、AccessState=usable。
func TestRefreshSessionCAS(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	userID := int64(42)
	exp := *mgmtExp(2 * time.Hour)
	id, err := f.store.CreateSessionAccount(ctx, f.site.ID, "sess", "access-1", "refresh-1", &exp, &userID, f.now)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	attemptAt := FormatTime(f.now.Add(30 * time.Second))
	retryAt := time.Now().Add(time.Minute).UnixMilli()
	if err := f.store.SaveSessionLifecycle(ctx, id, "access-1", "refresh-1", domain.SessionLifecycle{
		RefreshRecoveryRequired: true, LastRefreshAttemptAt: attemptAt, LastRefreshError: "refresh_failed",
		RefreshFailCount: 3, RefreshRetryAt: &retryAt, AccessState: "usable",
	}); err != nil {
		t.Fatalf("mark recovery: %v", err)
	}

	newExp := *mgmtExp(3 * time.Hour)
	refreshAt := f.now.Add(2 * time.Minute)
	if err := f.store.RefreshSessionCAS(ctx, id, "access-1", "refresh-1", "access-2", "refresh-2", newExp, 42, refreshAt); err != nil {
		t.Fatalf("refresh CAS: %v", err)
	}
	if _, _, plain, _ := f.store.AccountConnection(ctx, id); plain != "access-2" {
		t.Fatalf("access after refresh = %q", plain)
	}
	session, err := f.store.AccountSession(ctx, id)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if !session.HasRefreshToken || session.RefreshToken != "refresh-2" || session.TokenExpiresAt == nil || *session.TokenExpiresAt != newExp {
		t.Fatalf("session after refresh = %+v", session)
	}
	if session.RefreshRecoveryRequired || session.RefreshFailCount != 0 || session.RefreshRetryAt != nil || session.LastRefreshError != "" {
		t.Fatalf("recovery/backoff not cleared: %+v", session)
	}
	if session.LastRefreshAt != FormatTime(refreshAt) || session.LastRefreshAttemptAt != attemptAt || session.AccessState != "usable" {
		t.Fatalf("lifecycle timestamps = %+v", session)
	}
	if session.Status != "ready" || session.UpstreamUserID == nil || *session.UpstreamUserID != 42 {
		t.Fatalf("status/identity after refresh = %+v", session)
	}

	// 旧 refresh 已被轮换：再用旧 refresh 必须 CAS 失败。
	if err := f.store.RefreshSessionCAS(ctx, id, "access-2", "refresh-1", "access-x", "refresh-x", newExp, 42, refreshAt); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("old refresh reuse err = %v, want ErrManagementChanged", err)
	}
	if err := f.store.RefreshSessionCAS(ctx, id, "access-1", "refresh-2", "access-x", "refresh-x", newExp, 42, refreshAt); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("old access err = %v, want ErrManagementChanged", err)
	}
	if err := f.store.RefreshSessionCAS(ctx, id, "access-2", "refresh-2", "access-x", "refresh-x", newExp, 43, refreshAt); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("user mismatch err = %v, want ErrManagementIdentity", err)
	}
	if err := f.store.RefreshSessionCAS(ctx, id, "access-2", "refresh-2", "access-x", "refresh-x", newExp, 0, refreshAt); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("zero user err = %v, want ErrManagementIdentity", err)
	}
	if _, _, plain, _ := f.store.AccountConnection(ctx, id); plain != "access-2" {
		t.Fatalf("failed CAS changed access to %q", plain)
	}

	// 到期 <=0 视为未知（清空），会话回到 refresh_due。
	if err := f.store.RefreshSessionCAS(ctx, id, "access-2", "refresh-2", "access-3", "refresh-3", 0, 42, refreshAt); err != nil {
		t.Fatalf("refresh with unknown expiry: %v", err)
	}
	session, _ = f.store.AccountSession(ctx, id)
	if session.TokenExpiresAt != nil || session.Status != "refresh_due" {
		t.Fatalf("unknown expiry session = %+v", session)
	}
	// 无会话绑定的账号不可续期。
	local := f.newAccount(t, "local", "access-local")
	if err := f.store.RefreshSessionCAS(ctx, local.ID, "access-local", "", "a", "r", newExp, 42, refreshAt); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("unbound session refresh err = %v, want ErrManagementIdentity", err)
	}
	if err := f.store.RefreshSessionCAS(ctx, 9999, "a", "r", "a2", "r2", newExp, 42, refreshAt); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing account refresh err = %v, want ErrNotFound", err)
	}
}

// TestSaveSessionLifecycle 覆盖 §5.2 SaveSessionLifecycle：只写 metadata、CAS、固定词表归一。
func TestSaveSessionLifecycle(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	userID := int64(42)
	exp := *mgmtExp(2 * time.Hour)
	id, err := f.store.CreateSessionAccount(ctx, f.site.ID, "sess", "access-1", "refresh-1", &exp, &userID, f.now)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	retryAt := time.Now().Add(5 * time.Minute).UnixMilli()
	at := FormatTime(f.now)
	state := domain.SessionLifecycle{
		RefreshRecoveryRequired: true, LastRefreshAt: at, LastRefreshAttemptAt: at,
		LastRefreshError: "refresh_failed", RefreshRetryAt: &retryAt, RefreshFailCount: 2, AccessState: "usable",
	}
	if err := f.store.SaveSessionLifecycle(ctx, id, "access-1", "refresh-1", state); err != nil {
		t.Fatalf("save lifecycle: %v", err)
	}
	session, _ := f.store.AccountSession(ctx, id)
	if !session.RefreshRecoveryRequired || session.RefreshFailCount != 2 || session.RefreshRetryAt == nil || *session.RefreshRetryAt != retryAt {
		t.Fatalf("persisted lifecycle = %+v", session)
	}
	if session.LastRefreshAt != at || session.LastRefreshAttemptAt != at || session.LastRefreshError != "refresh_failed" {
		t.Fatalf("persisted timestamps/error = %+v", session)
	}
	if session.Status != "reauth_required" {
		t.Fatalf("status = %q", session.Status)
	}

	// 允许词表：refresh_identity_changed / reauth_required。
	if err := f.store.SaveSessionLifecycle(ctx, id, "access-1", "refresh-1", domain.SessionLifecycle{
		LastRefreshError: "refresh_identity_changed", AccessState: "usable",
	}); err != nil {
		t.Fatalf("save identity changed: %v", err)
	}
	session, _ = f.store.AccountSession(ctx, id)
	if session.RefreshRecoveryRequired || session.LastRefreshError != "refresh_identity_changed" || session.Status != "ready" {
		t.Fatalf("cleared lifecycle = %+v", session)
	}

	// 非法错误码/状态归一为固定词表；失败计数不为负。
	if err := f.store.SaveSessionLifecycle(ctx, id, "access-1", "refresh-1", domain.SessionLifecycle{
		LastRefreshError: "upstream returned secret body", AccessState: "weird", RefreshFailCount: -5,
	}); err != nil {
		t.Fatalf("save normalized lifecycle: %v", err)
	}
	session, _ = f.store.AccountSession(ctx, id)
	if session.LastRefreshError != "refresh_failed" || session.AccessState != "unknown" || session.RefreshFailCount != 0 {
		t.Fatalf("normalized lifecycle = %+v", session)
	}

	// CAS：旧 access 不符或提供了不匹配的旧 refresh → ErrManagementChanged。
	if err := f.store.SaveSessionLifecycle(ctx, id, "wrong", "", domain.SessionLifecycle{AccessState: "usable"}); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("wrong access err = %v, want ErrManagementChanged", err)
	}
	if err := f.store.SaveSessionLifecycle(ctx, id, "access-1", "wrong-refresh", domain.SessionLifecycle{AccessState: "usable"}); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("wrong refresh err = %v, want ErrManagementChanged", err)
	}
	// 旧 refresh 为空：只比对 access。
	if err := f.store.SaveSessionLifecycle(ctx, id, "access-1", "", domain.SessionLifecycle{AccessState: "usable"}); err != nil {
		t.Fatalf("empty old refresh: %v", err)
	}
	session, _ = f.store.AccountSession(ctx, id)
	if session.AccessState != "usable" || session.LastRefreshError != "" {
		t.Fatalf("lifecycle after empty-refresh save = %+v", session)
	}
	// 账号不存在 → ErrNotFound。
	if err := f.store.SaveSessionLifecycle(ctx, 9999, "a", "", domain.SessionLifecycle{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing account err = %v, want ErrNotFound", err)
	}
	// 无会话行的账号：写 metadata 并建立会话行（不绑定身份/Refresh）。
	local := f.newAccount(t, "local", "access-local")
	if err := f.store.SaveSessionLifecycle(ctx, local.ID, "access-local", "", domain.SessionLifecycle{AccessState: "usable"}); err != nil {
		t.Fatalf("save lifecycle for local: %v", err)
	}
	session, _ = f.store.AccountSession(ctx, local.ID)
	if session.AccessState != "usable" || session.HasRefreshToken || session.UpstreamUserID != nil || session.Status != "unmanaged" {
		t.Fatalf("local lifecycle = %+v", session)
	}
}

// TestBindSessionIdentityAndIdentityBoundElsewhere 覆盖 §5.2 身份绑定与唯一性检查。
func TestBindSessionIdentityAndIdentityBoundElsewhere(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	accA := f.newAccount(t, "a", "access-a")
	if err := f.store.BindSessionIdentity(ctx, accA.ID, 42); err != nil {
		t.Fatalf("bind 42: %v", err)
	}
	session, _ := f.store.AccountSession(ctx, accA.ID)
	if session.UpstreamUserID == nil || *session.UpstreamUserID != 42 {
		t.Fatalf("bound session = %+v", session)
	}
	if err := f.store.BindSessionIdentity(ctx, accA.ID, 42); err != nil {
		t.Fatalf("idempotent bind: %v", err)
	}
	if err := f.store.BindSessionIdentity(ctx, accA.ID, 43); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("rebind different user err = %v, want ErrManagementIdentity", err)
	}
	if err := f.store.BindSessionIdentity(ctx, accA.ID, 0); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("zero user err = %v, want ErrManagementIdentity", err)
	}
	if err := f.store.BindSessionIdentity(ctx, 9999, 42); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing account err = %v, want ErrNotFound", err)
	}

	accB := f.newAccount(t, "b", "access-b")
	if err := f.store.BindSessionIdentity(ctx, accB.ID, 42); !errors.Is(err, ErrSessionAccountDuplicate) {
		t.Fatalf("duplicate session bind err = %v, want ErrSessionAccountDuplicate", err)
	}

	// 快照已绑定的身份同样阻止会话绑定（即使没有会话行）。
	accSnap := f.newAccount(t, "snap", "access-snap")
	if _, err := f.store.SaveManagementSnapshot(ctx, accSnap.ID, mgmtSnapshot(43), "access-snap", f.now); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	accC := f.newAccount(t, "c", "access-c")
	if err := f.store.BindSessionIdentity(ctx, accC.ID, 43); !errors.Is(err, ErrSessionAccountDuplicate) {
		t.Fatalf("snapshot duplicate bind err = %v, want ErrSessionAccountDuplicate", err)
	}

	// 快照绑定身份存在但会话行缺失时，补录/绑定仍以快照身份为准。
	snapOnly := f.newAccount(t, "snap-only", "access-snap-only")
	if _, err := f.store.SaveManagementSnapshot(ctx, snapOnly.ID, mgmtSnapshot(88), "access-snap-only", f.now); err != nil {
		t.Fatalf("snapshot only: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `DELETE FROM account_sessions WHERE account_id=?`, snapOnly.ID); err != nil {
		t.Fatalf("clear session row: %v", err)
	}
	snapRefresh := "refresh-snap"
	if err := f.store.PatchSession(ctx, snapOnly.ID, "access-snap-only", "", &snapRefresh, nil, false, 89, f.now); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("patch against snapshot identity err = %v, want ErrManagementIdentity", err)
	}
	if err := f.store.BindSessionIdentity(ctx, snapOnly.ID, 89); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("bind against snapshot identity err = %v, want ErrManagementIdentity", err)
	}
	if err := f.store.BindSessionIdentity(ctx, snapOnly.ID, 88); err != nil {
		t.Fatalf("bind matching snapshot identity: %v", err)
	}

	// IdentityBoundElsewhere：检查同站点其他账号的会话或快照绑定。
	if bound, err := f.store.IdentityBoundElsewhere(ctx, f.site.ID, 42, accA.ID); err != nil || bound {
		t.Fatalf("self excluded = %v, %v; want false", bound, err)
	}
	if bound, err := f.store.IdentityBoundElsewhere(ctx, f.site.ID, 42, 0); err != nil || !bound {
		t.Fatalf("session binding elsewhere = %v, %v; want true", bound, err)
	}
	if bound, err := f.store.IdentityBoundElsewhere(ctx, f.site.ID, 43, accC.ID); err != nil || !bound {
		t.Fatalf("snapshot binding elsewhere = %v, %v; want true", bound, err)
	}
	if bound, err := f.store.IdentityBoundElsewhere(ctx, f.site.ID, 99, 0); err != nil || bound {
		t.Fatalf("unbound user = %v, %v; want false", bound, err)
	}
	if bound, err := f.store.IdentityBoundElsewhere(ctx, f.site.ID, 0, 0); err != nil || bound {
		t.Fatalf("zero user = %v, %v; want false", bound, err)
	}
}
