package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// catalogServer builds a Server over a throwaway database. Tests need the Server
// itself, not only its handler, so they can invalidate the catalog snapshot after
// arranging routing facts directly in the database.
func catalogServer(t *testing.T) (*Server, *persistence.Store) {
	t.Helper()
	vault, err := secure.New(bytes.Repeat([]byte{5}, 32))
	require.NoError(t, err)
	store, err := persistence.Open(filepath.Join(t.TempDir(), "catalog.db"), vault)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	s := &Server{Store: store, TokenHash: secure.Hash("test-admin-token"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return s, store
}

func seedSite(t *testing.T, store *persistence.Store, name string) int64 {
	t.Helper()
	id, err := store.CreateSite(context.Background(), domain.Site{Name: name, Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	require.NoError(t, err)
	return id
}

func seedAccount(t *testing.T, store *persistence.Store, siteID int64, name string) int64 {
	t.Helper()
	id, err := store.CreateAccount(context.Background(), domain.Account{SiteID: siteID, Name: name, Enabled: true}, "")
	require.NoError(t, err)
	return id
}

func seedToken(t *testing.T, store *persistence.Store, accountID int64, name, key string) int64 {
	t.Helper()
	id, err := store.CreateAccountToken(context.Background(), accountID, name, key, false)
	require.NoError(t, err)
	return id
}

// seedModelSetting writes one (token, model) switch. It is inserted directly
// because discovery would also reconcile model pools, which is not what these
// tests are about.
func seedModelSetting(t *testing.T, store *persistence.Store, tokenID int64, name string, enabled, available bool) {
	t.Helper()
	_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available) VALUES(?,?,?,?)
ON CONFLICT(token_id,name) DO UPDATE SET enabled=excluded.enabled,available=excluded.available`, tokenID, name, enabled, available)
	require.NoError(t, err)
}

func seedBilling(t *testing.T, store *persistence.Store, tokenID int64, mode string, until time.Time, rate float64) {
	t.Helper()
	settings := domain.TokenGatewaySettings{BillingMode: mode, BillingSource: "manual", EffectiveRate: &rate, ValidUntil: until.UTC().Format(time.RFC3339)}
	require.NoError(t, store.SetTokenGatewaySettings(context.Background(), tokenID, settings))
}

func seedRoute(t *testing.T, store *persistence.Store, name string, enabled bool, channels ...domain.Channel) int64 {
	t.Helper()
	for i := range channels {
		if channels[i].Priority == 0 {
			channels[i].Priority = 10
		}
	}
	id, err := store.CreateRoute(context.Background(), domain.Route{Name: name, Strategy: "balanced", Enabled: enabled, Channels: channels})
	require.NoError(t, err)
	return id
}

// TestModelCatalogReportsSourcesWithTheirOwnFacts pins the three facts the client
// evaluates locally: a source is enabled only when its whole chain is, the model
// switch comes from token_models, and a billable source is a balance account whose
// window has not lapsed. A disabled route must still be listed so the client can
// explain a pattern that matched nothing.
func TestModelCatalogReportsSourcesWithTheirOwnFacts(t *testing.T) {
	s, store := catalogServer(t)
	ctx := context.Background()
	siteID := seedSite(t, store, "自己")
	accountID := seedAccount(t, store, siteID, "zf")
	tokenA := seedToken(t, store, accountID, "ds", "sk-ds")
	tokenB := seedToken(t, store, accountID, "spare", "sk-spare")
	seedModelSetting(t, store, tokenA, "actual", true, true)
	seedModelSetting(t, store, tokenB, "other", true, true)
	seedBilling(t, store, tokenA, "balance", time.Now().Add(time.Hour), 1.5)
	// A lapsed window must never read as billable, even in balance mode.
	seedBilling(t, store, tokenB, "balance", time.Now().Add(-time.Hour), 2)
	seedRoute(t, store, "live-model", true, domain.Channel{TokenID: tokenA, UpstreamModel: "actual"})
	seedRoute(t, store, "off-model", true, domain.Channel{TokenID: tokenB, UpstreamModel: "other"})
	seedRoute(t, store, "archived-model", false, domain.Channel{TokenID: tokenA, UpstreamModel: "actual"})
	// The manual deny and the key switch are applied after the routes exist: a new
	// candidate for a denied model is refused at write time, which is a different
	// rule than the catalog read this test is about.
	seedModelSetting(t, store, tokenB, "other", false, true)
	require.NoError(t, store.ToggleAccountToken(ctx, tokenB, false))
	s.bumpCatalog()

	w := request(s.Handler(), http.MethodGet, "/api/v1/admin/model-catalog", "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	var body catalogResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	require.NotZero(t, body.Version, "the response must carry a catalog version")
	_, err := time.Parse(time.RFC3339, body.BuiltAt)
	require.NoError(t, err, "builtAt must be RFC3339: %q", body.BuiltAt)

	names := make([]string, 0, len(body.Models))
	for _, model := range body.Models {
		names = append(names, model.Name)
	}
	require.Equal(t, []string{"live-model", "off-model", "archived-model"}, names, "routes stay in id order and include disabled ones")
	require.True(t, body.Models[2].Enabled == false, "a disabled route must be reported as disabled: %+v", body.Models[2])

	live := body.Models[0]
	require.True(t, live.Enabled)
	require.Len(t, live.Sources, 1)
	source := live.Sources[0]
	require.Equal(t, tokenA, source.TokenID)
	require.Equal(t, accountID, source.AccountID)
	require.Equal(t, siteID, source.SiteID)
	require.Equal(t, "ds", source.TokenName)
	require.Equal(t, "zf", source.AccountName)
	require.Equal(t, "自己", source.SiteName)
	require.True(t, source.Enabled, "site, account, key, channel and credential are all live")
	require.True(t, source.HasKey)
	require.True(t, source.ModelEnabled)
	require.True(t, source.ModelAvailable)
	require.True(t, source.BillingValid)
	require.NotNil(t, source.EffectiveRate)
	require.EqualValues(t, 1.5, *source.EffectiveRate)
	require.Equal(t, []string{"chat"}, source.Protocols)
	require.False(t, source.Streaming, "no streaming evidence was recorded")

	off := body.Models[1]
	require.True(t, off.Enabled)
	require.Len(t, off.Sources, 1)
	require.False(t, off.Sources[0].Enabled, "a disabled upstream key is not an enabled source")
	require.False(t, off.Sources[0].ModelEnabled, "the model switch is off")
	require.True(t, off.Sources[0].ModelAvailable)
	require.False(t, off.Sources[0].BillingValid, "an expired window is not billable")
}

// TestModelCatalogEmptyStoreAnswersEmptyListed guards the shape a fresh install
// sees: a well-formed empty catalog, not a null or an error.
func TestModelCatalogEmptyStoreAnswersEmptyList(t *testing.T) {
	s, _ := catalogServer(t)
	w := request(s.Handler(), http.MethodGet, "/api/v1/admin/model-catalog", "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	var body catalogResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	require.NotNil(t, body.Models)
	require.Empty(t, body.Models)
	require.NotZero(t, body.Version, "the first build still produces a version")
}

// TestKeySourcesReturnsOneTreeWithModelCounts pins the endpoint that replaces the
// client's N+1 pulls: every site, account and key with its model counts, in one
// response, including sites and accounts that have no key yet.
func TestKeySourcesReturnsOneTreeWithModelCounts(t *testing.T) {
	s, store := catalogServer(t)
	siteA := seedSite(t, store, "自己")
	siteB := seedSite(t, store, "备用")
	accountA := seedAccount(t, store, siteA, "zf")
	accountB := seedAccount(t, store, siteA, "backup")
	tokenA := seedToken(t, store, accountA, "ds", "sk-a")
	tokenB := seedToken(t, store, accountA, "spare", "sk-b")
	tokenC := seedToken(t, store, accountB, "c", "sk-c")
	for i := 0; i < 4; i++ {
		seedModelSetting(t, store, tokenA, fmt.Sprintf("live-%d", i), i < 3, i < 3)
	}
	seedModelSetting(t, store, tokenC, "one", true, true)
	seedModelSetting(t, store, tokenC, "two", true, true)

	w := request(s.Handler(), http.MethodGet, "/api/v1/admin/key-sources", "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	var body struct {
		Sites []struct {
			ID       int64  `json:"id"`
			Name     string `json:"name"`
			Enabled  bool   `json:"enabled"`
			Platform string `json:"platform"`
			Accounts []struct {
				ID      int64  `json:"id"`
				Name    string `json:"name"`
				Enabled bool   `json:"enabled"`
				Tokens  []struct {
					ID              int64  `json:"id"`
					Name            string `json:"name"`
					Enabled         bool   `json:"enabled"`
					HasKey          bool   `json:"hasKey"`
					Models          int    `json:"models"`
					AvailableModels int    `json:"availableModels"`
				} `json:"tokens"`
			} `json:"accounts"`
		} `json:"sites"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	require.Len(t, body.Sites, 2)
	require.Equal(t, siteA, body.Sites[0].ID)
	require.Equal(t, "自己", body.Sites[0].Name)
	require.Equal(t, "sub2api", body.Sites[0].Platform)
	require.True(t, body.Sites[0].Enabled)
	require.Len(t, body.Sites[0].Accounts, 2)
	require.Equal(t, accountA, body.Sites[0].Accounts[0].ID)
	require.Len(t, body.Sites[0].Accounts[0].Tokens, 2)
	require.Equal(t, tokenA, body.Sites[0].Accounts[0].Tokens[0].ID)
	require.Equal(t, "ds", body.Sites[0].Accounts[0].Tokens[0].Name)
	require.True(t, body.Sites[0].Accounts[0].Tokens[0].HasKey)
	require.EqualValues(t, 4, body.Sites[0].Accounts[0].Tokens[0].Models)
	require.EqualValues(t, 3, body.Sites[0].Accounts[0].Tokens[0].AvailableModels)
	require.Equal(t, tokenB, body.Sites[0].Accounts[0].Tokens[1].ID)
	require.EqualValues(t, 0, body.Sites[0].Accounts[0].Tokens[1].Models)
	require.EqualValues(t, 0, body.Sites[0].Accounts[0].Tokens[1].AvailableModels)
	require.Equal(t, accountB, body.Sites[0].Accounts[1].ID)
	require.Len(t, body.Sites[0].Accounts[1].Tokens, 1)
	require.EqualValues(t, 2, body.Sites[0].Accounts[1].Tokens[0].Models)
	require.EqualValues(t, 2, body.Sites[0].Accounts[1].Tokens[0].AvailableModels)
	// A site with no account is still part of the tree, so the picker can show it.
	require.Equal(t, siteB, body.Sites[1].ID)
	require.Empty(t, body.Sites[1].Accounts)
}

// TestKeySourcesCarriesTheRateWindowBasis pins the fields that let the picker say
// why a key is excluded by a rate window. The number must be the same one the
// planner compares (TokenGatewaySettings.WindowRate), and a key without evidence
// must read null instead of dropping the field — the client distinguishes "rate
// unknown" from "this server does not report rates".
func TestKeySourcesCarriesTheRateWindowBasis(t *testing.T) {
	s, store := catalogServer(t)
	siteID := seedSite(t, store, "自己")
	accountID := seedAccount(t, store, siteID, "zf")
	priced := seedToken(t, store, accountID, "priced", "sk-priced")
	unpriced := seedToken(t, store, accountID, "unpriced", "sk-unpriced")
	seedBilling(t, store, priced, "balance", time.Now().Add(time.Hour), 1.5)

	w := request(s.Handler(), http.MethodGet, "/api/v1/admin/key-sources", "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	var body struct {
		Sites []struct {
			Accounts []struct {
				Tokens []struct {
					ID               int64    `json:"id"`
					WindowRate       *float64 `json:"windowRate"`
					WindowRateSource string   `json:"windowRateSource"`
				} `json:"tokens"`
			} `json:"accounts"`
		} `json:"sites"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	require.Len(t, body.Sites, 1)
	require.Len(t, body.Sites[0].Accounts, 1)
	tokens := body.Sites[0].Accounts[0].Tokens
	require.Len(t, tokens, 2)
	require.Equal(t, priced, tokens[0].ID)
	require.NotNil(t, tokens[0].WindowRate, "an operator-confirmed rate must be reported")
	require.EqualValues(t, 1.5, *tokens[0].WindowRate)
	require.Equal(t, domain.RateSourceEffective, tokens[0].WindowRateSource)
	require.Equal(t, unpriced, tokens[1].ID)
	require.Nil(t, tokens[1].WindowRate, "no evidence is null, never an assumed rate")
	require.Empty(t, tokens[1].WindowRateSource)
}

// catalogResponse mirrors GET /admin/model-catalog for the tests.
type catalogResponse struct {
	Version uint64                 `json:"version"`
	BuiltAt string                 `json:"builtAt"`
	Models  []catalogResponseModel `json:"models"`
}

type catalogResponseModel struct {
	Name    string                  `json:"name"`
	RouteID int64                   `json:"routeId"`
	Enabled bool                    `json:"enabled"`
	Sources []catalogResponseSource `json:"sources"`
}

type catalogResponseSource struct {
	TokenID        int64    `json:"tokenId"`
	AccountID      int64    `json:"accountId"`
	SiteID         int64    `json:"siteId"`
	TokenName      string   `json:"tokenName"`
	AccountName    string   `json:"accountName"`
	SiteName       string   `json:"siteName"`
	Enabled        bool     `json:"enabled"`
	HasKey         bool     `json:"hasKey"`
	ModelEnabled   bool     `json:"modelEnabled"`
	ModelAvailable bool     `json:"modelAvailable"`
	BillingValid   bool     `json:"billingValid"`
	EffectiveRate  *float64 `json:"effectiveRate"`
	Protocols      []string `json:"protocols"`
	Streaming      bool     `json:"streaming"`
}
