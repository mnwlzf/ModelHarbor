package persistence

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
	_ "modernc.org/sqlite"
)

func TestLegacySiteCredentialAndRouteMigrateToDefaultAccountAndKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	vault, _ := secure.New(make([]byte, 32))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	statements := []string{
		"CREATE TABLE sites(id INTEGER PRIMARY KEY,name TEXT NOT NULL,platform TEXT NOT NULL,base_url TEXT NOT NULL,enabled INTEGER NOT NULL,credential TEXT NOT NULL,created_at TEXT NOT NULL)",
		"CREATE TABLE routes(id INTEGER PRIMARY KEY,name TEXT NOT NULL,strategy TEXT NOT NULL,enabled INTEGER NOT NULL)",
		"CREATE TABLE route_channels(id INTEGER PRIMARY KEY,route_id INTEGER NOT NULL REFERENCES routes(id),site_id INTEGER NOT NULL REFERENCES sites(id),upstream_model TEXT NOT NULL,priority INTEGER NOT NULL)",
		"CREATE TABLE sync_jobs(id TEXT PRIMARY KEY,scope TEXT NOT NULL,cursor TEXT NOT NULL DEFAULT '',status TEXT NOT NULL DEFAULT 'pending',pages INTEGER NOT NULL DEFAULT 0,read_count INTEGER NOT NULL DEFAULT 0,inserted_count INTEGER NOT NULL DEFAULT 0,error_code TEXT NOT NULL DEFAULT '',updated_at TEXT NOT NULL DEFAULT '')",
		"CREATE TABLE upstream_call_logs(scope TEXT NOT NULL,external_id TEXT NOT NULL,occurred_at TEXT NOT NULL,model TEXT NOT NULL,input_tokens INTEGER NOT NULL,output_tokens INTEGER NOT NULL,PRIMARY KEY(scope,external_id))",
		"CREATE TABLE sync_seen_cursors(job_id TEXT NOT NULL REFERENCES sync_jobs(id),cursor TEXT NOT NULL,PRIMARY KEY(job_id,cursor))",
		"PRAGMA user_version=1",
	}
	for _, stmt := range statements {
		_, err = db.Exec(stmt)
		require.NoError(t, err)
	}
	credential, err := vault.Seal("legacy-upstream-key", "site:7")
	require.NoError(t, err)
	_, err = db.Exec("INSERT INTO sites VALUES(7,'Legacy','sub2api','https://legacy.example',1,?,'2026-01-02T03:04:05Z')", credential)
	require.NoError(t, err)
	_, err = db.Exec("INSERT INTO routes VALUES(3,'legacy-model','priority',1)")
	require.NoError(t, err)
	_, err = db.Exec("INSERT INTO route_channels VALUES(9,3,7,'upstream-model',40)")
	require.NoError(t, err)
	err = db.Close()
	require.NoError(t, err)
	wrongVault, _ := secure.New(bytes.Repeat([]byte{1}, 32))
	if failed, e := Open(path, wrongVault); e == nil {
		failed.DB.Close()
		t.Fatal("wrong key must abort migration")
	}
	unchanged, e := sql.Open("sqlite", path)
	require.NoError(t, e)
	var version int
	if e = unchanged.QueryRow("PRAGMA user_version").Scan(&version); e != nil || version != 1 {
		t.Fatalf("failed migration advanced schema: %d %v", version, e)
	}
	var original string
	if e = unchanged.QueryRow("SELECT credential FROM sites WHERE id=7").Scan(&original); e != nil || original != credential {
		t.Fatal("failed migration altered original secret")
	}
	unchanged.Close()

	store, err := Open(path, vault)
	require.NoError(t, err)
	defer store.DB.Close()
	sites, err := store.Sites(context.Background())
	if err != nil || len(sites) != 1 || sites[0].AccountCount != 1 || sites[0].KeyCount != 1 {
		t.Fatalf("legacy site not retained: %+v %v", sites, err)
	}
	accounts, err := store.Accounts(context.Background(), 7)
	if err != nil || len(accounts) != 1 || accounts[0].Name != "默认账号" {
		t.Fatalf("legacy account not migrated: %+v %v", accounts, err)
	}
	keys, err := store.AccountTokens(context.Background(), accounts[0].ID)
	if err != nil || len(keys) != 1 || !keys[0].HasKey || !keys[0].IsDefault {
		t.Fatalf("legacy key not migrated: %+v %v", keys, err)
	}
	_, _, _, plain, err := store.TokenCredential(context.Background(), keys[0].ID)
	if err != nil || plain != "legacy-upstream-key" {
		t.Fatalf("legacy key not decryptable: %q %v", plain, err)
	}
	routes, err := store.Routes(context.Background())
	if err != nil || len(routes) != 1 || len(routes[0].Channels) != 1 || routes[0].Channels[0].TokenID != keys[0].ID || routes[0].Channels[0].UpstreamModel != "upstream-model" {
		t.Fatalf("legacy route not migrated: %+v %v", routes, err)
	}
	var leftover string
	err = store.DB.QueryRow("SELECT credential FROM sites WHERE id=7").Scan(&leftover)
	require.Error(t, err, "site must no longer store a credential column")
	err = store.ValidateCredentials(context.Background())
	require.NoError(t, err)
	_, err = store.DB.Exec("DELETE FROM account_tokens WHERE id=?", keys[0].ID)
	require.Error(t, err, "must not delete key still referenced by route")
}

func TestRouteChannelRetainsSiteAccountAndKeyIdentity(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	store, err := Open(filepath.Join(t.TempDir(), "fresh.db"), vault)
	require.NoError(t, err)
	defer store.DB.Close()
	site, err := store.CreateSite(context.Background(), domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(context.Background(), domain.Account{SiteID: site, Name: "account", Enabled: true}, "account-management-secret")
	require.NoError(t, err)
	key, err := store.CreateAccountToken(context.Background(), account, "main", "secret", true)
	require.NoError(t, err)
	_, err = store.CreateRoute(context.Background(), domain.Route{Name: "route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "model", Priority: 10}}})
	require.NoError(t, err)
	routes, err := store.Routes(context.Background())
	if err != nil || len(routes) != 1 || routes[0].Channels[0].SiteID != site || routes[0].Channels[0].AccountID != account || routes[0].Channels[0].TokenID != key {
		t.Fatalf("channel hierarchy lost: %+v %v", routes, err)
	}
	err = store.ValidateCredentials(context.Background())
	require.NoError(t, err)
	var cipher string
	err = store.DB.QueryRow("SELECT credential FROM accounts WHERE id=?", account).Scan(&cipher)
	require.NoError(t, err)
	if cipher == "account-management-secret" || cipher == "" {
		t.Fatal("management token not encrypted")
	}
	if plain, e := vault.Open(cipher, "account:1"); e != nil || plain != "account-management-secret" {
		t.Fatal("management token cannot be recovered")
	}
	_, e := vault.Open(cipher, "token:1")
	require.Error(t, e, "management and call credential context must differ")
}
