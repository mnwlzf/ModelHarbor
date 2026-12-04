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

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
	_ "modernc.org/sqlite"
)

func TestDeleteEmptyAccountProtectsKeysAndCascadesOwnedState(t *testing.T) {
	s, keyed, credential, token := managementStore(t)
	ctx := context.Background()
	if err := s.SetManagementSettings(ctx, keyed, domain.ManagementSettings{IntervalMinutes: 30, Notes: "keep"}); err != nil {
		t.Fatal(err)
	}
	routeID, err := s.CreateRoute(ctx, domain.Route{Name: "keep-route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "model"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteEmptyAccount(ctx, keyed); !errors.Is(err, ErrAccountHasKeys) {
		t.Fatalf("keyed account deletion: %v", err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveManagementSnapshot(ctx, empty, domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: uid}, Keys: []domain.ManagementKey{}, Groups: []domain.ManagementGroup{}}, "empty-access"); err != nil {
		t.Fatal(err)
	}
	if err = s.SetBillingPageSize(ctx, empty, 50); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteEmptyAccount(ctx, empty); err != nil {
		t.Fatal(err)
	}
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
	if err = s.DeleteEmptyAccount(ctx, empty); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing account: %v", err)
	}
}

func TestManagementMigrationFromV4(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v4.db")
	v, _ := secure.New(make([]byte, 32))
	s, err := Open(path, v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateSite(context.Background(), domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateAccount(context.Background(), domain.Account{SiteID: 1, Name: "a", Enabled: true}, "management")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateAccountToken(context.Background(), a, "existing", "existing-key", true); err != nil {
		t.Fatal(err)
	}
	s.DB.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DROP TABLE account_sessions; DROP TABLE account_management"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("ALTER TABLE sites DROP COLUMN options"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("PRAGMA user_version=4"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	reopened, err := Open(path, v)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.DB.Close()
	var version int
	if err = reopened.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 16 {
		t.Fatalf("version=%d err=%v", version, err)
	}
	state, err := reopened.ManagementState(context.Background(), a)
	if err != nil || state.Settings.IntervalMinutes != 30 || state.Settings.AutoSync || state.Snapshot != nil {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

func managementStore(t *testing.T) (*Store, int64, string, int64) {
	t.Helper()
	v, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "management.db"), v)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.Close() })
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret-1")
	if err != nil {
		t.Fatal(err)
	}
	existing, err := s.CreateAccountToken(ctx, account, "manually named", "already-here", true)
	if err != nil {
		t.Fatal(err)
	}
	return s, account, "management-secret-1", existing
}

func TestManagementSnapshotImportsSecretsSafelyAndPreservesLocalKeys(t *testing.T) {
	s, id, management, existing := managementStore(t)
	ctx := context.Background()
	if err := s.ToggleAccountToken(ctx, existing, false); err != nil {
		t.Fatal(err)
	}
	originalModels, err := s.RefreshTokenModels(ctx, existing, []string{"keep-model"}, true)
	if err != nil || len(originalModels) != 1 {
		t.Fatal(originalModels, err)
	}
	originalModels, err = s.RefreshTokenModels(ctx, existing, []string{"keep-model"})
	if err != nil {
		t.Fatal(err)
	}
	// Keep an operator's model disable policy and token label even when the remote
	// snapshot reports an active key that resembles an existing local credential.
	if err = s.SetTokenModelsEnabled(ctx, existing, []string{"keep-model"}, false); err != nil {
		t.Fatal(err)
	}
	secretOld := "already-here"
	secretNew := "remote-secret-key"
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77, Username: "admin"}, Groups: []domain.ManagementGroup{{ID: 4, Name: "premium", Rate: ptrFloat(1.5)}}, Keys: []domain.ManagementKey{{ID: 1, Name: "remote-renamed", Secret: secretOld, Status: "active"}, {ID: 2, Name: "remote new", Secret: secretNew, Status: "active"}}, Source: "sub2api"}
	if err = s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
	state, err := s.ManagementState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if state.Snapshot == nil || state.Snapshot.Profile.ID != 77 || len(state.Snapshot.Keys) != 2 || state.Snapshot.Keys[0].LocalTokenID != existing || state.Snapshot.Keys[1].LocalTokenID == 0 {
		t.Fatalf("snapshot=%+v", state.Snapshot)
	}
	if state.Snapshot.Keys[0].Name != "remote-renamed" {
		t.Fatal(state.Snapshot.Keys[0])
	}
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
	if err = s.DB.QueryRow(`SELECT credential FROM account_tokens WHERE id=?`, state.Snapshot.Keys[1].LocalTokenID).Scan(&cipher); err != nil {
		t.Fatal(err)
	}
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
	if err = s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
	tokens, err = s.AccountTokens(ctx, id)
	if err != nil || len(tokens) != 2 {
		t.Fatalf("duplicate imported key: %+v %v", tokens, err)
	}
	// Re-synchronizing must not re-enable an operator-disabled key.
	if err = s.ToggleAccountToken(ctx, state.Snapshot.Keys[1].LocalTokenID, false); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.QueryRow(`SELECT enabled FROM account_tokens WHERE id=?`, state.Snapshot.Keys[1].LocalTokenID).Scan(&enabled); err != nil || enabled {
		t.Fatalf("resync overrode disabled state: %v %v", enabled, err)
	}
}

func tokenContext(id int64) string { return "token:" + strconv.FormatInt(id, 10) }

func TestManagementFailuresAndIdentityPreserveSnapshot(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77, Username: "admin"}, Keys: []domain.ManagementKey{{ID: 1, Name: "remote", Secret: "key-secret"}}}
	if err := s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
	before, err := s.ManagementState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordManagementFailure(ctx, id, "https://upstream/?token=secret key-secret"); err != nil {
		t.Fatal(err)
	}
	after, err := s.ManagementState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Snapshot == nil || after.Snapshot.Profile.ID != 77 || after.LastError != "sync_failed" {
		t.Fatalf("failed attempt damaged snapshot or was not redacted: %+v", after)
	}
	if after.LastAttemptAt == "" || after.LastAttemptAt < before.LastAttemptAt {
		t.Fatalf("attempt timestamp not recorded: %q", after.LastAttemptAt)
	}
	changed := snap
	changed.Profile.ID = 88
	changed.Keys = append(changed.Keys, domain.ManagementKey{ID: 2, Name: "bad", Secret: "must-not-import"})
	if err = s.SaveManagementSnapshot(ctx, id, changed, management); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("identity change accepted: %v", err)
	}
	after, err = s.ManagementState(ctx, id)
	if err != nil || after.Snapshot.Profile.ID != 77 {
		t.Fatalf("identity rejection damaged snapshot: %+v %v", after, err)
	}
	var count int
	if err = s.DB.QueryRow(`SELECT COUNT(*) FROM account_tokens WHERE account_id=?`, id).Scan(&count); err != nil || count != 2 {
		t.Fatalf("bad key imported: %d %v", count, err)
	}
}

func TestManagementCredentialRotationClearsSnapshotAndRejectsOldWorker(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77}, Keys: []domain.ManagementKey{{ID: 1, Name: "old", Secret: "old-key"}}}
	if err := s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
	rotated := "management-secret-2"
	if err := s.UpdateAccountDetails(ctx, id, "renamed", &rotated); err != nil {
		t.Fatal(err)
	}
	site, account, current, err := s.AccountConnection(ctx, id)
	if err != nil || site.Name != "site" || account.Name != "renamed" || current != rotated {
		t.Fatalf("connection=%+v %+v %q %v", site, account, current, err)
	}
	state, err := s.ManagementState(ctx, id)
	if err != nil || state.Snapshot != nil {
		t.Fatalf("rotation retained snapshot: %+v %v", state, err)
	}
	var bound int64
	if err = s.DB.QueryRow(`SELECT upstream_id FROM account_tokens WHERE account_id=?`, id).Scan(&bound); err != nil || bound != 0 {
		t.Fatalf("old upstream identity retained after credential rebind: %d %v", bound, err)
	}
	if err = s.SaveManagementSnapshot(ctx, id, snap, management); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("stale sync accepted: %v", err)
	}
	if err = s.SaveManagementSnapshot(ctx, id, snap, rotated); err != nil {
		t.Fatalf("new identity should bind after explicit rotation: %v", err)
	}
	if err = s.UpdateAccountDetails(ctx, id, "renamed again", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, current, err = s.AccountConnection(ctx, id); err != nil || current != rotated {
		t.Fatal("nil update cleared management credential", err)
	}
	empty := ""
	if err = s.UpdateAccountDetails(ctx, id, "renamed again", &empty); err != nil {
		t.Fatal(err)
	}
	if _, _, current, err = s.AccountConnection(ctx, id); err != nil || current != rotated {
		t.Fatal("empty update cleared management credential", err)
	}
	if err = s.UpdateSiteDetails(ctx, site.ID, "updated", site.BaseURL); err != nil {
		t.Fatal(err)
	}
	var platform string
	if err = s.DB.QueryRow(`SELECT platform FROM sites WHERE id=?`, site.ID).Scan(&platform); err != nil || platform != "sub2api" {
		t.Fatalf("unexpected platform change: %s %v", platform, err)
	}
}

func TestSiteAddressCannotChangeWithBoundAccounts(t *testing.T) {
	s, id, _, _ := managementStore(t)
	ctx := context.Background()
	site, _, _, err := s.AccountConnection(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateSiteDetails(ctx, site.ID, "renamed", "https://other.example"); !errors.Is(err, ErrSiteAddressBound) {
		t.Fatalf("bound site address accepted: %v", err)
	}
	var name, base string
	if err = s.DB.QueryRow(`SELECT name,base_url FROM sites WHERE id=?`, site.ID).Scan(&name, &base); err != nil {
		t.Fatal(err)
	}
	if name != "site" || base != site.BaseURL {
		t.Fatalf("rejected update partially applied: %s %s", name, base)
	}
	if err = s.UpdateSiteDetails(ctx, site.ID, "renamed", site.BaseURL); err != nil {
		t.Fatal(err)
	}
	// Empty sites may still be corrected before any account binds the address.
	emptySite, err := s.CreateSite(ctx, domain.Site{Name: "empty", Platform: "new-api", BaseURL: "https://before.example", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateSiteDetails(ctx, emptySite, "empty renamed", "https://after.example"); err != nil {
		t.Fatal(err)
	}
	var updated string
	if err = s.DB.QueryRow(`SELECT base_url FROM sites WHERE id=?`, emptySite).Scan(&updated); err != nil || updated != "https://after.example" {
		t.Fatalf("empty site address not changed: %s %v", updated, err)
	}
}

func TestManagementSnapshotRejectsCredentialRaceAndDoesNotPersistSecrets(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77}, Keys: []domain.ManagementKey{{ID: 1, Name: "remote", Secret: "remote-secret"}}}
	if err := s.SaveManagementSnapshot(ctx, id, snap, "wrong-credential"); !errors.Is(err, ErrManagementChanged) {
		t.Fatal(err)
	}
	var rows int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM account_tokens WHERE account_id=?`, id).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("race imported token: %d %v", rows, err)
	}
	var snapshot string
	err := s.DB.QueryRow(`SELECT snapshot FROM account_management WHERE account_id=?`, id).Scan(&snapshot)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed first sync must not create state: %v", err)
	}
	if err = s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.QueryRow(`SELECT snapshot FROM account_management WHERE account_id=?`, id).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(snapshot, "remote-secret") || strings.Contains(snapshot, management) {
		t.Fatal("secret in snapshot")
	}
}

func TestManagementSettingsAndImportNameCollisions(t *testing.T) {
	s, id, management, existing := managementStore(t)
	ctx := context.Background()
	settings := domain.ManagementSettings{AutoSync: true, IntervalMinutes: 45, Notes: "local notes"}
	if err := s.SetManagementSettings(ctx, id, settings); err != nil {
		t.Fatal(err)
	}
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 11}, Keys: []domain.ManagementKey{{ID: 1, Name: "manually named", Secret: "new-collision-key"}, {ID: 2, Name: "manually named", Secret: "other-collision-key"}, {ID: 3, Name: "duplicate remote secret", Secret: "new-collision-key"}}}
	if err := s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := s.CreateAccountToken(ctx, other, "foreign", "new-collision-key", false)
	if err != nil {
		t.Fatal(err)
	}
	if state.Snapshot.Keys[0].LocalTokenID == foreign {
		t.Fatal("cross-account key binding")
	}
	if err = s.UpdateAccountDetails(ctx, id, "rename", &management); err != nil {
		t.Fatal(err)
	}
	after, err := s.ManagementState(ctx, id)
	if err != nil || after.Snapshot == nil || after.Settings != settings {
		t.Fatalf("unchanged credential cleared state: %+v %v", after, err)
	}
}

func ptrFloat(v float64) *float64 { return &v }
