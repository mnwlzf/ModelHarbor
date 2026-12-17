package modelpool

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// OnPassed 在探测通过后自动维护路由与渠道（FR-POOL-003 / FR-RT-001）：
//   - 路由被删除（墓碑）→ 不重建（FR-POOL-004）；
//   - 路由不存在 → 按对外模型名创建；
//   - 渠道不存在 → 补建；渠道的 Protocols 只写"探测证据支持的原生协议集合"，
//     不覆盖人工调整的价格/权重/优先级（FR-RT-002/004）。
func (w *Worker) OnPassed(ctx context.Context, token domain.UpstreamToken, model, protocol string) error {
	return maintainOnPassed(ctx, w.store, w.logger, w.clock.Now(), token, model, protocol)
}

// maintainOnPassed 是主动探测与首探队列共用的路由/渠道维护（两条队列共享同一份证据与路由，
// 但各自的调度、预算与租约完全独立，FR-POOL-038）。
func maintainOnPassed(ctx context.Context, store *persistence.Store, logger *slog.Logger,
	now time.Time, token domain.UpstreamToken, model, protocol string) error {
	// FR-POOL-036：路由使用规范模型名，渠道保留该 Key 的原始上游模型名。
	canonical, err := store.ResolveModelName(ctx, model)
	if err != nil {
		return err
	}
	tombstoned, err := store.IsRouteTombstoned(ctx, canonical)
	if err != nil {
		return err
	}
	if tombstoned {
		if logger != nil {
			logger.Info("model pool skip route rebuild: tombstoned", "model", canonical)
		}
		return nil
	}

	route, err := store.GetRouteByName(ctx, canonical)
	if errors.Is(err, persistence.ErrNotFound) {
		route, err = store.CreateRoute(ctx, canonical, domain.StrategyPriority)
		if errors.Is(err, persistence.ErrDuplicate) {
			// 并发探测同一模型：另一路已经建好路由，直接复用。
			route, err = store.GetRouteByName(ctx, canonical)
		}
	}
	if err != nil {
		return err
	}

	// UpsertChannel 的 upstream_model 是原始模型名：发往上游时大小写/符号必须原样保留。
	channelID, err := store.UpsertChannel(ctx, route.ID, token.ID, model, 0)
	if err != nil {
		return err
	}

	supported, err := supportedNativeProtocols(ctx, store, token.ID, model, now)
	if err != nil {
		return err
	}
	if len(supported) == 0 {
		return nil
	}

	channel, err := store.GetChannel(ctx, channelID)
	if err != nil {
		return err
	}
	next := channel.Settings
	// 多协议渠道不能把"最后探测通过的那个协议"写成单一协议，否则规划器会把它当成
	// 唯一可承载协议而拒绝其它原生协议（FR-POOL-024：身份按协议分别成立）。
	next.Protocol = ""
	if len(supported) == 1 {
		next.Protocol = supported[0]
	}
	next.Protocols = supported
	if sameProtocols(channel.Settings.Protocols, supported) && channel.Settings.Protocol == next.Protocol {
		// 已经一致：不写库，避免每个 tick 递增目录版本（NFR-PERF-003）。
		return nil
	}
	if err := store.UpdateChannelSettings(ctx, channelID, next); err != nil {
		return err
	}
	if logger != nil {
		logger.Info("model pool channel updated",
			"routeId", route.ID, "channelId", channelID, "model", canonical, "upstreamModel", model, "protocols", supported)
	}
	return nil
}

// Maintain 做三件幂等的事（不删除人工停用、不重建墓碑路由）：
//  1. 补建证据行并入首探队列：目录里 available 的模型 × 配置协议各有一条 pending（FR-POOL-001），
//     归属首探队列（owner=first，FR-POOL-038）；旧的 pending 行（owner=active）被收养，
//     队列行缺失或已过期的 pending+first 行重新入队；并对已通过且仍在有效期的证据补建路由/渠道
//     （FR-POOL-003，进程重启后自愈）；
//  2. 转换链按需排期：路由开启 allowConversion 且原生支持集合非空时，为"客户端协议无原生支持、
//     上游协议有原生支持"的链各补一条 pending（FR-POOL-024/033，plan-m3 §3.2）；
//  3. 目录对账：模型在目录里 available=0 → 停用对应渠道（FR-RT-005），不复活人工停用。
//
// 未命中目录的模型一律不动，避免把"目录未确认"误判成"不可用"（FR-POOL-005）。
func (w *Worker) Maintain(ctx context.Context, now time.Time) error {
	tokens, err := w.store.ListAllTokens(ctx)
	if err != nil {
		return err
	}
	settings, err := w.store.GetProbeSettings(ctx)
	if err != nil {
		return err
	}
	firstTTL := time.Duration(settings.FirstQueueTTLHours) * time.Hour
	var errs []error
	modelsByToken := make(map[int64]map[string]domain.TokenModel, len(tokens))
	tokensByID := make(map[int64]domain.UpstreamToken, len(tokens))
	for _, token := range tokens {
		tokensByID[token.ID] = token
	}

	for _, token := range tokens {
		state, err := w.store.GetPoolState(ctx, token.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		cfg := state.Config

		models, err := w.store.ListTokenModels(ctx, token.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		index := make(map[string]domain.TokenModel, len(models))
		for _, m := range models {
			index[m.Name] = m
		}
		modelsByToken[token.ID] = index

		if !cfg.Enabled || !cfg.AutoProbe {
			continue
		}
		probes, err := w.store.ListProbesByToken(ctx, token.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		existing := make(map[string]bool, len(probes))
		probeByKey := make(map[string]domain.Probe, len(probes))
		for _, p := range probes {
			existing[probeKey(p.Model, p.Protocol)] = true
			probeByKey[probeKey(p.Model, p.Protocol)] = p
		}
		queueItems, err := w.store.ListFirstQueueByToken(ctx, token.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		queueByKey := make(map[string]persistence.FirstQueueItem, len(queueItems))
		for _, item := range queueItems {
			queueByKey[probeKey(item.Model, item.Protocol)] = item
		}
		protocols := cfg.Protocols
		if len(protocols) == 0 {
			protocols = domain.DefaultModelPoolConfig().Protocols
		}
		for _, m := range models {
			if !m.Available {
				continue
			}
			for _, protocol := range protocols {
				key := probeKey(m.Name, protocol)
				if !existing[key] {
					// M0 未实现媒体模型黑名单（FR-POOL-007 差距，见交付报告）。
					if err := w.store.EnsureFirstProbe(ctx, token.ID, m.Name, protocol, now, firstTTL); err != nil {
						errs = append(errs, err)
					}
					continue
				}
				probe := probeByKey[key]
				if probe.Status != domain.ProbePending {
					continue
				}
				if probe.Owner != domain.ProbeOwnerFirst {
					// 旧库/旧版本留下的 pending 行：收养进首探队列（FR-POOL-038）。
					if err := w.store.AdoptPendingProbe(ctx, token.ID, m.Name, protocol); err != nil {
						errs = append(errs, err)
						continue
					}
					if err := w.store.EnsureFirstQueueRow(ctx, token.ID, m.Name, protocol, now, firstTTL); err != nil {
						errs = append(errs, err)
					}
					continue
				}
				item, queued := queueByKey[key]
				switch {
				case !queued:
					if err := w.store.EnsureFirstQueueRow(ctx, token.ID, m.Name, protocol, now, firstTTL); err != nil {
						errs = append(errs, err)
					}
				case item.Status == domain.FirstQueueExpired:
					if err := w.store.RequeueExpiredFirstProbe(ctx, token.ID, m.Name, protocol, now, firstTTL); err != nil {
						errs = append(errs, err)
					}
				}
			}
		}
		for _, p := range probes {
			if !p.EvidenceValid(now) {
				continue
			}
			if err := w.OnPassed(ctx, token, p.Model, p.Protocol); err != nil {
				errs = append(errs, err)
			}
		}
	}

	routes, err := w.store.ListRoutes(ctx)
	if err != nil {
		errs = append(errs, err)
		return errors.Join(errs...)
	}
	// FR-POOL-024/033：只给已开启 allowConversion 的模型按需排期转换链探测（plan-m3 §3.2）。
	errs = append(errs, w.maintainConversionProbes(ctx, tokensByID, routes, now)...)
	for _, route := range routes {
		for _, channel := range route.Channels {
			index, ok := modelsByToken[channel.TokenID]
			if !ok {
				continue
			}
			model, ok := index[channel.UpstreamModel]
			if !ok {
				continue
			}
			if model.Available || !channel.Enabled {
				continue
			}
			if err := w.store.SetChannelEnabled(ctx, channel.ID, false); err != nil {
				errs = append(errs, err)
				continue
			}
			w.logger.Info("model pool channel disabled: model unavailable",
				"routeId", route.ID, "channelId", channel.ID, "model", channel.UpstreamModel)
		}
	}
	return errors.Join(errs...)
}

// conversionClientProtocols 是转换探测覆盖的客户端协议全集（plan-m3 §3.2）：
// 四个对外协议中"客户端协议无原生支持"的每个协议都要验证到各原生上游协议。
var conversionClientProtocols = []string{
	domain.ProtocolChat, domain.ProtocolMessages, domain.ProtocolResponses, domain.ProtocolGemini,
}

// maintainConversionProbes 按需把"需要转换但尚未验证"的链排入 model_pool_conversion_probes
// （docs/plan-m3.md §3.2；FR-POOL-024/025/029/033）：
//
//   - 触发条件：存在路由 route.Settings.AllowConversion == true，且路由有该 Key 的渠道；
//     该 (Key, 模型) 的原生支持集合 S 非空。模型键取 channel.UpstreamModel（自动生成的路由
//     route.Name == channel.UpstreamModel；与 T3 规划器 facts 的 nativeKey/conversionKey 一致）；
//   - 对每个客户端协议 C ∈ {chat,messages,responses,gemini} 且 C ∉ S，每个 P ∈ S、P != C：
//     若不存在受支持的转换证据 (C,P,basic) 且没有 next_at 未到期的失败转换探测行，
//     则 Ensure 一行 pending（已有行不覆盖）；
//   - 关闭 allowConversion 后已有行与证据都保留（不删证据、不花新预算）。
//
// 转换探测不写 model_pool_probes、不建路由（FR-POOL-024：身份独立，不借用原生结论）。
func (w *Worker) maintainConversionProbes(ctx context.Context, tokens map[int64]domain.UpstreamToken,
	routes []domain.Route, now time.Time) []error {
	var errs []error
	type tokenConversionState struct {
		evidence []domain.ProtocolEvidence
		probes   []domain.ConversionProbe
	}
	cache := make(map[int64]*tokenConversionState)
	load := func(tokenID int64) (*tokenConversionState, error) {
		if st, ok := cache[tokenID]; ok {
			return st, nil
		}
		evidence, err := w.store.ListProtocolEvidence(ctx, tokenID)
		if err != nil {
			return nil, err
		}
		probes, err := w.store.ListConversionProbesByToken(ctx, tokenID)
		if err != nil {
			return nil, err
		}
		st := &tokenConversionState{evidence: evidence, probes: probes}
		cache[tokenID] = st
		return st, nil
	}
	seen := make(map[string]struct{})
	for _, route := range routes {
		if !route.Settings.AllowConversion {
			continue // 未开启转换的模型不排期、不花探测预算（plan-m3 §3.2）
		}
		for _, channel := range route.Channels {
			if _, ok := tokens[channel.TokenID]; !ok {
				continue
			}
			// 模型键 = 渠道上游模型（自动生成路由时 route.Name == channel.UpstreamModel；
			// 规划器按 channel.UpstreamModel 查证据，排期必须写同一把键才能被选路消费）。
			model := channel.UpstreamModel
			if model == "" {
				model = route.Name
			}
			// 同一 (Key, 模型) 可能有多个渠道，排期只做一次。
			routeKey := strconv.FormatInt(channel.TokenID, 10) + "\x00" + model
			if _, ok := seen[routeKey]; ok {
				continue
			}
			seen[routeKey] = struct{}{}

			state, err := w.store.GetPoolState(ctx, channel.TokenID)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			// 池探测关闭时与原生探测一致：不自动排期（探测预算/自动探测总开关）。
			if !state.Config.Enabled || !state.Config.AutoProbe {
				continue
			}
			st, err := load(channel.TokenID)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			// S 只认"原生 + basic + 有效"的协议支持证据（FR-POOL-024/030）。
			supported := supportedNativeFrom(st.evidence, model, now)
			if len(supported) == 0 {
				continue
			}
			existing := make(map[string]domain.ConversionProbe, len(st.probes))
			for _, row := range st.probes {
				existing[conversionProbeKey(row.Model, row.ClientProtocol, row.UpstreamProtocol)] = row
			}
			for _, client := range conversionClientProtocols {
				if containsProtocol(supported, client) {
					continue // C ∈ S：原生已支持，不需要转换链
				}
				for _, upstream := range supported {
					if upstream == client {
						continue
					}
					// 已有受支持的转换证据 → 链已证明，不再排期（FR-POOL-024/030）。
					if hasConversionEvidence(st.evidence, model, client, upstream, now) {
						continue
					}
					// 失败/重试行的 next_at 未到期 → 等它到期，避免每 tick 重置退避（FR-POOL-017）。
					if row, ok := existing[conversionProbeKey(model, client, upstream)]; ok &&
						(row.Status == domain.ConversionProbeFailed || row.Status == domain.ConversionProbeRetry) &&
						row.NextAt != nil && row.NextAt.After(now) {
						continue
					}
					if _, err := w.store.EnsureConversionProbe(ctx, domain.ConversionProbe{
						TokenID:          channel.TokenID,
						Model:            model,
						ClientProtocol:   client,
						UpstreamProtocol: upstream,
						Status:           domain.ConversionProbePending,
					}); err != nil {
						errs = append(errs, err)
					}
				}
			}
		}
	}
	return errs
}

func conversionProbeKey(model, clientProtocol, upstreamProtocol string) string {
	return model + "\x00" + clientProtocol + "\x00" + upstreamProtocol
}

func containsProtocol(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}

// hasConversionEvidence 判定 (token, model, client, upstream, basic) 是否有受支持的转换证据。
func hasConversionEvidence(evidence []domain.ProtocolEvidence, model, clientProtocol, upstreamProtocol string, now time.Time) bool {
	for _, e := range evidence {
		if e.Model != model || e.Feature != featureBasic {
			continue
		}
		if e.ClientProtocol != clientProtocol || e.UpstreamProtocol != upstreamProtocol {
			continue
		}
		if domain.ConversionChainSupported(e, now) {
			return true
		}
	}
	return false
}

// supportedNativeFrom 从已加载的证据里取该 (Key, 模型) 的原生协议集合：
// 只认"client == upstream + basic + 有效"的原生支持证据（FR-POOL-024/030）。
func supportedNativeFrom(evidence []domain.ProtocolEvidence, model string, now time.Time) []string {
	set := make(map[string]struct{}, 3)
	for _, e := range evidence {
		if e.Model != model || e.Feature != featureBasic {
			continue
		}
		if e.ClientProtocol != e.UpstreamProtocol {
			continue // 转换链证据不参与原生集合，也不能反向推断（FR-POOL-024）
		}
		if !e.Supported(now) {
			continue
		}
		set[e.ClientProtocol] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for protocol := range set {
		out = append(out, protocol)
	}
	sort.Strings(out)
	return out
}

// supportedNativeProtocols 返回该 (Key, 模型) 已被探测证据确认的原生协议集合。
// 身份是 (token, model, clientProtocol, upstreamProtocol, feature)，转换链不能借用原生结论（FR-POOL-024）。
func supportedNativeProtocols(ctx context.Context, store *persistence.Store, tokenID int64, model string, now time.Time) ([]string, error) {
	evidence, err := store.ListProtocolEvidence(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	return supportedNativeFrom(evidence, model, now), nil
}

func sameProtocols(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	left := append([]string(nil), a...)
	right := append([]string(nil), b...)
	sort.Strings(left)
	sort.Strings(right)
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
