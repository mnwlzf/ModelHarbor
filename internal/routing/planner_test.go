package routing

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// fixture 是一套最小的可规划事实：站点/账号/Key/目录/证据/路由/渠道。
type fixture struct {
	store   *persistence.Store
	planner *Planner
	clock   *bizclock.Clock
	now     time.Time
	model   string
	site    domain.Site
	account domain.Account
	token   domain.UpstreamToken
	route   domain.Route
	channel domain.RouteChannel
	key     domain.KeyPolicy
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureWithChannels(t, 1)
}

func newFixtureWithChannels(t *testing.T, channels int) *fixture {
	t.Helper()
	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "harbor.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	clock := bizclock.New(time.UTC)
	now := time.Now().UTC().Truncate(time.Second)
	model := "gpt-test"

	site, err := store.CreateSite(ctx, domain.Site{
		Name: "site", Platform: domain.PlatformSub2API, BaseURL: "http://127.0.0.1:1", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "account", Credential: "cipher", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}

	f := &fixture{store: store, clock: clock, now: now, model: model, site: site, account: account}
	f.planner = New(store, clock, slog.New(slog.NewTextHandler(io.Discard, nil)), NewRoundRobin())

	route, err := store.CreateRoute(ctx, model, domain.StrategyPriority)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	f.route = route

	validUntil := now.Add(24 * time.Hour)
	dueAt := now.Add(16 * time.Hour)
	for i := 0; i < channels; i++ {
		token, err := store.CreateToken(ctx, domain.UpstreamToken{
			AccountID: account.ID, Name: "key-" + itoaTest(i), Credential: "cipher", Enabled: true,
		})
		if err != nil {
			t.Fatalf("create token: %v", err)
		}
		if i == 0 {
			f.token = token
		}
		if err := store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance}); err != nil {
			t.Fatalf("put token settings: %v", err)
		}
		if _, err := store.ReplaceTokenModels(ctx, token.ID, []string{model}); err != nil {
			t.Fatalf("replace token models: %v", err)
		}
		if err := store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID: token.ID, Model: model,
			ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
			Feature: "basic", Status: domain.SupportSupported, TestedAt: now,
			ValidUntil: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), Source: "probe", SiteID: site.ID,
		}); err != nil {
			t.Fatalf("upsert evidence: %v", err)
		}
		if err := store.UpsertProbe(ctx, domain.Probe{
			TokenID: token.ID, Model: model, Protocol: domain.ProtocolChat,
			Status: domain.ProbePassed, TestedAt: &now, ValidUntil: &validUntil, DueAt: &dueAt, NextAt: &dueAt,
		}); err != nil {
			t.Fatalf("upsert probe: %v", err)
		}
		channelID, err := store.UpsertChannel(ctx, route.ID, token.ID, model, 0)
		if err != nil {
			t.Fatalf("upsert channel: %v", err)
		}
		if err := store.UpdateChannelSettings(ctx, channelID, domain.ChannelGatewaySettings{
			Protocol:         domain.ProtocolChat,
			Protocols:        []string{domain.ProtocolChat},
			InputPriceMicro:  i64ptr(1_000_000),
			OutputPriceMicro: i64ptr(2_000_000),
			PriceSource:      "manual",
		}); err != nil {
			t.Fatalf("update channel settings: %v", err)
		}
	}

	route, err = store.GetRoute(ctx, route.ID)
	if err != nil {
		t.Fatalf("reload route: %v", err)
	}
	f.route = route
	if len(route.Channels) > 0 {
		f.channel = route.Channels[0]
	}
	f.key = domain.KeyPolicy{ID: 1, Name: "downstream", Enabled: true}
	return f
}

func (f *fixture) input() Input {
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

func (f *fixture) plan(t *testing.T, in Input) Plan {
	t.Helper()
	plan, err := f.planner.Plan(context.Background(), in)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return plan
}

func (f *fixture) planReason(t *testing.T, in Input) string {
	t.Helper()
	plan := f.plan(t, in)
	if len(plan.Candidates) == 0 {
		t.Fatalf("no candidates returned")
	}
	return plan.Candidates[0].Reason
}

func i64ptr(v int64) *int64 { return &v }

func itoaTest(v int) string { return string(rune('0' + v)) }

func TestPlanEligibleWithEstimatedCost(t *testing.T) {
	f := newFixture(t)
	plan := f.plan(t, f.input())

	if plan.Degraded {
		t.Fatal("degraded should be false for an eligible plan")
	}
	if len(plan.Candidates) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(plan.Candidates))
	}
	candidate := plan.Candidates[0]
	if candidate.Reason != domain.ReasonEligible {
		t.Fatalf("reason = %q, want eligible", candidate.Reason)
	}
	if candidate.PublicModel != "gpt-test" || candidate.UpstreamModel != "gpt-test" {
		t.Fatalf("model projection wrong: %+v", candidate)
	}
	if candidate.TokenID != f.token.ID || candidate.SiteID != f.site.ID || candidate.AccountID != f.account.ID {
		t.Fatalf("channel attribution wrong: %+v", candidate)
	}
	if candidate.Converted {
		t.Fatal("M0 only supports native forwarding")
	}
	// ceil(1000*1e6/1e6) + ceil(500*2e6/1e6) = 1000 + 1000
	if candidate.EstimatedMicro == nil || *candidate.EstimatedMicro != 2000 {
		t.Fatalf("estimated = %v, want 2000", candidate.EstimatedMicro)
	}
	if _, ok := plan.First(); !ok {
		t.Fatal("First() must return the eligible candidate")
	}
	if plan.Route.ID != f.route.ID || plan.Settings.Version != f.route.Settings.Version {
		t.Fatalf("plan route/settings mismatch")
	}
}

func TestPlanRouteMissing(t *testing.T) {
	f := newFixture(t)
	in := f.input()
	in.Model = "missing-model"
	if _, err := f.planner.Plan(context.Background(), in); !errors.Is(err, ErrNoEligible) {
		t.Fatalf("err = %v, want ErrNoEligible", err)
	}
}

func TestPlanHardFilterReasons(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		mutate func(t *testing.T, f *fixture, in *Input)
	}{
		{
			name:   "route disabled",
			reason: domain.ReasonRouteDisabled,
			mutate: func(t *testing.T, f *fixture, _ *Input) {
				if err := f.store.SetRouteEnabled(context.Background(), f.route.ID, false); err != nil {
					t.Fatalf("disable route: %v", err)
				}
			},
		},
		{
			name:   "route not allowed",
			reason: domain.ReasonRouteNotAllowed,
			mutate: func(_ *testing.T, _ *fixture, in *Input) {
				in.Key.Models = []string{"another-model"}
			},
		},
		{
			name:   "channel disabled",
			reason: domain.ReasonChannelDisabled,
			mutate: func(t *testing.T, f *fixture, _ *Input) {
				if err := f.store.SetChannelEnabled(context.Background(), f.channel.ID, false); err != nil {
					t.Fatalf("disable channel: %v", err)
				}
			},
		},
		{
			name:   "site disabled",
			reason: domain.ReasonSiteDisabled,
			mutate: func(t *testing.T, f *fixture, _ *Input) {
				if err := f.store.SetSiteEnabled(context.Background(), f.site.ID, false); err != nil {
					t.Fatalf("disable site: %v", err)
				}
			},
		},
		{
			name:   "account disabled",
			reason: domain.ReasonAccountDisabled,
			mutate: func(t *testing.T, f *fixture, _ *Input) {
				if err := f.store.SetAccountEnabled(context.Background(), f.account.ID, false); err != nil {
					t.Fatalf("disable account: %v", err)
				}
			},
		},
		{
			name:   "token disabled",
			reason: domain.ReasonKeySourceDisabled,
			mutate: func(t *testing.T, f *fixture, _ *Input) {
				if err := f.store.SetTokenEnabled(context.Background(), f.token.ID, false); err != nil {
					t.Fatalf("disable token: %v", err)
				}
			},
		},
		{
			name:   "source not allowed",
			reason: domain.ReasonSourceNotAllowed,
			mutate: func(_ *testing.T, _ *fixture, in *Input) {
				in.Key.SiteIDs = []int64{9999}
			},
		},
		{
			name:   "source rule not matched",
			reason: domain.ReasonSourceNotAllowed,
			mutate: func(_ *testing.T, _ *fixture, in *Input) {
				in.Key.SourceRules.Token = []string{"other-*"}
			},
		},
		{
			name:   "subscription not supported",
			reason: domain.ReasonSubscriptionNotSupported,
			mutate: func(t *testing.T, f *fixture, _ *Input) {
				if err := f.store.PutTokenSettings(context.Background(), f.token.ID,
					domain.TokenGatewaySettings{BillingMode: domain.BillingSubscription}); err != nil {
					t.Fatalf("put token settings: %v", err)
				}
			},
		},
		{
			name:   "billing unverified",
			reason: domain.ReasonBillingUnverified,
			mutate: func(t *testing.T, f *fixture, _ *Input) {
				if err := f.store.PutTokenSettings(context.Background(), f.token.ID,
					domain.TokenGatewaySettings{BillingMode: domain.BillingUnknown}); err != nil {
					t.Fatalf("put token settings: %v", err)
				}
			},
		},
		{
			name:   "protocol conversion unsupported",
			reason: domain.ReasonProtocolUnsupported,
			mutate: func(_ *testing.T, _ *fixture, in *Input) {
				in.ClientProtocol = domain.ProtocolResponses
			},
		},
		{
			name:   "evidence failed",
			reason: domain.ReasonEvidenceFailed,
			mutate: func(t *testing.T, f *fixture, _ *Input) {
				if err := f.store.UpsertProbe(context.Background(), domain.Probe{
					TokenID: f.token.ID, Model: f.model, Protocol: domain.ProtocolChat,
					Status: domain.ProbeFailed, ErrorCode: "upstream_model_not_found",
				}); err != nil {
					t.Fatalf("upsert probe: %v", err)
				}
			},
		},
		{
			name:   "rate unknown",
			reason: domain.ReasonRateUnknown,
			mutate: func(_ *testing.T, _ *fixture, in *Input) {
				in.Key.MinRate = ratePtr(0.5)
			},
		},
		{
			name:   "rate below minimum",
			reason: domain.ReasonRateBelowMinimum,
			mutate: func(t *testing.T, f *fixture, in *Input) {
				if err := f.store.PutTokenSettings(context.Background(), f.token.ID,
					domain.TokenGatewaySettings{BillingMode: domain.BillingBalance, ManualRate: ratePtr(0.2)}); err != nil {
					t.Fatalf("put token settings: %v", err)
				}
				in.Key.MinRate = ratePtr(0.5)
			},
		},
		{
			name:   "model manually disabled",
			reason: domain.ReasonModelManuallyDisabled,
			mutate: func(t *testing.T, f *fixture, _ *Input) {
				if err := f.store.SetTokenModelsEnabled(context.Background(), f.token.ID, []string{f.model}, false); err != nil {
					t.Fatalf("disable model: %v", err)
				}
			},
		},
		{
			name:   "request cost limit",
			reason: domain.ReasonRequestCostLimit,
			mutate: func(_ *testing.T, _ *fixture, in *Input) {
				in.Key.MaxRequestMicro = i64ptr(1000)
			},
		},
		{
			name:   "budget exceeded",
			reason: domain.ReasonBudgetExceeded,
			mutate: func(_ *testing.T, _ *fixture, in *Input) {
				in.Key.BudgetMicro = i64ptr(1500)
			},
		},
		{
			name:   "budget requires known price",
			reason: domain.ReasonBudgetRequiresKnownPrice,
			mutate: func(t *testing.T, f *fixture, in *Input) {
				// 价格未知（不配置价格）→ 预算无法核对。
				if err := f.store.UpdateChannelSettings(context.Background(), f.channel.ID, domain.ChannelGatewaySettings{
					Protocol:  domain.ProtocolChat,
					Protocols: []string{domain.ProtocolChat},
				}); err != nil {
					t.Fatalf("update channel settings: %v", err)
				}
				in.Key.BudgetMicro = i64ptr(1_000_000)
			},
		},
		{
			name:   "already attempted",
			reason: domain.ReasonAlreadyAttempted,
			mutate: func(_ *testing.T, f *fixture, in *Input) {
				in.Attempted = map[string]bool{domain.CandidateKey(f.channel.ID, domain.ProtocolChat): true}
			},
		},
		{
			name:   "concurrency full",
			reason: domain.ReasonConcurrencyFull,
			mutate: func(_ *testing.T, f *fixture, in *Input) {
				in.BusyTokens = map[int64]bool{f.token.ID: true}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			in := f.input()
			tc.mutate(t, f, &in)
			if got := f.planReason(t, in); got != tc.reason {
				t.Fatalf("reason = %q, want %q", got, tc.reason)
			}
		})
	}
}

func ratePtr(v float64) *float64 { return &v }

func TestPlanKeyDisabled(t *testing.T) {
	f := newFixture(t)
	in := f.input()
	in.Key.Enabled = false
	if got := f.planReason(t, in); got != domain.ReasonKeyDisabled {
		t.Fatalf("reason = %q, want %q", got, domain.ReasonKeyDisabled)
	}
}

func TestPlanPriceExpiredIsUnknown(t *testing.T) {
	f := newFixture(t)
	in := f.input()
	in.Key.BudgetMicro = i64ptr(1_000_000)
	expired := f.now.Add(-time.Hour)
	if err := f.store.UpdateChannelSettings(context.Background(), f.channel.ID, domain.ChannelGatewaySettings{
		Protocol:         domain.ProtocolChat,
		Protocols:        []string{domain.ProtocolChat},
		InputPriceMicro:  i64ptr(1_000_000),
		OutputPriceMicro: i64ptr(2_000_000),
		PriceValidUntil:  &expired,
	}); err != nil {
		t.Fatalf("update channel settings: %v", err)
	}
	// FR-RT-009：价格过期视为未知，不能参与预占。
	if got := f.planReason(t, in); got != domain.ReasonBudgetRequiresKnownPrice {
		t.Fatalf("reason = %q, want %q", got, domain.ReasonBudgetRequiresKnownPrice)
	}
}

func TestPlanAllCoolingFallback(t *testing.T) {
	f := newFixture(t)
	if err := f.store.SetCooldown(context.Background(), "token:"+itoaTest64(f.token.ID), f.now.Add(10*time.Minute), "upstream_unauthorized"); err != nil {
		t.Fatalf("set cooldown: %v", err)
	}
	plan := f.plan(t, f.input())
	if len(plan.Candidates) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(plan.Candidates))
	}
	if plan.Candidates[0].Reason != domain.ReasonAllCoolingFallback {
		t.Fatalf("reason = %q, want all_cooling_fallback (FR-RT-018)", plan.Candidates[0].Reason)
	}
	if !plan.Degraded {
		t.Fatal("plan must be marked degraded on all-cooling fallback")
	}
	if _, ok := plan.First(); ok {
		t.Fatal("fallback candidate must not be reported as eligible")
	}
}

func TestPlanCooldownActiveWithoutFallbackWhenOtherEligible(t *testing.T) {
	f := newFixtureWithChannels(t, 2)
	// 第一条渠道被冷却，第二条仍可用 → 不降级。
	if err := f.store.SetCooldown(context.Background(), "channel:"+itoaTest64(f.route.Channels[0].ID), f.now.Add(10*time.Minute), "upstream_temporary_failure"); err != nil {
		t.Fatalf("set cooldown: %v", err)
	}
	plan := f.plan(t, f.input())
	reasons := map[string]int{}
	for _, c := range plan.Candidates {
		reasons[c.Reason]++
	}
	if reasons[domain.ReasonEligible] != 1 || reasons[domain.ReasonCooldownActive] != 1 {
		t.Fatalf("unexpected reasons: %v", reasons)
	}
	if plan.Degraded {
		t.Fatal("plan must not be degraded when another channel is eligible")
	}
	candidate, ok := plan.First()
	if !ok {
		t.Fatal("expected an eligible candidate")
	}
	if candidate.ChannelID == f.route.Channels[0].ID {
		t.Fatal("cooling channel must not be selected while another is eligible")
	}
}

func TestPlanRoundRobinRotatesWithinLayer(t *testing.T) {
	f := newFixtureWithChannels(t, 3)
	if _, err := f.store.UpdateRouteSettings(context.Background(), f.route.ID,
		domain.RouteGatewaySettings{Strategy: domain.StrategyRoundRobin}, 0); err != nil {
		t.Fatalf("update route settings: %v", err)
	}

	first := make([]int64, 0, 3)
	for i := 0; i < 3; i++ {
		plan := f.plan(t, f.input())
		candidate, ok := plan.First()
		if !ok {
			t.Fatalf("plan %d has no eligible candidate", i)
		}
		first = append(first, candidate.ChannelID)
	}
	// 同一优先级层内按请求次数轮转，三次覆盖三个不同渠道（FR-RT-011）。
	seen := map[int64]bool{}
	for _, id := range first {
		if seen[id] {
			t.Fatalf("round robin repeated channel %d in %v", id, first)
		}
		seen[id] = true
	}
}

func TestPlanPriorityKeepsStableOrder(t *testing.T) {
	f := newFixtureWithChannels(t, 3)
	ctx := context.Background()
	// 把第二个渠道放到更高优先层（数字小的先用）。
	if err := f.store.UpdateChannelSettings(ctx, f.route.Channels[1].ID, domain.ChannelGatewaySettings{
		Protocol: domain.ProtocolChat, Protocols: []string{domain.ProtocolChat},
	}); err != nil {
		t.Fatalf("update channel settings: %v", err)
	}
	route, err := f.store.GetRoute(ctx, f.route.ID)
	if err != nil {
		t.Fatalf("reload route: %v", err)
	}
	plan := f.plan(t, f.input())
	if plan.Candidates[0].Priority > plan.Candidates[len(plan.Candidates)-1].Priority {
		t.Fatal("candidates must be sorted by priority ascending")
	}
	_ = route
}

func TestPlanCostFirstSortsByEstimate(t *testing.T) {
	f := newFixtureWithChannels(t, 2)
	ctx := context.Background()
	// 第二条渠道更便宜。
	if err := f.store.UpdateChannelSettings(ctx, f.route.Channels[1].ID, domain.ChannelGatewaySettings{
		Protocol:         domain.ProtocolChat,
		Protocols:        []string{domain.ProtocolChat},
		InputPriceMicro:  i64ptr(1),
		OutputPriceMicro: i64ptr(1),
	}); err != nil {
		t.Fatalf("update channel settings: %v", err)
	}
	if _, err := f.store.UpdateRouteSettings(ctx, f.route.ID,
		domain.RouteGatewaySettings{Strategy: domain.StrategyCostFirst}, 0); err != nil {
		t.Fatalf("update route settings: %v", err)
	}
	plan := f.plan(t, f.input())
	candidate, ok := plan.First()
	if !ok {
		t.Fatal("expected eligible candidate")
	}
	if candidate.ChannelID != f.route.Channels[1].ID {
		t.Fatalf("cost_first picked channel %d, want cheapest %d", candidate.ChannelID, f.route.Channels[1].ID)
	}
}

func TestPlanStrategyOverrideByKey(t *testing.T) {
	f := newFixtureWithChannels(t, 2)
	in := f.input()
	in.Key.Strategy = domain.StrategyRoundRobin
	first := f.plan(t, in)
	second := f.plan(t, in)
	a, _ := first.First()
	b, _ := second.First()
	if a.ChannelID == b.ChannelID {
		t.Fatalf("key strategy override should rotate, got %d twice", a.ChannelID)
	}
}

func TestEstimateMicro(t *testing.T) {
	t.Run("unknown when either price missing", func(t *testing.T) {
		if got, overflow := estimateMicro(10, 10, nil, i64ptr(1)); got != nil || overflow {
			t.Fatalf("got %v overflow=%v, want nil/false", got, overflow)
		}
	})
	t.Run("ceil per component", func(t *testing.T) {
		got, overflow := estimateMicro(1, 1, i64ptr(1), i64ptr(1))
		if overflow || got == nil || *got != 2 {
			t.Fatalf("got %v overflow=%v, want 2", got, overflow)
		}
	})
	t.Run("zero tokens", func(t *testing.T) {
		got, overflow := estimateMicro(0, 0, i64ptr(1_000_000), i64ptr(1_000_000))
		if overflow || got == nil || *got != 0 {
			t.Fatalf("got %v overflow=%v, want 0", got, overflow)
		}
	})
	t.Run("overflow", func(t *testing.T) {
		if _, overflow := estimateMicro(1<<62, 1, i64ptr(1<<40), i64ptr(1)); !overflow {
			t.Fatal("expected overflow flag")
		}
	})
}

func TestRoundRobinCounterIsPerRoute(t *testing.T) {
	rr := NewRoundRobin()
	if got := rr.Next(1); got != 0 {
		t.Fatalf("first = %d, want 0", got)
	}
	if got := rr.Next(1); got != 1 {
		t.Fatalf("second = %d, want 1", got)
	}
	if got := rr.Next(2); got != 0 {
		t.Fatalf("other route first = %d, want 0", got)
	}
}

func itoaTest64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for v > 0 {
		pos--
		buf[pos] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[pos:])
}
