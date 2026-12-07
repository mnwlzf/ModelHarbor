package modelpool

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// The whole path ReservePoolWork -> Worker.execute -> CommitPoolProbe must run
// for a recovery visit, because the worker rejects a job whose ProtocolSnapshot
// differs from the one the reservation committed. The daily budget has room for
// one more probe: exhaustion stopping the recovery lane is covered by
// TestDailyBudgetStopsProbingButServesTraffic.
func TestRecoveryVisitRunsThroughWorker(t *testing.T) {
	var requests atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("x-request-id", "recovery-link")
		raw, _ := io.ReadAll(r.Body)
		if answer, challenge := challengeExpectedAnswer(raw); challenge {
			writeChallengeStream(w, "chat", answer)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"c","choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":4,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	vault, _ := secure.New(make([]byte, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "recovery.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	must := func(err error) {
		t.Helper()
		require.NoError(t, err)
	}
	site, err := s.CreateSite(ctx, domain.Site{Name: "mock", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	must(err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	must(err)
	token, err := s.CreateAccountToken(ctx, account, "key", "upstream-secret", true)
	must(err)
	rate := 1.0
	must(s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339), MaxAccountInflight: 2, MaxKeyInflight: 2}))
	cfg, err := s.PoolConfig(ctx, token)
	must(err)
	cfg.Enabled, cfg.AutoProbe, cfg.ProbeDailyLimit = true, true, 2
	cfg.Protocols = []string{"chat"}
	must(s.SetPoolConfig(ctx, token, cfg))
	cfg, err = s.PoolConfig(ctx, token)
	must(err)
	job := persistence.PoolWork{TokenID: token, Config: cfg, Version: cfg.Version}
	must(s.DB.QueryRow(`SELECT p.catalog_version,t.credential,p.lease_visit FROM model_pool_config p JOIN account_tokens t ON t.id=p.token_id WHERE p.token_id=?`, token).Scan(&job.CatalogVersion, &job.SealedKey, &job.VisitID))
	must(s.CommitPoolCatalog(ctx, job, []string{"m"}, now))
	cfg, err = s.PoolConfig(ctx, token)
	must(err)
	job = persistence.PoolWork{TokenID: token, Config: cfg, Version: cfg.Version}
	must(s.DB.QueryRow(`SELECT p.catalog_version,t.credential,p.lease_visit FROM model_pool_config p JOIN account_tokens t ON t.id=p.token_id WHERE p.token_id=?`, token).Scan(&job.CatalogVersion, &job.SealedKey, &job.VisitID))
	job.Model, job.Protocol = "m", "chat"
	must(s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, now))
	_, err = s.DB.ExecContext(ctx, `INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,'`+upstream.URL+`',?,'probe',1)`, token, now.Unix())
	require.NoError(t, err)
	err = s.SetCooldown(ctx, "token:"+strconv.FormatInt(token, 10), "upstream_rate_limited", now.Add(-time.Minute))
	require.NoError(t, err)
	worker := New(s)
	err = worker.Tick(ctx, now.Add(2*time.Minute))
	require.NoError(t, err)
	require.EqualValues(t, 1, requests.Load(), "recovery probe did not reach upstream: %d", requests.Load())
	var kind string
	err = s.DB.QueryRow(`SELECT kind FROM model_pool_visits WHERE token_id=? AND kind='recovery'`, token).Scan(&kind)
	require.NoError(t, err, "recovery visit not committed: %v", err)
	var cooldowns int
	err = s.DB.QueryRow(`SELECT COUNT(*) FROM gateway_cooldowns WHERE scope=?`, "token:"+strconv.FormatInt(token, 10)).Scan(&cooldowns)
	require.NoError(t, err, "successful recovery did not clear cooldown: %d %v", cooldowns, err)
	require.EqualValues(t, 0, cooldowns, "successful recovery did not clear cooldown: %d %v", cooldowns, err)
	var tested, valid int64
	err = s.DB.QueryRow(`SELECT tested_at,valid_until FROM model_pool_probes WHERE token_id=? AND model='m' AND protocol='chat'`, token).Scan(&tested, &valid)
	require.NoError(t, err, "probe result not committed: tested=%d valid=%d %v", tested, valid, err)
	require.GreaterOrEqual(t, tested, now.Add(2*time.Minute).Unix(), "probe result not committed: tested=%d valid=%d %v", tested, valid, err)
}
