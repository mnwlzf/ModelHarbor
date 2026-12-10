package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
	_ "modernc.org/sqlite"
)

func TestDeleteEmptyAccountProtectsKeysAndCascadesOwnedState(t *testing.T) {
	s, keyed, credential, token := managementStore(t)
	ctx := context.Background()
	err := s.SetManagementSettings(ctx, keyed, domain.ManagementSettings{IntervalMinutes: 30, Notes: "keep"})
	require.NoError(t, err)
	routeID, err := s.CreateRoute(ctx, domain.Route{Name: "keep-route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "model"}}})
	require.NoError(t, err)
	err = s.DeleteEmptyAccount(ctx, keyed)
	require.True(t, errors.Is(err, ErrAccountHasKeys), "keyed account deletion: %v", err)
	_, _, current, err := s.AccountConnection(ctx, keyed)
	if err != nil || current != credential {
		t.Fatal("refused delete changed credential", err)
	}
	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 1 || routes[0].ID != routeID {
		t.Fatal("refused delete changed route", err)
	}
	uid := int64(99)
	empty, err := s.CreateSessionAccount(ctx, 1, "empty", "empty-access", "empty-refresh", nil, &uid)
	require.NoError(t, err)
	err = s.SaveManagementSnapshot(ctx, empty, domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: uid}, Keys: []domain.ManagementKey{}, Groups: []domain.ManagementGroup{}}, "empty-access")
	require.NoError(t, err)
	err = s.SetBillingPageSize(ctx, empty, 50)
	require.NoError(t, err)
	err = s.DeleteEmptyAccount(ctx, empty)
	require.NoError(t, err)
	for _, table := range []string{"accounts", "account_sessions", "account_management", "billing_options"} {
		column := "account_id"
		if table == "accounts" {
			column = "id"
		}
		var count int
		if err = s.DB.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE "+column+"=?", empty).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s orphan count=%d err=%v", table, count, err)
		}
	}
	accounts, err := s.Accounts(ctx, 1)
	if err != nil || len(accounts) != 1 || accounts[0].ID != keyed {
		t.Fatal("other account affected", accounts, err)
	}
	err = s.DeleteEmptyAccount(ctx, empty)
	require.True(t, errors.Is(err, sql.ErrNoRows), "missing account: %v", err)
}

func TestManagementMigrationFromV4(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v4.db")
	v, _ := secure.New(make([]byte, 32))
	s, err := Open(path, v)
	require.NoError(t, err)
	_, err = s.CreateSite(context.Background(), domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	a, err := s.CreateAccount(context.Background(), domain.Account{SiteID: 1, Name: "a", Enabled: true}, "management")
	require.NoError(t, err)
	_, err = s.CreateAccountToken(context.Background(), a, "existing", "existing-key", true)
	require.NoError(t, err)
	s.DB.Close()
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	_, err = db.Exec("DROP TABLE account_sessions; DROP TABLE account_management")
	require.NoError(t, err)
	_, err = db.Exec("ALTER TABLE sites DROP COLUMN options")
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA user_version=4")
	require.NoError(t, err)
	db.Close()
	reopened, err := Open(path, v)
	require.NoError(t, err)
	defer reopened.DB.Close()
	var version int
	if err = reopened.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 16 {
		t.Fatalf("version=%d err=%v", version, err)
	}
	state, err := reopened.ManagementState(context.Background(), a)
	if err != nil || state.Settings.IntervalMinutes != domain.DefaultManagementIntervalMinutes || state.Snapshot != nil {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

// 自动同步从「可选」变成「始终开启」后，旧数据里 autoSync=false 的账号必须被拉回默认
// 间隔，否则它们会一直停在旧快照上；迁移只做一次，不能覆盖操作员后来改过的间隔。
func TestMigrateManagementIntervalUnifiesExistingAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-management.db")
	v, _ := secure.New(make([]byte, 32))
	ctx := context.Background()
	s, err := Open(path, v)
	require.NoError(t, err)
	_, err = s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: 1, Name: "a", Enabled: true}, "management")
	require.NoError(t, err)
	// 旧数据：关掉自动同步、间隔 120 分钟、带备注。
	_, err = s.DB.ExecContext(ctx, `INSERT INTO account_management(account_id,settings) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET settings=excluded.settings`, account, `{"autoSync":false,"intervalMinutes":120,"notes":"keep me"}`)
	require.NoError(t, err)
	s.DB.Close()

	reopened, err := Open(path, v)
	require.NoError(t, err)
	state, err := reopened.ManagementState(ctx, account)
	require.NoError(t, err)
	require.Equal(t, domain.DefaultManagementIntervalMinutes, state.Settings.IntervalMinutes)
	require.Equal(t, "keep me", state.Settings.Notes, "迁移不得丢掉备注")
	var raw string
	require.NoError(t, reopened.DB.QueryRow(`SELECT settings FROM account_management WHERE account_id=?`, account).Scan(&raw))
	require.NotContains(t, raw, "autoSync", "废弃字段必须清掉")

	// 操作员之后改成 90 分钟；再次打开数据库不能被迁移覆盖回 15。
	require.NoError(t, reopened.SetManagementSettings(ctx, account, domain.ManagementSettings{IntervalMinutes: 90}))
	reopened.DB.Close()
	again, err := Open(path, v)
	require.NoError(t, err)
	defer again.DB.Close()
	state, err = again.ManagementState(ctx, account)
	require.NoError(t, err)
	require.Equal(t, 90, state.Settings.IntervalMinutes, "迁移必须只做一次，不能每次打开都覆盖")
}

func managementStore(t *testing.T) (*Store, int64, string, int64) {
	t.Helper()
	v, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "management.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { s.DB.Close() })
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret-1")
	require.NoError(t, err)
	existing, err := s.CreateAccountToken(ctx, account, "manually named", "already-here", true)
	require.NoError(t, err)
	return s, account, "management-secret-1", existing
}

func TestManagementSnapshotImportsSecretsSafelyAndPreservesLocalKeys(t *testing.T) {
	s, id, management, existing := managementStore(t)
	ctx := context.Background()
	err := s.ToggleAccountToken(ctx, existing, false)
	require.NoError(t, err)
	originalModels, err := s.RefreshTokenModels(ctx, existing, []string{"keep-model"}, true)
	if err != nil || len(originalModels) != 1 {
		t.Fatal(originalModels, err)
	}
	originalModels, err = s.RefreshTokenModels(ctx, existing, []string{"keep-model"})
	require.NoError(t, err)
	// Keep an operator's model disable policy and token label even when the remote
	// snapshot reports an active key that resembles an existing local credential.
	err = s.SetTokenModelsEnabled(ctx, existing, []string{"keep-model"}, false)
	require.NoError(t, err)
	secretOld := "already-here"
	secretNew := "remote-secret-key"
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77, Username: "admin"}, Groups: []domain.ManagementGroup{{ID: 4, Name: "premium", Rate: ptrFloat(1.5)}}, Keys: []domain.ManagementKey{{ID: 1, Name: "remote-renamed", Secret: secretOld, Status: "active"}, {ID: 2, Name: "remote new", Secret: secretNew, Status: "active"}}, Source: "sub2api"}
	err = s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	state, err := s.ManagementState(ctx, id)
	require.NoError(t, err)
	if state.Snapshot == nil || state.Snapshot.Profile.ID != 77 || len(state.Snapshot.Keys) != 2 || state.Snapshot.Keys[0].LocalTokenID != existing || state.Snapshot.Keys[1].LocalTokenID == 0 {
		t.Fatalf("snapshot=%+v", state.Snapshot)
	}
	require.EqualValues(t, "remote-renamed", state.Snapshot.Keys[0].Name, state.Snapshot.Keys[0])
	stored, _ := json.Marshal(state.Snapshot)
	if strings.Contains(string(stored), secretOld) || strings.Contains(string(stored), secretNew) {
		t.Fatal("secret leaked into snapshot", string(stored))
	}
	tokens, err := s.AccountTokens(ctx, id)
	if err != nil || len(tokens) != 2 {
		t.Fatalf("tokens=%+v err=%v", tokens, err)
	}
	oldToken := tokens[0]
	if oldToken.ID != existing || oldToken.Name != "manually named" || oldToken.Enabled {
		t.Fatalf("operator key changed: %+v", oldToken)
	}
	var cipher string
	err = s.DB.QueryRow(`SELECT credential FROM account_tokens WHERE id=?`, state.Snapshot.Keys[1].LocalTokenID).Scan(&cipher)
	require.NoError(t, err)
	if cipher == secretNew || cipher == "" {
		t.Fatal("secret not encrypted")
	}
	plain, err := s.Vault.Open(cipher, tokenContext(state.Snapshot.Keys[1].LocalTokenID))
	if err != nil || plain != secretNew {
		t.Fatalf("decrypt=%q err=%v", plain, err)
	}
	var enabled bool
	if err = s.DB.QueryRow(`SELECT enabled FROM account_tokens WHERE id=?`, state.Snapshot.Keys[1].LocalTokenID).Scan(&enabled); err != nil || !enabled {
		t.Fatalf("new key should be enabled: %v %v", enabled, err)
	}
	var enabledModel bool
	if err = s.DB.QueryRow(`SELECT enabled FROM token_models WHERE token_id=? AND name='keep-model'`, existing).Scan(&enabledModel); err != nil || enabledModel {
		t.Fatalf("local model strategy overwritten: %v %v", enabledModel, err)
	}
	// Same snapshot on the next sync must not create another Key.
	err = s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	tokens, err = s.AccountTokens(ctx, id)
	if err != nil || len(tokens) != 2 {
		t.Fatalf("duplicate imported key: %+v %v", tokens, err)
	}
	// Re-synchronizing must not re-enable an operator-disabled key.
	err = s.ToggleAccountToken(ctx, state.Snapshot.Keys[1].LocalTokenID, false)
	require.NoError(t, err)
	err = s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	if err = s.DB.QueryRow(`SELECT enabled FROM account_tokens WHERE id=?`, state.Snapshot.Keys[1].LocalTokenID).Scan(&enabled); err != nil || enabled {
		t.Fatalf("resync overrode disabled state: %v %v", enabled, err)
	}
}

func tokenContext(id int64) string { return "token:" + strconv.FormatInt(id, 10) }

func TestManagementFailuresAndIdentityPreserveSnapshot(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77, Username: "admin"}, Keys: []domain.ManagementKey{{ID: 1, Name: "remote", Secret: "key-secret"}}}
	err := s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	before, err := s.ManagementState(ctx, id)
	require.NoError(t, err)
	err = s.RecordManagementFailure(ctx, id, "https://upstream/?token=secret key-secret")
	require.NoError(t, err)
	after, err := s.ManagementState(ctx, id)
	require.NoError(t, err)
	if after.Snapshot == nil || after.Snapshot.Profile.ID != 77 || after.LastError != "sync_failed" {
		t.Fatalf("failed attempt damaged snapshot or was not redacted: %+v", after)
	}
	if after.LastAttemptAt == "" || after.LastAttemptAt < before.LastAttemptAt {
		t.Fatalf("attempt timestamp not recorded: %q", after.LastAttemptAt)
	}
	changed := snap
	changed.Profile.ID = 88
	changed.Keys = append(changed.Keys, domain.ManagementKey{ID: 2, Name: "bad", Secret: "must-not-import"})
	err = s.SaveManagementSnapshot(ctx, id, changed, management)
	require.True(t, errors.Is(err, ErrManagementIdentity), "identity change accepted: %v", err)
	after, err = s.ManagementState(ctx, id)
	if err != nil || after.Snapshot.Profile.ID != 77 {
		t.Fatalf("identity rejection damaged snapshot: %+v %v", after, err)
	}
	var count int
	if err = s.DB.QueryRow(`SELECT COUNT(*) FROM account_tokens WHERE account_id=?`, id).Scan(&count); err != nil || count != 2 {
		t.Fatalf("bad key imported: %d %v", count, err)
	}
}

func TestUnprovenCredentialChangeCannotInheritKeys(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	rotated := "management-secret-2"
	// managementStore's account already owns a key, so the keys (and their
	// upstream ids, bills and cooldowns) belong to the bound identity. A
	// credential whose identity is not proven may not adopt them.
	err := s.UpdateAccountDetails(ctx, id, "renamed", &rotated)
	require.True(t, errors.Is(err, ErrAccountHasKeys), "unproven credential replaced an account with keys: %v", err)
	_, account, current, err := s.AccountConnection(ctx, id)
	if err != nil || current != management || account.Name != "account" {
		t.Fatalf("rejected update mutated the account: %+v %q %v", account, current, err)
	}
	err = s.UpdateAccountDetails(ctx, id, "renamed again", nil)
	require.NoError(t, err)
	if _, _, current, err = s.AccountConnection(ctx, id); err != nil || current != management {
		t.Fatal("nil update cleared management credential", err)
	}
	empty := ""
	err = s.UpdateAccountDetails(ctx, id, "renamed again", &empty)
	require.NoError(t, err)
	if _, _, current, err = s.AccountConnection(ctx, id); err != nil || current != management {
		t.Fatal("empty update cleared management credential", err)
	}
	// An account with nothing to inherit may adopt a replacement credential.
	siteID := int64(1)
	fresh, err := s.CreateAccount(ctx, domain.Account{SiteID: siteID, Name: "fresh", Enabled: true}, "old-management")
	require.NoError(t, err)
	err = s.UpdateAccountDetails(ctx, fresh, "fresh", &rotated)
	require.NoError(t, err, "keyless account rejected a replacement credential: %v", err)
	if _, _, current, err = s.AccountConnection(ctx, fresh); err != nil || current != rotated {
		t.Fatalf("keyless replacement not stored: %q %v", current, err)
	}
	site, _, _, err := s.AccountConnection(ctx, id)
	require.NoError(t, err)
	err = s.UpdateSiteDetails(ctx, site.ID, "updated", site.BaseURL)
	require.NoError(t, err)
	var platform string
	if err = s.DB.QueryRow(`SELECT platform FROM sites WHERE id=?`, site.ID).Scan(&platform); err != nil || platform != "sub2api" {
		t.Fatalf("unexpected platform change: %s %v", platform, err)
	}
}

func TestSiteAddressCannotChangeWithBoundAccounts(t *testing.T) {
	s, id, _, _ := managementStore(t)
	ctx := context.Background()
	site, _, _, err := s.AccountConnection(ctx, id)
	require.NoError(t, err)
	err = s.UpdateSiteDetails(ctx, site.ID, "renamed", "https://other.example")
	require.True(t, errors.Is(err, ErrSiteAddressBound), "bound site address accepted: %v", err)
	var name, base string
	err = s.DB.QueryRow(`SELECT name,base_url FROM sites WHERE id=?`, site.ID).Scan(&name, &base)
	require.NoError(t, err)
	if name != "site" || base != site.BaseURL {
		t.Fatalf("rejected update partially applied: %s %s", name, base)
	}
	err = s.UpdateSiteDetails(ctx, site.ID, "renamed", site.BaseURL)
	require.NoError(t, err)
	// Empty sites may still be corrected before any account binds the address.
	emptySite, err := s.CreateSite(ctx, domain.Site{Name: "empty", Platform: "new-api", BaseURL: "https://before.example", Enabled: true})
	require.NoError(t, err)
	err = s.UpdateSiteDetails(ctx, emptySite, "empty renamed", "https://after.example")
	require.NoError(t, err)
	var updated string
	if err = s.DB.QueryRow(`SELECT base_url FROM sites WHERE id=?`, emptySite).Scan(&updated); err != nil || updated != "https://after.example" {
		t.Fatalf("empty site address not changed: %s %v", updated, err)
	}
}

func TestManagementSnapshotRejectsCredentialRaceAndDoesNotPersistSecrets(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77}, Keys: []domain.ManagementKey{{ID: 1, Name: "remote", Secret: "remote-secret"}}}
	err := s.SaveManagementSnapshot(ctx, id, snap, "wrong-credential")
	require.True(t, errors.Is(err, ErrManagementChanged), err)
	var rows int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM account_tokens WHERE account_id=?`, id).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("race imported token: %d %v", rows, err)
	}
	var snapshot string
	err = s.DB.QueryRow(`SELECT snapshot FROM account_management WHERE account_id=?`, id).Scan(&snapshot)
	require.True(t, errors.Is(err, sql.ErrNoRows), "failed first sync must not create state: %v", err)
	err = s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	err = s.DB.QueryRow(`SELECT snapshot FROM account_management WHERE account_id=?`, id).Scan(&snapshot)
	require.NoError(t, err)
	if strings.Contains(snapshot, "remote-secret") || strings.Contains(snapshot, management) {
		t.Fatal("secret in snapshot")
	}
}

func TestManagementSettingsAndImportNameCollisions(t *testing.T) {
	s, id, management, existing := managementStore(t)
	ctx := context.Background()
	settings := domain.ManagementSettings{IntervalMinutes: 45, Notes: "local notes"}
	err := s.SetManagementSettings(ctx, id, settings)
	require.NoError(t, err)
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 11}, Keys: []domain.ManagementKey{{ID: 1, Name: "manually named", Secret: "new-collision-key"}, {ID: 2, Name: "manually named", Secret: "other-collision-key"}, {ID: 3, Name: "duplicate remote secret", Secret: "new-collision-key"}}}
	err = s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	state, err := s.ManagementState(ctx, id)
	if err != nil || state.Settings != settings {
		t.Fatalf("settings changed on save: %+v %v", state, err)
	}
	if state.Snapshot.Keys[0].LocalTokenID == existing || state.Snapshot.Keys[0].LocalTokenID != state.Snapshot.Keys[2].LocalTokenID {
		t.Fatal("secret matching/name conflict wrong", state.Snapshot.Keys)
	}
	tokens, err := s.AccountTokens(ctx, id)
	if err != nil || len(tokens) != 3 {
		t.Fatalf("collision failed: %+v %v", tokens, err)
	}
	other, err := s.CreateAccount(ctx, domain.Account{SiteID: 1, Name: "other", Enabled: true}, "another-management")
	require.NoError(t, err)
	foreign, err := s.CreateAccountToken(ctx, other, "foreign", "new-collision-key", false)
	require.NoError(t, err)
	require.NotEqual(t, foreign, state.Snapshot.Keys[0].LocalTokenID, "cross-account key binding")
	err = s.UpdateAccountDetails(ctx, id, "rename", &management)
	require.NoError(t, err)
	after, err := s.ManagementState(ctx, id)
	if err != nil || after.Snapshot == nil || after.Settings != settings {
		t.Fatalf("unchanged credential cleared state: %+v %v", after, err)
	}
}

func ptrFloat(v float64) *float64 { return &v }

// setSyncEvidence stores a management snapshot whose syncedAt is the anchor a
// rescheduled billing window has to start from. It writes the row directly because
// SaveManagementSnapshot would also rewrite the billing settings under test.
func setSyncEvidence(t *testing.T, s *Store, account int64, syncedAt time.Time, keys ...domain.ManagementKey) {
	t.Helper()
	snap := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 77, Status: "active"}, Keys: keys, SyncedAt: syncedAt.UTC().Format(time.RFC3339Nano)}
	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO account_management(account_id,snapshot) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET snapshot=excluded.snapshot`, account, string(raw))
	require.NoError(t, err)
}

// Switching background sync changes how long a sync-derived confirmation may live.
// Turning it off used to keep the one-hour window, so the whole pool dropped to
// "billing_required" an hour after the switch; turning it back on must not leave
// the long manual window behind. The rewrite happens in the same transaction, and
// operator-owned or evidence-free keys are never touched.
func TestSetManagementSettingsReschedulesBillingWindow(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now()
	rate := 0.5
	// 自动同步始终开启：窗口只由间隔决定，30 分钟间隔对应 1 小时窗口。
	require.NoError(t, s.SetManagementSettings(ctx, account, domain.ManagementSettings{IntervalMinutes: 30}))
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "sub2api_key_group", EffectiveRate: &rate, GroupRate: &rate, GroupID: "80", ValidUntil: now.Add(time.Hour).UTC().Format(time.RFC3339), MaxAccountInflight: 2, MaxKeyInflight: 2}))

	manual, err := s.CreateAccountToken(ctx, account, "manual", "manual-key", false)
	require.NoError(t, err)
	manualUntil := now.Add(2 * time.Hour).UTC().Format(time.RFC3339)
	require.NoError(t, s.SetTokenGatewaySettings(ctx, manual, domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "manual", EffectiveRate: &rate, ValidUntil: manualUntil, MaxKeyInflight: 7}))
	// A key that never had a window must not gain one.
	unverified, err := s.CreateAccountToken(ctx, account, "unverified", "unverified-key", false)
	require.NoError(t, err)
	require.NoError(t, s.SetTokenGatewaySettings(ctx, unverified, domain.TokenGatewaySettings{BillingMode: "unknown", BillingSource: "unverified"}))
	// A reschedule is anchored on the snapshot that backs the confirmation, so the
	// account needs a fresh one; without it nothing may be extended at all.
	setSyncEvidence(t, s, account, now, domain.ManagementKey{ID: 1, LocalTokenID: token, Status: "active"})

	// 改间隔必须重算：2 小时间隔 → 4 小时窗口。
	require.NoError(t, s.SetManagementSettings(ctx, account, domain.ManagementSettings{IntervalMinutes: 120, Notes: "slower cadence"}))
	got, err := s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	until, err := time.Parse(time.RFC3339, got.ValidUntil)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().Add(4*time.Hour), until, time.Minute, "a slower cadence kept the old window: %s", got.ValidUntil)
	require.Equal(t, "sub2api_key_group", got.BillingSource, "rescheduling changed the source: %+v", got)
	require.NotNil(t, got.EffectiveRate, "rescheduling dropped the verified rate: %+v", got)

	manualGot, err := s.TokenGatewaySettings(ctx, manual)
	require.NoError(t, err)
	require.Equal(t, manualUntil, manualGot.ValidUntil, "operator-owned window was rewritten")
	unverifiedGot, err := s.TokenGatewaySettings(ctx, unverified)
	require.NoError(t, err)
	require.EqualValues(t, "", unverifiedGot.ValidUntil, "a key without evidence gained a window")

	// 一天的间隔被日上限压住，不会变成两天。
	require.NoError(t, s.SetManagementSettings(ctx, account, domain.ManagementSettings{IntervalMinutes: 1440}))
	got, err = s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	until, err = time.Parse(time.RFC3339, got.ValidUntil)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().Add(maxAutoBillingWindow), until, time.Minute, "an interval change kept the old window, or the daily cap is missing: %s", got.ValidUntil)

	// 只改备注不得延长任何窗口。
	require.NoError(t, s.SetManagementSettings(ctx, account, domain.ManagementSettings{IntervalMinutes: 1440, Notes: "note"}))
	again, err := s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	require.Equal(t, got.ValidUntil, again.ValidUntil, "a notes-only save extended the confirmation")
}

// A policy switch may only move a window, never revive evidence that is gone.
// Rescheduling from "now" renewed a key whose snapshot was weeks old — or whose
// snapshot had been cleared by a management credential change — for another 30 days,
// so a pool that should read as stale kept admitting traffic.
func TestRescheduleAccountBillingWindowsKeepsStaleEvidenceExpired(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now()
	rate := 0.5
	require.NoError(t, s.SetManagementSettings(ctx, account, domain.ManagementSettings{IntervalMinutes: 30}))
	expired := now.Add(-time.Minute).UTC().Format(time.RFC3339)
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "sub2api_management_import", EffectiveRate: &rate, GroupRate: &rate, GroupID: "80", ValidUntil: expired, MaxAccountInflight: 2, MaxKeyInflight: 2}))

	// No snapshot at all (a credential change clears it): switching the policy off
	// must not invent a month of trust.
	require.NoError(t, s.SetManagementSettings(ctx, account, domain.ManagementSettings{IntervalMinutes: 30}))
	got, err := s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	require.Equal(t, expired, got.ValidUntil, "a key without a snapshot was renewed for a month")

	// A snapshot from 40 days ago is not evidence for a window starting now: the
	// recomputed window has already passed, so the key stays expired instead of
	// being revived by the switch.
	setSyncEvidence(t, s, account, now.Add(-40*24*time.Hour), domain.ManagementKey{ID: 1, LocalTokenID: token, Status: "active"})
	require.NoError(t, s.SetManagementSettings(ctx, account, domain.ManagementSettings{IntervalMinutes: 120}))
	got, err = s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	until, err := time.Parse(time.RFC3339, got.ValidUntil)
	require.NoError(t, err)
	require.False(t, until.After(now), "a 40-day-old snapshot was treated as fresh evidence: %s", got.ValidUntil)

	// The upstream key's own expiry caps the rescheduled window too.
	expiry := now.Add(2 * time.Hour).UTC().Truncate(time.Second)
	setSyncEvidence(t, s, account, now, domain.ManagementKey{ID: 1, LocalTokenID: token, Status: "active", ExpiresAt: expiry.Format(time.RFC3339)})
	require.NoError(t, s.SetManagementSettings(ctx, account, domain.ManagementSettings{IntervalMinutes: 180}))
	got, err = s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	until, err = time.Parse(time.RFC3339, got.ValidUntil)
	require.NoError(t, err)
	require.True(t, until.Equal(expiry), "the rescheduled window outlived the upstream key: %s != %s", got.ValidUntil, expiry.Format(time.RFC3339))
}
