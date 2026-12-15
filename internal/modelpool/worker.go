// Package modelpool 实现模型池主动探测 worker、证据写入与路由/渠道自动维护。
//
// 需求编号：
//   - MH-SPEC-04 FR-POOL-001（目录是候选来源）、003（路由自动生成）、004（删除不复活）、
//     009（探测请求形态）、010（预算与并发）、011（判定与归因）、013（探测正文不落库）、
//     015/016（调度节拍与四档优先级）、017（排期）、018（发现额度）、019（流量新鲜期停探）、
//     022（决策留痕）、024/025（证据身份与有效期）、029/030/031（协议支持发现）、
//     033（证据失效触发）
//   - MH-SPEC-05 FR-RT-001（路由自动维护）、005（停用的传播）
//   - MH-SPEC-06 FR-PROTO-013/033（M3 转换链探测与转换证据，docs/plan-m3.md §3）
package modelpool

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
)

// 调度上限与默认值（MH-SPEC-04 FR-POOL-010 表格）。
const (
	DefaultInterval          = 15 * time.Second
	DefaultConcurrency       = 3
	DefaultTimeout           = 45 * time.Second
	DefaultSiteRatePerMinute = 2
	DefaultSiteRatePerHour   = 30

	// leaseTTL 是工作租约（进程崩溃后自动过期），FR-POOL-010。
	leaseTTL = 5 * time.Minute
	// manualWindow 是人工触发后的 manual 档窗口，FR-POOL-016。
	manualWindow = time.Minute
	// accountBackoff 是账号级拒绝的最小退避，FR-POOL-010/011。
	accountBackoff = 15 * time.Minute
	// modelBackoff 是模型级失败的起步退避，FR-POOL-017。
	modelBackoff = 10 * time.Minute
	// unsupportedRetryAfter 是"端点不存在"的复审间隔，FR-POOL-031。
	unsupportedRetryAfter = 30 * 24 * time.Hour
	// transportGateBackoff 是传输类失败后的站点级短退避，FR-POOL-011。
	transportGateBackoff = time.Minute
	// DefaultDiscoveryDailyLimit 是每 Key 每业务日的发现额度，FR-POOL-018。
	DefaultDiscoveryDailyLimit = 12
)

// 四档优先级（FR-POOL-016；M0 未单独实现 bootstrap 档，见 docs/plan-mainline GAP-M0-06）。
const (
	TierManual       = "manual"
	TierRecovery     = "recovery"
	TierRevalidation = "revalidation"
	TierDiscovery    = "discovery"
)

// 决策值（FR-POOL-022：每次 tick 看过某个 Key 就落一条决策）。
const (
	decisionProbed  = "probed"
	decisionSkipped = "skipped"
)

// 决策原因码（FR-POOL-022 权威清单；未列出的档位用 tier 表示）。
const (
	reasonNotDue          = "not_due"
	reasonQueueEmpty      = "queue_empty"
	reasonBudgetDiscovery = "budget_discovery"
	reasonBudgetRate      = "budget_rate"
	reasonGateCooldown    = "gate_cooldown"
	reasonBackoff         = "backoff"
	reasonTrafficFresh    = "traffic_fresh"
	reasonLeaseHeld       = "lease_held"
	reasonCredential      = "credential"
)

// 同源预算的 kind（model_pool_origin_reads.kind）。
const (
	kindProbe     = "probe"
	kindDiscovery = "discovery"
)

// Options 是 worker 的可调上限；零值取默认。
type Options struct {
	Interval          time.Duration
	Concurrency       int
	Timeout           time.Duration
	SiteRatePerMinute int
	SiteRatePerHour   int
}

func (o Options) withDefaults() Options {
	if o.Interval <= 0 {
		o.Interval = DefaultInterval
	}
	if o.Concurrency <= 0 {
		o.Concurrency = DefaultConcurrency
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.SiteRatePerMinute <= 0 {
		o.SiteRatePerMinute = DefaultSiteRatePerMinute
	}
	if o.SiteRatePerHour <= 0 {
		o.SiteRatePerHour = DefaultSiteRatePerHour
	}
	return o
}

// Worker 是池维护与探测调度器。它只读本地事实，唯一出网口是 platform.Adapter。
type Worker struct {
	store   *persistence.Store
	vault   *secure.Vault
	clock   *bizclock.Clock
	adapter platform.Adapter
	logger  *slog.Logger
	opts    Options

	trigger     chan struct{}
	manualUntil atomic.Int64 // unix nano；Trigger 后 1 分钟内的探测按 manual 档
	sem         chan struct{}
	runMu       sync.Mutex // 防止上一轮未结束时叠加执行
}

// New 构造 worker；logger/clock 为空时取安全默认值。
func New(store *persistence.Store, vault *secure.Vault, clock *bizclock.Clock,
	adapter platform.Adapter, logger *slog.Logger, opts Options) *Worker {
	if logger == nil {
		logger = slog.Default()
	}
	if clock == nil {
		clock = bizclock.New(time.UTC)
	}
	opts = opts.withDefaults()
	return &Worker{
		store:   store,
		vault:   vault,
		clock:   clock,
		adapter: adapter,
		logger:  logger,
		opts:    opts,
		trigger: make(chan struct{}, 1),
		sem:     make(chan struct{}, opts.Concurrency),
	}
}

// Start 启动调度循环：
//   - 维护/复审循环：15 秒 tick、启动先跑一次，并响应 Trigger（FR-POOL-015）；
//   - 首探队列：1 秒 tick，只处理"仍有 pending 记录"的 Key，快速完成新 Key 的首批探测
//     （FR-POOL-020）。它仍然先扣预算/租约再联网，不是无限制并发。
func (w *Worker) Start(ctx context.Context) {
	go func() {
		w.runOnceLogged(ctx)
		ticker := time.NewTicker(w.opts.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				w.runOnceLogged(ctx)
			case <-w.trigger:
				w.runOnceLogged(ctx)
			}
		}
	}()
	go func() {
		w.runFirstLogged(ctx)
		ticker := time.NewTicker(FirstQueueInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				w.runFirstLogged(ctx)
			}
		}
	}()
}

// FirstQueueInterval 是首探队列节拍（FR-POOL-020）。
const FirstQueueInterval = time.Second

func (w *Worker) runFirstLogged(ctx context.Context) {
	if err := w.RunFirstOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
		w.logger.Warn("model pool first queue failed", "error", err.Error())
	}
}

// RunFirstOnce 跑一轮首探队列：只挑仍有 pending 证据的 Key，每 Key 一律最多 1 件。
func (w *Worker) RunFirstOnce(ctx context.Context) error {
	if !w.runMu.TryLock() {
		return nil
	}
	defer w.runMu.Unlock()

	now := w.clock.Now()
	tokens, siteByID, accounts, err := w.loadTopology(ctx)
	if err != nil {
		return err
	}
	tasks := make([]probeTask, 0, len(tokens))
	var errs []error
	for _, token := range tokens {
		probes, err := w.store.ListProbesByToken(ctx, token.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		hasPending := false
		for _, p := range probes {
			if p.Status == domain.ProbePending {
				hasPending = true
				break
			}
		}
		if !hasPending {
			// 转换链探测同为按需队列：原生没有 pending 时，仍有转换 pending 的 Key 也走首探队列
			// （plan-m3 §3.2：RunOnce/RunFirstOnce 每 Key 每轮最多 1 件、原生优先）。
			conversion, err := w.store.ListConversionProbesByToken(ctx, token.ID)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, p := range conversion {
				if p.Status == domain.ConversionProbePending {
					hasPending = true
					break
				}
			}
		}
		if !hasPending {
			continue
		}
		task, err := w.planToken(ctx, token, siteByID, accounts, now, false, true)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if task != nil {
			tasks = append(tasks, *task)
		}
	}
	return errors.Join(append(errs, w.runTasks(ctx, tasks)...)...)
}

// loadTopology 读取站点/账号映射，供调度使用。
func (w *Worker) loadTopology(ctx context.Context) ([]domain.UpstreamToken, map[int64]domain.Site, map[int64]domain.Account, error) {
	tokens, err := w.store.ListAllTokens(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	sites, err := w.store.ListSites(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	siteByID := make(map[int64]domain.Site, len(sites))
	for _, s := range sites {
		siteByID[s.ID] = s
	}
	accounts := make(map[int64]domain.Account)
	for _, s := range sites {
		list, err := w.store.ListAccounts(ctx, s.ID)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, a := range list {
			accounts[a.ID] = a
		}
	}
	return tokens, siteByID, accounts, nil
}

// runTasks 并发执行本轮任务（最多 Concurrency 个）。
func (w *Worker) runTasks(ctx context.Context, tasks []probeTask) []error {
	if len(tasks) == 0 {
		return nil
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, task := range tasks {
		wg.Add(1)
		go func(task probeTask) {
			defer wg.Done()
			w.sem <- struct{}{}
			defer func() { <-w.sem }()
			if err := w.runProbe(ctx, task); err != nil {
				w.logger.Warn("model pool probe failed",
					"tokenId", task.token.ID, "model", task.probe.Model,
					"protocol", task.probe.Protocol, "error", err.Error())
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}(task)
	}
	wg.Wait()
	return errs
}

func (w *Worker) runOnceLogged(ctx context.Context) {
	if err := w.RunOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
		w.logger.Warn("model pool run failed", "error", err.Error())
	}
}

// Trigger 非阻塞地请求尽快跑一轮（人工 probe-reset / 目录刷新后调用）。
// 之后 1 分钟内的探测按 manual 档处理，不受同源速率与发现额度限制（FR-POOL-016）。
func (w *Worker) Trigger() {
	w.manualUntil.Store(w.clock.Now().Add(manualWindow).UnixNano())
	select {
	case w.trigger <- struct{}{}:
	default:
	}
}

func (w *Worker) manualActive(now time.Time) bool {
	until := w.manualUntil.Load()
	return until > 0 && now.Before(time.Unix(0, until))
}

// RunOnce 执行一轮：幂等补建 → 目录对账 → 逐 Key 取一件到期工作 → 并发探测。
// 它是测试入口，同时被 Start 的 ticker 与 Trigger 调用（FR-POOL-015）。
func (w *Worker) RunOnce(ctx context.Context) error {
	if !w.runMu.TryLock() {
		// 上一轮还在跑：本轮直接跳过，避免同一 Key 被重复调度。
		return nil
	}
	defer w.runMu.Unlock()

	now := w.clock.Now()
	var errs []error

	// FR-POOL-001/003/004：每轮先做一次幂等补建与目录对账。
	if err := w.Maintain(ctx, now); err != nil {
		w.logger.Warn("model pool maintain failed", "error", err.Error())
		errs = append(errs, err)
	}

	tokens, siteByID, accounts, err := w.loadTopology(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	if len(tokens) == 0 {
		return errors.Join(errs...)
	}

	manual := w.manualActive(now)
	tasks := make([]probeTask, 0, len(tokens))
	for _, token := range tokens {
		task, err := w.planToken(ctx, token, siteByID, accounts, now, manual, false)
		if err != nil {
			w.logger.Warn("model pool schedule failed", "tokenId", token.ID, "error", err.Error())
			errs = append(errs, err)
			continue
		}
		if task != nil {
			tasks = append(tasks, *task)
		}
	}
	// 最多 Concurrency 个探测并发（FR-POOL-010）；每个 Key 一件工作且串行领取。
	return errors.Join(append(errs, w.runTasks(ctx, tasks)...)...)
}

// planToken 为单个上游 Key 选出一件本轮工作（每 Key 每轮最多 1 件，FR-POOL-015）。
func (w *Worker) planToken(ctx context.Context, token domain.UpstreamToken,
	siteByID map[int64]domain.Site, accounts map[int64]domain.Account,
	now time.Time, manual, bootstrap bool) (*probeTask, error) {

	site, ok := siteByID[token.SiteID]
	if !ok || !site.Enabled || !token.Enabled {
		// 三层启停是运行时判定，不级联写库（MH-SPEC-01 不变量 9 / FR-POOL-002）。
		return nil, nil
	}
	account, ok := accounts[token.AccountID]
	if !ok || !account.Enabled {
		return nil, nil
	}

	state, err := w.store.GetPoolState(ctx, token.ID)
	if err != nil {
		return nil, err
	}
	cfg := state.Config
	if !cfg.Enabled || !cfg.AutoProbe {
		return nil, nil
	}

	// 只探余额型来源：订阅/未确认不参与（FR-POOL-008）。
	settings, err := w.store.GetTokenSettings(ctx, token.ID)
	if err != nil {
		return nil, err
	}
	if ready, _ := settings.BillingReady(now); !ready {
		return nil, nil
	}

	// 流量新鲜期停探（FR-POOL-019）：该 Key 近期有成功真实请求则跳过合成探测。
	// trafficFreshMinutes 为负表示关闭闸门（MH-SPEC-04 §2.3）。
	if cfg.TrafficFreshMinutes >= 0 {
		last, err := w.store.LastTokenSuccess(ctx, token.ID)
		if err != nil {
			return nil, err
		}
		if last != nil && last.After(now.Add(-time.Duration(cfg.TrafficFreshMinutes)*time.Minute)) {
			return nil, w.recordDecision(ctx, token.ID, decisionSkipped, reasonTrafficFresh, "", now)
		}
	}

	// 账号级退避未到期 → 整账号暂停（FR-POOL-011）。
	backoff, _, err := w.store.GetAccountBackoff(ctx, token.AccountID)
	if err != nil {
		return nil, err
	}
	if backoff != nil && backoff.After(now) {
		return nil, w.recordDecision(ctx, token.ID, decisionSkipped, reasonBackoff, "", now)
	}

	probes, err := w.store.ListProbesByToken(ctx, token.ID)
	if err != nil {
		return nil, err
	}
	// FR-POOL-015/016 + plan-m3 §3.2：每 Key 每轮最多 1 件工作。
	//  - 普通档：原生探测优先（recovery > revalidation > discovery）；原生没有到期工作时才走转换探测
	//    （recovery > discovery）；
	//  - manual 档：原生 pending/失败到期 → 转换 pending/失败到期 → 原生已通过复审 → 其它未到期行。
	//    若 manual 仍无条件挑"最久未测的原生 probe"，已通过的原生复审会在 manual 窗口内饿死转换探测
	//    （Worker.Trigger 后 1 分钟内转换链证据永远排不上，e2e 开启 allowConversion 后即踩到）。
	var work *probeWork
	var skip string
	if manual {
		conversions, err := w.store.ListConversionProbesByToken(ctx, token.ID)
		if err != nil {
			return nil, err
		}
		work, skip = chooseManualWork(probes, conversions, now)
	} else {
		work, skip = chooseWork(probes, now, false, validityOf(cfg))
		if work == nil {
			conversions, err := w.store.ListConversionProbesByToken(ctx, token.ID)
			if err != nil {
				return nil, err
			}
			if len(conversions) > 0 {
				work, skip = chooseConversionWork(conversions, now)
			}
		}
	}
	if work == nil {
		return nil, w.recordDecision(ctx, token.ID, decisionSkipped, skip, "", now)
	}

	origin := siteOriginKey(token.SiteID)
	// 站点访问间隔：传输类失败后的短退避（FR-POOL-010/011）。
	gate, err := w.store.GetGate(ctx, origin)
	if err != nil {
		return nil, err
	}
	if gate != nil && gate.After(now) {
		return nil, w.recordDecision(ctx, token.ID, decisionSkipped, reasonGateCooldown, work.tier, now)
	}

	// 站点闸门：先扣预算再联网（FR-POOL-010）；人工触发不受同源速率限制（FR-POOL-016）。
	if work.tier != TierManual {
		perMinute := cfg.ProbeRatePerMinute
		if perMinute <= 0 {
			perMinute = w.opts.SiteRatePerMinute
		}
		minuteCount, err := w.store.CountOriginReads(ctx, origin, kindProbe, now.Add(-time.Minute))
		if err != nil {
			return nil, err
		}
		if minuteCount >= perMinute {
			return nil, w.recordDecision(ctx, token.ID, decisionSkipped, reasonBudgetRate, work.tier, now)
		}
		hourCount, err := w.store.CountOriginReads(ctx, origin, kindProbe, now.Add(-time.Hour))
		if err != nil {
			return nil, err
		}
		if hourCount >= w.opts.SiteRatePerHour {
			return nil, w.recordDecision(ctx, token.ID, decisionSkipped, reasonBudgetRate, work.tier, now)
		}
	}

	// 发现日额度：只有原生 discovery 档计数；复审/恢复/人工不计（FR-POOL-018）。
	// 首探队列的付费探测仍受同源速率约束，但不占"从未验证模型"的每日发现额度（FR-POOL-020）。
	// 转换探测不占 discoveryDailyLimit（plan-m3 §3.2）：它走同一 probe 预算（kindProbe），
	// 只为"已开 allowConversion 的链"补证据，不属于"从未验证模型"的发现额度。
	if work.tier == TierDiscovery && !bootstrap && work.clientProtocol == "" {
		limit := cfg.DiscoveryDailyLimit
		if limit <= 0 {
			limit = DefaultDiscoveryDailyLimit
		}
		used, err := w.store.CountOriginReads(ctx, tokenOriginKey(token.ID), kindDiscovery, w.clock.StartOfToday())
		if err != nil {
			return nil, err
		}
		if used >= limit {
			return nil, w.recordDecision(ctx, token.ID, decisionSkipped, reasonBudgetDiscovery, work.tier, now)
		}
	}

	// 工作租约：同一 Key 在任一时刻只有一个 worker 在探测（FR-POOL-010）。
	acquired, err := w.store.AcquirePoolLease(ctx, token.ID, now.Add(leaseTTL))
	if err != nil {
		return nil, err
	}
	if !acquired {
		return nil, w.recordDecision(ctx, token.ID, decisionSkipped, reasonLeaseHeld, work.tier, now)
	}
	return &probeTask{
		token: token, site: site, cfg: cfg, probe: work.probe, tier: work.tier,
		// clientProtocol 非空表示转换链探测：probe.Protocol 是上游协议 P。
		clientProtocol: work.clientProtocol,
	}, nil
}

// probeWork 是一件待执行的探测工作（(Key, 模型, 协议) × 档位）。
type probeWork struct {
	probe domain.Probe
	tier  string
	// clientProtocol 非空表示这是一件转换链探测：probe.Model 是模型、probe.Protocol 是上游协议 P，
	// clientProtocol 是客户端协议 C（plan-m3 §3.2/§3.3）。原生工作为空串。
	clientProtocol string
}

// chooseWork 按四档优先级选出一件工作（FR-POOL-016）：
// manual > recovery（退避结束的失败/重试）> revalidation（通过但临期）> discovery（从未验证）。
//
// 注意：planToken 的 manual 档改用 chooseManualWork（把转换探测与原生探测合并排序，
// 避免已通过的原生复审饿死转换探测）；这里的 manual 分支保留给直接调用与原生单测。
//
// M0 差距：recovery 档用"失败/重试且 next_at 已到"近似"Key 冷却到期后的一次复测"，
// 因为持久层不提供已过期冷却的读取接口；语义与 FR-RT-025 一致（退避结束后先复测）。
func chooseWork(probes []domain.Probe, now time.Time, manual bool, validity time.Duration) (*probeWork, string) {
	if len(probes) == 0 {
		return nil, reasonQueueEmpty
	}
	if manual {
		// manual 档不受 next_at/due_at 约束；优先取最久未测的一条。
		var pick *domain.Probe
		for i := range probes {
			if pick == nil || testedBefore(probes[i], *pick) {
				pick = &probes[i]
			}
		}
		return &probeWork{probe: *pick, tier: TierManual}, ""
	}
	for i := range probes {
		p := probes[i]
		if (p.Status == domain.ProbeFailed || p.Status == domain.ProbeRetry) && due(p.NextAt, now) {
			return &probeWork{probe: p, tier: TierRecovery}, ""
		}
	}
	for i := range probes {
		p := probes[i]
		if p.Status == domain.ProbePassed && revalidateDue(p, now, validity) {
			return &probeWork{probe: p, tier: TierRevalidation}, ""
		}
	}
	for i := range probes {
		p := probes[i]
		if p.Status == domain.ProbePending && due(p.NextAt, now) {
			return &probeWork{probe: p, tier: TierDiscovery}, ""
		}
	}
	return nil, reasonNotDue
}

func due(at *time.Time, now time.Time) bool { return at == nil || !at.After(now) }

// chooseConversionWork 按四档优先级为转换链探测选出一件工作（plan-m3 §3.2；FR-POOL-016）：
// recovery（failed/retry 且 next_at 到期）> discovery（pending 且到期）。
//
// 与原生 chooseWork 的差异：转换链通过是永久证据（FR-POOL-030），普通轮次不再复审已 passed 的行；
// manual 档的顺序由 chooseManualWork 统一决定（原生与转换合并排序）。
func chooseConversionWork(rows []domain.ConversionProbe, now time.Time) (*probeWork, string) {
	if len(rows) == 0 {
		return nil, reasonQueueEmpty
	}
	for i := range rows {
		row := rows[i]
		if (row.Status == domain.ConversionProbeFailed || row.Status == domain.ConversionProbeRetry) && due(row.NextAt, now) {
			return conversionWork(row, TierRecovery), ""
		}
	}
	for i := range rows {
		row := rows[i]
		if row.Status == domain.ConversionProbePending && due(row.NextAt, now) {
			return conversionWork(row, TierDiscovery), ""
		}
	}
	return nil, reasonNotDue
}

// chooseManualWork 是 manual 档（Worker.Trigger 后 1 分钟内）的选择顺序（plan-m3 §3.2）：
//
//  1. 原生 pending 或失败/重试已到期；
//  2. 转换 pending 或失败/重试已到期；
//  3. 原生已通过行（复审/复测）；
//  4. 兜底：原生未到期的失败/重试行，再转换未到期的失败/重试行（manual 仍跨过 next_at，不空转）。
//
// 同一桶内取最久未测的一行（与原生 manual 口径一致；nil tested_at 排在已测之前）。
// 这样已通过的原生复审不会在 manual 窗口内把"待验证/失败到期"的转换探测饿死（e2e 开启
// allowConversion 后调 Trigger 并连续 RunOnce 期望转换探测执行）。
func chooseManualWork(probes []domain.Probe, conversions []domain.ConversionProbe, now time.Time) (*probeWork, string) {
	if len(probes) == 0 && len(conversions) == 0 {
		return nil, reasonQueueEmpty
	}
	// 1) 原生 pending / 失败到期。
	if pick := pickManualNative(probes, now, true); pick != nil {
		return &probeWork{probe: *pick, tier: TierManual}, ""
	}
	// 2) 转换 pending / 失败到期。
	if pick := pickManualConversion(conversions, now, true); pick != nil {
		return conversionWork(*pick, TierManual), ""
	}
	// 3) 原生已通过行（复审/复测）。
	if pick := pickManualNativePassed(probes); pick != nil {
		return &probeWork{probe: *pick, tier: TierManual}, ""
	}
	// 4) 兜底：未到期的失败行（原生优先），manual 忽略 next_at。
	if pick := pickManualNative(probes, now, false); pick != nil {
		return &probeWork{probe: *pick, tier: TierManual}, ""
	}
	if pick := pickManualConversion(conversions, now, false); pick != nil {
		return conversionWork(*pick, TierManual), ""
	}
	return nil, reasonNotDue
}

// pickManualNative 在原生探测行里挑最久未测的非通过行；requireDue=true 时只取 next_at 已到期的。
// 沿用原生 manual 既有的 testedBefore 口径（多个从未测过的行时取排序靠后者），保持 M0/M2 行为不变。
func pickManualNative(probes []domain.Probe, now time.Time, requireDue bool) *domain.Probe {
	var pick *domain.Probe
	for i := range probes {
		p := probes[i]
		if p.Status == domain.ProbePassed {
			continue
		}
		if requireDue && !due(p.NextAt, now) {
			continue
		}
		if pick == nil || testedBefore(p, *pick) {
			pick = &probes[i]
		}
	}
	return pick
}

// pickManualNativePassed 在原生探测行里挑最久未测的已通过行（manual 复审/复测），口径同 pickManualNative。
func pickManualNativePassed(probes []domain.Probe) *domain.Probe {
	var pick *domain.Probe
	for i := range probes {
		p := probes[i]
		if p.Status != domain.ProbePassed {
			continue
		}
		if pick == nil || testedBefore(p, *pick) {
			pick = &probes[i]
		}
	}
	return pick
}

// pickManualConversion 在转换探测行里挑最久未测的非通过行；requireDue=true 时只取 next_at 已到期的。
// 未测行之间取排序靠前者（与转换探测的确定性顺序一致，避免同一批 pending 反复挑最后一条）。
func pickManualConversion(rows []domain.ConversionProbe, now time.Time, requireDue bool) *domain.ConversionProbe {
	var pick *domain.ConversionProbe
	for i := range rows {
		row := rows[i]
		if row.Status == domain.ConversionProbePassed {
			continue
		}
		if requireDue && !due(row.NextAt, now) {
			continue
		}
		if pick == nil || manualTestedBefore(row.TestedAt, pick.TestedAt) {
			pick = &rows[i]
		}
	}
	return pick
}

// manualTestedBefore 比较两行的 tested_at：nil（从未测过）排在已测之前；
// 两个都未测时保持候选顺序里的先来者（与原生 testedBefore 的"后者覆盖前者"区分开）。
func manualTestedBefore(a, b *time.Time) bool {
	if a == nil {
		return b != nil
	}
	if b == nil {
		return false
	}
	return a.Before(*b)
}

// conversionWork 把一条转换探测行包装成探测工作：probe.Protocol 记上游协议 P，
// probe.FailCount 供退避阶梯使用；clientProtocol 记客户端协议 C。
func conversionWork(row domain.ConversionProbe, tier string) *probeWork {
	return &probeWork{
		probe: domain.Probe{
			TokenID: row.TokenID, Model: row.Model, Protocol: row.UpstreamProtocol, FailCount: row.FailCount,
		},
		tier:           tier,
		clientProtocol: row.ClientProtocol,
	}
}

// revalidateDue 判定通过证据是否临期：due_at 已到，或剩余有效期 < 有效期 1/6（FR-POOL-016/017）。
func revalidateDue(p domain.Probe, now time.Time, validity time.Duration) bool {
	if due(p.DueAt, now) {
		return true
	}
	if p.ValidUntil != nil && validity > 0 && p.ValidUntil.Sub(now) < validity/6 {
		return true
	}
	return false
}

func testedBefore(a, b domain.Probe) bool {
	if a.TestedAt == nil {
		return true
	}
	if b.TestedAt == nil {
		return false
	}
	return a.TestedAt.Before(*b.TestedAt)
}

func (w *Worker) recordDecision(ctx context.Context, tokenID int64, decision, reason, tier string, now time.Time) error {
	// FR-POOL-022：被闸门挡住也落一条 skipped + reason，否则"为什么没探测"只剩日志。
	return w.store.AddProbeDecision(ctx, tokenID, decision, reason, tier, now)
}

func siteOriginKey(siteID int64) string   { return "site:" + strconv.FormatInt(siteID, 10) }
func tokenOriginKey(tokenID int64) string { return "token:" + strconv.FormatInt(tokenID, 10) }

func validityOf(cfg domain.ModelPoolConfig) time.Duration {
	hours := cfg.ProbeValidityHours
	if hours <= 0 {
		hours = domain.DefaultModelPoolConfig().ProbeValidityHours
	}
	return time.Duration(hours) * time.Hour
}

func probeKey(model, protocol string) string { return model + "\x00" + protocol }

// transportBackoff 是传输类失败的退避阶梯 10 → 20 → 40 → 60 分钟，封顶 60 分钟（FR-POOL-017）。
func transportBackoff(failCount int) time.Duration {
	switch {
	case failCount <= 0:
		return 10 * time.Minute
	case failCount == 1:
		return 20 * time.Minute
	case failCount == 2:
		return 40 * time.Minute
	default:
		return 60 * time.Minute
	}
}
