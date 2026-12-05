package modelpool

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
	"modelharbor/internal/secure"
)

// A two-visit tool chain must be continued on the host that produced the tool
// call. platform.InferenceBase rotates apiEndpoints, so without pinning the
// follow-up lands on the sibling endpoint, which rejects the unknown tool-call id
// and rebuilds the chain on every visit.
func TestToolProbeTurnIsContinuedOnItsOwnEndpoint(t *testing.T) {
	var hitsA, hitsB atomic.Int64
	var sawToolResult atomic.Bool
	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		if r.URL.Path != "/v1/chat/completions" {
			t.Error("unexpected path", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		var body protocolpkg.Obj
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		req, err := protocolpkg.DecodeRequest("chat", body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		for _, m := range req.Messages {
			if m.Role == "tool" {
				sawToolResult.Store(true)
			}
		}
		reply := protocolpkg.Response{ID: "probe", Model: "m", Text: probeMarker, Finish: "stop"}
		out, _ := protocolpkg.EncodeResponse("chat", reply)
		json.NewEncoder(w).Encode(out)
	}))
	defer serverA.Close()
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		w.WriteHeader(502)
	}))
	defer serverB.Close()

	vault, _ := secure.New(make([]byte, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "probe-turn.db"), vault)
	require.NoError(t, err)
	defer store.DB.Close()
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	must := func(err error) {
		t.Helper()
		require.NoError(t, err)
	}
	site, err := store.CreateSite(ctx, domain.Site{Name: "mock", Platform: "sub2api", BaseURL: serverA.URL, Enabled: true})
	must(err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	must(err)
	token, err := store.CreateAccountToken(ctx, account, "key", "test-only", true)
	must(err)
	// The sibling endpoint rotates first, so a follow-up that is not pinned is
	// guaranteed to reach the wrong host.
	must(store.UpdateSiteConfiguration(ctx, site, "mock", serverA.URL, domain.SiteOptions{
		GlobalWeight: 1,
		APIEndpoints: []domain.APIEndpoint{{URL: serverB.URL, Enabled: true}, {URL: serverA.URL, Enabled: true}},
	}))
	rate := 1.0
	must(store.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(24 * time.Hour).Format(time.RFC3339)}))
	cfg, err := store.PoolConfig(ctx, token)
	must(err)
	cfg.Enabled, cfg.AutoProbe, cfg.ProbeProfile = true, true, "coding"
	cfg.Protocols, cfg.RefreshMinutes, cfg.ProbeDailyLimit, cfg.ProbeValidityHours = []string{"chat"}, 1440, 50, 24
	must(store.SetPoolConfig(ctx, token, cfg))
	must(func() error { _, err := store.RefreshTokenModels(ctx, token, []string{"m"}, true); return err }())
	snapshotA, err := store.ProtocolSnapshotForBase(ctx, token, serverA.URL)
	must(err)
	var sealed, options string
	must(store.DB.QueryRowContext(ctx, `SELECT t.credential,s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, token).Scan(&sealed, &options))
	_, err = store.DB.ExecContext(ctx, `INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint) VALUES(?,?,?,'passed',?,?,?,'',?,?) ON CONFLICT(token_id,model,protocol) DO UPDATE SET status='passed',tested_at=excluded.tested_at,valid_until=excluded.valid_until,next_at=excluded.next_at,error_code='',credential=excluded.credential,endpoint=excluded.endpoint`, token, "m", "chat", now.Unix(), now.Add(2*time.Hour).Unix(), now.Add(2*time.Hour).Unix(), sealed, snapshotA.Endpoint)
	require.NoError(t, err)
	must(store.ReconcileModelPools(ctx, now))
	// Streaming capability is already proven; tool_roundtrip is the visit under
	// test and its first half (the stored turn) is seeded explicitly.
	for _, feature := range []string{"streaming", "streaming_tools"} {
		must(store.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", feature, "passed", "", "coding_probe", snapshotA, now, 2*time.Hour))
	}
	job := persistence.PoolWork{TokenID: token, Config: cfg, Model: "m", Protocol: "chat", ClientProtocol: "chat", Feature: "tools", ProtocolSnapshot: snapshotA}
	// Reconcile may have bumped the pool version; the commit must carry the fresh one.
	cfg, err = store.PoolConfig(ctx, token)
	must(err)
	job.Config, job.Version = cfg, cfg.Version
	must(store.DB.QueryRowContext(ctx, `SELECT p.catalog_version,t.credential,p.lease_visit FROM model_pool_config p JOIN account_tokens t ON t.id=p.token_id WHERE p.token_id=?`, token).Scan(&job.CatalogVersion, &job.SealedKey, &job.VisitID))
	turn := persistence.ProbeToolTurn{ID: "call-probe", Name: "modelharbor_echo", Arguments: `{"value":"harbor-ok"}`}
	must(store.CommitCodingProbe(ctx, job, "passed", "", &turn, now.Add(time.Minute)))
	must(func() error {
		_, err := store.DB.ExecContext(ctx, `UPDATE model_pool_config SET next_refresh=? WHERE token_id=?`, now.Add(time.Hour).Unix(), token)
		return err
	}())
	worker := New(store)
	must(worker.Tick(ctx, now.Add(2*time.Minute)))
	require.EqualValues(t, 1, hitsA.Load(), "follow-up not sent to the endpoint that owns the turn: A=%d B=%d", hitsA.Load(), hitsB.Load())
	require.EqualValues(t, 0, hitsB.Load(), "follow-up replayed on the sibling endpoint: B=%d", hitsB.Load())
	require.True(t, sawToolResult.Load(), "follow-up did not carry the stored tool result")
	evidence, err := store.ProtocolEvidence(ctx, token, "m", "chat", "chat", "tool_roundtrip")
	must(err)
	require.EqualValues(t, "passed", evidence.Status, "tool_roundtrip not proven after the pinned follow-up: %+v", evidence)
}
