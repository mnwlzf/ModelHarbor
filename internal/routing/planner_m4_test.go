package routing

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// M4 准入 / 倍率窗口 / 管理代次测试（docs/plan-m4.md §8；FR-UP-016/038、FR-DK-023、FR-UP-012）。
//
// 夹具与 planner_test.go 的区别：账号/上游 Key 凭证经 vault 加密，可以走
// Store.SaveManagementSnapshot / RotateAccountCredential 构造"有时效的管理证据"。

const m4ManagementAccess = "access-m4"

type mgmtPlanFixture struct {
	t          *testing.T
	ctx        context.Context
	store      *persistence.Store
	vault      *secure.Vault
	planner    *Planner
	now        time.Time
	model      string
	site       domain.Site
	account    domain.Account
	token      domain.UpstreamToken
	route      domain.Route
	channel    domain.RouteChannel
	key        domain.KeyPolicy
	management string
}

func planF64(v float64) *float64 { return &v }
func planI64(v int64) *int64     { return &v }

// newMgmtPlanFixture 只建"站点 → 账号 → 路由 → 规划器"，上游 Key 由各用例按需添加。
func newMgmtPlanFixture(t *testing.T) *mgmtPlanFixture {
	t.Helper()
	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "harbor.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	vault, err := secure.Open(dir)
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	store.SetVault(vault)

	ctx := context.Background()
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	model := "gpt-test"
	site, err := store.CreateSite(ctx, domain.Site{
		Name: "site-m4", Platform: domain.PlatformSub2API, BaseURL: "http://127.0.0.1:1", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	accessCipher, err := vault.Encrypt(m4ManagementAccess)
	if err != nil {
		t.Fatalf("encrypt account credential: %v", err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "account-m4", Credential: accessCipher, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	route, err := store.CreateRoute(ctx, model, domain.StrategyPriority)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	clock := bizclock.New(time.UTC)
	f := &mgmtPlanFixture{
		t: t, ctx: ctx, store: store, vault: vault, now: now, model: model,
		site: site, account: account, route: route,
		key:        domain.KeyPolicy{ID: 1, Name: "downstream", Enabled: true},
		management: m4ManagementAccess,
	}
	f.planner = New(store, clock, slog.New(slog.NewTextHandler(io.Discard, nil)), NewRoundRobin())
	return f
}

// addKey 加一把上游 Key、它的目录/证据/探测与渠道；返回新建 Key。
func (f *mgmtPlanFixture) addKey(t *testing.T, secret string, upstreamID int64, settings domain.TokenGatewaySettings) domain.UpstreamToken {
	t.Helper()
	ctx := f.ctx
	cipher, err := f.vault.Encrypt(secret)
	if err != nil {
		t.Fatalf("encrypt token credential: %v", err)
	}
	token, err := f.store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: f.account.ID, Name: "key-" + secret, Credential: cipher,
		Enabled: true, UpstreamID: upstreamID,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if _, err := f.store.ReplaceTokenModels(ctx, token.ID, []string{f.model}); err != nil {
		t.Fatalf("replace token models: %v", err)
	}
	if err := f.store.PutTokenSettings(ctx, token.ID, settings); err != nil {
		t.Fatalf("put token settings: %v", err)
	}
	if err := f.store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
		TokenID: token.ID, Model: f.model,
		ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
		Feature: "basic", Status: domain.SupportSupported, TestedAt: f.now,
		ValidUntil: farFuture(), Source: "probe", SiteID: f.site.ID,
	}); err != nil {
		t.Fatalf("upsert evidence: %v", err)
	}
	passedAt := f.now
	validUntil := farFuture()
	dueAt := f.now.Add(time.Hour)
	if err := f.store.UpsertProbe(ctx, domain.Probe{
		TokenID: token.ID, Model: f.model, Protocol: domain.ProtocolChat,
		Status: domain.ProbePassed, TestedAt: &passedAt, ValidUntil: &validUntil, DueAt: &dueAt, NextAt: &dueAt,
	}); err != nil {
		t.Fatalf("upsert probe: %v", err)
	}
	channelID, err := f.store.UpsertChannel(ctx, f.route.ID, token.ID, f.model, 0)
	if err != nil {
		t.Fatalf("upsert channel: %v", err)
	}
	if err := f.store.UpdateChannelSettings(ctx, channelID, domain.ChannelGatewaySettings{
		Protocol:         domain.ProtocolChat,
		Protocols:        []string{domain.ProtocolChat},
		InputPriceMicro:  planI64(1_000_000),
		OutputPriceMicro: planI64(2_000_000),
		PriceSource:      "manual",
	}); err != nil {
		t.Fatalf("update channel settings: %v", err)
	}
	route, err := f.store.GetRoute(ctx, f.route.ID)
	if err != nil {
		t.Fatalf("reload route: %v", err)
	}
	f.route = route
	if f.token.ID == 0 {
		f.token = token
		for _, ch := range route.Channels {
			if ch.TokenID == token.ID {
				f.channel = ch
			}
		}
	}
	return token
}

// addStandardKey 加一把使用默认余额计费设置的本地 Key（未绑定上游编号）。
func (f *mgmtPlanFixture) addStandardKey(t *testing.T, secret string) domain.UpstreamToken {
	t.Helper()
	return f.addKey(t, secret, 0, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance})
}

// saveSnapshot 用当前管理凭证保存一次管理快照（FR-UP-013）。
func (f *mgmtPlanFixture) saveSnapshot(t *testing.T, snap domain.ManagementSnapshot) {
	t.Helper()
	if _, err := f.store.SaveManagementSnapshot(f.ctx, f.account.ID, snap, f.management, f.now); err != nil {
		t.Fatalf("save management snapshot: %v", err)
	}
}

// bumpEpoch 通过"无法验证身份"的凭证替换递增账号管理代次（FR-UP-012；要求账号尚无 Key）。
func (f *mgmtPlanFixture) bumpEpoch(t *testing.T) {
	t.Helper()
	const nextAccess = "access-m4-v2"
	if _, err := f.store.RotateAccountCredential(f.ctx, f.account.ID, persistence.CredentialRotation{
		OldAccess: f.management, Access: nextAccess, UserID: 0,
	}, f.now); err != nil {
		t.Fatalf("rotate account credential: %v", err)
	}
	f.management = nextAccess
	account, err := f.store.GetAccount(f.ctx, f.account.ID)
	if err != nil {
		t.Fatalf("reload account: %v", err)
	}
	f.account = account
}

func (f *mgmtPlanFixture) input() Input {
	return Input{
		Key:            f.key,
		KeyID:          f.key.ID,
		Model:          f.model,
		ClientProtocol: domain.ProtocolChat,
		InputTokens:    1000,
		OutputTokens:   500,
		Now:            f.now,
	}
}

// candidateForToken 规划并取指定上游 Key 的候选（每个渠道至少一条）。
func (f *mgmtPlanFixture) candidateForToken(t *testing.T, in Input, tokenID int64) (Plan, domain.Candidate) {
	t.Helper()
	plan, err := f.planner.Plan(f.ctx, in)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	for _, c := range plan.Candidates {
		if c.TokenID == tokenID {
			return plan, c
		}
	}
	t.Fatalf("no candidate for token %d in %+v", tokenID, plan.Candidates)
	return Plan{}, domain.Candidate{}
}

// recordLogRate 走真实对账链路写入一条 token_log_rates 实测倍率（FR-BILL-006）：
// 已发往上游的尝试 → 播种 → 提交一页 usage（rate_multiplier）→ 匹配写回日志倍率。
func (f *mgmtPlanFixture) recordLogRate(t *testing.T, tokenID int64, rate string, occurred time.Time) {
	t.Helper()
	ctx := f.ctx
	clientID := "cid-m4-log-1"
	reqID, err := f.store.CreateRequest(ctx, domain.RequestRecord{
		Status: domain.RequestSucceeded, StartedAt: occurred, Data: domain.RequestData{},
	})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	finished := occurred
	data := domain.AttemptData{
		SiteID: f.site.ID, AccountID: f.account.ID, UpstreamModel: f.model,
		HTTPStatus: 200, UpstreamSent: true,
		StartedAt: &occurred, FinishedAt: &finished,
		UpstreamClientRequestID: clientID,
	}
	if err := f.store.AddAttempt(ctx, domain.Attempt{
		RequestID: reqID, Sequence: 1, TokenID: tokenID, Status: "succeeded", Data: data,
	}); err != nil {
		t.Fatalf("add attempt: %v", err)
	}
	if err := f.store.SeedBillingPending(ctx, f.now); err != nil {
		t.Fatalf("seed billing pending: %v", err)
	}
	day := persistence.BillingDay(occurred)
	task, err := f.store.GetBillingTask(ctx, f.account.ID, f.model, day)
	if err != nil {
		t.Fatalf("get billing task: %v", err)
	}
	inTokens, outTokens := int64(1000), int64(500)
	actual, listed, multiplier := "0.0001", "0.0002", rate
	rec := domain.Sub2APIUsageRecord{
		ID: 9001, RequestID: "client:" + clientID, Model: f.model,
		CreatedAt:   occurred.UTC().Format(time.RFC3339Nano),
		InputTokens: &inTokens, OutputTokens: &outTokens,
		ActualCostUSD: &actual, ListedCostUSD: &listed, RateMultiplier: &multiplier,
	}
	outcome, err := f.store.ApplyBillingPage(ctx, task, []domain.Sub2APIUsageRecord{rec}, 1, f.now,
		persistence.BillingPageInput{Timing: persistence.BillingTiming{}})
	if err != nil {
		t.Fatalf("apply billing page: %v", err)
	}
	if len(outcome.Matched) != 1 {
		t.Fatalf("billing matched = %d, want 1", len(outcome.Matched))
	}
}

func (f *mgmtPlanFixture) settings(t *testing.T, tokenID int64) domain.TokenGatewaySettings {
	t.Helper()
	s, err := f.store.GetTokenSettings(f.ctx, tokenID)
	if err != nil {
		t.Fatalf("get token settings: %v", err)
	}
	return s
}

// planStdGroup / planStdKey / planSnapshot：构造一个健康的单 Key 管理快照。
func planStdGroup() domain.ManagementGroup {
	return domain.ManagementGroup{
		ID: 1, Name: "standard", Platform: "openai", Status: "active",
		SubscriptionType: "standard", Rate: planF64(1.0),
	}
}

func planStdKey() domain.ManagementKey {
	return domain.ManagementKey{ID: 101, Name: "key-sk-key", GroupID: planI64(1), Status: "active", Secret: "sk-key"}
}

func planSnapshot(profileStatus string, balance float64, group domain.ManagementGroup, key domain.ManagementKey) domain.ManagementSnapshot {
	if key.ID == 0 {
		key.ID = 101
	}
	if key.Name == "" {
		key.Name = "key-sk-key"
	}
	if key.Status == "" {
		key.Status = "active"
	}
	if key.Secret == "" {
		key.Secret = "sk-key"
	}
	return domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{
			ID: 42, Username: "up-user", Status: profileStatus, Balance: planF64(balance),
		},
		Groups: []domain.ManagementGroup{group},
		Keys:   []domain.ManagementKey{key},
	}
}

// 上游状态原因码矩阵（FR-UP-016/038；docs/plan-m4.md §8）：走 planner 端到端断言 reason。
func TestPlanUpstreamStatusReasonMatrix(t *testing.T) {
	type statusCase struct {
		name       string
		setup      func(t *testing.T, f *mgmtPlanFixture) (Input, int64)
		want       string
		candidates int // 0 表示默认 1（单渠道）
	}
	baseline := func(t *testing.T, f *mgmtPlanFixture) {
		t.Helper()
		f.addStandardKey(t, "sk-key")
		f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), planStdKey()))
	}
	cases := []statusCase{
		{
			name: "healthy standard snapshot is eligible",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				baseline(t, f)
				return f.input(), f.token.ID
			},
			want: domain.ReasonEligible,
		},
		{
			name: "snapshot expired past 2x interval",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				baseline(t, f)
				in := f.input()
				in.Now = f.now.Add(31 * time.Minute) // 默认 15 分钟 → TTL 30 分钟
				return in, f.token.ID
			},
			want: domain.ReasonUpstreamStatusExpired,
		},
		{
			name: "upstream account disabled",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				f.saveSnapshot(t, planSnapshot("disabled", 25, planStdGroup(), planStdKey()))
				return f.input(), f.token.ID
			},
			want: domain.ReasonUpstreamAccountUnavailable,
		},
		{
			name: "upstream balance exhausted",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				f.saveSnapshot(t, planSnapshot("active", 0, planStdGroup(), planStdKey()))
				return f.input(), f.token.ID
			},
			want: domain.ReasonUpstreamBalanceExhausted,
		},
		{
			name: "upstream key inactive",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				key := planStdKey()
				key.Status = "inactive"
				f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), key))
				return f.input(), f.token.ID
			},
			want: domain.ReasonUpstreamKeyUnavailable,
		},
		{
			name: "upstream key expired",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				key := planStdKey()
				key.ExpiresAt = f.now.Add(-time.Hour).Format(time.RFC3339)
				f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), key))
				return f.input(), f.token.ID
			},
			want: domain.ReasonUpstreamKeyExpired,
		},
		{
			name: "upstream key quota exhausted",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				key := planStdKey()
				key.Quota = planF64(10)
				key.QuotaUsed = planF64(10)
				f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), key))
				return f.input(), f.token.ID
			},
			want: domain.ReasonUpstreamQuotaExhausted,
		},
		{
			name: "upstream group unavailable",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				group := planStdGroup()
				group.Status = "disabled"
				f.saveSnapshot(t, planSnapshot("active", 25, group, planStdKey()))
				return f.input(), f.token.ID
			},
			want: domain.ReasonUpstreamGroupUnavailable,
		},
		{
			name: "upstream group missing from snapshot",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				key := planStdKey()
				key.GroupID = planI64(9)
				f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), key))
				return f.input(), f.token.ID
			},
			want: domain.ReasonUpstreamGroupUnavailable,
		},
		{
			name: "upstream subscription group",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				group := planStdGroup()
				group.SubscriptionType = "subscription"
				f.saveSnapshot(t, planSnapshot("active", 25, group, planStdKey()))
				return f.input(), f.token.ID
			},
			want: domain.ReasonSubscriptionNotSupported,
		},
		{
			name: "upstream unknown subscription type",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				group := planStdGroup()
				group.SubscriptionType = ""
				f.saveSnapshot(t, planSnapshot("active", 25, group, planStdKey()))
				return f.input(), f.token.ID
			},
			want: domain.ReasonBillingUnverified,
		},
		{
			name: "upstream key without group",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				key := planStdKey()
				key.GroupID = nil
				f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), key))
				return f.input(), f.token.ID
			},
			want: domain.ReasonBillingUnverified,
		},
		{
			name: "bound local key missing from snapshot",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				baseline(t, f)
				extra := f.addKey(t, "sk-extra", 777, domain.TokenGatewaySettings{
					BillingMode: domain.BillingBalance, BillingValidUntil: planTimePtr(farFuture()),
				})
				return f.input(), extra.ID
			},
			want:       domain.ReasonUpstreamKeyMissing,
			candidates: 2,
		},
		{
			name: "bound key without snapshot is unverified",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				bound := f.addKey(t, "sk-bound", 555, domain.TokenGatewaySettings{
					BillingMode: domain.BillingBalance, BillingValidUntil: planTimePtr(farFuture()),
				})
				return f.input(), bound.ID
			},
			want: domain.ReasonUpstreamStatusUnverified,
		},
		{
			name: "unbound local key without snapshot is unaffected",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				token := f.addStandardKey(t, "sk-key")
				return f.input(), token.ID
			},
			want: domain.ReasonEligible,
		},
		{
			name: "upstream status applied before subscription/billing",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				key := planStdKey()
				key.Status = "inactive"
				f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), key))
				// 快照 Key 停用 + 本地人工改成订阅计费：状态过滤先于订阅/计费，应报上游 Key 不可用。
				if err := f.store.PutTokenSettings(f.ctx, f.token.ID, domain.TokenGatewaySettings{
					BillingMode: domain.BillingSubscription,
				}); err != nil {
					t.Fatalf("put token settings: %v", err)
				}
				return f.input(), f.token.ID
			},
			want: domain.ReasonUpstreamKeyUnavailable,
		},
		{
			name: "upstream status applied after three-level enablement",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				baseline(t, f)
				if err := f.store.SetTokenEnabled(f.ctx, f.token.ID, false); err != nil {
					t.Fatalf("disable token: %v", err)
				}
				return f.input(), f.token.ID
			},
			want: domain.ReasonKeySourceDisabled,
		},
		{
			name: "upstream status applied after account enablement",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				baseline(t, f)
				if err := f.store.SetAccountEnabled(f.ctx, f.account.ID, false); err != nil {
					t.Fatalf("disable account: %v", err)
				}
				return f.input(), f.token.ID
			},
			want: domain.ReasonAccountDisabled,
		},
		{
			name: "upstream status applied after model manual disable",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				key := planStdKey()
				key.Status = "inactive"
				f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), key))
				if err := f.store.SetTokenModelsEnabled(f.ctx, f.token.ID, []string{f.model}, false); err != nil {
					t.Fatalf("disable model: %v", err)
				}
				return f.input(), f.token.ID
			},
			want: domain.ReasonModelManuallyDisabled,
		},
		{
			name: "upstream status applied after source authorization",
			setup: func(t *testing.T, f *mgmtPlanFixture) (Input, int64) {
				f.addStandardKey(t, "sk-key")
				key := planStdKey()
				key.Status = "inactive"
				f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), key))
				in := f.input()
				in.Key.SiteIDs = []int64{9999}
				return in, f.token.ID
			},
			want: domain.ReasonSourceNotAllowed,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newMgmtPlanFixture(t)
			in, tokenID := tc.setup(t, f)
			plan, cand := f.candidateForToken(t, in, tokenID)
			if cand.Reason != tc.want {
				t.Fatalf("reason = %q, want %q (candidates=%+v)", cand.Reason, tc.want, plan.Candidates)
			}
			wantCandidates := tc.candidates
			if wantCandidates == 0 {
				wantCandidates = 1
			}
			if len(plan.Candidates) != wantCandidates {
				t.Fatalf("candidates = %d, want %d (%+v)", len(plan.Candidates), wantCandidates, plan.Candidates)
			}
		})
	}
}

// 本地手工录入未绑定 Key（upstreamId=0 且无快照 Key 项）不受上游状态过滤影响：
// 即使同账号已绑定 Key 的快照项不可用，未绑定 Key 仍可凭独立计费证据参与选路。
func TestPlanUnboundLocalKeyUnaffectedByUpstreamStatus(t *testing.T) {
	f := newMgmtPlanFixture(t)
	bound := f.addStandardKey(t, "sk-key")
	unbound := f.addStandardKey(t, "sk-other")
	key := planStdKey()
	key.Status = "inactive"
	f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), key))

	plan, boundCand := f.candidateForToken(t, f.input(), bound.ID)
	if boundCand.Reason != domain.ReasonUpstreamKeyUnavailable {
		t.Fatalf("bound key reason = %q, want %q", boundCand.Reason, domain.ReasonUpstreamKeyUnavailable)
	}
	if len(plan.Candidates) != 2 {
		t.Fatalf("candidates = %d, want 2", len(plan.Candidates))
	}
	for _, cand := range plan.Candidates {
		if cand.TokenID != unbound.ID {
			continue
		}
		if cand.Reason != domain.ReasonEligible {
			t.Fatalf("unbound key reason = %q, want eligible (upstream status must not filter unbound local keys)", cand.Reason)
		}
		return
	}
	t.Fatalf("unbound token %d has no candidate: %+v", unbound.ID, plan.Candidates)
}

// 倍率窗口四来源顺序（FR-DK-023）：24h 日志 > 人工锁定 > 快照 > 实际有效；未知不是范围内。
// 直接验证 domain.WindowRate 的取值顺序与 24h 失效边界，作为规划器/目录可见性共用口径。
func TestWindowRateSourceOrder(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	rate := func(v float64) *float64 { return &v }
	all := domain.TokenGatewaySettings{
		LogRate: rate(0.75), LogRateAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
		ManualRate: rate(5), SnapshotRate: rate(9), EffectiveRate: rate(8),
	}
	cases := []struct {
		name       string
		settings   domain.TokenGatewaySettings
		wantRate   *float64
		wantSource string
	}{
		{
			name:       "fresh log wins over manual/snapshot/effective",
			settings:   all,
			wantRate:   rate(0.75),
			wantSource: domain.RateSourceLog,
		},
		{
			name: "stale log older than 24h falls back to manual",
			settings: domain.TokenGatewaySettings{
				LogRate: rate(0.75), LogRateAt: now.Add(-domain.LogRateFreshWindow - time.Second).Format(time.RFC3339Nano),
				ManualRate: rate(5), SnapshotRate: rate(9), EffectiveRate: rate(8),
			},
			wantRate:   rate(5),
			wantSource: domain.RateSourceManual,
		},
		{
			name: "log with unparsable timestamp falls back to manual",
			settings: domain.TokenGatewaySettings{
				LogRate: rate(0.75), LogRateAt: "not-a-time",
				ManualRate: rate(5),
			},
			wantRate:   rate(5),
			wantSource: domain.RateSourceManual,
		},
		{
			name: "log exactly at 24h boundary is still fresh",
			settings: domain.TokenGatewaySettings{
				LogRate: rate(0.75), LogRateAt: now.Add(-domain.LogRateFreshWindow).Format(time.RFC3339Nano),
				ManualRate: rate(5),
			},
			wantRate:   rate(0.75),
			wantSource: domain.RateSourceLog,
		},
		{
			name:       "manual wins over snapshot and effective",
			settings:   domain.TokenGatewaySettings{ManualRate: rate(5), SnapshotRate: rate(9), EffectiveRate: rate(8)},
			wantRate:   rate(5),
			wantSource: domain.RateSourceManual,
		},
		{
			name:       "snapshot wins over effective",
			settings:   domain.TokenGatewaySettings{SnapshotRate: rate(9), EffectiveRate: rate(8)},
			wantRate:   rate(9),
			wantSource: domain.RateSourceSnapshot,
		},
		{
			name:       "effective is last resort",
			settings:   domain.TokenGatewaySettings{EffectiveRate: rate(8)},
			wantRate:   rate(8),
			wantSource: domain.RateSourceEffective,
		},
		{
			name:       "no evidence is unknown",
			settings:   domain.TokenGatewaySettings{},
			wantRate:   nil,
			wantSource: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotRate, gotSource := tc.settings.WindowRate(now)
			if gotSource != tc.wantSource {
				t.Fatalf("source = %q, want %q", gotSource, tc.wantSource)
			}
			switch {
			case tc.wantRate == nil && gotRate != nil:
				t.Fatalf("rate = %v, want nil", *gotRate)
			case tc.wantRate != nil && gotRate == nil:
				t.Fatalf("rate = nil, want %v", *tc.wantRate)
			case tc.wantRate != nil && !domain.SameRate(*gotRate, *tc.wantRate):
				t.Fatalf("rate = %v, want %v", *gotRate, *tc.wantRate)
			}
		})
	}
}

// 规划器倍率窗口端到端（FR-DK-023；docs/plan-m4.md §8）：由 WindowRate 驱动，而不是只看 ManualRate。
func TestPlanRateWindowSources(t *testing.T) {
	window := func(min, max float64) domain.KeyPolicy {
		key := domain.KeyPolicy{ID: 1, Name: "downstream", Enabled: true, MinRate: planF64(min), MaxRate: planF64(max)}
		return key
	}
	validUntil := planTimePtr(farFuture())

	t.Run("fresh log rate wins over out-of-window manual rate", func(t *testing.T) {
		f := newMgmtPlanFixture(t)
		token := f.addKey(t, "sk-key", 0, domain.TokenGatewaySettings{
			BillingMode: domain.BillingBalance, BillingValidUntil: validUntil, ManualRate: planF64(5.0),
		})
		f.recordLogRate(t, token.ID, "0.75", f.now.Add(-10*time.Minute))
		settings := f.settings(t, token.ID)
		if settings.LogRate == nil || !domain.SameRate(*settings.LogRate, 0.75) {
			t.Fatalf("log rate = %v, want 0.75", settings.LogRate)
		}
		if !domain.LogRateFresh(settings.LogRateAt, f.now) {
			t.Fatalf("log rate at %q should be fresh at %s", settings.LogRateAt, f.now)
		}
		in := f.input()
		in.Key = window(0.7, 0.8)
		if _, cand := f.candidateForToken(t, in, token.ID); cand.Reason != domain.ReasonEligible {
			t.Fatalf("reason = %q, want eligible (fresh log 0.75 beats manual 5.0)", cand.Reason)
		}
	})

	t.Run("stale log rate older than 24h falls back to manual", func(t *testing.T) {
		f := newMgmtPlanFixture(t)
		token := f.addKey(t, "sk-key", 0, domain.TokenGatewaySettings{
			BillingMode: domain.BillingBalance, BillingValidUntil: validUntil, ManualRate: planF64(0.5),
		})
		f.recordLogRate(t, token.ID, "0.75", f.now.Add(-25*time.Hour))
		settings := f.settings(t, token.ID)
		if settings.LogRate == nil || !domain.SameRate(*settings.LogRate, 0.75) {
			t.Fatalf("log rate = %v, want stale 0.75", settings.LogRate)
		}
		if domain.LogRateFresh(settings.LogRateAt, f.now) {
			t.Fatalf("log rate at %q must be stale at %s", settings.LogRateAt, f.now)
		}
		in := f.input()
		in.Key = window(0.6, 0.8)
		// 若误用过期日志倍率（0.75 在窗口内）会放行；正确口径回退人工 0.5 → 低于下限。
		if _, cand := f.candidateForToken(t, in, token.ID); cand.Reason != domain.ReasonRateBelowMinimum {
			t.Fatalf("reason = %q, want %q (stale log must be ignored; manual 0.5 below min 0.6)", cand.Reason, domain.ReasonRateBelowMinimum)
		}
	})

	t.Run("manual rate wins over snapshot rate", func(t *testing.T) {
		f := newMgmtPlanFixture(t)
		token := f.addKey(t, "sk-key", 0, domain.TokenGatewaySettings{
			BillingMode: domain.BillingBalance, ManualRate: planF64(0.5),
		})
		f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), planStdKey())) // 快照倍率 1.0
		settings := f.settings(t, token.ID)
		if settings.SnapshotRate == nil || !domain.SameRate(*settings.SnapshotRate, 1.0) {
			t.Fatalf("snapshot rate = %v, want 1.0", settings.SnapshotRate)
		}
		if settings.ManualRate == nil || !domain.SameRate(*settings.ManualRate, 0.5) {
			t.Fatalf("manual rate = %v, want 0.5 (must survive snapshot recompute)", settings.ManualRate)
		}
		in := f.input()
		in.Key = window(0.4, 0.6)
		if _, cand := f.candidateForToken(t, in, token.ID); cand.Reason != domain.ReasonEligible {
			t.Fatalf("reason = %q, want eligible (manual 0.5 wins over snapshot 1.0)", cand.Reason)
		}
	})

	t.Run("snapshot rate wins over effective rate", func(t *testing.T) {
		f := newMgmtPlanFixture(t)
		token := f.addKey(t, "sk-key", 0, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance})
		f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), planStdKey())) // SnapshotRate=1.0
		merged, err := f.store.ApplyBillingInspection(f.ctx, token.ID, domain.TokenGatewaySettings{
			BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceInspection,
			BillingValidUntil: validUntil, EffectiveRate: planF64(0.2),
		}, 0)
		if err != nil {
			t.Fatalf("apply billing inspection: %v", err)
		}
		if merged.SnapshotRate == nil || !domain.SameRate(*merged.SnapshotRate, 1.0) {
			t.Fatalf("snapshot rate after inspection = %v, want 1.0", merged.SnapshotRate)
		}
		if merged.EffectiveRate == nil || !domain.SameRate(*merged.EffectiveRate, 0.2) {
			t.Fatalf("effective rate = %v, want 0.2", merged.EffectiveRate)
		}
		in := f.input()
		in.Key = window(0.9, 1.1)
		// 快照 1.0 在窗口内；实际有效 0.2 会被误判低于下限。
		if _, cand := f.candidateForToken(t, in, token.ID); cand.Reason != domain.ReasonEligible {
			t.Fatalf("reason = %q, want eligible (snapshot 1.0 wins over effective 0.2)", cand.Reason)
		}
	})

	t.Run("snapshot rate out of window excludes", func(t *testing.T) {
		f := newMgmtPlanFixture(t)
		token := f.addKey(t, "sk-key", 0, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance})
		group := planStdGroup()
		group.Rate = planF64(2.0)
		f.saveSnapshot(t, planSnapshot("active", 25, group, planStdKey()))
		in := f.input()
		in.Key = window(0, 1.0)
		if _, cand := f.candidateForToken(t, in, token.ID); cand.Reason != domain.ReasonRateAboveMaximum {
			t.Fatalf("reason = %q, want %q", cand.Reason, domain.ReasonRateAboveMaximum)
		}
	})

	t.Run("effective rate is used when no log manual or snapshot evidence", func(t *testing.T) {
		f := newMgmtPlanFixture(t)
		token := f.addKey(t, "sk-key", 0, domain.TokenGatewaySettings{
			BillingMode: domain.BillingBalance, BillingValidUntil: validUntil, EffectiveRate: planF64(0.3),
		})
		in := f.input()
		in.Key = window(0.2, 0.4)
		if _, cand := f.candidateForToken(t, in, token.ID); cand.Reason != domain.ReasonEligible {
			t.Fatalf("reason = %q, want eligible (effective 0.3)", cand.Reason)
		}
	})

	t.Run("no rate evidence stays unknown", func(t *testing.T) {
		f := newMgmtPlanFixture(t)
		token := f.addKey(t, "sk-key", 0, domain.TokenGatewaySettings{
			BillingMode: domain.BillingBalance, BillingValidUntil: validUntil,
		})
		in := f.input()
		in.Key = window(0.2, 0.4)
		if _, cand := f.candidateForToken(t, in, token.ID); cand.Reason != domain.ReasonRateUnknown {
			t.Fatalf("reason = %q, want %q (unknown is not in range)", cand.Reason, domain.ReasonRateUnknown)
		}
	})
}

// 管理代次（FR-UP-012 / docs/plan-m4 §8）：事实里有 account 时，候选一律携带准入时的账号代次。
func TestPlanCandidateCarriesManagementEpoch(t *testing.T) {
	f := newMgmtPlanFixture(t)
	f.bumpEpoch(t) // 账号尚无 Key，可走"无法验证身份"的换绑：代次 0 → 1
	account, err := f.store.GetAccount(f.ctx, f.account.ID)
	if err != nil {
		t.Fatalf("get account: %v", err)
	}
	if account.ManagementEpoch != 1 {
		t.Fatalf("account epoch = %d, want 1", account.ManagementEpoch)
	}
	token := f.addStandardKey(t, "sk-key")
	f.saveSnapshot(t, planSnapshot("active", 25, planStdGroup(), planStdKey()))

	in := f.input()
	plan, cand := f.candidateForToken(t, in, token.ID)
	if cand.Reason != domain.ReasonEligible {
		t.Fatalf("reason = %q, want eligible", cand.Reason)
	}
	if cand.ManagementEpoch != 1 {
		t.Fatalf("eligible candidate epoch = %d, want 1", cand.ManagementEpoch)
	}
	for _, c := range plan.Candidates {
		if c.ManagementEpoch != 1 {
			t.Fatalf("candidate %+v epoch = %d, want 1", c, c.ManagementEpoch)
		}
	}

	// 事实加载后的渠道级排除候选同样携带代次（供请求详情/尝试记录归因）。
	if err := f.store.SetSiteEnabled(f.ctx, f.site.ID, false); err != nil {
		t.Fatalf("disable site: %v", err)
	}
	_, excluded := f.candidateForToken(t, in, token.ID)
	if excluded.Reason != domain.ReasonSiteDisabled {
		t.Fatalf("reason = %q, want %q", excluded.Reason, domain.ReasonSiteDisabled)
	}
	if excluded.ManagementEpoch != 1 {
		t.Fatalf("excluded candidate epoch = %d, want 1", excluded.ManagementEpoch)
	}
}

// planTimePtr 只是测试里取 *time.Time 的小工具。
func planTimePtr(t time.Time) *time.Time { return &t }
