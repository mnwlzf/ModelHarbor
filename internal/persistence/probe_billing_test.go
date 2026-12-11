package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

// 探测是真实计费调用：事件里先记 token 与 client id，账本缓存命中后把实报金额写回。
// 匹配只按 (账号, request_id)：探测的模型名保留目录大小写，账本行是小写。
func TestProbeBillingMatchesLedgerByClientID(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "probe-billing.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "management")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "k", "sk-probe", true)
	require.NoError(t, err)

	now := time.Now()
	eventID, err := s.RecordProbeEvent(ctx, ProbeEvent{
		SiteID: site, AccountID: account, TokenID: token,
		Model: "Deepseek-V4-Pro", UpstreamProtocol: "chat", ClientProtocol: "chat",
		Tier: TierRevalidation, StartedAt: now.Unix(), FinishedAt: now.Unix(), Status: "passed",
		ExternalID: "11111111-2222-3333-4444-555555555555",
		InputTokens: 99, OutputTokens: 4,
	})
	require.NoError(t, err)

	// 账本行：上游按 `client:<id>` 记录这笔探测，并给出实报金额与倍率。
	record := `{"Input":99,"Output":4,"CacheRead":0,"CacheCreation":0,"ActualCostUSD":"0.00042","RateMultiplier":"1.25"}`
	_, err = s.DB.ExecContext(ctx, `INSERT INTO billing_ledger(account_id,external_id,request_id,model,record,occurred_at,expires_at) VALUES(?,?,?,?,?,?,?)`,
		account, 777, "client:11111111-2222-3333-4444-555555555555", "deepseek-v4-pro", record, now.UnixNano(), now.Add(time.Hour).Unix())
	require.NoError(t, err)

	require.NoError(t, s.MatchCachedBilling(ctx, now))
	var cost, rate, source string
	var in, out int64
	require.NoError(t, s.DB.QueryRow(`SELECT cost_usd,rate_multiplier,cost_source,input_tokens,output_tokens FROM model_pool_probe_events WHERE id=?`, eventID).
		Scan(&cost, &rate, &source, &in, &out))
	require.Equal(t, "0.00042", cost)
	require.Equal(t, "1.25", rate)
	require.Equal(t, "actual", source)
	require.EqualValues(t, 99, in)
	require.EqualValues(t, 4, out)
}

// 账本还没读到这一笔时，事件必须保持「待对账」而不是 0 元；重复匹配不得改变结果。
func TestProbeBillingLeavesUnmatchedEventsPending(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "probe-pending.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "management")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "k", "sk-probe", true)
	require.NoError(t, err)
	now := time.Now()
	eventID, err := s.RecordProbeEvent(ctx, ProbeEvent{
		SiteID: site, AccountID: account, TokenID: token,
		Model: "Deepseek-V4-Pro", UpstreamProtocol: "chat", ClientProtocol: "chat",
		Tier: TierDiscovery, StartedAt: now.Unix(), FinishedAt: now.Unix(), Status: "passed",
		ExternalID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		InputTokens: 50, OutputTokens: 1,
	})
	require.NoError(t, err)
	require.NoError(t, s.MatchCachedBilling(ctx, now))
	var cost, source string
	require.NoError(t, s.DB.QueryRow(`SELECT cost_usd,cost_source FROM model_pool_probe_events WHERE id=?`, eventID).Scan(&cost, &source))
	require.Empty(t, cost, "没有账本证据时不能写 0 元")
	require.Empty(t, source)
}

// 探测拿到 client id 时，应该为 (账号 × 小写模型 × 业务日) 建一条账单任务，
// 让对账 worker 顺带把那一页读回来。已有任务的页码与检查点不能被改写。
func TestEnsureProbeBillingTaskKeepsExistingProgress(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "probe-task.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "management")
	require.NoError(t, err)
	now := time.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, ensureProbeBillingTask(ctx, tx, PoolWork{AccountID: account, Model: "Deepseek-V4-Pro"}, now))
	require.NoError(t, tx.Commit())

	var model, day string
	var page int
	require.NoError(t, s.DB.QueryRow(`SELECT model,day,page FROM billing_tasks WHERE account_id=?`, account).Scan(&model, &day, &page))
	require.Equal(t, "deepseek-v4-pro", model, "账本行是小写，任务模型也要小写")
	require.NotEmpty(t, day)
	require.EqualValues(t, 1, page)

	// 业务对账已经把这一页推进到 5；探测不能再把它拨回 1。
	_, err = s.DB.ExecContext(ctx, `UPDATE billing_tasks SET page=5 WHERE account_id=?`, account)
	require.NoError(t, err)
	tx, err = s.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, ensureProbeBillingTask(ctx, tx, PoolWork{AccountID: account, Model: "Deepseek-V4-Pro"}, now))
	require.NoError(t, tx.Commit())
	require.NoError(t, s.DB.QueryRow(`SELECT page FROM billing_tasks WHERE account_id=?`, account).Scan(&page))
	require.EqualValues(t, 5, page, "探测不得改写对账进度")
}
