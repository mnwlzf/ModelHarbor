package modelpool

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/protocol"
	"modelharbor/internal/secure"
)

// 首探独立队列（FR-POOL-038 / DEC-014）。
//
// 与主动探测的边界：首探有自己的表（model_pool_first_queue / _reads / _leases）、自己的循环、
// 自己的互斥锁与并发、自己的站点速率与每 Key 每日上限、自己的租约、自己的超时与挑战参数；
// 不共享主动探测的 runMu、同源预算表、站点门与账号退避，也不调用 Maintain。
// 两条队列共享的只有"结果"：证据行（model_pool_probes / protocol_evidence）与路由维护。
//
// 归属：首探只处理 model_pool_probes.owner = first 的组合；给出结论后（通过、明确失败、
// 或尝试次数用尽）把行交回主动探测（owner = active）。
const (
	// TierFirst 是首探探测事件与决策的档位。
	TierFirst = "first"
	// firstLeaseTTL 是首探自己的租约（进程崩溃后自动过期）。
	firstLeaseTTL = 5 * time.Minute

	firstKindProbe = "probe"
	firstKindDaily = "daily"
)

// 首探队列的决策原因码（FR-POOL-022 的 first_* 系列）。
const (
	reasonFirstRateLimited = "first_rate_limited"
	reasonFirstDailyLimit  = "first_daily_limit"
	reasonFirstLeaseHeld   = "first_lease_held"
	reasonFirstExpired     = "first_expired"
)

// FirstWorker 是首探队列的执行器。
type FirstWorker struct {
	store   *persistence.Store
	vault   *secure.Vault
	clock   *bizclock.Clock
	adapter platform.Adapter
	logger  *slog.Logger

	mu      sync.Mutex // 防止上一轮未结束时叠加执行（首探自己的锁，与主动探测无关）
	trigger chan struct{}
}

// NewFirst 构造首探队列执行器；logger/clock 为空时取安全默认值。
func NewFirst(store *persistence.Store, vault *secure.Vault, clock *bizclock.Clock,
	adapter platform.Adapter, logger *slog.Logger) *FirstWorker {
	if logger == nil {
		logger = slog.Default()
	}
	if clock == nil {
		clock = bizclock.New(time.UTC)
	}
	return &FirstWorker{
		store: store, vault: vault, clock: clock, adapter: adapter, logger: logger,
		trigger: make(chan struct{}, 1),
	}
}

// Start 启动首探循环：节拍取 firstIntervalSeconds（每轮重读设置，保存后下一轮生效）。
func (f *FirstWorker) Start(ctx context.Context) {
	go func() {
		f.runOnceLogged(ctx)
		for {
			interval := f.interval(ctx)
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			case <-f.trigger:
				timer.Stop()
			}
			f.runOnceLogged(ctx)
		}
	}()
}

func (f *FirstWorker) interval(ctx context.Context) time.Duration {
	settings, err := f.store.GetProbeSettings(ctx)
	if err != nil || settings.FirstIntervalSeconds <= 0 {
		return time.Duration(domain.DefaultProbeSettings().FirstIntervalSeconds) * time.Second
	}
	return time.Duration(settings.FirstIntervalSeconds) * time.Second
}

// Trigger 非阻塞地请求尽快跑一轮（目录刷新 / probe-reset 后调用）。
func (f *FirstWorker) Trigger() {
	select {
	case f.trigger <- struct{}{}:
	default:
	}
}

func (f *FirstWorker) runOnceLogged(ctx context.Context) {
	if err := f.RunOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
		f.logger.Warn("first probe queue failed", "error", err.Error())
	}
}

// firstTask 是本轮要执行的一件首探工作。
type firstTask struct {
	token    domain.UpstreamToken
	site     domain.Site
	item     persistence.FirstQueueItem
	settings domain.ProbeSettings
}

// RunOnce 跑一轮首探队列：每 Key 最多 1 件，按首探自己的预算/租约/并发执行。
func (f *FirstWorker) RunOnce(ctx context.Context) error {
	if !f.mu.TryLock() {
		return nil
	}
	defer f.mu.Unlock()

	settings, err := f.store.GetProbeSettings(ctx)
	if err != nil {
		return err
	}
	if !settings.FirstEnabled {
		return nil
	}
	now := f.clock.Now()
	tokens, siteByID, accounts, err := loadTopology(ctx, f.store)
	if err != nil {
		return err
	}

	tasks := make([]firstTask, 0, len(tokens))
	var errs []error
	for _, token := range tokens {
		task, err := f.planToken(ctx, token, siteByID, accounts, now, settings)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if task != nil {
			tasks = append(tasks, *task)
		}
	}
	return errors.Join(append(errs, f.runTasks(ctx, tasks, settings.FirstConcurrency)...)...)
}

func (f *FirstWorker) runTasks(ctx context.Context, tasks []firstTask, concurrency int) []error {
	if len(tasks) == 0 {
		return nil
	}
	if concurrency <= 0 {
		concurrency = domain.DefaultProbeSettings().FirstConcurrency
	}
	sem := make(chan struct{}, concurrency)
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, task := range tasks {
		wg.Add(1)
		go func(task firstTask) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := f.runFirstProbe(ctx, task); err != nil {
				f.logger.Warn("first probe failed",
					"tokenId", task.token.ID, "model", task.item.Model,
					"protocol", task.item.Protocol, "error", err.Error())
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}(task)
	}
	wg.Wait()
	return errs
}

// planToken 为单个 Key 选出一件到期的首探工作；没有可做的事时返回 nil。
func (f *FirstWorker) planToken(ctx context.Context, token domain.UpstreamToken,
	siteByID map[int64]domain.Site, accounts map[int64]domain.Account,
	now time.Time, settings domain.ProbeSettings) (*firstTask, error) {

	site, ok := siteByID[token.SiteID]
	if !ok || !site.Enabled || !token.Enabled {
		return nil, nil
	}
	account, ok := accounts[token.AccountID]
	if !ok || !account.Enabled {
		return nil, nil
	}
	state, err := f.store.GetPoolState(ctx, token.ID)
	if err != nil {
		return nil, err
	}
	cfg := state.Config
	if !cfg.Enabled || !cfg.AutoProbe {
		return nil, nil
	}
	// 只探余额型来源：订阅/未确认不参与（FR-POOL-008）。
	tokenSettings, err := f.store.GetTokenSettings(ctx, token.ID)
	if err != nil {
		return nil, err
	}
	if ready, _ := tokenSettings.BillingReady(now); !ready {
		return nil, f.recordDecision(ctx, token.ID, decisionSkipped, "billing", now)
	}

	items, err := f.store.ListFirstQueueByToken(ctx, token.ID)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	probes, err := f.store.ListProbesByToken(ctx, token.ID)
	if err != nil {
		return nil, err
	}
	probeByKey := make(map[string]domain.Probe, len(probes))
	for _, p := range probes {
		probeByKey[probeKey(p.Model, p.Protocol)] = p
	}

	var (
		pick       *persistence.FirstQueueItem
		live       bool
		expiredAny bool
	)
	for i := range items {
		item := items[i]
		if item.Status != domain.FirstQueuePending && item.Status != domain.FirstQueueFailed {
			continue
		}
		probe, ok := probeByKey[probeKey(item.Model, item.Protocol)]
		if !ok || probe.Owner != domain.ProbeOwnerFirst {
			// 已交回主动探测或证据行不存在：不是首探队列的事。
			continue
		}
		live = true
		if !item.ExpiresAt.After(now) {
			expiredAny = true
			item.Status = domain.FirstQueueExpired
			item.LastError = reasonFirstExpired
			if err := f.store.SaveFirstQueueItem(ctx, item); err != nil {
				return nil, err
			}
			continue
		}
		if item.Attempts >= settings.FirstMaxAttempts {
			// 尝试次数用尽：交回主动探测（FR-POOL-038）。
			if err := f.store.SetProbeOwner(ctx, token.ID, item.Model, item.Protocol, domain.ProbeOwnerActive); err != nil {
				return nil, err
			}
			continue
		}
		if !due(&item.NextAt, now) {
			continue
		}
		pick = &items[i]
		break
	}
	if pick == nil {
		if !live {
			return nil, nil
		}
		if expiredAny {
			return nil, f.recordDecision(ctx, token.ID, decisionSkipped, reasonFirstExpired, now)
		}
		// 全部未到期：首探节拍远快于主动探测（默认 2 秒），未到期不值得每轮落一条决策。
		return nil, nil
	}

	// 首探自己的同源预算（先扣预算再联网由 runFirstProbe 负责，这里只做闸门判定）。
	origin := siteOriginKey(token.SiteID)
	minute, err := f.store.CountFirstReads(ctx, origin, firstKindProbe, now.Add(-time.Minute))
	if err != nil {
		return nil, err
	}
	if minute >= settings.FirstSiteRatePerMinute {
		return nil, f.recordDecision(ctx, token.ID, decisionSkipped, reasonFirstRateLimited, now)
	}
	hour, err := f.store.CountFirstReads(ctx, origin, firstKindProbe, now.Add(-time.Hour))
	if err != nil {
		return nil, err
	}
	if hour >= settings.FirstSiteRatePerHour {
		return nil, f.recordDecision(ctx, token.ID, decisionSkipped, reasonFirstRateLimited, now)
	}
	if settings.FirstKeyDailyLimit > 0 {
		used, err := f.store.CountFirstReads(ctx, tokenOriginKey(token.ID), firstKindDaily, f.clock.StartOfToday())
		if err != nil {
			return nil, err
		}
		if used >= settings.FirstKeyDailyLimit {
			return nil, f.recordDecision(ctx, token.ID, decisionSkipped, reasonFirstDailyLimit, now)
		}
	}

	acquired, err := f.store.AcquireFirstLease(ctx, token.ID, now.Add(firstLeaseTTL))
	if err != nil {
		return nil, err
	}
	if !acquired {
		return nil, f.recordDecision(ctx, token.ID, decisionSkipped, reasonFirstLeaseHeld, now)
	}
	return &firstTask{token: token, site: site, item: *pick, settings: settings}, nil
}

func (f *FirstWorker) recordDecision(ctx context.Context, tokenID int64, decision, reason string, now time.Time) error {
	return f.store.AddProbeDecision(ctx, tokenID, decision, reason, TierFirst, now)
}

// runFirstProbe 执行一次首探并落库判定结果；正文只在内存里用于判定（FR-POOL-013）。
func (f *FirstWorker) runFirstProbe(ctx context.Context, task firstTask) error {
	cleanup := context.WithoutCancel(ctx)
	defer func() {
		if err := f.store.ReleaseFirstLease(cleanup, task.token.ID); err != nil {
			f.logger.Warn("first probe lease release failed", "tokenId", task.token.ID, "error", err.Error())
		}
	}()

	now := f.clock.Now()
	credential, err := f.vault.Decrypt(task.token.Credential)
	if err != nil || credential == "" {
		// 凭证不可用不是上游事实，不能伪造证据（FR-POOL-005）；只记决策。
		f.logger.Warn("first probe skipped: credential unavailable", "tokenId", task.token.ID)
		return f.recordDecision(ctx, task.token.ID, decisionSkipped, reasonCredential, now)
	}

	// 先扣预算再联网，失败也计次（FR-POOL-010 的同一原则，但记在首探自己的预算表里）。
	if err := f.store.AddFirstRead(ctx, siteOriginKey(task.site.ID), firstKindProbe, now, 1); err != nil {
		return err
	}
	if err := f.store.AddFirstRead(ctx, tokenOriginKey(task.token.ID), firstKindDaily, now, 1); err != nil {
		return err
	}

	ch := newChallenge()
	req, err := buildProbeRequest(task.item.Protocol, task.item.Model, ch.Prompt, task.settings.FirstMaxOutputTokens)
	if err != nil {
		return f.applyFirstOutcome(ctx, task, probeOutcome{
			status:       domain.ProbeRetry,
			failureClass: failureTransport,
			errorCode:    errProbeShapeUnsupported,
		}, now)
	}

	timeout := time.Duration(task.settings.FirstTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = time.Duration(domain.DefaultProbeSettings().FirstTimeoutSeconds) * time.Second
	}
	forwardCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started := time.Now()
	resp, err := f.adapter.Forward(forwardCtx, task.site, credential, req)
	durationMS := time.Since(started).Milliseconds()
	if err != nil {
		return f.applyFirstOutcome(ctx, task, probeOutcome{
			status:       domain.ProbeRetry,
			failureClass: failureTransport,
			errorCode:    transportErrorCode(err),
			durationMS:   durationMS,
		}, now)
	}
	defer resp.Body.Close()

	externalID := probeClientRequestID(resp.Header)
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, probeBodyLimit))
	if readErr != nil {
		return f.applyFirstOutcome(ctx, task, probeOutcome{
			status:       domain.ProbeRetry,
			failureClass: failureTransport,
			errorCode:    errUpstreamNetwork,
			httpStatus:   resp.StatusCode,
			durationMS:   durationMS,
			externalID:   externalID,
		}, now)
	}

	outcome := classify(task.item.Protocol, resp.StatusCode, body)
	outcome.durationMS = durationMS
	outcome.externalID = externalID
	// 已解析用量（上游响应里报的 token）；没有 usage 保持 nil，不补 0（AGENTS.md §3）。
	outcome.usage = protocol.UsageFromResponse(protocol.Kind(task.item.Protocol), body)
	return f.applyFirstOutcome(ctx, task, outcome, now)
}

// applyFirstOutcome 落库一次首探结果：
//
//   - 通过：证据行 passed（有效期 firstValidityHours），写协议支持证据并维护路由/渠道；毕业。
//   - 模型类明确失败（400/404/405/422）：证据行 failed；端点不存在写 unsupported（30 天）；毕业。
//   - 账号类 / 传输类：证据行 failed / retry，按 firstRetryDelayMinutes 重试，
//     次数用尽后毕业；不写主动探测的账号退避与站点门（两条队列的退避互不影响）。
func (f *FirstWorker) applyFirstOutcome(ctx context.Context, task firstTask, outcome probeOutcome, now time.Time) error {
	settings := task.settings
	validity := time.Duration(settings.FirstValidityHours) * time.Hour
	retryDelay := time.Duration(settings.FirstRetryDelayMinutes) * time.Minute
	attempts := task.item.Attempts + 1

	probe := domain.Probe{
		TokenID:      task.token.ID,
		Model:        task.item.Model,
		Protocol:     task.item.Protocol,
		Owner:        domain.ProbeOwnerFirst,
		TestedAt:     &now,
		HTTPStatus:   outcome.httpStatus,
		FailureClass: outcome.failureClass,
		ErrorCode:    outcome.errorCode,
		FailCount:    attempts,
	}
	item := task.item
	item.TestedAt = &now
	item.LastError = outcome.errorCode
	item.Attempts = attempts

	graduate := false
	unsupportedEndpoint := false
	switch outcome.failureClass {
	case failureNone:
		validUntil := now.Add(validity)
		dueAt := validUntil.Add(-validity / 3) // FR-POOL-017：有效期 2/3 处复审
		probe.Status = domain.ProbePassed
		probe.ValidUntil = &validUntil
		probe.DueAt = &dueAt
		probe.NextAt = &dueAt
		probe.FailCount = 0
		probe.ErrorCode = ""
		item.Status = domain.FirstQueueDone
		item.Attempts = 0
		item.LastError = ""
		graduate = true
	case failureModel:
		probe.Status = domain.ProbeFailed
		next := now.Add(retryDelay)
		if isConvertibleProtocol(task.item.Protocol) &&
			(outcome.httpStatus == http.StatusNotFound || outcome.httpStatus == http.StatusMethodNotAllowed) {
			// 端点不存在 → 协议不支持，30 天后复审一次（FR-POOL-031）。
			next = now.Add(unsupportedRetryAfter)
			unsupportedEndpoint = true
		}
		probe.NextAt = &next
		item.Status = domain.FirstQueueFailed
		item.NextAt = next
		graduate = true
	default: // failureAccount / failureTransport：按首探自己的间隔重试
		next := now.Add(retryDelay)
		probe.NextAt = &next
		if outcome.failureClass == failureAccount {
			probe.Status = domain.ProbeFailed
		} else {
			probe.Status = domain.ProbeRetry
		}
		item.Status = domain.FirstQueueFailed
		item.NextAt = next
		if attempts >= settings.FirstMaxAttempts {
			graduate = true
		}
	}

	if err := f.store.UpsertProbe(ctx, probe); err != nil {
		return err
	}
	if err := f.store.SaveFirstQueueItem(ctx, item); err != nil {
		return err
	}

	switch {
	case probe.Status == domain.ProbePassed:
		if err := recordSupportedEvidence(ctx, f.store, task.token.ID, task.item.Model,
			task.item.Protocol, task.site.ID, now); err != nil {
			return err
		}
		if err := maintainOnPassed(ctx, f.store, f.logger, now, task.token, task.item.Model, task.item.Protocol); err != nil {
			return err
		}
	case unsupportedEndpoint:
		if err := recordUnsupportedEvidence(ctx, f.store, task.token.ID, task.item.Model,
			task.item.Protocol, task.site.ID, outcome, now); err != nil {
			return err
		}
	}
	if graduate {
		if err := f.store.SetProbeOwner(ctx, task.token.ID, task.item.Model, task.item.Protocol, domain.ProbeOwnerActive); err != nil {
			return err
		}
	}

	// 单次执行记录（FR-POOL-034）：正文与凭证永不落库（FR-POOL-013）。
	event := persistence.ProbeBillingEvent{
		TokenID:      task.token.ID,
		AccountID:    task.token.AccountID,
		Model:        task.item.Model,
		Protocol:     task.item.Protocol,
		Tier:         TierFirst,
		Status:       probe.Status,
		HTTPStatus:   outcome.httpStatus,
		ErrorCode:    outcome.errorCode,
		FailureClass: outcome.failureClass,
		DurationMS:   outcome.durationMS,
		At:           now,
		ExternalID:   outcome.externalID,
	}
	if outcome.usage != nil {
		// 未知 token 保持 nil（列可空），不写 0 冒充"未消耗"。
		event.InputTokens = outcome.usage.PromptTokens
		event.OutputTokens = outcome.usage.CompletionTokens
	}
	if _, err := f.store.AddProbeBillingEvent(ctx, event); err != nil {
		return err
	}
	return f.recordDecision(ctx, task.token.ID, decisionProbed, probe.Status, now)
}
