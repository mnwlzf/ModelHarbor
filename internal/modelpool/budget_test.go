package modelpool

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// The budget only ever stops *active probing*. A key whose probe budget is
// exhausted must still serve user traffic: that is the single most important
// property of the whole gate.
func TestDailyBudgetStopsProbingButServesTraffic(t *testing.T) {
	probes := atomic.Int64{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"model-0"},{"id":"model-1"},{"id":"model-2"}]}`)
			return
		}
		probes.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if answer, challenge := challengeExpectedAnswer(raw); challenge {
			writeChallengeStream(w, "chat", answer)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"biz","choices":[{"message":{"role":"assistant","content":"hello"}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
	}))
	defer upstream.Close()

	vault, _ := secure.New(make([]byte, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "budget.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx, now := context.Background(), time.Now().Truncate(time.Second)
	site, err := s.CreateSite(ctx, domain.Site{Name: "mock", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "key", "upstream-secret", true)
	require.NoError(t, err)
	rate := 1.0
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(24 * time.Hour).Format(time.RFC3339), MaxAccountInflight: 2, MaxKeyInflight: 2}))
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.Enabled, cfg.AutoProbe, cfg.Protocols = true, true, []string{"chat"}
	// The acceptance case: two probes a day, the third refused.
	cfg.ProbeDailyLimit = 2
	cfg.RefreshMinutes = 1440
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	_, key, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "client", MaxRpm: 100, MaxInflight: 2})
	require.NoError(t, err)

	worker := New(s)
	// Catalog, then two paid probes on two different models.
	require.NoError(t, worker.Tick(ctx, now))
	require.NoError(t, worker.Tick(ctx, now.Add(time.Minute)))
	require.NoError(t, worker.Tick(ctx, now.Add(2*time.Minute)))
	require.EqualValues(t, 2, probes.Load(), "expected exactly two paid probes")

	// The third visit is refused: no network call at all.
	before := probes.Load()
	require.NoError(t, worker.Tick(ctx, now.Add(4*time.Minute)))
	require.EqualValues(t, before, probes.Load(), "an exhausted budget still spent a probe")

	// The ledger says so, and the key is paused.
	status, err := s.ProbeBudget(ctx, token, now.Add(4*time.Minute))
	require.NoError(t, err)
	require.True(t, status.Paused, "the budget did not report the pause: %+v", status)
	require.EqualValues(t, 2, status.DailyUsed)

	// Business traffic is untouched: the same key still answers 200.
	engine := gateway.New(s)
	call := func(method, path, key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		return w
	}
	for _, model := range []string{"model-0", "model-1"} {
		w := call("POST", "/v1/chat/completions", key, fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}],"max_tokens":8}`, model))
		require.EqualValues(t, 200, w.Code, "business request refused while the probe budget was paused: %d %s", w.Code, w.Body.String())
	}
	require.EqualValues(t, before+2, probes.Load(), "business traffic did not reach the upstream")
	// The pause survives another tick and never blocks the gateway.
	require.NoError(t, worker.Tick(ctx, now.Add(6*time.Minute)))
	w := call("POST", "/v1/chat/completions", key, `{"model":"model-1","messages":[{"role":"user","content":"again"}],"max_tokens":8}`)
	require.EqualValues(t, 200, w.Code, "paused budget changed business behaviour: %d %s", w.Code, w.Body.String())
}
