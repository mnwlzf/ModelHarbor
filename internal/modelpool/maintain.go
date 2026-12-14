package modelpool

import (
	"context"
	"errors"
	"sort"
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
	tombstoned, err := w.store.IsRouteTombstoned(ctx, model)
	if err != nil {
		return err
	}
	if tombstoned {
		w.logger.Info("model pool skip route rebuild: tombstoned", "model", model)
		return nil
	}

	route, err := w.store.GetRouteByName(ctx, model)
	if errors.Is(err, persistence.ErrNotFound) {
		route, err = w.store.CreateRoute(ctx, model, domain.StrategyPriority)
		if errors.Is(err, persistence.ErrDuplicate) {
			// 并发探测同一模型：另一路已经建好路由，直接复用。
			route, err = w.store.GetRouteByName(ctx, model)
		}
	}
	if err != nil {
		return err
	}

	channelID, err := w.store.UpsertChannel(ctx, route.ID, token.ID, model, 0)
	if err != nil {
		return err
	}

	supported, err := w.supportedNativeProtocols(ctx, token.ID, model)
	if err != nil {
		return err
	}
	if len(supported) == 0 {
		return nil
	}

	channel, err := w.store.GetChannel(ctx, channelID)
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
	if err := w.store.UpdateChannelSettings(ctx, channelID, next); err != nil {
		return err
	}
	w.logger.Info("model pool channel updated",
		"routeId", route.ID, "channelId", channelID, "model", model, "protocols", supported)
	return nil
}

// Maintain 做两件幂等的事（不删除人工停用、不重建墓碑路由）：
//  1. 补建证据行：目录里 available 的模型 × 配置协议各有一条 pending（FR-POOL-001），
//     并对已通过且仍在有效期的证据补建路由/渠道（FR-POOL-003，进程重启后自愈）；
//  2. 目录对账：模型在目录里 available=0 → 停用对应渠道（FR-RT-005），不复活人工停用。
//
// 未命中目录的模型一律不动，避免把"目录未确认"误判成"不可用"（FR-POOL-005）。
func (w *Worker) Maintain(ctx context.Context, now time.Time) error {
	tokens, err := w.store.ListAllTokens(ctx)
	if err != nil {
		return err
	}
	var errs []error
	modelsByToken := make(map[int64]map[string]domain.TokenModel, len(tokens))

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
		for _, p := range probes {
			existing[probeKey(p.Model, p.Protocol)] = true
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
				if existing[probeKey(m.Name, protocol)] {
					continue
				}
				// M0 未实现媒体模型黑名单（FR-POOL-007 差距，见交付报告）。
				if err := w.store.UpsertProbe(ctx, domain.Probe{
					TokenID:  token.ID,
					Model:    m.Name,
					Protocol: protocol,
					Status:   domain.ProbePending,
				}); err != nil {
					errs = append(errs, err)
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

// supportedNativeProtocols 返回该 (Key, 模型) 已被探测证据确认的原生协议集合。
// 身份是 (token, model, clientProtocol, upstreamProtocol, feature)，转换链不能借用原生结论（FR-POOL-024）。
func (w *Worker) supportedNativeProtocols(ctx context.Context, tokenID int64, model string) ([]string, error) {
	now := w.clock.Now()
	evidence, err := w.store.ListProtocolEvidence(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, 3)
	for _, e := range evidence {
		if e.Model != model || e.Feature != featureBasic {
			continue
		}
		if e.ClientProtocol != e.UpstreamProtocol {
			continue // M0 只做原生（GAP-M0-03）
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
	return out, nil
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
