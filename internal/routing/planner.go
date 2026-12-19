package routing

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/protocol"
)

// RoundRobin 是分层轮转与站点加权的进程内游标（FR-RT-011）。
//
// 键按 (routeID, strategy, priority 层, 作用域/父级) 隔离，作用域包括
// site / account:<siteID> / token:<accountID>；balanced 的站点信用另存
// <routeID>/balanced/p<priority>/credit:<siteID>。真实请求每次 Plan 每个用到的游标
// 前进一次；预演（Input.Preview=true，FR-RT-010）只读当前游标（PeekKey / cursor(_, false)），
// 不推进游标也不写回站点信用。
type RoundRobin struct {
	counters sync.Map // key string -> *atomic.Uint64
	mu       sync.Mutex
	credits  map[string]int64
}

func NewRoundRobin() *RoundRobin { return &RoundRobin{credits: map[string]int64{}} }

// Next 返回该路由第 n 次调用的序号（从 0 开始）；保留与既有调用方/测试兼容。
func (r *RoundRobin) Next(routeID int64) uint64 {
	return r.NextKey("route:" + strconv.FormatInt(routeID, 10))
}

// NextKey 推进字符串键对应的游标一次，返回推进前的值。
func (r *RoundRobin) NextKey(key string) uint64 {
	value, ok := r.counters.Load(key)
	if !ok {
		value, _ = r.counters.LoadOrStore(key, new(atomic.Uint64))
	}
	return value.(*atomic.Uint64).Add(1) - 1
}

// PeekKey 返回键对应游标的当前值但不推进（预演用，FR-RT-010 不占轮询位置）。
func (r *RoundRobin) PeekKey(key string) uint64 {
	value, ok := r.counters.Load(key)
	if !ok {
		return 0
	}
	return value.(*atomic.Uint64).Load()
}

// cursor 在 advance=true 时推进并返回推进前的值；advance=false 时只读取当前值，
// 使预演返回"下一个真实请求会选到"的同一顺序且不改变游标（FR-RT-010）。
func (r *RoundRobin) cursor(key string, advance bool) uint64 {
	if advance {
		return r.NextKey(key)
	}
	return r.PeekKey(key)
}

// cursorKey 生成分层轮转游标键（按路由、策略、priority 层与作用域隔离）。
func cursorKey(routeID int64, strategy string, priority int, scope string) string {
	return strconv.FormatInt(routeID, 10) + "/" + strategy + "/p" + strconv.Itoa(priority) + "/" + scope
}

// pickWeightedSite 执行站点级平滑加权轮转（FR-RT-011 / FR-RT-008）：
// 每个站点先加本次固定点权重（×1000），取信用最高者，再从胜者扣掉总权重；
// 信用按路由与 priority 层保存（进程内）。weights 已是固定点单位且 ≥1。
// advance=false（预演，FR-RT-010）时只按当前信用计算下一站点，不写回信用与扣减。
func (r *RoundRobin) pickWeightedSite(routeID int64, priority int, sites []int64, weights map[int64]int64, advance bool) int64 {
	if len(sites) == 0 {
		return 0
	}
	if len(sites) == 1 {
		return sites[0]
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.credits == nil {
		r.credits = map[string]int64{}
	}
	prefix := strconv.FormatInt(routeID, 10) + "/balanced/p" + strconv.Itoa(priority) + "/credit:"
	bestSite := sites[0]
	best := int64(math.MinInt64)
	var total int64
	for _, site := range sites {
		units := weights[site]
		if units < 1 {
			units = 1
		}
		total += units
		key := prefix + strconv.FormatInt(site, 10)
		credit := r.credits[key] + units
		if advance {
			r.credits[key] = credit
		}
		if credit > best {
			best = credit
			bestSite = site
		}
	}
	if advance {
		r.credits[prefix+strconv.FormatInt(bestSite, 10)] -= total
	}
	return bestSite
}

// Planner 实现 routing.Engine：一次请求的全部候选与原因码（MH-SPEC-05 §4.3 / plan-m3 §4）。
//
// M3 起支持：
//   - 跨协议转换候选（原生层优先，转换层按 plan-m3 §4.2 的准入门槛）；
//   - 六种策略完整排序（priority / round_robin / fair_share / cost_first / stable_first / balanced）；
//   - 策略统计来自 proxy_attempts 最近 50 条（FR-RT-011）。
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

// Plan 按 plan-m3 §4.2 生成候选、按 §4.3 排序（FR-RT-011/012/013/014）。
// Input.Preview=true 时（FR-RT-010 预演）结果与真实请求同一套算法，但不推进轮转游标与站点信用。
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
		now:         now,
		route:       route,
		settings:    settings,
		strategy:    strategy,
		source:      source,
		committed:   committed,
		active:      active,
		in:          in,
		facts:       &factsLoader{store: p.Store, now: now, cache: map[int64]*tokenFacts{}},
		history:     &historyLoader{store: p.Store, cache: map[int64][]persistence.ChannelHistoryStat{}},
		siteWeights: map[int64]int{},
	}

	candidates := make([]domain.Candidate, 0, len(route.Channels))
	for _, channel := range route.Channels {
		items, err := p.evaluate(ctx, ec, channel)
		if err != nil {
			return Plan{}, err
		}
		candidates = append(candidates, items...)
	}

	// FR-RT-010：预演不推进轮转游标 / balanced 站点信用；真实请求（Preview=false）正常推进。
	arranged, degraded := p.arrange(route, candidates, strategy, ec.siteWeights, !in.Preview)

	return Plan{
		Route:      route,
		Candidates: arranged,
		Degraded:   degraded,
		Settings:   settings,
	}, nil
}

// evalContext 是一次 Plan 的共享事实（每路由只查一次）。
type evalContext struct {
	now       time.Time
	route     domain.Route
	settings  domain.RouteGatewaySettings
	strategy  string
	source    *domain.SourceSet
	committed int64
	active    map[string]bool
	in        Input
	facts     *factsLoader
	history   *historyLoader
	// siteWeights 记录站点级调度权重（globalWeight），供 balanced 的站点加权轮转使用（FR-RT-008）。
	siteWeights map[int64]int
}

// protocolPath 是一条可承载本次请求的协议路径（原生或转换，plan-m3 §4.2）。
type protocolPath struct {
	upstreamProtocol string
	converted        bool
}

// evaluate 对一个渠道按 plan-m3 §4.2 / plan-m4 §8 的顺序判定：
//   - 渠道级硬过滤（Key 状态、路由授权/启停、渠道停用、三级启停、模型手动禁用、来源、
//     上游状态时效、订阅/计费、倍率窗口、目录可用性、价格/预算、并发、冷却）任一失败
//     → 只产出一条被排除候选；
//   - 协议路径（原生 + 转换）按证据与请求体可转换性生成；有 ≥1 条可用路径时每条路径一条候选，
//     无可用路径时只产出一条被排除候选（原因 media > evidence_failed > protocol_conversion_unsupported）；
//   - already_attempted 按 domain.CandidateKey(channel.ID, upstreamProtocol) 判定（FR-RT-016）。
func (p *Planner) evaluate(ctx context.Context, ec *evalContext, channel domain.RouteChannel) ([]domain.Candidate, error) {
	candidate := domain.Candidate{
		RouteID:          ec.route.ID,
		ChannelID:        channel.ID,
		TokenID:          channel.TokenID,
		SiteID:           channel.SiteID,
		AccountID:        channel.AccountID,
		PublicModel:      ec.in.Model,
		UpstreamModel:    channel.UpstreamModel,
		ClientProtocol:   ec.in.ClientProtocol,
		UpstreamProtocol: ec.in.ClientProtocol,
		Priority:         channel.Priority,
	}
	single := func(reason string) ([]domain.Candidate, error) {
		candidate.Reason = reason
		return []domain.Candidate{candidate}, nil
	}

	// 1. 分发 Key 状态（FR-DK-004）。
	if ok, reason := ec.in.Key.KeyStateProblem(ec.now); !ok {
		return single(reason)
	}
	// 2. 路由授权与路由启停（FR-RT-002/005）。
	if ok, _, _ := ec.in.Key.ModelsAllow(ec.in.Model); !ok {
		return single(domain.ReasonRouteNotAllowed)
	}
	if !ec.route.Enabled {
		return single(domain.ReasonRouteDisabled)
	}
	// 3. 渠道人工停用（FR-RT-002）。
	if !channel.Enabled {
		return single(domain.ReasonChannelDisabled)
	}

	facts, err := ec.facts.get(ctx, channel.TokenID)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			// token 已删除（渠道应已被级联删除）：不构造证据，只标记不可用。
			p.Logger.Warn("routing channel points to missing token", "channelId", channel.ID, "tokenId", channel.TokenID)
			return single(domain.ReasonChannelDisabled)
		}
		return nil, err
	}
	// 站点级调度权重（FR-RT-008）：只影响 balanced 的站点加权轮转，不改变硬过滤。
	ec.siteWeights[channel.SiteID] = facts.site.Options.GlobalWeight
	// 管理代次（FR-UP-012 / plan-m4 §8）：事实里已有 account 时，候选一律携带准入时的
	// 账号代次，由网关写入 attempt.data.managementEpoch 供计费代次隔离使用。
	candidate.ManagementEpoch = facts.account.ManagementEpoch

	// 4. 站点/账号/上游 Key 三级启停（FR-RT-005）：只做运行时判定，不级联写库。
	if !facts.site.Enabled {
		return single(domain.ReasonSiteDisabled)
	}
	if !facts.account.Enabled {
		return single(domain.ReasonAccountDisabled)
	}
	if !facts.token.Enabled {
		return single(domain.ReasonKeySourceDisabled)
	}
	// 5. 模型手动禁用（FR-UP-029）。
	model, hasModel := facts.models[channel.UpstreamModel]
	if hasModel && !model.Enabled {
		return single(domain.ReasonModelManuallyDisabled)
	}
	// 6. 来源授权（FR-DK-017~020）。
	if !ec.source.Allows(domain.Source{
		SiteID: channel.SiteID, AccountID: channel.AccountID, TokenID: channel.TokenID,
		SiteName: channel.SiteName, AccountName: channel.AccountName, TokenName: channel.TokenName,
	}) {
		return single(domain.ReasonSourceNotAllowed)
	}
	// 6.5 上游状态时效过滤（FR-UP-016/038；plan-m4 §8）：在三级启停/模型禁用/来源之后、
	// 订阅/计费之前应用管理快照证据。本地手工录入未绑定 Key（upstreamId=0 且无快照项）
	// 由 UpstreamStatusReason 返回空串，不受影响，继续走独立计费证据。
	if facts.upstreamStatus != "" {
		return single(facts.upstreamStatus)
	}
	// 7. 订阅/计费准入（FR-POOL-002 / FR-UP-031）。
	if facts.settings.BillingMode == domain.BillingSubscription {
		return single(domain.ReasonSubscriptionNotSupported)
	}
	if ready, reason := facts.settings.BillingReady(ec.now); !ready {
		return single(reason)
	}

	// 8. 协议路径（FR-PROTO-013 / FR-RT-013 / FR-POOL-024）：原生路径 + 允许时的转换路径。
	paths, failReason, err := ec.protocolPaths(channel, facts)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return single(failReason)
	}
	// 渠道级失败（倍率/目录/价格/并发/冷却）只产出一条被排除候选，但仍带上首条可用路径的
	// 协议投影：全冷却兜底（FR-RT-018）放行时网关才能按正确协议/转换路径转发。
	candidate.UpstreamProtocol = paths[0].upstreamProtocol
	candidate.Converted = paths[0].converted

	// 9. 已尝试的链路（FR-RT-016）：按 (channelID, upstreamProtocol) 判定；
	//    全部路径都尝试过 → 只产出一条 already_attempted（渠道级失败语义）。
	attempted := make([]bool, len(paths))
	unattempted := 0
	for i, path := range paths {
		attempted[i] = ec.in.Attempted[domain.CandidateKey(channel.ID, path.upstreamProtocol)]
		if !attempted[i] {
			unattempted++
		}
	}
	if unattempted == 0 {
		return single(domain.ReasonAlreadyAttempted)
	}

	// 10. 倍率窗口（FR-DK-023）：24h 内日志倍率 → 人工锁定 → 快照 → 实际有效倍率；
	// 全无证据即未知，设了窗口的 Key 以原因码排除（未知不等于在范围内）。
	windowRate, _ := facts.settings.WindowRate(ec.now)
	candidate.GroupRate = facts.settings.GroupRate
	if ok, reason := ec.in.Key.RateWithin(windowRate); !ok {
		return single(reason)
	}
	// 11. 目录可用性（FR-POOL-001/005）。
	if !hasModel || !model.Available {
		return single(domain.ReasonModelNotAvailable)
	}
	// 12. 价格与预算（FR-RT-009/033/034）。
	estimated, overflow, reason := ec.checkPrice(channel)
	if overflow {
		// 金额是 int64 微单位：溢出时按"成本不可判定"排除，绝不截断成错的值（FR-RT-033）。
		return single(domain.ReasonCostOverflow)
	}
	candidate.InputPriceMicro = channel.Settings.InputPriceMicro
	candidate.OutputPriceMicro = channel.Settings.OutputPriceMicro
	if channel.Settings.PriceValidUntil != nil && !channel.Settings.PriceValidUntil.After(ec.now) {
		// FR-RT-009：价格过期视为未知，不能参与成本优先，也不能预占。
		candidate.InputPriceMicro = nil
		candidate.OutputPriceMicro = nil
	}
	candidate.EstimatedMicro = estimated
	if reason != "" {
		return single(reason)
	}
	// 13. 并发已满（FR-RT-029）。
	if ec.in.BusyTokens[channel.TokenID] {
		return single(domain.ReasonConcurrencyFull)
	}
	// 14. 冷却中（FR-RT-023）。
	for _, scope := range []string{
		"token:" + strconv.FormatInt(channel.TokenID, 10),
		"account:" + strconv.FormatInt(channel.AccountID, 10),
		"channel:" + strconv.FormatInt(channel.ID, 10),
	} {
		if ec.active[scope] {
			return single(domain.ReasonCooldownActive)
		}
	}

	// 15. 每条可用路径各产出一条候选（原生路径在前，转换路径按 U 顺序，plan-m3 §4.2.5）。
	out := make([]domain.Candidate, 0, len(paths))
	for i, path := range paths {
		item := candidate
		item.UpstreamProtocol = path.upstreamProtocol
		item.Converted = path.converted
		if attempted[i] {
			item.Reason = domain.ReasonAlreadyAttempted
		} else {
			item.Reason = domain.ReasonEligible
		}
		if err := ec.applyStrategyFacts(ctx, &item, facts, channel); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// protocolPaths 生成一个渠道的可承载协议路径（plan-m3 §4.2）：
//   - 原生路径：client ∈ U 且原生证据 (client, client) 与健康证据有效；
//   - 转换路径：allowConversion 且 P ∈ U、P != client、原生证据 (P, P) 与健康证据有效、
//     转换链证据 (client, P) 为 supported 且在有效期、SupportedConversion 为真、
//     请求体非空时 ConvertRequest 成功；
//   - 无可用路径时返回原因（media > evidence_failed > protocol_conversion_unsupported）。
func (ec *evalContext) protocolPaths(channel domain.RouteChannel, facts *tokenFacts) ([]protocolPath, string, error) {
	client := ec.in.ClientProtocol
	upstreams := channelUpstreamProtocols(channel, client)
	evidenceFailed := false

	paths := make([]protocolPath, 0, len(upstreams))
	// 原生路径（FR-RT-013：原生永远在转换层之前，排序阶段再分层）。
	if contains(upstreams, client) {
		if !facts.evidence[nativeKey(channel.UpstreamModel, client)] {
			// 无原生协议支持证据：不因配置或探测通过就放行（不变量 6）。
		} else if probe, ok := facts.probes[probeKey(channel.UpstreamModel, client)]; !ok || !probe.EvidenceValid(ec.now) {
			// 原生证据有效但健康证据不可用（FR-POOL-005）。
			evidenceFailed = true
		} else {
			paths = append(paths, protocolPath{upstreamProtocol: client})
		}
	}

	mediaFailed := false
	if ec.settings.AllowConversion { // FR-RT-013 / FR-PROTO-013
		for _, upstream := range upstreams {
			if upstream == client {
				continue
			}
			// 上游确实会说 P：原生证据 + 健康证据必须有效（不能由 client 的原生证据推断）。
			if !facts.evidence[nativeKey(channel.UpstreamModel, upstream)] {
				continue
			}
			if probe, ok := facts.probes[probeKey(channel.UpstreamModel, upstream)]; !ok || !probe.EvidenceValid(ec.now) {
				evidenceFailed = true
				continue
			}
			// 转换链证据 (token, model, client, upstream, basic)（FR-POOL-024/025）。
			switch facts.conversion[conversionKey(channel.UpstreamModel, client, upstream)] {
			case conversionSupported:
				// 证据有效，继续检查桥与请求体。
			case conversionUnsupported:
				// 存在有效但为 unsupported 的转换证据 → evidence_failed（plan-m3 §4.2.5）。
				evidenceFailed = true
				continue
			default:
				// 无证据：不能用原生通过推断转换通过（FR-POOL-024）。
				continue
			}
			if !protocol.SupportedConversion(protocol.Kind(client), protocol.Kind(upstream)) {
				continue
			}
			if len(ec.in.RequestBody) > 0 {
				// 请求体可转换性（FR-PROTO-011/013）：预演缺省 body 时只按协议对/证据判定。
				if _, err := protocol.ConvertRequest(protocol.Kind(client), protocol.Kind(upstream), ec.in.RequestBody, channel.UpstreamModel); err != nil {
					if ce, ok := protocol.AsConversionError(err); ok && ce.Media {
						// 媒体不可转换优先于其它原因（plan-m3 §4.2.5）。
						mediaFailed = true
					}
					continue
				}
			}
			paths = append(paths, protocolPath{upstreamProtocol: upstream, converted: true})
		}
	}

	if len(paths) > 0 {
		return paths, "", nil
	}
	// FR-RT-015：原因按 media > evidence_failed > protocol_conversion_unsupported 取。
	switch {
	case mediaFailed:
		return nil, domain.ReasonMediaConversionUnsupported, nil
	case evidenceFailed:
		return nil, domain.ReasonEvidenceFailed, nil
	default:
		return nil, domain.ReasonProtocolUnsupported, nil
	}
}

// channelUpstreamProtocols 返回渠道可承载的上游协议集合 U（plan-m3 §4.2.2）：
// settings.protocols 非空取它；否则 settings.protocol 非空取单元素；都空取 [client]。
func channelUpstreamProtocols(channel domain.RouteChannel, client string) []string {
	raw := channel.Settings.Protocols
	if len(raw) == 0 && channel.Settings.Protocol != "" {
		raw = []string{channel.Settings.Protocol}
	}
	if len(raw) == 0 {
		return []string{client}
	}
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p == "" || contains(out, p) {
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return []string{client}
	}
	return out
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

// 转换链证据状态（factsLoader 的解析结果）。
const (
	conversionSupported   = "supported"
	conversionUnsupported = "unsupported"
)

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
	// evidence 只存"原生 + basic + 仍在有效期"的支持证据（FR-POOL-024/030）。
	evidence map[string]bool
	// conversion 存转换链证据：key = model\x00client\x00upstream（client != upstream），
	// 值为 conversionSupported / conversionUnsupported（unsupported 用于 evidence_failed 判定）。
	conversion map[string]string
	// upstreamStatus 是管理快照时效证据给出的原因码（FR-UP-016/038）：
	// 空串表示不在上游状态层排除（非 sub2api / 未绑定本地 Key / 快照与 Key 均健康）。
	// 只用于规划器候选过滤，不参与目录可见性（不变量 8：可见性不含健康）。
	upstreamStatus string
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
	facts.conversion = map[string]string{}
	evidence, err := l.store.ListProtocolEvidence(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	for _, e := range evidence {
		if e.Feature != "basic" {
			continue
		}
		if e.ClientProtocol == e.UpstreamProtocol {
			// 原生证据：必须 supported 且在有效期。
			if e.Supported(l.now) {
				facts.evidence[nativeKey(e.Model, e.ClientProtocol)] = true
			}
			continue
		}
		// 转换链证据：supported 有效 → supported；明确拒绝且在有效期内 → unsupported。
		if domain.ConversionChainSupported(e, l.now) {
			facts.conversion[conversionKey(e.Model, e.ClientProtocol, e.UpstreamProtocol)] = conversionSupported
		} else if e.Status == domain.SupportUnsupported && e.ValidUntil.After(l.now) {
			facts.conversion[conversionKey(e.Model, e.ClientProtocol, e.UpstreamProtocol)] = conversionUnsupported
		}
	}
	// 上游状态原因码（FR-UP-016/038）：只读本地快照/设置，不联网；缺少快照或本地未绑定
	// Key 返回空串。查询失败按存储错误上抛（由 Plan 返回，网关映射为 routing_unavailable），
	// 不静默当作"健康"放行，也不因单个 Key 的问题吞掉状态事实。
	if facts.upstreamStatus, err = l.store.UpstreamStatusReason(ctx, tokenID, l.now); err != nil {
		return nil, err
	}
	l.cache[tokenID] = facts
	return facts, nil
}

func probeKey(model, protocol string) string { return model + "\x00" + protocol }

func nativeKey(model, protocol string) string {
	return model + "\x00" + protocol + "\x00" + protocol
}

// conversionKey 是转换链证据键：(model, clientProtocol, upstreamProtocol)。
func conversionKey(model, clientProtocol, upstreamProtocol string) string {
	return model + "\x00" + clientProtocol + "\x00" + upstreamProtocol
}

func contains(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}
