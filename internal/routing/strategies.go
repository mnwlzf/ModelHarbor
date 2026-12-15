package routing

import (
	"math"
	"sort"
	"strconv"

	"modelharbor/internal/domain"
)

// arrange 排列候选（FR-RT-011/012/013/015，plan-m3 §4.3）：
//   - eligible 先按原生层 / 转换层（FR-RT-013：原生层全部不可用才用转换层）；
//   - 层内按 priority 升序分层，层内再应用策略；
//   - blocked 稳定排在最后（priority 升序、channelId 升序）；
//   - 没有任何 eligible 时对 cooldown_active 做全冷却兜底（FR-RT-018）。
//
// advance=false 表示预演（FR-RT-010）：返回与当前游标一致的顺序但不推进游标/站点信用。
func (p *Planner) arrange(route domain.Route, candidates []domain.Candidate, strategy string, siteWeights map[int64]int, advance bool) ([]domain.Candidate, bool) {
	// 稳定基线序：priority 升序、channelID 升序、tokenID 升序（FR-RT-015：每条候选都可解释）。
	domain.SortCandidatesStable(candidates)

	nativeTier := make([]domain.Candidate, 0, len(candidates))
	conversionTier := make([]domain.Candidate, 0, len(candidates))
	blocked := make([]domain.Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		switch {
		case candidate.Reason != domain.ReasonEligible:
			blocked = append(blocked, candidate)
		case candidate.Converted:
			conversionTier = append(conversionTier, candidate)
		default:
			nativeTier = append(nativeTier, candidate)
		}
	}

	out := make([]domain.Candidate, 0, len(candidates))
	out = append(out, p.orderTier(route, strategy, nativeTier, siteWeights, advance)...)
	out = append(out, p.orderTier(route, strategy, conversionTier, siteWeights, advance)...)
	// blocked 稳定排在最后（priority 升序、channelId 升序）：SortCandidatesStable 已保证。
	out = append(out, blocked...)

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

// orderTier 对一个原生/转换层按 priority 升序分层并逐层应用策略（FR-RT-012）。
func (p *Planner) orderTier(route domain.Route, strategy string, tier []domain.Candidate, siteWeights map[int64]int, advance bool) []domain.Candidate {
	if len(tier) == 0 {
		return nil
	}
	out := make([]domain.Candidate, 0, len(tier))
	for start := 0; start < len(tier); {
		end := start + 1
		for end < len(tier) && tier[end].Priority == tier[start].Priority {
			end++
		}
		out = append(out, p.orderLayer(route, strategy, tier[start].Priority, tier[start:end], siteWeights, advance)...)
		start = end
	}
	return out
}

// orderLayer 在同一个 priority 层内应用策略（FR-RT-011）；层内输入已按稳定序排列。
func (p *Planner) orderLayer(route domain.Route, strategy string, priority int, layer []domain.Candidate, siteWeights map[int64]int, advance bool) []domain.Candidate {
	ordered := append([]domain.Candidate(nil), layer...)
	switch strategy {
	case domain.StrategyRoundRobin, domain.StrategyFairShare:
		// FR-RT-011：按站点 → 账号 → 上游 Key 分层轮转；fair_share 与 round_robin 采用相同的
		// 站点/账号公平轮转，不按 Token 或消费均摊。
		return p.rotateLayer(route.ID, strategy, priority, ordered, advance)
	case domain.StrategyCostFirst:
		// FR-RT-014：估计费用升序，同价按平滑成功率降序；准入门槛已在候选生成阶段判定。
		sort.SliceStable(ordered, func(i, j int) bool {
			left, right := ordered[i], ordered[j]
			if (left.EstimatedMicro == nil) != (right.EstimatedMicro == nil) {
				return left.EstimatedMicro != nil
			}
			if left.EstimatedMicro != nil && *left.EstimatedMicro != *right.EstimatedMicro {
				return *left.EstimatedMicro < *right.EstimatedMicro
			}
			return left.SuccessRate > right.SuccessRate
		})
		return ordered
	case domain.StrategyStable:
		// FR-RT-011：SuccessRate 降序 → Samples 降序 → Score 降序（冷启动先验 19/20）。
		sort.SliceStable(ordered, func(i, j int) bool {
			left, right := ordered[i], ordered[j]
			if left.SuccessRate != right.SuccessRate {
				return left.SuccessRate > right.SuccessRate
			}
			if left.Samples != right.Samples {
				return left.Samples > right.Samples
			}
			return left.Score > right.Score
		})
		return ordered
	case domain.StrategyBalanced:
		// FR-RT-011：站点级平滑加权轮转 → 账号轮转 → 站点内按 Score 降序（同分稳定顺序）。
		return p.balancedLayer(route, priority, ordered, siteWeights, advance)
	default:
		// priority：稳定顺序（priority 升序、channelId 升序、tokenId 升序）。
		return ordered
	}
}

// rotateLayer 执行站点 → 账号 → 上游 Key 的分层轮转（FR-RT-011）。
// 真实请求（advance=true）每次 Plan 每个用到的游标前进一次；预演（advance=false，FR-RT-010）
// 只读取当前游标，返回与下一个真实请求一致的顺序且不推进。返回顺序保证选中的候选排在最前，
// 并让后续回退候选按同一分层顺序轮转。
func (p *Planner) rotateLayer(routeID int64, strategy string, priority int, layer []domain.Candidate, advance bool) []domain.Candidate {
	sites, siteIDs := groupBySite(layer)
	siteIdx := int(p.RR.cursor(cursorKey(routeID, strategy, priority, "site"), advance) % uint64(len(siteIDs)))
	chosenSite := siteIDs[siteIdx]

	accounts, accountIDs := groupByAccount(sites[chosenSite])
	accountIdx := int(p.RR.cursor(cursorKey(routeID, strategy, priority,
		"account:"+strconv.FormatInt(chosenSite, 10)), advance) % uint64(len(accountIDs)))
	chosenAccount := accountIDs[accountIdx]

	tokens := groupByToken(accounts[chosenAccount])
	tokenIdx := int(p.RR.cursor(cursorKey(routeID, strategy, priority,
		"token:"+strconv.FormatInt(chosenAccount, 10)), advance) % uint64(len(tokens)))

	out := make([]domain.Candidate, 0, len(layer))
	for si := 0; si < len(siteIDs); si++ {
		site := siteIDs[(siteIdx+si)%len(siteIDs)]
		siteAccounts, aids := groupByAccount(sites[site])
		accountStart := 0
		if si == 0 {
			accountStart = accountIdx
		}
		for ai := 0; ai < len(aids); ai++ {
			account := aids[(accountStart+ai)%len(aids)]
			groups := groupByToken(siteAccounts[account])
			tokenStart := 0
			if si == 0 && ai == 0 {
				tokenStart = tokenIdx
			}
			for ti := 0; ti < len(groups); ti++ {
				out = append(out, groups[(tokenStart+ti)%len(groups)].cands...)
			}
		}
	}
	return out
}

// balancedLayer 执行 balanced 的排序（FR-RT-011 / FR-RT-008）：
//   - 站点级平滑加权轮转：权重 = max(Score × max(0.1, channelWeight × siteGlobalWeight))，
//     固定点 ×1000（四舍五入、每站点至少 1 单位），按路由保存信用；
//     渠道/站点权重未设置（0）按 1 处理（见 effectiveWeight）；
//   - 选定站点后账号轮转；站点内按 Score 降序、同分按稳定顺序，账号内按 Key 轮转；
//   - advance=false（预演，FR-RT-010）时不写回站点信用、不推进账号/Key 游标。
func (p *Planner) balancedLayer(route domain.Route, priority int, layer []domain.Candidate, siteWeights map[int64]int, advance bool) []domain.Candidate {
	weights := make(map[int64]int, len(route.Channels))
	for _, channel := range route.Channels {
		weights[channel.ID] = channel.Settings.Weight
	}
	sites, siteIDs := groupBySite(layer)
	siteUnits := make(map[int64]int64, len(siteIDs))
	for _, site := range siteIDs {
		best := 0.0
		for _, candidate := range sites[site] {
			value := candidate.Score * effectiveWeight(weights[candidate.ChannelID], siteWeights[site])
			if value > best {
				best = value
			}
		}
		units := int64(math.Round(best * 1000))
		if units < 1 {
			units = 1
		}
		siteUnits[site] = units
	}
	chosenSite := p.RR.pickWeightedSite(route.ID, priority, siteIDs, siteUnits, advance)

	accounts, accountIDs := groupByAccount(sites[chosenSite])
	accountIdx := int(p.RR.cursor(cursorKey(route.ID, domain.StrategyBalanced, priority,
		"account:"+strconv.FormatInt(chosenSite, 10)), advance) % uint64(len(accountIDs)))
	chosenAccount := accountIDs[accountIdx]

	// 账号内按 Score 降序（同分稳定顺序），再按 Key 轮转（FR-RT-011：站点内轮转账号/Key）。
	chosenCands := sortByScoreDesc(accounts[chosenAccount])
	tokenIdx := int(p.RR.cursor(cursorKey(route.ID, domain.StrategyBalanced, priority,
		"token:"+strconv.FormatInt(chosenAccount, 10)), advance) % uint64(len(chosenCands)))

	out := make([]domain.Candidate, 0, len(layer))
	appendRotated := func(cands []domain.Candidate, start int) {
		for i := 0; i < len(cands); i++ {
			out = append(out, cands[(start+i)%len(cands)])
		}
	}
	// 选定站点：选中的账号（从选中的 Key 起）→ 同站点其它账号（Score 降序、稳定顺序）。
	appendRotated(chosenCands, tokenIdx)
	for ai := 0; ai < len(accountIDs); ai++ {
		account := accountIDs[(accountIdx+ai)%len(accountIDs)]
		if account == chosenAccount {
			continue
		}
		appendRotated(sortByScoreDesc(accounts[account]), 0)
	}
	// 其它站点：不再消耗轮转游标，按 Score 降序稳定输出。
	for _, site := range siteIDs {
		if site == chosenSite {
			continue
		}
		siteAccounts, aids := groupByAccount(sites[site])
		for _, account := range aids {
			appendRotated(sortByScoreDesc(siteAccounts[account]), 0)
		}
	}
	return out
}

// effectiveWeight 把渠道 weight 与站点 globalWeight 合成有效权重（FR-RT-008 / FR-RT-011）：
// 未设置（0）视为 1（与参考实现的默认权重一致），合成后下限 0.1 防止 0/负权重吞掉站点。
func effectiveWeight(weight, globalWeight int) float64 {
	channel := float64(weight)
	if weight == 0 {
		channel = 1
	}
	site := float64(globalWeight)
	if globalWeight <= 0 {
		site = 1
	}
	return math.Max(0.1, channel*site)
}

func sortByScoreDesc(candidates []domain.Candidate) []domain.Candidate {
	out := append([]domain.Candidate(nil), candidates...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}

// groupBySite 按站点分组；站点 ID 升序，组内保持输入稳定顺序。
func groupBySite(candidates []domain.Candidate) (map[int64][]domain.Candidate, []int64) {
	groups := make(map[int64][]domain.Candidate, len(candidates))
	ids := make([]int64, 0, len(candidates))
	for _, candidate := range candidates {
		if _, ok := groups[candidate.SiteID]; !ok {
			ids = append(ids, candidate.SiteID)
		}
		groups[candidate.SiteID] = append(groups[candidate.SiteID], candidate)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return groups, ids
}

// groupByAccount 按账号分组；账号 ID 升序，组内保持输入稳定顺序。
func groupByAccount(candidates []domain.Candidate) (map[int64][]domain.Candidate, []int64) {
	groups := make(map[int64][]domain.Candidate, len(candidates))
	ids := make([]int64, 0, len(candidates))
	for _, candidate := range candidates {
		if _, ok := groups[candidate.AccountID]; !ok {
			ids = append(ids, candidate.AccountID)
		}
		groups[candidate.AccountID] = append(groups[candidate.AccountID], candidate)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return groups, ids
}

// tokenGroup 是同一上游 Key 的候选组：同渠道多协议路径共享一次 Key 轮转席位。
type tokenGroup struct {
	tokenID int64
	cands   []domain.Candidate
}

// groupByToken 按上游 Key 分组，组按首次出现顺序排列；组内保持稳定顺序。
func groupByToken(candidates []domain.Candidate) []tokenGroup {
	groups := make([]tokenGroup, 0, len(candidates))
	index := make(map[int64]int, len(candidates))
	for _, candidate := range candidates {
		pos, ok := index[candidate.TokenID]
		if !ok {
			pos = len(groups)
			index[candidate.TokenID] = pos
			groups = append(groups, tokenGroup{tokenID: candidate.TokenID})
		}
		groups[pos].cands = append(groups[pos].cands, candidate)
	}
	return groups
}
