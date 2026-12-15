package persistence

import (
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// TestRotateAccountCredentialRenewal 覆盖 §5.3 同用户续期：CAS、三态 RefreshToken、
// 换 Access 清旧 Refresh、到期更新/清空、名称、会话身份；不清快照/Key 编号/计费/代次。
func TestRotateAccountCredentialRenewal(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	acc := f.newAccount(t, "main", "access-v1")
	tok := f.newToken(t, acc.ID, "Key1", "sk-one", 0)
	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, mgmtSnapshot(42,
		domain.ManagementKey{ID: 101, Name: "Key1", GroupID: mgmtI64(1), Status: "active", Secret: "sk-one"},
	), "access-v1", f.now); err != nil {
		t.Fatalf("initial snapshot: %v", err)
	}
	snapBefore, err := f.store.ManagementState(ctx, acc.ID)
	if err != nil {
		t.Fatalf("state before: %v", err)
	}
	settingsBefore := f.settings(t, tok.ID)

	exp := *mgmtExp(2 * time.Hour)
	outcome, err := f.store.RotateAccountCredential(ctx, acc.ID, CredentialRotation{
		Access: "access-v2", Refresh: "refresh-v2", ExpiresAt: &exp, UserID: 42, OldAccess: "access-v1",
	}, f.now)
	if err != nil {
		t.Fatalf("renew with refresh: %v", err)
	}
	if outcome.RefreshToken != "stored" || outcome.Epoch != 0 || !outcome.HasKeys {
		t.Fatalf("renew outcome = %+v", outcome)
	}
	if _, _, plain, err := f.store.AccountConnection(ctx, acc.ID); err != nil || plain != "access-v2" {
		t.Fatalf("access after renew = %q, %v", plain, err)
	}
	session, err := f.store.AccountSession(ctx, acc.ID)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if !session.HasRefreshToken || session.RefreshToken != "refresh-v2" || session.UpstreamUserID == nil || *session.UpstreamUserID != 42 {
		t.Fatalf("session after renew = %+v", session)
	}
	if session.TokenExpiresAt == nil || *session.TokenExpiresAt != exp || session.AccessState != "usable" || session.RefreshRecoveryRequired {
		t.Fatalf("session expiry/lifecycle = %+v", session)
	}
	if session.Status != "ready" {
		t.Fatalf("session status = %q (%s)", session.Status, session.StatusMessage)
	}
	if got, _ := f.store.GetAccount(ctx, acc.ID); got.Name != "main" || got.ManagementEpoch != 0 || !got.HasManagementCredential {
		t.Fatalf("account after renew = %+v", got)
	}
	// 续期不改变快照、Key 上游编号、计费设置与代次。
	stateAfter, err := f.store.ManagementState(ctx, acc.ID)
	if err != nil {
		t.Fatalf("state after: %v", err)
	}
	if stateAfter.Snapshot == nil || stateAfter.Snapshot.SyncedAt != snapBefore.Snapshot.SyncedAt {
		t.Fatalf("snapshot changed by renewal: %+v", stateAfter.Snapshot)
	}
	gotTok, _ := f.store.GetToken(ctx, tok.ID)
	if gotTok.UpstreamID != 101 {
		t.Fatalf("token upstream_id changed by renewal: %d", gotTok.UpstreamID)
	}
	if got := f.settings(t, tok.ID); got.BillingSource != settingsBefore.BillingSource ||
		got.BillingValidUntil == nil || !got.BillingValidUntil.Equal(*settingsBefore.BillingValidUntil) {
		t.Fatalf("settings changed by renewal: %+v vs %+v", got, settingsBefore)
	}

	// 换 Access 且不提供 Refresh → 旧 Refresh 清除、旧到期清空。
	outcome, err = f.store.RotateAccountCredential(ctx, acc.ID, CredentialRotation{
		Access: "access-v3", UserID: 42, OldAccess: "access-v2",
	}, f.now.Add(time.Minute))
	if err != nil {
		t.Fatalf("renew access only: %v", err)
	}
	if outcome.RefreshToken != "cleared" || outcome.Epoch != 0 || !outcome.HasKeys {
		t.Fatalf("access-only outcome = %+v", outcome)
	}
	session, _ = f.store.AccountSession(ctx, acc.ID)
	if session.HasRefreshToken || session.RefreshToken != "" || session.TokenExpiresAt != nil {
		t.Fatalf("refresh/expiry must be cleared on access replacement: %+v", session)
	}
	if session.Status != "unmanaged" {
		t.Fatalf("status after clearing refresh = %q", session.Status)
	}

	// 仅改名：RefreshToken=unchanged，凭据不变。
	outcome, err = f.store.RotateAccountCredential(ctx, acc.ID, CredentialRotation{
		Name: "renamed", UserID: 42, OldAccess: "access-v3",
	}, f.now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("rename only: %v", err)
	}
	if outcome.RefreshToken != "unchanged" {
		t.Fatalf("rename-only outcome = %+v", outcome)
	}
	gotAcc, _ := f.store.GetAccount(ctx, acc.ID)
	if gotAcc.Name != "renamed" {
		t.Fatalf("name = %q", gotAcc.Name)
	}
	if _, _, plain, _ := f.store.AccountConnection(ctx, acc.ID); plain != "access-v3" {
		t.Fatalf("rename-only changed access to %q", plain)
	}

	// 仅补 Refresh（Access 为空）：access 不变，RefreshToken=stored。
	outcome, err = f.store.RotateAccountCredential(ctx, acc.ID, CredentialRotation{
		Refresh: "refresh-v4", UserID: 42, OldAccess: "access-v3",
	}, f.now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("refresh only: %v", err)
	}
	if outcome.RefreshToken != "stored" {
		t.Fatalf("refresh-only outcome = %+v", outcome)
	}
	if _, _, plain, _ := f.store.AccountConnection(ctx, acc.ID); plain != "access-v3" {
		t.Fatalf("refresh-only changed access to %q", plain)
	}
	session, _ = f.store.AccountSession(ctx, acc.ID)
	if !session.HasRefreshToken || session.RefreshToken != "refresh-v4" {
		t.Fatalf("refresh-only session = %+v", session)
	}

	// 相同的 Access 再次提交且未给 Refresh：不视为"换 Access"，三态 unchanged 且保留 Refresh。
	outcome, err = f.store.RotateAccountCredential(ctx, acc.ID, CredentialRotation{
		Access: "access-v3", UserID: 42, OldAccess: "access-v3",
	}, f.now.Add(4*time.Minute))
	if err != nil {
		t.Fatalf("same access: %v", err)
	}
	if outcome.RefreshToken != "unchanged" {
		t.Fatalf("same-access outcome = %+v", outcome)
	}
	session, _ = f.store.AccountSession(ctx, acc.ID)
	if session.RefreshToken != "refresh-v4" {
		t.Fatalf("same-access must keep refresh: %+v", session)
	}
}

// TestRotateAccountCredentialIdentityGuards 覆盖 §5.3 的 CAS/身份/重复绑定拒绝路径。
func TestRotateAccountCredentialIdentityGuards(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx

	// 会话绑定的身份：CAS 错误 / 不同上游用户。
	acc := f.newAccount(t, "main", "access-1")
	if err := f.store.BindSessionIdentity(ctx, acc.ID, 42); err != nil {
		t.Fatalf("bind 42: %v", err)
	}
	if _, err := f.store.RotateAccountCredential(ctx, acc.ID, CredentialRotation{
		Access: "new", UserID: 42, OldAccess: "wrong",
	}, f.now); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("wrong old access: err = %v, want ErrManagementChanged", err)
	}
	if _, err := f.store.RotateAccountCredential(ctx, acc.ID, CredentialRotation{
		Access: "new", UserID: 43, OldAccess: "access-1",
	}, f.now); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("different user: err = %v, want ErrManagementIdentity", err)
	}
	if _, _, plain, _ := f.store.AccountConnection(ctx, acc.ID); plain != "access-1" {
		t.Fatalf("failed rotation changed access to %q", plain)
	}

	// 快照绑定的身份不同 → ErrManagementIdentity。
	snapAcc := f.newAccount(t, "snap", "access-snap")
	if _, err := f.store.SaveManagementSnapshot(ctx, snapAcc.ID, mgmtSnapshot(77), "access-snap", f.now); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if _, err := f.store.RotateAccountCredential(ctx, snapAcc.ID, CredentialRotation{
		Access: "new", UserID: 43, OldAccess: "access-snap",
	}, f.now); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("snapshot identity mismatch: err = %v, want ErrManagementIdentity", err)
	}

	// 同站点他账号已绑定目标上游用户 → ErrSessionAccountDuplicate。
	boundOther := f.newAccount(t, "bound-other", "access-other")
	if err := f.store.BindSessionIdentity(ctx, boundOther.ID, 55); err != nil {
		t.Fatalf("bind 55: %v", err)
	}
	fresh := f.newAccount(t, "fresh", "access-fresh")
	if _, err := f.store.RotateAccountCredential(ctx, fresh.ID, CredentialRotation{
		Access: "new", UserID: 55, OldAccess: "access-fresh",
	}, f.now); !errors.Is(err, ErrSessionAccountDuplicate) {
		t.Fatalf("duplicate binding: err = %v, want ErrSessionAccountDuplicate", err)
	}
	if _, err := f.store.RotateAccountCredential(ctx, 9999, CredentialRotation{
		Access: "new", UserID: 42, OldAccess: "x",
	}, f.now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing account: err = %v, want ErrNotFound", err)
	}
}

// TestRotateAccountCredentialUnverifiedReplacement 覆盖 §5.3 UserID==0 分支：
// 无法验证的新凭证：无 Key 时允许换绑，代次 +1、清快照/Refresh/会话身份；已匹配账单由
// billing_epoch_test.go 覆盖。
func TestRotateAccountCredentialUnverifiedReplacement(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	exp := f.now.Add(time.Hour).UnixMilli()
	accID, err := f.store.CreateSessionAccount(ctx, f.site.ID, "sess", "old-access", "old-refresh", &exp, mgmtI64(42), f.now)
	if err != nil {
		t.Fatalf("create session account: %v", err)
	}
	// 带 Refresh 的无法验证凭证 → ErrCredentialSetUnverified，状态不变。
	if _, err := f.store.RotateAccountCredential(ctx, accID, CredentialRotation{
		Access: "new-access", Refresh: "new-refresh", UserID: 0, OldAccess: "old-access",
	}, f.now); !errors.Is(err, ErrCredentialSetUnverified) {
		t.Fatalf("unverified refresh: err = %v, want ErrCredentialSetUnverified", err)
	}
	gotAcc, _ := f.store.GetAccount(ctx, accID)
	if gotAcc.ManagementEpoch != 0 {
		t.Fatalf("failed unverified rotation bumped epoch: %d", gotAcc.ManagementEpoch)
	}
	session, _ := f.store.AccountSession(ctx, accID)
	if !session.HasRefreshToken || session.RefreshToken != "old-refresh" || session.UpstreamUserID == nil || *session.UpstreamUserID != 42 {
		t.Fatalf("failed unverified rotation changed session: %+v", session)
	}

	newExp := f.now.Add(3 * time.Hour).UnixMilli()
	outcome, err := f.store.RotateAccountCredential(ctx, accID, CredentialRotation{
		Access: "new-access", Name: "renamed", ExpiresAt: &newExp, UserID: 0, OldAccess: "old-access",
	}, f.now)
	if err != nil {
		t.Fatalf("unverified replacement: %v", err)
	}
	if outcome.RefreshToken != "cleared" || outcome.Epoch != 1 || outcome.HasKeys {
		t.Fatalf("replacement outcome = %+v", outcome)
	}
	gotAcc, _ = f.store.GetAccount(ctx, accID)
	if gotAcc.ManagementEpoch != 1 || gotAcc.Name != "renamed" || !gotAcc.HasManagementCredential {
		t.Fatalf("account after replacement = %+v", gotAcc)
	}
	if _, _, plain, _ := f.store.AccountConnection(ctx, accID); plain != "new-access" {
		t.Fatalf("access after replacement = %q", plain)
	}
	session, _ = f.store.AccountSession(ctx, accID)
	if session.HasRefreshToken || session.RefreshToken != "" || session.UpstreamUserID != nil {
		t.Fatalf("refresh/identity must be cleared: %+v", session)
	}
	if session.TokenExpiresAt == nil || *session.TokenExpiresAt != newExp || session.ManagementEpoch != 1 {
		t.Fatalf("session expiry/epoch = %+v", session)
	}
	if session.AccessState != "unknown" || session.Status != "unmanaged" || session.RefreshRecoveryRequired {
		t.Fatalf("session lifecycle after replacement = %+v", session)
	}
	state, err := f.store.ManagementState(ctx, accID)
	if err != nil {
		t.Fatalf("state after replacement: %v", err)
	}
	if state.Snapshot != nil || state.LastError != "" || state.LastAttemptAt != "" {
		t.Fatalf("snapshot/last attempt must be cleared: %+v", state)
	}
	// 新代次账号应被立即视为到期可同步（last_attempt_at 已清空）。
	if ids, err := f.store.ManagementDue(ctx, f.now); err != nil || !containsInt64(ids, accID) {
		t.Fatalf("unverified replacement should make account due: %v, %v", ids, err)
	}
}

// TestRotateAccountCredentialUnverifiedGuards 覆盖 UserID==0 且账号已有 Key → ErrAccountHasKeys。
func TestRotateAccountCredentialUnverifiedGuards(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	acc := f.newAccount(t, "keyed", "access-k")
	f.newToken(t, acc.ID, "Key1", "sk-k", 0)

	if _, err := f.store.RotateAccountCredential(ctx, acc.ID, CredentialRotation{
		Access: "new", UserID: 0, OldAccess: "access-k",
	}, f.now); !errors.Is(err, ErrAccountHasKeys) {
		t.Fatalf("unverified replacement with keys: err = %v, want ErrAccountHasKeys", err)
	}
	// 同时带 Refresh 仍先拒绝 account_has_keys。
	if _, err := f.store.RotateAccountCredential(ctx, acc.ID, CredentialRotation{
		Access: "new", Refresh: "r", UserID: 0, OldAccess: "access-k",
	}, f.now); !errors.Is(err, ErrAccountHasKeys) {
		t.Fatalf("unverified replacement with keys+refresh: err = %v, want ErrAccountHasKeys", err)
	}
	gotAcc, _ := f.store.GetAccount(ctx, acc.ID)
	if gotAcc.ManagementEpoch != 0 || gotAcc.Name != "keyed" {
		t.Fatalf("rejected replacement changed account: %+v", gotAcc)
	}
	if _, _, plain, _ := f.store.AccountConnection(ctx, acc.ID); plain != "access-k" {
		t.Fatalf("rejected replacement changed access to %q", plain)
	}
	// 空 Key 账号但仍带 Refresh → ErrCredentialSetUnverified。
	empty := f.newAccount(t, "empty", "access-e")
	if _, err := f.store.RotateAccountCredential(ctx, empty.ID, CredentialRotation{
		Access: "new", Refresh: "r", UserID: 0, OldAccess: "access-e",
	}, f.now); !errors.Is(err, ErrCredentialSetUnverified) {
		t.Fatalf("unverified refresh on empty account: err = %v", err)
	}
}
