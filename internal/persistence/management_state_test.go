package persistence

import (
	"errors"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func mgmtValidationCode(t *testing.T, err error) string {
	t.Helper()
	var ve *domain.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want *domain.ValidationError, got %T: %v", err, err)
	}
	return ve.Code
}

// TestManagementStateSettingsAndFailure 覆盖 §5.1 的读取/设置/失败记录语义：
// 行不存在给默认设置；非法设置 → invalid_sync_settings；失败码归一并保留旧快照。
func TestManagementStateSettingsAndFailure(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx

	if _, err := f.store.ManagementState(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("state missing account: %v", err)
	}
	if err := f.store.SetManagementSettings(ctx, 9999, domain.ManagementSettings{IntervalMinutes: 15}, f.now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("set settings missing account: %v", err)
	}
	if err := f.store.RecordManagementFailure(ctx, 9999, "sync_failed", f.now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("record failure missing account: %v", err)
	}

	acc := f.newAccount(t, "main", "access-1")
	state, err := f.store.ManagementState(ctx, acc.ID)
	if err != nil {
		t.Fatalf("default state: %v", err)
	}
	if state.Settings.IntervalMinutes != 15 || state.Snapshot != nil || state.LastAttemptAt != "" || state.LastError != "" {
		t.Fatalf("default state = %+v", state)
	}

	// 非法间隔 / 超长备注 → invalid_sync_settings。
	if err := f.store.SetManagementSettings(ctx, acc.ID, domain.ManagementSettings{IntervalMinutes: 1}, f.now); mgmtValidationCode(t, err) != domain.CodeInvalidSyncSettings {
		t.Fatalf("invalid interval code: %v", err)
	}
	if err := f.store.SetManagementSettings(ctx, acc.ID, domain.ManagementSettings{IntervalMinutes: 1441}, f.now); mgmtValidationCode(t, err) != domain.CodeInvalidSyncSettings {
		t.Fatalf("invalid interval code: %v", err)
	}
	if err := f.store.SetManagementSettings(ctx, acc.ID, domain.ManagementSettings{IntervalMinutes: 15, Notes: strings.Repeat("x", domain.ManagementMaxNotesBytes+1)}, f.now); mgmtValidationCode(t, err) != domain.CodeInvalidSyncSettings {
		t.Fatalf("oversized notes code: %v", err)
	}
	// 0 归一为默认 15 且可保存。
	if err := f.store.SetManagementSettings(ctx, acc.ID, domain.ManagementSettings{IntervalMinutes: 0, Notes: "备注"}, f.now); err != nil {
		t.Fatalf("set default interval: %v", err)
	}
	state, _ = f.store.ManagementState(ctx, acc.ID)
	if state.Settings.IntervalMinutes != 15 || state.Settings.Notes != "备注" {
		t.Fatalf("normalized settings = %+v", state.Settings)
	}
	if err := f.store.SetManagementSettings(ctx, acc.ID, domain.ManagementSettings{IntervalMinutes: 60, Notes: "每小时"}, f.now); err != nil {
		t.Fatalf("set 60: %v", err)
	}
	state, _ = f.store.ManagementState(ctx, acc.ID)
	if state.Settings.IntervalMinutes != 60 || state.Settings.Notes != "每小时" {
		t.Fatalf("saved settings = %+v", state.Settings)
	}

	// 失败记录：非法码归一 sync_failed；保留旧快照；后续成功清空 last_error。
	snap := mgmtSnapshot(42,
		domain.ManagementKey{ID: 101, Name: "k", GroupID: mgmtI64(1), Status: "active", Secret: "sk-1"},
	)
	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, snap, "access-1", f.now); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	failAt := f.now.Add(2 * time.Minute)
	if err := f.store.RecordManagementFailure(ctx, acc.ID, "some arbitrary upstream body", failAt); err != nil {
		t.Fatalf("record failure: %v", err)
	}
	state, _ = f.store.ManagementState(ctx, acc.ID)
	if state.LastError != "sync_failed" || state.LastAttemptAt != FormatTime(failAt) {
		t.Fatalf("normalized failure = %q/%q", state.LastError, state.LastAttemptAt)
	}
	if state.Snapshot == nil || state.Snapshot.KeyByUpstreamID(101) == nil {
		t.Fatalf("failure must keep previous snapshot: %+v", state.Snapshot)
	}
	if state.Settings.IntervalMinutes != 60 {
		t.Fatalf("failure must keep settings: %+v", state.Settings)
	}
	if err := f.store.RecordManagementFailure(ctx, acc.ID, "sync_timeout", failAt.Add(time.Minute)); err != nil {
		t.Fatalf("record timeout: %v", err)
	}
	state, _ = f.store.ManagementState(ctx, acc.ID)
	if state.LastError != "sync_timeout" {
		t.Fatalf("allowed failure code = %q", state.LastError)
	}
	// 成功同步清空 last_error、刷新 last_attempt_at。
	okAt := failAt.Add(2 * time.Minute)
	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, snap, "access-1", okAt); err != nil {
		t.Fatalf("resync: %v", err)
	}
	state, _ = f.store.ManagementState(ctx, acc.ID)
	if state.LastError != "" || state.LastAttemptAt != FormatTime(okAt) {
		t.Fatalf("after success = %q/%q", state.LastError, state.LastAttemptAt)
	}
	// 改设置不影响快照与最近尝试。
	if err := f.store.SetManagementSettings(ctx, acc.ID, domain.ManagementSettings{IntervalMinutes: 30}, okAt); err != nil {
		t.Fatalf("set 30: %v", err)
	}
	state, _ = f.store.ManagementState(ctx, acc.ID)
	if state.Snapshot == nil || state.LastAttemptAt != FormatTime(okAt) || state.Settings.IntervalMinutes != 30 {
		t.Fatalf("settings change clobbered snapshot/attempt: %+v", state)
	}
}

// TestManagementDueHonorsIntervalJitterAndScope 覆盖 FR-UP-014 的到期条件：
// 只选 sub2api 且启用站点/账号且有管理凭证；间隔 + SyncJitter(accountID)。
func TestManagementDueHonorsIntervalJitterAndScope(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	due := f.newAccount(t, "due", "access-due")

	// 其他不满足条件的账号不得进入到期集合。
	noCred := f.newAccount(t, "no-cred", "")
	disabledAcc := f.newAccount(t, "disabled", "access-disabled")
	if err := f.store.SetAccountEnabled(ctx, disabledAcc.ID, false); err != nil {
		t.Fatalf("disable account: %v", err)
	}
	otherSite, err := f.store.CreateSite(ctx, domain.Site{
		Name: "newapi-site", Platform: domain.PlatformNewAPI, BaseURL: "https://newapi.example.com", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create new-api site: %v", err)
	}
	cipher, _ := f.vault.Encrypt("access-newapi")
	if _, err := f.store.CreateAccount(ctx, domain.Account{SiteID: otherSite.ID, Name: "newapi", Credential: cipher, Enabled: true}); err != nil {
		t.Fatalf("create new-api account: %v", err)
	}
	disabledSite, err := f.store.CreateSite(ctx, domain.Site{
		Name: "disabled-site", Platform: domain.PlatformSub2API, BaseURL: "https://off.example.com", Enabled: false,
	})
	if err != nil {
		t.Fatalf("create disabled site: %v", err)
	}
	cipher2, _ := f.vault.Encrypt("access-off")
	if _, err := f.store.CreateAccount(ctx, domain.Account{SiteID: disabledSite.ID, Name: "off", Credential: cipher2, Enabled: true}); err != nil {
		t.Fatalf("create disabled-site account: %v", err)
	}

	ids, err := f.store.ManagementDue(ctx, f.now)
	if err != nil {
		t.Fatalf("management due: %v", err)
	}
	if len(ids) != 1 || ids[0] != due.ID {
		t.Fatalf("due = %v, want only %d (noCred=%d disabled=%d)", ids, due.ID, noCred.ID, disabledAcc.ID)
	}

	// 间隔 30 分钟 + jitter；last_attempt_at = now 之后未到点不选，到点才选。
	if err := f.store.SetManagementSettings(ctx, due.ID, domain.ManagementSettings{IntervalMinutes: 30}, f.now); err != nil {
		t.Fatalf("set interval: %v", err)
	}
	if _, err := f.store.SaveManagementSnapshot(ctx, due.ID, mgmtSnapshot(42), "access-due", f.now); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	dueAt := f.now.Add(30*time.Minute + domain.SyncJitter(due.ID))
	if ids, err := f.store.ManagementDue(ctx, dueAt.Add(-time.Second)); err != nil || len(ids) != 0 {
		t.Fatalf("due before dueAt = %v, %v; want none", ids, err)
	}
	if ids, err := f.store.ManagementDue(ctx, dueAt); err != nil || len(ids) != 1 || ids[0] != due.ID {
		t.Fatalf("due at dueAt = %v, %v; want [%d]", ids, err, due.ID)
	}
	// 失败尝试同样刷新 last_attempt_at（按所设间隔重试）。
	if err := f.store.RecordManagementFailure(ctx, due.ID, "sync_failed", dueAt); err != nil {
		t.Fatalf("record failure: %v", err)
	}
	if ids, err := f.store.ManagementDue(ctx, dueAt.Add(30*time.Minute+domain.SyncJitter(due.ID)-time.Second)); err != nil || len(ids) != 0 {
		t.Fatalf("due after failure before next = %v, %v", ids, err)
	}
}

// TestAccountConnectionDecryptsAndReportsState 覆盖 §5.1 AccountConnection：
// 站点选项随连接返回（写回上游复用代理/请求头），账号带管理代次/是否已配置凭证。
func TestAccountConnectionDecryptsAndReportsState(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	site, err := f.store.CreateSite(ctx, domain.Site{
		Name: "options-site", Platform: domain.PlatformSub2API, BaseURL: "https://opts.example.com", Enabled: true,
		Options: domain.SiteOptions{CustomHeaders: map[string]string{"X-Test": "1"}, GlobalWeight: 3},
	})
	if err != nil {
		t.Fatalf("create options site: %v", err)
	}
	cipher, _ := f.vault.Encrypt("access-opts")
	acc, err := f.store.CreateAccount(ctx, domain.Account{SiteID: site.ID, Name: "opts", Credential: cipher, Enabled: true})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	gotSite, gotAcc, plain, err := f.store.AccountConnection(ctx, acc.ID)
	if err != nil {
		t.Fatalf("account connection: %v", err)
	}
	if gotSite.Options.CustomHeaders["X-Test"] != "1" || gotSite.Options.GlobalWeight != 3 {
		t.Fatalf("site options not loaded: %+v", gotSite.Options)
	}
	if plain != "access-opts" || !gotAcc.HasManagementCredential || gotAcc.ManagementEpoch != 0 || gotAcc.Credential != cipher {
		t.Fatalf("account connection = %+v, plain=%q", gotAcc, plain)
	}

	// 未配置管理凭证：明文为空、HasManagementCredential=false。
	empty, err := f.store.CreateAccount(ctx, domain.Account{SiteID: site.ID, Name: "empty", Credential: "", Enabled: true})
	if err != nil {
		t.Fatalf("create empty account: %v", err)
	}
	_, gotEmpty, plain, err := f.store.AccountConnection(ctx, empty.ID)
	if err != nil || plain != "" || gotEmpty.HasManagementCredential {
		t.Fatalf("empty account connection = %+v, plain=%q, err=%v", gotEmpty, plain, err)
	}
	if _, _, _, err := f.store.AccountConnection(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing account connection err = %v", err)
	}
}

// TestUpdateAccountDetailsRenamesOnly 覆盖 UpdateAccountDetails：改名、空名保持、重名冲突、缺失。
func TestUpdateAccountDetailsRenamesOnly(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	acc1 := f.newAccount(t, "first", "access-1")
	acc2 := f.newAccount(t, "second", "access-2")

	if err := f.store.UpdateAccountDetails(ctx, acc1.ID, "renamed"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	got, err := f.store.GetAccount(ctx, acc1.ID)
	if err != nil || got.Name != "renamed" || !got.HasManagementCredential || got.ManagementEpoch != 0 {
		t.Fatalf("renamed account = %+v, %v", got, err)
	}
	_, _, access, err := f.store.AccountConnection(ctx, acc1.ID)
	if err != nil || access != "access-1" {
		t.Fatalf("rename must not touch credential: %q, %v", access, err)
	}
	if err := f.store.UpdateAccountDetails(ctx, acc1.ID, ""); err != nil {
		t.Fatalf("empty name should keep current: %v", err)
	}
	got, _ = f.store.GetAccount(ctx, acc1.ID)
	if got.Name != "renamed" {
		t.Fatalf("empty rename changed name to %q", got.Name)
	}
	if err := f.store.UpdateAccountDetails(ctx, acc1.ID, "second"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate rename err = %v, want ErrDuplicate", err)
	}
	if err := f.store.UpdateAccountDetails(ctx, 9999, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing rename err = %v, want ErrNotFound", err)
	}
	_ = acc2
}
