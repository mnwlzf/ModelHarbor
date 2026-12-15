package routing

import (
	"context"
	"math"
	"strconv"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// ----------------------------- 统计口径（FR-RT-011） -----------------------------

func TestPlanStatsCounting(t *testing.T) {
	f := newFixture(t)
	f.setStrategy(t, domain.StrategyStable, false)
	ch := f.channel
	model := f.model

	// 计入：成功 3 条（TTFT 100 / 0 / 300）；failed 且 network/timeout/upstream_error(500) 3 条；
	// outcome_unknown 2 条。其余为不计入的渠道级/本地原因或上游明确拒绝。
	f.seedAttempt(t, ch, 0, domain.ProtocolChat, model, attemptStatusSucceeded, "", 200, 100)
	f.seedAttempt(t, ch, 1, domain.ProtocolChat, model, attemptStatusSucceeded, "", 200, 0)
	f.seedAttempt(t, ch, 2, domain.ProtocolChat, model, attemptStatusSucceeded, "", 200, 300)
	f.seedAttempt(t, ch, 3, domain.ProtocolChat, model, attemptStatusFailed, "network", 502, 0)
	f.seedAttempt(t, ch, 4, domain.ProtocolChat, model, attemptStatusFailed, "timeout", 504, 0)
	f.seedAttempt(t, ch, 5, domain.ProtocolChat, model, attemptStatusFailed, "upstream_error", 500, 0)
	// 失败但带 TTFT：计入样本，但不进 AverageTTFTMs（只统计成功尝试的实报首响应时间）。
	f.seedAttempt(t, ch, 6, domain.ProtocolChat, model, attemptStatusFailed, "network", 502, 777)
	// 400/404/422 是上游明确拒绝，不计。
	f.seedAttempt(t, ch, 7, domain.ProtocolChat, model, attemptStatusFailed, "upstream_error", 400, 0)
	f.seedAttempt(t, ch, 8, domain.ProtocolChat, model, attemptStatusFailed, "upstream_error", 404, 0)
	f.seedAttempt(t, ch, 9, domain.ProtocolChat, model, attemptStatusFailed, "upstream_error", 422, 0)
	// 渠道级/本地原因不计。
	f.seedAttempt(t, ch, 10, domain.ProtocolChat, model, attemptStatusFailed, "auth", 401, 0)
	f.seedAttempt(t, ch, 11, domain.ProtocolChat, model, attemptStatusFailed, "rate_limit", 429, 0)
	f.seedAttempt(t, ch, 12, domain.ProtocolChat, model, attemptStatusFailed, "protocol_unsupported", 404, 0)
	f.seedAttempt(t, ch, 13, domain.ProtocolChat, model, attemptStatusFailed, "upstream_rejected", 400, 0)
	f.seedAttempt(t, ch, 14, domain.ProtocolChat, model, attemptStatusFailed, "credential", 0, 0)
	f.seedAttempt(t, ch, 15, domain.ProtocolChat, model, attemptStatusFailed, "capacity", 0, 0)
	f.seedAttempt(t, ch, 16, domain.ProtocolChat, model, "cancelled", "cancelled", 499, 0)
	f.seedAttempt(t, ch, 17, domain.ProtocolChat, model, attemptStatusFailed, "storage", 0, 0)
	// outcome_unknown 计入（失败），即使 HTTP 状态不同。
	f.seedAttempt(t, ch, 18, domain.ProtocolChat, model, attemptStatusOutcomeUnknown, "timeout", 0, 0)
	f.seedAttempt(t, ch, 19, domain.ProtocolChat, model, attemptStatusOutcomeUnknown, "invalid_response", 502, 0)
	// 其它 (upstreamProtocol, upstreamModel) 不计入本候选。
	f.seedAttempt(t, ch, 20, domain.ProtocolMessages, model, attemptStatusSucceeded, "", 200, 999)
	f.seedAttempt(t, ch, 21, domain.ProtocolChat, "other-model", attemptStatusSucceeded, "", 200, 888)
	f.seedAttempt(t, ch, 22, domain.ProtocolChat, "other-model", attemptStatusFailed, "network", 502, 0)

	plan := f.plan(t, f.input())
	if len(plan.Candidates) != 1 {
		t.Fatalf("want 1 candidate, got %v", candidateReasons(plan.Candidates))
	}
	candidate := plan.Candidates[0]
	if candidate.Reason != domain.ReasonEligible {
		t.Fatalf("reason = %q, want eligible", candidate.Reason)
	}
	// 计入：成功 3 + failed 4（network×2、timeout、upstream_error 500）+ outcome_unknown 2 = 9。
	wantSamples := 9
	wantRate := float64(3+successPriorSuccess) / float64(wantSamples+successPriorTotal)
	if candidate.Samples != wantSamples {
		t.Fatalf("samples = %d, want %d", candidate.Samples, wantSamples)
	}
	if math.Abs(candidate.SuccessRate-wantRate) > 1e-12 {
		t.Fatalf("successRate = %v, want %v", candidate.SuccessRate, wantRate)
	}
	if candidate.AverageTTFTMs != 200 {
		t.Fatalf("averageTtftMs = %v, want 200", candidate.AverageTTFTMs)
	}
}

func TestPlanColdStartSuccessRate(t *testing.T) {
	f := newFixture(t)
	f.setStrategy(t, domain.StrategyStable, false)
	plan := f.plan(t, f.input())
	candidate := plan.Candidates[0]
	if candidate.Samples != 0 {
		t.Fatalf("samples = %d, want 0", candidate.Samples)
	}
	if candidate.SuccessRate != 0.95 {
		t.Fatalf("successRate = %v, want 0.95 (19/20 cold-start prior)", candidate.SuccessRate)
	}
	if candidate.AverageTTFTMs != 0 {
		t.Fatalf("averageTtftMs = %v, want 0 (no samples)", candidate.AverageTTFTMs)
	}
	if candidate.Score <= 0 {
		t.Fatalf("stable_first should populate Score, got %v", candidate.Score)
	}
}

// TestPlanPriorityDoesNotLoadStats 验证统计只在需要时查询：priority/round_robin/fair_share
// 不读历史统计，候选不带统计字段（避免无谓查询）。
func TestPlanPriorityDoesNotLoadStats(t *testing.T) {
	f := newFixture(t)
	f.seedAttempt(t, f.channel, 0, domain.ProtocolChat, f.model, attemptStatusSucceeded, "", 200, 100)
	plan := f.plan(t, f.input())
	candidate := plan.Candidates[0]
	if candidate.Samples != 0 || candidate.SuccessRate != 0 || candidate.AverageTTFTMs != 0 || candidate.Score != 0 {
		t.Fatalf("priority strategy must not load stats: %+v", candidate)
	}
}

// TestPlanStableFirstOrdering 覆盖 FR-RT-011：SuccessRate 降序 → Samples 降序 → Score 降序。
func TestPlanStableFirstOrdering(t *testing.T) {
	t.Run("success rate first", func(t *testing.T) {
		f := newFixtureWithChannels(t, 3)
		f.setStrategy(t, domain.StrategyStable, false)
		channels := f.route.Channels
		// ch0：5 成功 → 24/25 = 0.96；ch1：5 失败 → 19/25 = 0.76；ch2：冷启动 → 19/20 = 0.95。
		for i := 0; i < 5; i++ {
			f.seedAttempt(t, channels[0], i, domain.ProtocolChat, f.model, attemptStatusSucceeded, "", 200, 0)
			f.seedAttempt(t, channels[1], i, domain.ProtocolChat, f.model, attemptStatusFailed, "network", 502, 0)
		}
		plan := f.plan(t, f.input())
		if len(plan.Candidates) != 3 {
			t.Fatalf("want 3 candidates, got %d", len(plan.Candidates))
		}
		gotOrder := []int64{plan.Candidates[0].ChannelID, plan.Candidates[1].ChannelID, plan.Candidates[2].ChannelID}
		wantOrder := []int64{channels[0].ID, channels[2].ID, channels[1].ID}
		for i := range wantOrder {
			if gotOrder[i] != wantOrder[i] {
				t.Fatalf("order = %v, want %v (0.96 > 0.95 > 0.76)", gotOrder, wantOrder)
			}
		}
		if plan.Candidates[0].Samples != 5 || plan.Candidates[0].SuccessRate != 0.96 {
			t.Fatalf("ch0 stats wrong: %+v", plan.Candidates[0])
		}
		if plan.Candidates[2].Samples != 5 || plan.Candidates[2].SuccessRate != 0.76 {
			t.Fatalf("ch1 stats wrong: %+v", plan.Candidates[2])
		}
	})

	t.Run("samples tiebreak at equal success rate", func(t *testing.T) {
		f := newFixtureWithChannels(t, 2)
		f.setStrategy(t, domain.StrategyStable, false)
		channels := f.route.Channels
		// ch1：19 成功 + 1 失败 → (19+19)/(20+20) = 0.95，样本 20；ch0 冷启动 0.95，样本 0。
		for i := 0; i < 19; i++ {
			f.seedAttempt(t, channels[1], i, domain.ProtocolChat, f.model, attemptStatusSucceeded, "", 200, 0)
		}
		f.seedAttempt(t, channels[1], 19, domain.ProtocolChat, f.model, attemptStatusFailed, "network", 502, 0)
		plan := f.plan(t, f.input())
		if plan.Candidates[0].ChannelID != channels[1].ID {
			t.Fatalf("samples tiebreak failed: first = %d, want %d", plan.Candidates[0].ChannelID, channels[1].ID)
		}
		if math.Abs(plan.Candidates[0].SuccessRate-plan.Candidates[1].SuccessRate) > 1e-12 {
			t.Fatalf("rates should tie at 0.95: %v vs %v", plan.Candidates[0].SuccessRate, plan.Candidates[1].SuccessRate)
		}
		if plan.Candidates[0].Samples != 20 || plan.Candidates[1].Samples != 0 {
			t.Fatalf("samples wrong: %d vs %d", plan.Candidates[0].Samples, plan.Candidates[1].Samples)
		}
	})

	t.Run("score tiebreak at equal rate and samples", func(t *testing.T) {
		f := newFixtureWithChannels(t, 2)
		ctx := context.Background()
		channels := f.route.Channels
		// 两条渠道都冷启动（0.95/0 样本），ch0 价格更高 → 综合分更低。
		if err := f.store.UpdateChannelSettings(ctx, channels[0].ID, domain.ChannelGatewaySettings{
			Protocol: domain.ProtocolChat, Protocols: []string{domain.ProtocolChat},
			InputPriceMicro: i64ptr(10_000_000), OutputPriceMicro: i64ptr(10_000_000),
		}); err != nil {
			t.Fatalf("update channel settings: %v", err)
		}
		f.setStrategy(t, domain.StrategyStable, false)
		plan := f.plan(t, f.input())
		if plan.Candidates[0].ChannelID != channels[1].ID {
			t.Fatalf("score tiebreak failed: first = %d, want cheaper %d", plan.Candidates[0].ChannelID, channels[1].ID)
		}
		if !(plan.Candidates[0].Score > plan.Candidates[1].Score) {
			t.Fatalf("cheaper score %v should exceed expensive %v", plan.Candidates[0].Score, plan.Candidates[1].Score)
		}
	})
}

// ----------------------------- cost_first 门槛与排序（FR-RT-014） -----------------------------

func TestPlanCostFirstGate(t *testing.T) {
	t.Run("unknown price yields cost_requires_known_price", func(t *testing.T) {
		f := newFixture(t)
		if err := f.store.UpdateChannelSettings(context.Background(), f.channel.ID, domain.ChannelGatewaySettings{
			Protocol: domain.ProtocolChat, Protocols: []string{domain.ProtocolChat},
		}); err != nil {
			t.Fatalf("update channel settings: %v", err)
		}
		f.setStrategy(t, domain.StrategyCostFirst, false)
		plan := f.plan(t, f.input())
		if got := plan.Candidates[0].Reason; got != domain.ReasonCostRequiresKnownPrice {
			t.Fatalf("reason = %q, want %q", got, domain.ReasonCostRequiresKnownPrice)
		}
		if _, ok := plan.First(); ok {
			t.Fatal("cost-gated candidate must not be eligible")
		}
	})

	t.Run("success rate below floor yields cost_reliability_below_floor", func(t *testing.T) {
		f := newFixture(t)
		// 2 次失败 → (0+19)/(2+20) = 0.8636 < 0.90。
		f.seedAttempt(t, f.channel, 0, domain.ProtocolChat, f.model, attemptStatusFailed, "network", 502, 0)
		f.seedAttempt(t, f.channel, 1, domain.ProtocolChat, f.model, attemptStatusFailed, "timeout", 504, 0)
		f.setStrategy(t, domain.StrategyCostFirst, false)
		plan := f.plan(t, f.input())
		candidate := plan.Candidates[0]
		if candidate.Reason != domain.ReasonCostReliabilityBelowFloor {
			t.Fatalf("reason = %q, want %q", candidate.Reason, domain.ReasonCostReliabilityBelowFloor)
		}
		if candidate.Samples != 2 || math.Abs(candidate.SuccessRate-19.0/22.0) > 1e-12 {
			t.Fatalf("stats wrong: samples=%d rate=%v", candidate.Samples, candidate.SuccessRate)
		}
	})

	t.Run("single failure stays above floor and is eligible", func(t *testing.T) {
		f := newFixture(t)
		// 1 次失败 → (0+19)/(1+20) = 0.9048 ≥ 0.90。
		f.seedAttempt(t, f.channel, 0, domain.ProtocolChat, f.model, attemptStatusFailed, "network", 502, 0)
		f.setStrategy(t, domain.StrategyCostFirst, false)
		plan := f.plan(t, f.input())
		if plan.Candidates[0].Reason != domain.ReasonEligible {
			t.Fatalf("reason = %q, want eligible (0.9048 ≥ 0.90)", plan.Candidates[0].Reason)
		}
	})

	t.Run("cold start passes the floor", func(t *testing.T) {
		f := newFixture(t)
		f.setStrategy(t, domain.StrategyCostFirst, false)
		plan := f.plan(t, f.input())
		if plan.Candidates[0].Reason != domain.ReasonEligible || plan.Candidates[0].SuccessRate != 0.95 {
			t.Fatalf("cold start should be eligible with 0.95: %+v", plan.Candidates[0])
		}
	})

	t.Run("key strategy override applies cost gate", func(t *testing.T) {
		f := newFixture(t)
		if err := f.store.UpdateChannelSettings(context.Background(), f.channel.ID, domain.ChannelGatewaySettings{
			Protocol: domain.ProtocolChat, Protocols: []string{domain.ProtocolChat},
		}); err != nil {
			t.Fatalf("update channel settings: %v", err)
		}
		in := f.input()
		in.Key.Strategy = domain.StrategyCostFirst // FR-RT-019
		plan := f.plan(t, in)
		if got := plan.Candidates[0].Reason; got != domain.ReasonCostRequiresKnownPrice {
			t.Fatalf("reason = %q, want %q", got, domain.ReasonCostRequiresKnownPrice)
		}
	})

	t.Run("equal estimate ties by success rate desc", func(t *testing.T) {
		f := newFixtureWithChannels(t, 2)
		f.setStrategy(t, domain.StrategyCostFirst, false)
		channels := f.route.Channels
		// 两渠道估计费用相同（夹具同价）；ch1 有 1 次成功 → 20/21 ≈ 0.9524 > ch0 冷启动 0.95。
		f.seedAttempt(t, channels[1], 0, domain.ProtocolChat, f.model, attemptStatusSucceeded, "", 200, 0)
		plan := f.plan(t, f.input())
		if len(plan.Candidates) != 2 || plan.Candidates[0].Reason != domain.ReasonEligible {
			t.Fatalf("unexpected plan: %v", candidateReasons(plan.Candidates))
		}
		if plan.Candidates[0].ChannelID != channels[1].ID {
			t.Fatalf("cost tie should pick higher success rate: first = %d, want %d", plan.Candidates[0].ChannelID, channels[1].ID)
		}
		if !(plan.Candidates[0].SuccessRate > plan.Candidates[1].SuccessRate) {
			t.Fatalf("success rate tiebreak wrong: %v vs %v", plan.Candidates[0].SuccessRate, plan.Candidates[1].SuccessRate)
		}
	})
}

// ----------------------------- balanced（FR-RT-011） -----------------------------

func TestBalancedScore(t *testing.T) {
	est20k := i64ptr(20000)
	zero := i64ptr(0)
	cases := []struct {
		name        string
		rate        float64
		est         *int64
		ttft        float64
		inflight    int
		concurrency int
		want        float64
	}{
		{
			// 0.5·1 + 0.25·0.4 + 0.10·0.5 + 0.15·1
			name: "unknown price and no ttft", rate: 1, est: nil, ttft: 0, want: 0.5 + 0.1 + 0.05 + 0.15,
		},
		{
			// 0 + 0.25·0.5 + 0.10·0.5 + 0.15·(1-0.5)
			name: "known price, ttft and load", rate: 0, est: est20k, ttft: 1000, inflight: 2, concurrency: 4,
			want: 0 + 0.125 + 0.05 + 0.075,
		},
		{
			// load 超过上限时 max(0, 1-load) = 0。
			name: "load over capacity clamps to zero", rate: 1, est: zero, ttft: 0, inflight: 5, concurrency: 4,
			want: 0.5 + 0.25 + 0.05,
		},
		{
			// 并发上限为 0 时负载按 0 处理。
			name: "no concurrency limit means zero load", rate: 1, est: zero, ttft: 0, inflight: 5, concurrency: 0,
			want: 0.5 + 0.25 + 0.05 + 0.15,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := balancedScore(tc.rate, tc.est, tc.ttft, tc.inflight, tc.concurrency)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("score = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPlanBalancedCandidateScore(t *testing.T) {
	f := newFixture(t)
	f.setStrategy(t, domain.StrategyBalanced, false)
	plan := f.plan(t, f.input())
	candidate := plan.Candidates[0]
	if candidate.Reason != domain.ReasonEligible {
		t.Fatalf("reason = %q, want eligible", candidate.Reason)
	}
	// 冷启动 0.95；估计费用 1000·1 + 500·2 = 2000；无 TTFT；无在途。
	want := 0.5*math.Pow(0.95, 3) + 0.25*(1/(1+2000.0/20000)) + 0.10*0.5 + 0.15
	if math.Abs(candidate.Score-want) > 1e-9 {
		t.Fatalf("score = %v, want %v", candidate.Score, want)
	}
	if candidate.SuccessRate != 0.95 || candidate.Samples != 0 {
		t.Fatalf("cold start fields wrong: %+v", candidate)
	}

	// 负载项：并发上限 4、在途 2 → load 0.5 → 0.15·0.5 而非 0.15。
	if err := f.store.PutTokenSettings(context.Background(), f.token.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, Concurrency: 4,
	}); err != nil {
		t.Fatalf("put token settings: %v", err)
	}
	in := f.input()
	in.TokenInflight = map[int64]int{f.token.ID: 2}
	plan = f.plan(t, in)
	wantLoaded := 0.5*math.Pow(0.95, 3) + 0.25*(1/(1+2000.0/20000)) + 0.10*0.5 + 0.15*0.5
	if math.Abs(plan.Candidates[0].Score-wantLoaded) > 1e-9 {
		t.Fatalf("loaded score = %v, want %v", plan.Candidates[0].Score, wantLoaded)
	}
}

func TestPlanBalancedSiteWeightedRotation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	// 站点 1（基础渠道）权重 3；站点 2 权重 1；两者价格/状态相同 → 同分。
	if err := f.store.UpdateChannelSettings(ctx, f.channel.ID, domain.ChannelGatewaySettings{
		Protocol: domain.ProtocolChat, Protocols: []string{domain.ProtocolChat},
		InputPriceMicro: i64ptr(1_000_000), OutputPriceMicro: i64ptr(2_000_000), Weight: 3,
	}); err != nil {
		t.Fatalf("update channel 1: %v", err)
	}
	site2 := f.newSite(t, "site-2")
	account2 := f.newAccount(t, site2.ID, "account-2")
	token2 := f.newToken(t, account2.ID, "key-2")
	f.addEvidence(t, token2.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
	f.addProbe(t, token2.ID, domain.ProtocolChat, false)
	channel2 := f.addChannel(t, token2.ID, f.model, 0, domain.ChannelGatewaySettings{
		Protocol: domain.ProtocolChat, Protocols: []string{domain.ProtocolChat},
		InputPriceMicro: i64ptr(1_000_000), OutputPriceMicro: i64ptr(2_000_000), Weight: 1,
	})
	f.setStrategy(t, domain.StrategyBalanced, false)

	got := make([]int64, 0, 4)
	for i := 0; i < 4; i++ {
		plan := f.plan(t, f.input())
		first, ok := plan.First()
		if !ok {
			t.Fatalf("plan %d has no eligible candidate: %v", i, candidateReasons(plan.Candidates))
		}
		got = append(got, first.ChannelID)
	}
	// 平滑加权轮转（固定点 ×1000）在 3:1 权重下四次的选中序列是 重、重、轻、重。
	want := []int64{f.channel.ID, f.channel.ID, channel2.ID, f.channel.ID}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("weighted site rotation = %v, want %v", got, want)
		}
	}
}

func TestPlanBalancedSiteGlobalWeight(t *testing.T) {
	f := newFixture(t)
	// FR-RT-008：站点 globalWeight 与渠道 weight 共同参与站点加权轮转。
	if err := f.store.UpdateSiteFields(context.Background(), f.site.ID, f.site.Name, f.site.BaseURL,
		domain.SiteOptions{GlobalWeight: 2}); err != nil {
		t.Fatalf("update site fields: %v", err)
	}
	site2 := f.newSite(t, "site-2")
	channel2 := addSiteChannel(t, f, site2, "account-2", 0)
	f.setStrategy(t, domain.StrategyBalanced, false)

	got := make([]int64, 0, 3)
	for i := 0; i < 3; i++ {
		plan := f.plan(t, f.input())
		candidate, ok := plan.First()
		if !ok {
			t.Fatalf("plan %d has no eligible candidate", i)
		}
		got = append(got, candidate.ChannelID)
	}
	want := []int64{f.channel.ID, channel2.ID, f.channel.ID}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("globalWeight site rotation = %v, want %v", got, want)
		}
	}
}

func TestPlanBalancedAccountRotation(t *testing.T) {
	f := newFixture(t)
	// 同一站点两个账号（各一个 Key / 渠道），同分 → 账号轮转。
	account2 := f.newAccount(t, f.site.ID, "account-2")
	token2 := f.newToken(t, account2.ID, "key-2")
	f.addEvidence(t, token2.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
	f.addProbe(t, token2.ID, domain.ProtocolChat, false)
	channel2 := f.addChannel(t, token2.ID, f.model, 0, chatChannelSettings(domain.ProtocolChat))
	f.setStrategy(t, domain.StrategyBalanced, false)

	first := make([]int64, 0, 2)
	for i := 0; i < 2; i++ {
		plan := f.plan(t, f.input())
		candidate, ok := plan.First()
		if !ok {
			t.Fatalf("plan %d has no eligible candidate", i)
		}
		first = append(first, candidate.ChannelID)
	}
	if first[0] == first[1] {
		t.Fatalf("balanced should rotate accounts within a site, got %d twice", first[0])
	}
	if first[0] != f.channel.ID || first[1] != channel2.ID {
		t.Fatalf("account rotation = %v, want [%d %d]", first, f.channel.ID, channel2.ID)
	}
}

func TestPlanBalancedTokenRotation(t *testing.T) {
	f := newFixtureWithChannels(t, 2)
	f.setStrategy(t, domain.StrategyBalanced, false)
	channels := f.route.Channels
	first := make([]int64, 0, 2)
	for i := 0; i < 2; i++ {
		plan := f.plan(t, f.input())
		candidate, ok := plan.First()
		if !ok {
			t.Fatalf("plan %d has no eligible candidate", i)
		}
		first = append(first, candidate.ChannelID)
	}
	// 同一站点/账号、同分：按 Key 轮转覆盖两个渠道。
	seen := map[int64]bool{}
	for _, id := range first {
		if seen[id] {
			t.Fatalf("balanced should rotate keys, got %d twice", id)
		}
		seen[id] = true
	}
	if !seen[channels[0].ID] || !seen[channels[1].ID] {
		t.Fatalf("balanced token rotation missed a channel: %v", first)
	}
}

// ----------------------------- 分层轮转 / fair_share / priority -----------------------------

// addSiteChannel 在给定站点/账号下新建 Key 与原生 chat 渠道（非加权默认价格）。
func addSiteChannel(t *testing.T, f *fixture, site domain.Site, accountName string, priority int) domain.RouteChannel {
	t.Helper()
	account := f.newAccount(t, site.ID, accountName)
	token := f.newToken(t, account.ID, accountName+"-key")
	f.addEvidence(t, token.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
	f.addProbe(t, token.ID, domain.ProtocolChat, false)
	return f.addChannel(t, token.ID, f.model, priority, chatChannelSettings(domain.ProtocolChat))
}

// TestRoundRobinCursorKeys 验证游标键按 (routeID, strategy, priority 层, 作用域) 隔离，
// 且保留 Next(routeID) 兼容接口（FR-RT-011）。
func TestRoundRobinCursorKeys(t *testing.T) {
	rr := NewRoundRobin()
	// 兼容接口：按路由隔离。
	if got := rr.Next(7); got != 0 {
		t.Fatalf("Next(7) first = %d, want 0", got)
	}
	if got := rr.Next(7); got != 1 {
		t.Fatalf("Next(7) second = %d, want 1", got)
	}
	if got := rr.Next(8); got != 0 {
		t.Fatalf("Next(8) first = %d, want 0", got)
	}

	siteKey := cursorKey(7, domain.StrategyRoundRobin, 0, "site")
	if got := rr.NextKey(siteKey); got != 0 {
		t.Fatalf("site cursor first = %d, want 0", got)
	}
	if got := rr.NextKey(siteKey); got != 1 {
		t.Fatalf("site cursor second = %d, want 1", got)
	}
	// 不同策略、不同 priority 层、不同路由互不影响。
	if got := rr.NextKey(cursorKey(7, domain.StrategyFairShare, 0, "site")); got != 0 {
		t.Fatalf("fair_share cursor should be independent, got %d", got)
	}
	if got := rr.NextKey(cursorKey(7, domain.StrategyRoundRobin, 1, "site")); got != 0 {
		t.Fatalf("priority layer cursor should be independent, got %d", got)
	}
	if got := rr.NextKey(cursorKey(8, domain.StrategyRoundRobin, 0, "site")); got != 0 {
		t.Fatalf("other route cursor should be independent, got %d", got)
	}
	// 账号/Key 游标按父级分键。
	accountKey := cursorKey(7, domain.StrategyRoundRobin, 0, "account:1")
	if got := rr.NextKey(accountKey); got != 0 {
		t.Fatalf("account cursor first = %d, want 0", got)
	}
	if got := rr.NextKey(cursorKey(7, domain.StrategyRoundRobin, 0, "account:2")); got != 0 {
		t.Fatalf("other site's account cursor should be independent, got %d", got)
	}
}

// TestPlanPriorityStableOrder 覆盖 FR-RT-011/012：priority 升序分层，同层按 channelId 升序稳定排序。
func TestPlanPriorityStableOrder(t *testing.T) {
	f := newFixture(t)
	ch0b := addSiteChannel(t, f, f.site, "account-b", 0)
	ch1 := addSiteChannel(t, f, f.site, "account-c", 1)
	f.setStrategy(t, domain.StrategyPriority, false)

	plan := f.plan(t, f.input())
	if len(plan.Candidates) != 3 {
		t.Fatalf("want 3 candidates, got %d", len(plan.Candidates))
	}
	got := []int64{plan.Candidates[0].ChannelID, plan.Candidates[1].ChannelID, plan.Candidates[2].ChannelID}
	want := []int64{f.channel.ID, ch0b.ID, ch1.ID}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("priority order = %v, want %v (priority asc, channelId asc)", got, want)
		}
	}
	if plan.Candidates[0].Priority != 0 || plan.Candidates[1].Priority != 0 || plan.Candidates[2].Priority != 1 {
		t.Fatalf("priority values wrong: %d,%d,%d", plan.Candidates[0].Priority,
			plan.Candidates[1].Priority, plan.Candidates[2].Priority)
	}
}

func TestPlanRoundRobinLayered(t *testing.T) {
	t.Run("site rotation", func(t *testing.T) {
		f := newFixture(t)
		site2 := f.newSite(t, "site-2")
		channel2 := addSiteChannel(t, f, site2, "account-2", 0)
		f.setStrategy(t, domain.StrategyRoundRobin, false)

		got := make([]int64, 0, 4)
		for i := 0; i < 4; i++ {
			plan := f.plan(t, f.input())
			candidate, ok := plan.First()
			if !ok {
				t.Fatalf("plan %d has no eligible candidate", i)
			}
			got = append(got, candidate.ChannelID)
		}
		want := []int64{f.channel.ID, channel2.ID, f.channel.ID, channel2.ID}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("site rotation = %v, want %v", got, want)
			}
		}
	})

	t.Run("account rotation", func(t *testing.T) {
		f := newFixture(t)
		account2 := f.newAccount(t, f.site.ID, "account-2")
		token2 := f.newToken(t, account2.ID, "key-2")
		f.addEvidence(t, token2.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		f.addProbe(t, token2.ID, domain.ProtocolChat, false)
		channel2 := f.addChannel(t, token2.ID, f.model, 0, chatChannelSettings(domain.ProtocolChat))
		f.setStrategy(t, domain.StrategyRoundRobin, false)

		first := make([]int64, 0, 2)
		for i := 0; i < 2; i++ {
			plan := f.plan(t, f.input())
			candidate, ok := plan.First()
			if !ok {
				t.Fatalf("plan %d has no eligible candidate", i)
			}
			first = append(first, candidate.ChannelID)
		}
		if first[0] != f.channel.ID || first[1] != channel2.ID {
			t.Fatalf("account rotation = %v, want [%d %d]", first, f.channel.ID, channel2.ID)
		}
	})

	t.Run("priority layer isolation", func(t *testing.T) {
		f := newFixture(t)
		// 基础渠道 priority 0；再加一个 priority 0 与两个 priority 1。
		ch0b := addSiteChannel(t, f, f.site, "account-b", 0)
		ch1a := addSiteChannel(t, f, f.site, "account-c", 1)
		ch1b := addSiteChannel(t, f, f.site, "account-d", 1)
		f.setStrategy(t, domain.StrategyRoundRobin, false)

		layer0 := map[int64]bool{f.channel.ID: true, ch0b.ID: true}
		first := make([]int64, 0, 4)
		for i := 0; i < 4; i++ {
			plan := f.plan(t, f.input())
			if len(plan.Candidates) != 4 {
				t.Fatalf("want 4 candidates, got %d", len(plan.Candidates))
			}
			// 最小可用优先级层（0）始终在前；同层内轮转。
			if plan.Candidates[0].Priority != 0 {
				t.Fatalf("priority 0 layer must stay first: %+v", plan.Candidates[0])
			}
			first = append(first, plan.Candidates[0].ChannelID)
		}
		for _, id := range first {
			if !layer0[id] {
				t.Fatalf("round robin crossed priority layer: chose %d (p1 channels %d,%d)", id, ch1a.ID, ch1b.ID)
			}
		}
		// 同一层内按 Key 轮转：前两次覆盖两个 priority-0 渠道，随后重复。
		if first[0] == first[1] {
			t.Fatalf("round robin should rotate within layer, got %d twice in %v", first[0], first)
		}
		if first[0] != first[2] || first[1] != first[3] {
			t.Fatalf("round robin cycle = %v, want alternation of two channels", first)
		}
	})

	t.Run("cursor advances once per plan", func(t *testing.T) {
		f := newFixtureWithChannels(t, 2)
		f.setStrategy(t, domain.StrategyRoundRobin, false)
		for i := 0; i < 2; i++ {
			_ = f.plan(t, f.input())
		}
		// 每次 Plan 每个用到的游标前进一次（与既有 RoundRobin 语义一致）。
		tokenKey := cursorKey(f.route.ID, domain.StrategyRoundRobin, 0,
			"token:"+strconv.FormatInt(f.account.ID, 10))
		if got := f.planner.RR.NextKey(tokenKey); got != 2 {
			t.Fatalf("token cursor after 2 plans = %d, want 2 (advance once per Plan)", got)
		}
		siteKey := cursorKey(f.route.ID, domain.StrategyRoundRobin, 0, "site")
		if got := f.planner.RR.NextKey(siteKey); got != 2 {
			t.Fatalf("site cursor after 2 plans = %d, want 2", got)
		}
	})

	t.Run("cursor isolated per strategy", func(t *testing.T) {
		f := newFixtureWithChannels(t, 2)
		channels := f.route.Channels
		f.setStrategy(t, domain.StrategyRoundRobin, false)
		first, _ := f.plan(t, f.input()).First()
		second, _ := f.plan(t, f.input()).First()
		if first.ChannelID == second.ChannelID {
			t.Fatalf("round_robin should rotate, got %d twice", first.ChannelID)
		}
		// 切换策略：fair_share 使用独立游标，从第一个渠道重新开始，不继承 round_robin 游标。
		f.setStrategy(t, domain.StrategyFairShare, false)
		fair, _ := f.plan(t, f.input()).First()
		if fair.ChannelID != channels[0].ID {
			t.Fatalf("fair_share cursor should be independent, first = %d, want %d", fair.ChannelID, channels[0].ID)
		}
	})
}

func TestPlanFairShareSites(t *testing.T) {
	f := newFixture(t)
	// 站点 1 有 3 个 Key、站点 2 有 1 个 Key：分层轮转按站点给票，不按 Key 数量摊薄。
	site2 := f.newSite(t, "site-2")
	channel2 := addSiteChannel(t, f, site2, "account-2", 0)
	for _, name := range []string{"account-b", "account-c"} {
		account := f.newAccount(t, f.site.ID, name)
		token := f.newToken(t, account.ID, name+"-key")
		f.addEvidence(t, token.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		f.addProbe(t, token.ID, domain.ProtocolChat, false)
		f.addChannel(t, token.ID, f.model, 0, chatChannelSettings(domain.ProtocolChat))
	}
	f.setStrategy(t, domain.StrategyFairShare, false)

	got := make([]int64, 0, 4)
	for i := 0; i < 4; i++ {
		plan := f.plan(t, f.input())
		candidate, ok := plan.First()
		if !ok {
			t.Fatalf("plan %d has no eligible candidate", i)
		}
		got = append(got, candidate.ChannelID)
	}
	// 站点级轮转：站点 1、站点 2、站点 1、站点 2。
	site1Count, site2Count := 0, 0
	for i, id := range got {
		if id == channel2.ID {
			site2Count++
			if i%2 != 1 {
				t.Fatalf("site-2 should be picked on even plans: %v", got)
			}
			continue
		}
		site1Count++
		if i%2 != 0 {
			t.Fatalf("site-1 should be picked on odd plans: %v", got)
		}
	}
	if site1Count != 2 || site2Count != 2 {
		t.Fatalf("fair_share site split = %d/%d, want 2/2 (%v)", site1Count, site2Count, got)
	}
}

// TestPlanPreviewDoesNotAdvanceRotation 覆盖 FR-RT-010：
// 预演返回与当前游标一致的顺序（下一个真实请求会选到的候选），但不推进轮转游标
// 与 balanced 站点信用；后续真实请求的轮转结果不受预演影响。
func TestPlanPreviewDoesNotAdvanceRotation(t *testing.T) {
	t.Run("round_robin token cursor", func(t *testing.T) {
		f := newFixtureWithChannels(t, 2)
		f.setStrategy(t, domain.StrategyRoundRobin, false)
		channels := f.route.Channels
		previewIn := f.input()
		previewIn.Preview = true

		// 连续预演始终与当前游标一致（下一个真实请求会选 channels[0]），且不推进游标。
		for i := 0; i < 3; i++ {
			plan := f.plan(t, previewIn)
			candidate, ok := plan.First()
			if !ok {
				t.Fatalf("preview %d has no eligible candidate", i)
			}
			if candidate.ChannelID != channels[0].ID {
				t.Fatalf("preview %d picked channel %d, want %d (cursor must not move)",
					i, candidate.ChannelID, channels[0].ID)
			}
		}
		// 真实请求仍按原游标推进：channels[0] → channels[1]。
		first, _ := f.plan(t, f.input()).First()
		second, _ := f.plan(t, f.input()).First()
		if first.ChannelID != channels[0].ID || second.ChannelID != channels[1].ID {
			t.Fatalf("real rotation after previews = %d,%d; want %d,%d",
				first.ChannelID, second.ChannelID, channels[0].ID, channels[1].ID)
		}
		// 预演再次与当前游标一致（下一轮回到 channels[0]）。
		plan := f.plan(t, previewIn)
		if candidate, _ := plan.First(); candidate.ChannelID != channels[0].ID {
			t.Fatalf("preview after 2 real plans picked %d, want %d", candidate.ChannelID, channels[0].ID)
		}
	})

	t.Run("round_robin site cursor", func(t *testing.T) {
		f := newFixture(t)
		site2 := f.newSite(t, "site-2")
		channel2 := addSiteChannel(t, f, site2, "account-2", 0)
		f.setStrategy(t, domain.StrategyRoundRobin, false)
		previewIn := f.input()
		previewIn.Preview = true

		for i := 0; i < 2; i++ {
			candidate, ok := f.plan(t, previewIn).First()
			if !ok {
				t.Fatalf("preview %d has no eligible candidate", i)
			}
			if candidate.ChannelID != f.channel.ID {
				t.Fatalf("preview %d picked site-2 channel %d, want site-1 %d", i, candidate.ChannelID, f.channel.ID)
			}
		}
		first, _ := f.plan(t, f.input()).First()
		second, _ := f.plan(t, f.input()).First()
		if first.ChannelID != f.channel.ID || second.ChannelID != channel2.ID {
			t.Fatalf("site rotation after previews = %d,%d; want %d,%d",
				first.ChannelID, second.ChannelID, f.channel.ID, channel2.ID)
		}
	})

	t.Run("balanced site credit", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		// 站点 1 权重 3、站点 2 权重 1；4 次真实请求的序列为 重、重、轻、重。
		if err := f.store.UpdateChannelSettings(ctx, f.channel.ID, domain.ChannelGatewaySettings{
			Protocol: domain.ProtocolChat, Protocols: []string{domain.ProtocolChat},
			InputPriceMicro: i64ptr(1_000_000), OutputPriceMicro: i64ptr(2_000_000), Weight: 3,
		}); err != nil {
			t.Fatalf("update channel 1: %v", err)
		}
		site2 := f.newSite(t, "site-2")
		account2 := f.newAccount(t, site2.ID, "account-2")
		token2 := f.newToken(t, account2.ID, "key-2")
		f.addEvidence(t, token2.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		f.addProbe(t, token2.ID, domain.ProtocolChat, false)
		channel2 := f.addChannel(t, token2.ID, f.model, 0, domain.ChannelGatewaySettings{
			Protocol: domain.ProtocolChat, Protocols: []string{domain.ProtocolChat},
			InputPriceMicro: i64ptr(1_000_000), OutputPriceMicro: i64ptr(2_000_000), Weight: 1,
		})
		f.setStrategy(t, domain.StrategyBalanced, false)
		previewIn := f.input()
		previewIn.Preview = true

		// 连续预演始终返回当前信用下的下一站点（重站点），且不消耗信用。
		for i := 0; i < 4; i++ {
			candidate, ok := f.plan(t, previewIn).First()
			if !ok {
				t.Fatalf("balanced preview %d has no eligible candidate", i)
			}
			if candidate.ChannelID != f.channel.ID {
				t.Fatalf("balanced preview %d picked %d, want heavy site %d", i, candidate.ChannelID, f.channel.ID)
			}
		}
		got := make([]int64, 0, 4)
		for i := 0; i < 4; i++ {
			candidate, ok := f.plan(t, f.input()).First()
			if !ok {
				t.Fatalf("real plan %d has no eligible candidate", i)
			}
			got = append(got, candidate.ChannelID)
		}
		want := []int64{f.channel.ID, f.channel.ID, channel2.ID, f.channel.ID}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("balanced rotation after previews = %v, want %v", got, want)
			}
		}
	})

	t.Run("balanced account cursor", func(t *testing.T) {
		f := newFixture(t)
		account2 := f.newAccount(t, f.site.ID, "account-2")
		token2 := f.newToken(t, account2.ID, "key-2")
		f.addEvidence(t, token2.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
		f.addProbe(t, token2.ID, domain.ProtocolChat, false)
		channel2 := f.addChannel(t, token2.ID, f.model, 0, chatChannelSettings(domain.ProtocolChat))
		f.setStrategy(t, domain.StrategyBalanced, false)
		previewIn := f.input()
		previewIn.Preview = true

		for i := 0; i < 2; i++ {
			candidate, ok := f.plan(t, previewIn).First()
			if !ok {
				t.Fatalf("preview %d has no eligible candidate", i)
			}
			if candidate.ChannelID != f.channel.ID {
				t.Fatalf("preview %d picked account-2 channel %d, want account-1 %d",
					i, candidate.ChannelID, f.channel.ID)
			}
		}
		first, _ := f.plan(t, f.input()).First()
		second, _ := f.plan(t, f.input()).First()
		if first.ChannelID != f.channel.ID || second.ChannelID != channel2.ID {
			t.Fatalf("account rotation after previews = %d,%d; want %d,%d",
				first.ChannelID, second.ChannelID, f.channel.ID, channel2.ID)
		}
	})
}

func TestPlanBlockedCandidatesComeLast(t *testing.T) {
	f := newFixtureWithChannels(t, 2)
	ctx := context.Background()
	channels := f.route.Channels
	// 渠道 0（priority 0）冷却中；渠道 1（priority 5）可用 → 可用候选必须排在 blocked 之前。
	if err := f.store.SetCooldown(ctx, "channel:"+strconv.FormatInt(channels[0].ID, 10),
		f.now.Add(10*time.Minute), "upstream_temporary_failure"); err != nil {
		t.Fatalf("set cooldown: %v", err)
	}
	// 把渠道 1 的优先级调后：用新渠道替代（UpsertChannel 不改已有优先级）。
	token3 := f.newToken(t, f.account.ID, "key-3")
	f.addEvidence(t, token3.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported, time.Time{})
	f.addProbe(t, token3.ID, domain.ProtocolChat, false)
	chHigh := f.addChannel(t, token3.ID, f.model, 5, chatChannelSettings(domain.ProtocolChat))
	f.setStrategy(t, domain.StrategyPriority, false)

	plan := f.plan(t, f.input())
	if len(plan.Candidates) != 3 {
		t.Fatalf("want 3 candidates, got %v", candidateReasons(plan.Candidates))
	}
	// 可用候选按 priority 升序在前（ch1 priority 0、chHigh priority 5），
	// 冷却中的渠道（priority 0）即使优先级更靠前也只能排在 blocked 区。
	if plan.Candidates[0].ChannelID != channels[1].ID || plan.Candidates[0].Reason != domain.ReasonEligible {
		t.Fatalf("eligible priority-0 candidate must come first: %+v", plan.Candidates[0])
	}
	if plan.Candidates[1].ChannelID != chHigh.ID || plan.Candidates[1].Reason != domain.ReasonEligible {
		t.Fatalf("second eligible candidate wrong: %+v", plan.Candidates[1])
	}
	if plan.Candidates[2].ChannelID != channels[0].ID || plan.Candidates[2].Reason != domain.ReasonCooldownActive {
		t.Fatalf("blocked candidate must be last: %+v", plan.Candidates[2])
	}
	if plan.Degraded {
		t.Fatal("plan with an eligible candidate must not be degraded")
	}
}
