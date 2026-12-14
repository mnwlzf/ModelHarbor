package routing

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// RoundRobin 是分层轮询的进程内游标（FR-RT-011）：按路由维护原子计数。
// 只对需要轮转的策略（round_robin / fair_share）消耗计数，priority 等策略不动它。
type RoundRobin struct {
	counters sync.Map // routeID(int64) -> *atomic.Uint64
}

func NewRoundRobin() *RoundRobin { return &RoundRobin{} }

// Next 返回该路由第 n 次调用的序号（从 0 开始）。
func (r *RoundRobin) Next(routeID int64) uint64 {
	value, ok := r.counters.Load(routeID)
	if !ok {
		value, _ = r.counters.LoadOrStore(routeID, new(atomic.Uint64))
	}
	return value.(*atomic.Uint64).Add(1) - 1
}

// Planner 实现 routing.Engine：一次请求的全部候选与原因码（MH-SPEC-05 §4.3）。
//
// M0 差距（见 docs/plan-mainline.md §7）：
//   - 只做同协议原生转发，跨协议一律 protocol_conversion_unsupported（GAP-M0-03）；
//   - 不做 Responses 续接判定（GAP-M0-07）；
//   - stable_first / balanced 退化为 priority（缺少成功率与首响应时间的本地样本）；
//   - fair_share 与 round_robin 相同，尚不按 Token 或消费均摊。
type Planner struct {
	Store  *persistence.Store
	Clock  *bizclock.Clock
	Logger *slog.Logger
	RR     *RoundRobin
}

// New 构造规划器；RR 为空时新建一份进程内游标。
func New(store *persistence.Store, clock *bizclock.Clock, logger *slog.Logger, rr *RoundRobin) *Planner {
	if rr == nil {
		rr = NewRoundRobin()
	}
	if logger == nil {
		logger = slog.Default()
	}
	if clock == nil {
		clock = bizclock.New(time.UTC)
	}
	return &Planner{Store: store, Clock: clock, Logger: logger, RR: rr}
}

// Plan 按 MH-SPEC-05 §4.3 的顺序做硬过滤，再按策略排序（FR-RT-012）。
// 路由不存在时返回空候选 + ErrNoEligible，由调用方映射 no_eligible_upstream。
func (p *Planner) Plan(ctx context.Context, in Input) (Plan, error) {
	now := in.Now
	if now.IsZero() {
		now = p.Clock.Now()
	}

	route, err := p.Store.GetRouteByName(ctx, in.Model)
	if errors.Is(err, persistence.ErrNotFound) {
		return Plan{Settings: domain.DefaultRouteSettings()}, ErrNoEligible
	}
	if err != nil {
		return Plan{}, err
	}

	settings := route.Settings.Normalize()
	strategy := settings.Strategy
	if in.Key.Strategy != "" {
		// FR-RT-019：分发 Key 的策略覆盖路由策略。
		strategy = in.Key.Strategy
	}

	source, err := domain.NewSourceSet(in.Key)
	if err != nil {
		// 已保存的 Key 不应出现非法规则；这里不构造候选，也不静默放行。
		return Plan{Route: route, Settings: settings}, err
	}

	// 预算口径 = 已结算 + 所有预留（FR-RT-034）；未知预算不查库。
	var committed int64
	if in.Key.BudgetMicro != nil {
		committed, err = p.Store.SumKeyCommittedMicro(ctx, in.KeyID)
		if err != nil {
			return Plan{}, err
		}
	}

	cooldowns, err := p.Store.ListActiveCooldowns(ctx, now)
	if err != nil {
		return Plan{}, err
	}
	active := make(map[string]bool, len(cooldowns))
	for _, c := range cooldowns {
		if c.UntilAt.After(now) {
			active[c.Scope] = true
		}
	}

	ec := &evalContext{
		now:       now,
		route:     route,
		settings:  settings,
		source:    source,
		committed: committed,
		active:    active,
		in:        in,
		facts:     &factsLoader{store: p.Store, now: now, cache: map[int64]*tokenFacts{}},
	}

	candidates := make([]domain.Candidate, 0, len(route.Channels))
	for _, channel := range route.Channels {
		candidate, err := p.evaluate(ctx, ec, channel)
		if err != nil {
			return Plan{}, err
		}
		candidates = append(candidates, candidate)
	}

	arranged, degraded := p.arrange(route.ID, candidates, strategy)

	return Plan{
		Route:      route,
		Candidates: arranged,
		Degraded:   degraded,
		Settings:   settings,
	}, nil
}

// arrange 先按优先级分层，再在层内应用策略；层内合格候选排在前面，
// 这样 Plan.First() 取到的就是策略选中的那条（FR-RT-011/FR-RT-012）。
func (p *Planner) arrange(routeID int64, candidates []domain.Candidate, strategy string) ([]domain.Candidate, bool) {
	// 稳定基线序：priority 升序、channelID 升序（FR-RT-015：每条候选都可解释）。
	domain.SortCandidatesStable(candidates)

	var offset uint64
	switch strategy {
	case domain.StrategyRoundRobin, domain.StrategyFairShare:
		// FR-RT-011：分层轮询；fair_share 的站点/账号公平轮转在 M0 与轮询等价
		// （尚未按 Token 或消费均摊，见交付报告差距）。
		offset = p.RR.Next(routeID)
	}

	out := make([]domain.Candidate, 0, len(candidates))
	for start := 0; start < len(candidates); {
		end := start
		for end < len(candidates) && candidates[end].Priority == candidates[start].Priority {
			end++
		}
		layer := append([]domain.Candidate(nil), candidates[start:end]...)
		eligible := make([]domain.Candidate, 0, len(layer))
		blocked := make([]domain.Candidate, 0, len(layer))
		for _, candidate := range layer {
			if candidate.Reason == domain.ReasonEligible {
				eligible = append(eligible, candidate)
			} else {
				blocked = append(blocked, candidate)
			}
		}
		switch strategy {
		case domain.StrategyRoundRobin, domain.StrategyFairShare:
			if n := len(eligible); n > 1 {
				shift := int(offset % uint64(n))
				eligible = append(eligible[shift:], eligible[:shift]...)
			}
		case domain.StrategyCostFirst:
			// FR-RT-011/014：按本次估计费用升序；未知价格排在已知价格之后
			// （M0 不把"未知"当成 0，也不剔除候选，见交付报告差距）。
			sort.SliceStable(eligible, func(i, j int) bool {
				left, right := eligible[i].EstimatedMicro, eligible[j].EstimatedMicro
				if left == nil || right == nil {
					return left != nil && right == nil
				}
				return *left < *right
			})
		default:
			// priority / stable_first / balanced 在 M0 都是"稳定顺序优先"。
			// stable_first 需要平滑成功率样本，balanced 需要费用/首响应/负载权重，
			// 本地还没有这些样本，因此不做伪排序（见交付报告差距）。
		}
		out = append(out, eligible...)
		out = append(out, blocked...)
		start = end
	}

	// FR-RT-018 全冷却兜底：没有可执行候选时，取最健康的被冷却候选放行并标降级。
	for _, candidate := range out {
		if candidate.Reason == domain.ReasonEligible {
			return out, false
		}
	}
	fallback := -1
	for i, candidate := range out {
		if candidate.Reason != domain.ReasonCooldownActive {
			continue
		}
		if fallback < 0 {
			fallback = i
			continue
		}
		if candidate.Priority < out[fallback].Priority ||
			(candidate.Priority == out[fallback].Priority && candidate.ChannelID < out[fallback].ChannelID) {
			fallback = i
		}
	}
	if fallback < 0 {
		return out, false
	}
	out[fallback].Reason = domain.ReasonAllCoolingFallback
	return out, true
}

// evalContext 是一次 Plan 的共享事实（每路由只查一次）。
type evalContext struct {
	now       time.Time
	route     domain.Route
	settings  domain.RouteGatewaySettings
	source    *domain.SourceSet
	committed int64
	active    map[string]bool
	in        Input
	facts     *factsLoader
}

// evaluate 对一个渠道按 MH-SPEC-05 §4.3 的顺序判定，返回带第一个失败原因码的候选。
func (p *Planner) evaluate(ctx context.Context, ec *evalContext, channel domain.RouteChannel) (domain.Candidate, error) {
	candidate := domain.Candidate{
		RouteID:          ec.route.ID,
		ChannelID:        channel.ID,
		TokenID:          channel.TokenID,
		SiteID:           channel.SiteID,
		AccountID:        channel.AccountID,
		PublicModel:      ec.in.Model,
		UpstreamModel:    channel.UpstreamModel,
		ClientProtocol:   ec.in.ClientProtocol,
		UpstreamProtocol: ec.in.ClientProtocol, // M0 只做原生（FR-RT-013）
		Priority:         channel.Priority,
	}
	fail := func(reason string) (domain.Candidate, error) {
		candidate.Reason = reason
		return candidate, nil
	}

	// 1. 分发 Key 状态（FR-DK-004）。
	if ok, reason := ec.in.Key.KeyStateProblem(ec.now); !ok {
		return fail(reason)
	}
	// 2. 路由授权与路由启停（FR-RT-002/005）。
	if ok, _, _ := ec.in.Key.ModelsAllow(ec.in.Model); !ok {
		return fail(domain.ReasonRouteNotAllowed)
	}
	if !ec.route.Enabled {
		return fail(domain.ReasonRouteDisabled)
	}
	// 3. 渠道人工停用（FR-RT-002）。
	if !channel.Enabled {
		return fail(domain.ReasonChannelDisabled)
	}

	facts, err := ec.facts.get(ctx, channel.TokenID)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			// token 已删除（渠道应已被级联删除）：不构造证据，只标记不可用。
			p.Logger.Warn("routing channel points to missing token", "channelId", channel.ID, "tokenId", channel.TokenID)
			return fail(domain.ReasonChannelDisabled)
		}
		return domain.Candidate{}, err
	}

	// 4. 站点/账号/上游 Key 三级启停（FR-RT-005）：只做运行时判定，不级联写库。
	if !facts.site.Enabled {
		return fail(domain.ReasonSiteDisabled)
	}
	if !facts.account.Enabled {
		return fail(domain.ReasonAccountDisabled)
	}
	if !facts.token.Enabled {
		return fail(domain.ReasonKeySourceDisabled)
	}
	// 5. 模型手动禁用（FR-UP-029）。
	model, hasModel := facts.models[channel.UpstreamModel]
	if hasModel && !model.Enabled {
		return fail(domain.ReasonModelManuallyDisabled)
	}
	// 6. 来源授权（FR-DK-017~020）。
	if !ec.source.Allows(domain.Source{
		SiteID: channel.SiteID, AccountID: channel.AccountID, TokenID: channel.TokenID,
		SiteName: channel.SiteName, AccountName: channel.AccountName, TokenName: channel.TokenName,
	}) {
		return fail(domain.ReasonSourceNotAllowed)
	}
	// 7. 订阅/计费准入（FR-POOL-002 / FR-UP-031）。
	if facts.settings.BillingMode == domain.BillingSubscription {
		return fail(domain.ReasonSubscriptionNotSupported)
	}
	if ready, reason := facts.settings.BillingReady(ec.now); !ready {
		return fail(reason)
	}
	// 8. 协议：M0 只做原生（client == upstream）。渠道声明的协议与客户端不一致时
	//    需要转换链，而转换链在 M0 不实现 → 显式拒绝，不静默改协议（GAP-M0-03）。
	clientProtocol := ec.in.ClientProtocol
	if len(channel.Settings.Protocols) > 0 {
		// FR-POOL-024：可承载集合是逐协议成立的；有 Protocols 时以它为准，
		// 不再用单一 Protocol 字段否决（该字段只在"只支持一个协议"时有意义）。
		if !contains(channel.Settings.Protocols, clientProtocol) {
			return fail(domain.ReasonProtocolUnsupported)
		}
	} else if channel.Settings.Protocol != "" && channel.Settings.Protocol != clientProtocol {
		return fail(domain.ReasonProtocolUnsupported)
	}
	if !facts.evidence[nativeKey(channel.UpstreamModel, clientProtocol)] {
		return fail(domain.ReasonProtocolUnsupported)
	}
	// 9. 健康证据必须通过且在有效期内（FR-POOL-005）。
	probe, ok := facts.probes[probeKey(channel.UpstreamModel, clientProtocol)]
	if !ok || !probe.EvidenceValid(ec.now) {
		return fail(domain.ReasonEvidenceFailed)
	}
	// 10. 本次请求已尝试过的链路不重复（FR-RT-016）。
	if ec.in.Attempted[channel.ID] {
		return fail(domain.ReasonAlreadyAttempted)
	}
	// 11. 倍率窗口（FR-DK-023）：M0 只有人工锁定倍率，未知即原因码。
	if ok, reason := ec.in.Key.RateWithin(facts.settings.ManualRate); !ok {
		return fail(reason)
	}
	// 12. Responses 续接（FR-RT-041~046）在 M0 不实现：不做任何续接判定，
	//     也不把"未实现"当成可用（GAP-M0-07）。
	// 13. 目录可用性（FR-POOL-001/005）。
	if !hasModel || !model.Available {
		return fail(domain.ReasonModelNotAvailable)
	}
	// 14. 价格与预算（FR-RT-009/033/034）。
	estimated, overflow, reason := ec.checkPrice(channel)
	if overflow {
		// 金额是 int64 微单位：溢出时按"成本不可判定"排除，绝不截断成错的值（FR-RT-033）。
		return fail(domain.ReasonCostOverflow)
	}
	if reason != "" {
		candidate.InputPriceMicro = channel.Settings.InputPriceMicro
		candidate.OutputPriceMicro = channel.Settings.OutputPriceMicro
		candidate.EstimatedMicro = estimated
		return fail(reason)
	}
	candidate.InputPriceMicro = channel.Settings.InputPriceMicro
	candidate.OutputPriceMicro = channel.Settings.OutputPriceMicro
	if channel.Settings.PriceValidUntil != nil && !channel.Settings.PriceValidUntil.After(ec.now) {
		// FR-RT-009：价格过期视为未知，不能参与成本优先，也不能预占。
		candidate.InputPriceMicro = nil
		candidate.OutputPriceMicro = nil
	}
	candidate.EstimatedMicro = estimated
	// 15. 并发已满（FR-RT-029）。
	if ec.in.BusyTokens[channel.TokenID] {
		return fail(domain.ReasonConcurrencyFull)
	}
	// 16. 冷却中（FR-RT-023）。
	for _, scope := range []string{
		"token:" + strconv.FormatInt(channel.TokenID, 10),
		"account:" + strconv.FormatInt(channel.AccountID, 10),
		"channel:" + strconv.FormatInt(channel.ID, 10),
	} {
		if ec.active[scope] {
			return fail(domain.ReasonCooldownActive)
		}
	}
	// 17. 全部通过。
	candidate.Reason = domain.ReasonEligible
	return candidate, nil
}

// checkPrice 计算本次请求的估计费用并检查上限/预算；返回值分别是估算、是否溢出、失败原因码。
func (ec *evalContext) checkPrice(channel domain.RouteChannel) (*int64, bool, string) {
	inputPrice := channel.Settings.InputPriceMicro
	outputPrice := channel.Settings.OutputPriceMicro
	if channel.Settings.PriceValidUntil != nil && !channel.Settings.PriceValidUntil.After(ec.now) {
		inputPrice, outputPrice = nil, nil
	}
	estimated, overflow := estimateMicro(ec.in.InputTokens, ec.in.OutputTokens, inputPrice, outputPrice)
	if overflow {
		return nil, true, ""
	}
	if ec.in.Key.MaxRequestMicro != nil && estimated != nil && *estimated > *ec.in.Key.MaxRequestMicro {
		return estimated, false, domain.ReasonRequestCostLimit
	}
	if ec.in.Key.BudgetMicro != nil {
		if estimated == nil {
			// 预算核对需要已知价格；未知不按 0 处理（MH-SPEC-01 不变量 1）。
			return nil, false, domain.ReasonBudgetRequiresKnownPrice
		}
		if ec.committed+*estimated > *ec.in.Key.BudgetMicro {
			return estimated, false, domain.ReasonBudgetExceeded
		}
	}
	return estimated, false, ""
}

// estimateMicro 是整数微单位估算：ceil(tokens*priceMicro/1e6) 之和，禁止浮点承载金额。
// 没有 input/output 价格时返回 nil（未知），不补 0。
func estimateMicro(inputTokens, outputTokens int64, inputPrice, outputPrice *int64) (*int64, bool) {
	if inputPrice == nil || outputPrice == nil {
		return nil, false
	}
	if inputTokens < 0 || outputTokens < 0 {
		return nil, false
	}
	in, ok := mulDivCeilMicro(inputTokens, *inputPrice)
	if !ok {
		return nil, true
	}
	out, ok := mulDivCeilMicro(outputTokens, *outputPrice)
	if !ok {
		return nil, true
	}
	if in > math.MaxInt64-out {
		return nil, true
	}
	total := in + out
	return &total, false
}

func mulDivCeilMicro(tokens, priceMicro int64) (int64, bool) {
	if tokens == 0 || priceMicro == 0 {
		return 0, true
	}
	if priceMicro < 0 {
		priceMicro = 0
	}
	if tokens > math.MaxInt64/priceMicro {
		return 0, false
	}
	product := tokens * priceMicro
	value := product / 1_000_000
	if product%1_000_000 != 0 {
		value++
	}
	return value, true
}

// factsLoader 按上游 Key 缓存静态事实，避免每个渠道重复查库。
type factsLoader struct {
	store *persistence.Store
	now   time.Time
	cache map[int64]*tokenFacts
}

type tokenFacts struct {
	token    domain.UpstreamToken
	settings domain.TokenGatewaySettings
	site     domain.Site
	account  domain.Account
	models   map[string]domain.TokenModel
	probes   map[string]domain.Probe
	evidence map[string]bool
}

func (l *factsLoader) get(ctx context.Context, tokenID int64) (*tokenFacts, error) {
	if cached, ok := l.cache[tokenID]; ok {
		return cached, nil
	}
	token, err := l.store.GetToken(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	facts := &tokenFacts{token: token}
	if facts.settings, err = l.store.GetTokenSettings(ctx, tokenID); err != nil {
		return nil, err
	}
	if facts.site, err = l.store.GetSite(ctx, token.SiteID); err != nil {
		return nil, err
	}
	if facts.account, err = l.store.GetAccount(ctx, token.AccountID); err != nil {
		return nil, err
	}
	facts.models = map[string]domain.TokenModel{}
	models, err := l.store.ListTokenModels(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	for _, m := range models {
		facts.models[m.Name] = m
	}
	facts.probes = map[string]domain.Probe{}
	probes, err := l.store.ListProbesByToken(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	for _, probe := range probes {
		facts.probes[probeKey(probe.Model, probe.Protocol)] = probe
	}
	facts.evidence = map[string]bool{}
	evidence, err := l.store.ListProtocolEvidence(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	for _, e := range evidence {
		// 只认"原生 + 基础能力 + 仍在有效期"的协议支持证据（FR-POOL-024/030）。
		if e.Feature != "basic" || e.ClientProtocol != e.UpstreamProtocol {
			continue
		}
		if e.Supported(l.now) {
			facts.evidence[nativeKey(e.Model, e.ClientProtocol)] = true
		}
	}
	l.cache[tokenID] = facts
	return facts, nil
}

func probeKey(model, protocol string) string { return model + "\x00" + protocol }

func nativeKey(model, clientProtocol string) string {
	return model + "\x00" + clientProtocol + "\x00" + clientProtocol
}

func contains(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}
