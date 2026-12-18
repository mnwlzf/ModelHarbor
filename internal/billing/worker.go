// Package billing 中本文件实现上游账单的对账采集 worker（MH-SPEC-07 FR-BILL-001~012；
// docs/plan-m2.md §3.2）。
//
// 职责边界（与 billing.go 的本地额度结算互不混淆——两套账，AGENTS.md §3）：
//   - 每轮：播种（SeedBillingPending）→ 本地缓存匹配（不联网）→ 到期任务（≤30）逐页读取；
//   - 先扣预算（写 billing_reads）再联网；被门/预算挡住只记 billing.page_waiting（不是错误）；
//   - 全局同一时刻只允许 1 个分页读；每页间隔 + 抖动、首读延迟、轮间隔、检查点缺失重扫
//     由 WorkerOptions 控制（测试可设为 0）；
//   - 失败状态用 context.WithoutCancel 落库；worker 故障不影响转发与报表接口；
//   - 日志只记 ID / 错误分类 / 状态，不打印凭证、请求正文、上游错误原文（NFR-SEC-010）。
package billing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/config"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
)

// 默认节拍与上限（MH-SPEC-07 FR-BILL-003；docs/plan-m2.md §3.2）。
const (
	DefaultInterval        = 10 * time.Second
	DefaultFirstReadDelay  = 90 * time.Second
	DefaultPageInterval    = 60 * time.Second
	DefaultPageJitter      = 20 * time.Second
	DefaultRoundInterval   = 5 * time.Minute
	DefaultRoundGap        = 30 * time.Minute
	DefaultAccountBudget   = 12
	DefaultOriginBudget    = 30
	DefaultHTTPTimeout     = 20 * time.Second
	DefaultMaxTasksPerTick = 30
	DefaultMaxSeedPerRound = 500

	// credentialFailureCode 表示任务所属账号缺少可用的管理凭证（FR-BILL-007：账号 scope 暂停）。
	credentialFailureCode = "management_credential_required"
	// managementEpochChangedReason 表示任务所属账号的管理代次已变化（换绑；FR-UP-012 / FR-BILL-009）：
	// 旧代次任务本轮停止，不扣预算、不联网、不写账，也绝不视为内部错误或重试打转。
	managementEpochChangedReason = "management_epoch_changed"
	// commitTimeout 是一次分页提交/失败落库的时间上限（与请求上下文解耦）。
	commitTimeout = 10 * time.Second
)

// WorkerOptions 是可调节拍与上限。语义（docs/plan-m2.md §3.2）：
//
//   - Interval / AccountBudget / OriginBudget / HTTPTimeout / MaxTasksPerTick / MaxSeedPerRound：
//     零值（或负值）取规格默认；
//   - RoundGap：零值取默认 30 分钟，负值表示 0（测试把检查点缺失重扫设成立即）；
//   - FirstReadDelay / PageInterval / PageJitter / RoundInterval：按字面值生效（0 即不等待），
//     方便验收把间隔设小；生产值来自 config（Load 已填默认 90s/60s/20s/300s）。
//     负值一律按 0 处理。
//
// 需要规格默认值时用 DefaultWorkerOptions()；从配置装配用 OptionsFromConfig(cfg)。
type WorkerOptions struct {
	Interval        time.Duration // tick 间隔，默认 10s
	FirstReadDelay  time.Duration // 播种/探测建任务后的首读延迟，默认 90s
	PageInterval    time.Duration // 相邻两次上游分页读的最小间隔，默认 60s
	PageJitter      time.Duration // 0–PageJitter 抖动，默认 20s
	RoundInterval   time.Duration // 一轮扫完到下一轮，默认 5min
	RoundGap        time.Duration // 检查点缺失重扫，默认 30min
	AccountBudget   int           // 每账号每小时读预算，默认 12
	OriginBudget    int           // 每同源每小时读预算，默认 30
	HTTPTimeout     time.Duration // 分页读取 HTTP 超时，默认 20s
	MaxTasksPerTick int           // 单 tick 任务数上限，默认 30
	MaxSeedPerRound int           // 每轮播种上限，默认 500（只能调低）
}

// DefaultWorkerOptions 返回规格默认值（docs/plan-m2.md §3.2）。
func DefaultWorkerOptions() WorkerOptions {
	return WorkerOptions{
		Interval:        DefaultInterval,
		FirstReadDelay:  DefaultFirstReadDelay,
		PageInterval:    DefaultPageInterval,
		PageJitter:      DefaultPageJitter,
		RoundInterval:   DefaultRoundInterval,
		RoundGap:        DefaultRoundGap,
		AccountBudget:   DefaultAccountBudget,
		OriginBudget:    DefaultOriginBudget,
		HTTPTimeout:     DefaultHTTPTimeout,
		MaxTasksPerTick: DefaultMaxTasksPerTick,
		MaxSeedPerRound: DefaultMaxSeedPerRound,
	}
}

// OptionsFromConfig 从服务配置装配 WorkerOptions（供 internal/app 调用）。
//
// 延迟类字段按 cfg 原值映射：config.Load 已填入规格默认，显式环境变量（含 0）原样生效；
// 手工构造的零值 config（如 e2e）得到 0 延迟与规格默认的预算/上限，便于测试。
func OptionsFromConfig(cfg config.Config) WorkerOptions {
	o := DefaultWorkerOptions()
	o.Interval = cfg.BillingTickInterval
	o.FirstReadDelay = cfg.BillingFirstReadDelay
	o.PageInterval = cfg.BillingPageInterval
	o.PageJitter = cfg.BillingPageJitter
	o.RoundInterval = cfg.BillingRoundInterval
	o.AccountBudget = cfg.BillingAccountBudgetPerHour
	o.OriginBudget = cfg.BillingOriginBudgetPerHour
	return o.normalized()
}

// normalized 把零值/负值归一为可运行的安全取值（规则见 WorkerOptions 注释）。
func (o WorkerOptions) normalized() WorkerOptions {
	if o.Interval <= 0 {
		o.Interval = DefaultInterval
	}
	if o.FirstReadDelay < 0 {
		o.FirstReadDelay = 0
	}
	if o.PageInterval < 0 {
		o.PageInterval = 0
	}
	if o.PageJitter < 0 {
		o.PageJitter = 0
	}
	if o.RoundInterval < 0 {
		o.RoundInterval = 0
	}
	if o.RoundGap == 0 {
		o.RoundGap = DefaultRoundGap
	} else if o.RoundGap < 0 {
		o.RoundGap = 0
	}
	if o.AccountBudget <= 0 {
		o.AccountBudget = DefaultAccountBudget
	}
	if o.OriginBudget <= 0 {
		o.OriginBudget = DefaultOriginBudget
	}
	if o.HTTPTimeout <= 0 {
		o.HTTPTimeout = DefaultHTTPTimeout
	}
	if o.MaxTasksPerTick <= 0 {
		o.MaxTasksPerTick = DefaultMaxTasksPerTick
	}
	if o.MaxSeedPerRound <= 0 || o.MaxSeedPerRound > DefaultMaxSeedPerRound {
		o.MaxSeedPerRound = DefaultMaxSeedPerRound
	}
	return o
}

// Worker 是上游账单对账采集器。它只读本地任务表、只通过 platform.FetchSub2APIUsage
// 访问上游账单端点；不触碰额度/价格/路由（FR-BILL-003/020）。
type Worker struct {
	store  *persistence.Store
	vault  *secure.Vault
	clock  *bizclock.Clock
	logger *slog.Logger
	opts   WorkerOptions
	client *http.Client

	// runMu 防止上一轮未结束时叠加执行（TryLock 失败直接跳过本轮）。
	runMu sync.Mutex
	// pageMu 保证全局同一时刻只允许 1 个分页读（FR-BILL-003）。
	pageMu sync.Mutex

	// jitter 可被测试替换；nil 时用 crypto/rand 在 [0, PageJitter] 取抖动。
	jitter func() time.Duration

	// lastPositions 记忆每个任务上一页的最旧位置，用于识别"整页重叠"（FR-BILL-005）。
	// 进程重启后为空时按"有进展"处理（不误报 approximate）。
	posMu         sync.Mutex
	lastPositions map[string]persistence.BillingPosition
}

// NewWorker 构造采集 worker；logger/clock 为空时取安全默认值。
//
// 同时把业务时区、首读延迟、播种上限注入持久层与平台适配层（docs/plan-m2.md §3.2/§3.4），
// 保证切日、usage 查询时区与任务调度同口径（FR-BILL-002/017）。
func NewWorker(store *persistence.Store, vault *secure.Vault, clock *bizclock.Clock,
	logger *slog.Logger, opts WorkerOptions) *Worker {

	if logger == nil {
		logger = slog.Default()
	}
	if clock == nil {
		clock = bizclock.New(time.UTC)
	}
	opts = opts.normalized()

	loc := clock.Location
	if loc == nil {
		loc = time.UTC
	}
	persistence.SetBillingLocation(loc)
	persistence.SetBillingFirstReadDelay(opts.FirstReadDelay)
	if store != nil {
		store.SetBillingFirstReadJitter(opts.PageJitter)
	}
	persistence.SetBillingSeedLimit(opts.MaxSeedPerRound)
	platform.SetUsageTimezone(loc.String())

	client := &http.Client{
		Timeout: opts.HTTPTimeout,
		// NFR-SEC-006：不跟随重定向（3xx 按上游不可达处理）。
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Worker{
		store:  store,
		vault:  vault,
		clock:  clock,
		logger: logger,
		opts:   opts,
		client: client,
		// 默认 rng：crypto/rand 在 [0, PageJitter] 取整数纳秒。
		jitter:        nil,
		lastPositions: make(map[string]persistence.BillingPosition),
	}
}

func (w *Worker) effectiveOptions(ctx context.Context) (WorkerOptions, error) {
	opts := w.opts
	s, err := w.store.GetBillingSchedule(ctx)
	if err != nil || s == nil {
		return opts, err
	}
	opts.FirstReadDelay = time.Duration(s.FirstReadDelaySeconds) * time.Second
	opts.PageInterval = time.Duration(s.PageIntervalSeconds) * time.Second
	opts.PageJitter = time.Duration(s.JitterSeconds) * time.Second
	opts.RoundInterval = time.Duration(s.RoundIntervalSeconds) * time.Second
	opts.AccountBudget = s.AccountBudgetPerHour
	opts.OriginBudget = s.OriginBudgetPerHour
	return opts, nil
}

// Options 返回生效的 worker 选项（测试/诊断用）。
func (w *Worker) Options() WorkerOptions { return w.opts }

// Start 启动采集循环（非阻塞）：立即跑一轮，之后每 Interval tick 一次（FR-BILL-003）。
// ctx 取消后 goroutine 退出；在途分页由调用方关闭存储前等待（或依赖数据库关闭）。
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
			}
		}
	}()
}

func (w *Worker) runOnceLogged(ctx context.Context) {
	if err := w.RunOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
		w.logger.Warn("billing.tick_failed", "errorCode", "storage_error")
	}
}

// RunOnce 执行一轮采集（可测试入口）：
//
//	播种（≤MaxSeedPerRound）→ 本地缓存匹配（不联网）→ 到期任务（≤MaxTasksPerTick）逐页读取
//	→ 清理过期账本与 48h 前读取审计。
//
// 单个任务失败不阻断其它任务；返回本轮可记录的错误汇总。
func (w *Worker) RunOnce(ctx context.Context) error {
	if !w.runMu.TryLock() {
		// 上一轮还在跑：直接跳过，避免同一范围被重复调度（并发安全由 runMu 保证）。
		return nil
	}
	defer w.runMu.Unlock()

	now := w.clock.Now()
	var errs []error

	// 1) 播种（FR-BILL-001）：只入已完成且真正发往上游的尝试；幂等。
	if err := w.store.SeedBillingPending(ctx, now); err != nil {
		w.logger.Warn("billing.seed_failed", "errorCode", "storage_error")
		return err
	}

	// 2) 本地缓存匹配（FR-BILL-006）：已缓存页对回 pending/探测事件，不联网，暂停期间也可用。
	if outcome, err := w.store.MatchCachedBilling(ctx, now); err != nil {
		w.logger.Warn("billing.local_match_failed", "errorCode", "storage_error")
		errs = append(errs, err)
	} else {
		w.logMatched(outcome.Matched, outcome.ProbeMatched)
	}

	// 3) 到期任务（≤MaxTasksPerTick）。
	opts, err := w.effectiveOptions(ctx)
	if err != nil {
		w.logger.Warn("billing.schedule_load_failed", "errorCode", "storage_error")
		return errors.Join(append(errs, err)...)
	}
	tasks, err := w.store.DueBillingTasks(ctx, now, w.opts.MaxTasksPerTick)
	if err != nil {
		w.logger.Warn("billing.task_load_failed", "errorCode", "storage_error")
		return errors.Join(append(errs, err)...)
	}
	// skippedAccounts 记录本轮因管理代次变化而停止的账号（FR-UP-012 / FR-BILL-009）：
	// 同一账号的后续任务直接跳过，不重复尝试、不重试打转，也不影响其它账号。
	skippedAccounts := make(map[int64]string)
	for _, task := range tasks {
		if ctx.Err() != nil {
			break
		}
		if reason, skipped := skippedAccounts[task.AccountID]; skipped {
			w.logger.Debug("billing.task_skipped",
				"accountId", task.AccountID, "siteId", task.SiteID,
				"model", task.Model, "day", task.Day, "page", task.Page,
				"reason", reason)
			continue
		}
		skipReason, err := w.processTask(ctx, task, w.clock.Now(), opts)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if skipReason != "" {
			skippedAccounts[task.AccountID] = skipReason
		}
	}

	// 4) 清理过期账本 / 缓存上限外行 / 48h 前读取审计（FR-BILL-003/007）。
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	if err := w.store.CleanupBilling(cleanupCtx, now); err != nil {
		w.logger.Warn("billing.cleanup_failed", "errorCode", "storage_error")
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// processTask 处理一个到期任务：取凭证 → 扣预算 → 读一页 → 提交/失败落库 → 记日志。
//
// 返回值 skipReason 非空表示该任务所属账号本轮因管理代次变化而停止（FR-UP-012）：调用方
// 据此跳过同账号剩余任务；这种停止是预期状态而不是错误，不计入 RunOnce 的错误汇总。
// error 只用于汇总存储类错误；上游失败与预算等待已在内部落库并记日志。
func (w *Worker) processTask(ctx context.Context, task persistence.BillingTask, now time.Time, opts WorkerOptions) (string, error) {

	base := []any{
		"accountId", task.AccountID,
		"siteId", task.SiteID,
		"model", task.Model,
		"day", task.Day,
		"page", task.Page,
		"pageSize", task.PageSize,
	}

	// 管理凭证：缺失/不可解密不是上游事实，按 FR-BILL-007 记账号 scope 暂停 15 分钟。
	credential, err := w.managementCredential(ctx, task.AccountID)
	if err != nil {
		w.logger.Warn("billing.page_blocked", append(base, "reason", credentialFailureCode)...)
		failCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
		defer cancel()
		if ferr := w.store.BillingReadFailed(failCtx, task, now, credentialFailureCode, 15*time.Minute, true); ferr != nil {
			if errors.Is(ferr, persistence.ErrManagementChanged) {
				// 账号被换绑/删除：旧代次任务不得把暂停写进新代次的门。
				w.logAccountSkipped(base)
				return managementEpochChangedReason, nil
			}
			w.logger.Error("billing.failure_state_persist_failed", append(base, "errorCode", "storage_error")...)
			return "", ferr
		}
		return "", nil
	}

	// 先扣预算（写 billing_reads）再联网（FR-BILL-003）；被门/预算挡住不是错误。
	jitter := w.jitterDuration(opts.PageJitter)
	accepted, err := w.store.ReserveBillingRead(ctx, task, now, opts.PageInterval, jitter,
		opts.AccountBudget, opts.OriginBudget)
	if err != nil {
		if errors.Is(err, persistence.ErrManagementChanged) {
			// 管理代次已变（FR-UP-012 / FR-BILL-009）：旧任务不扣预算、不联网、不写账；
			// 记录可读原因并停止该账号本轮，不当作内部错误。
			w.logAccountSkipped(base)
			return managementEpochChangedReason, nil
		}
		w.logger.Error("billing.read_budget_check_failed", append(base, "errorCode", "storage_error")...)
		return "", err
	}
	if !accepted {
		w.logger.Debug("billing.page_waiting", append(base, "reason", "gate_or_budget")...)
		return "", nil
	}

	readID := newReadID()
	// 事件顺序（FR-BILL-012）：read_reserved → page_started → (page_failed | page_committed)。
	w.logger.Debug("billing.read_reserved", append(base,
		"readId", readID,
		"cursorVersion", task.CursorVersion,
		"jitterSeconds", int64(jitter/time.Second))...)
	w.logger.Info("billing.page_started", append(base,
		"readId", readID,
		"totalBefore", task.Total,
		"scanCount", task.ScanCount,
		"approximate", task.Approximate,
		"checkpointTime", logTimeText(task.CheckpointTime),
		"checkpointId", task.CheckpointID,
		"headId", task.HeadID)...)

	started := time.Now()
	page, fetchErr := w.fetchPage(ctx, task, credential)
	if fetchErr != nil {
		if ctx.Err() != nil {
			// 进程收尾/取消：预算已计次，但不把取消当成上游失败（不冷却账号）。
			w.logger.Debug("billing.page_aborted", append(base, "readId", readID, "reason", "context_cancelled")...)
			return "", nil
		}
		failure := platform.ClassifyUsageError(fetchErr)
		failCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
		perr := w.store.BillingReadFailed(failCtx, task, now, failure.Code, failure.Retry, failure.Pause)
		cancel()
		if perr != nil {
			if errors.Is(perr, persistence.ErrManagementChanged) {
				// 读取期间发生换绑：失败状态不得写进新代次的冷却/暂停门与任务。
				w.logAccountSkipped(append(base, "readId", readID))
				return managementEpochChangedReason, nil
			}
			w.logger.Error("billing.failure_state_persist_failed",
				append(base, "readId", readID, "errorCode", "storage_error")...)
			return "", perr
		}
		w.logger.Warn("billing.page_failed", append(base,
			"readId", readID,
			"errorCode", failure.Code,
			"retryAfterSeconds", int64(failure.Retry/time.Second),
			"paused", failure.Pause,
			"elapsedMs", time.Since(started).Milliseconds())...)
		return "", nil
	}

	// 提交：即使父 context 在读取后被取消，已取回的页也要落库（原子事务）。
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	outcome, applyErr := w.applyPage(commitCtx, task, page, now, opts, jitter)
	cancel()
	if applyErr != nil {
		if errors.Is(applyErr, persistence.ErrBillingCursorConflict) {
			// 检查点被并发修改（如操作员改了页大小）：整页回滚，下一轮按新游标重扫。
			w.logger.Warn("billing.page_failed", append(base,
				"readId", readID,
				"errorCode", "checkpoint_conflict",
				"elapsedMs", time.Since(started).Milliseconds())...)
			return "", nil
		}
		if errors.Is(applyErr, persistence.ErrManagementChanged) {
			// 读取期间发生换绑（FR-UP-012 / FR-BILL-009）：整页回滚，旧代次数据不写入新代次
			// 账目/游标；保留旧账与旧 pending，记录可读原因并停止该账号本轮。
			w.logAccountSkipped(append(base, "readId", readID))
			return managementEpochChangedReason, nil
		}
		w.logger.Error("billing.page_commit_failed", append(base,
			"readId", readID,
			"errorCode", "storage_error",
			"records", len(page.Records),
			"total", page.Total,
			"elapsedMs", time.Since(started).Milliseconds())...)
		return "", applyErr
	}

	w.rememberPosition(task, outcome)
	w.logger.Info("billing.page_committed", append(base,
		"readId", readID,
		"records", len(page.Records),
		"total", page.Total,
		"nextPage", outcome.Task.Page,
		"scanCount", outcome.Task.ScanCount,
		"checkpointTime", logTimeText(outcome.Task.CheckpointTime),
		"checkpointId", outcome.Task.CheckpointID,
		"checkpointHit", outcome.Task.CheckpointHit,
		"headId", outcome.Task.HeadID,
		"approximate", outcome.Task.Approximate,
		"lastError", outcome.Task.LastError,
		"nextAt", logTimeText(outcome.Task.NextAt),
		"elapsedMs", time.Since(started).Milliseconds())...)

	// billing.request_matched / billing.probe_matched 只在事务提交后打印（FR-BILL-012）。
	w.logMatched(outcome.Matched, outcome.ProbeMatched)
	return "", nil
}

// logAccountSkipped 记录"该账号本轮因管理代次变化停止补账"的可读原因（FR-UP-012 /
// FR-BILL-009）：不是内部错误，不重试；旧账、旧 pending 与任务游标保持原样。
func (w *Worker) logAccountSkipped(args []any) {
	fields := make([]any, 0, len(args)+2)
	fields = append(fields, args...)
	fields = append(fields, "reason", managementEpochChangedReason)
	w.logger.Info("billing.account_skipped", fields...)
}

// managementCredential 读取并解密账号的管理凭证（usage 端点用）。
func (w *Worker) managementCredential(ctx context.Context, accountID int64) (string, error) {
	if w.vault == nil {
		return "", errors.New("vault unavailable")
	}
	account, err := w.store.GetAccount(ctx, accountID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(account.Credential) == "" {
		return "", errors.New("credential missing")
	}
	plain, err := w.vault.Decrypt(account.Credential)
	if err != nil || strings.TrimSpace(plain) == "" {
		return "", errors.New("credential unavailable")
	}
	return plain, nil
}

// fetchPage 执行一次分页读；pageMu 保证全局同一时刻只允许 1 个分页读（FR-BILL-003）。
func (w *Worker) fetchPage(ctx context.Context, task persistence.BillingTask, credential string) (platform.Sub2APIUsagePage, error) {
	w.pageMu.Lock()
	defer w.pageMu.Unlock()
	fetchCtx, cancel := context.WithTimeout(ctx, w.opts.HTTPTimeout)
	defer cancel()
	return platform.FetchSub2APIUsage(fetchCtx, w.client, task.BaseURL, credential,
		task.Model, task.Day, task.Page, task.PageSize)
}

// applyPage 提交一页并带回上一页位置（整页重叠判定，FR-BILL-005）。
func (w *Worker) applyPage(ctx context.Context, task persistence.BillingTask,
	page platform.Sub2APIUsagePage, now time.Time, opts WorkerOptions, jitter time.Duration) (persistence.BillingPageOutcome, error) {

	key := positionKey(task.AccountID, task.Model, task.Day)
	var previous *persistence.BillingPosition
	w.posMu.Lock()
	if pos, ok := w.lastPositions[key]; ok {
		copied := pos
		previous = &copied
	}
	w.posMu.Unlock()

	return w.store.ApplyBillingPage(ctx, task, page.Records, page.Total, now, persistence.BillingPageInput{
		Timing: persistence.BillingTiming{
			PageInterval:  opts.PageInterval,
			RoundInterval: opts.RoundInterval,
			RoundGap:      opts.RoundGap,
			Jitter:        jitter,
		},
		PreviousLast: previous,
	})
}

// rememberPosition 更新整页重叠判定所需的"上一页最旧位置"：一轮结束/重开时清除。
func (w *Worker) rememberPosition(task persistence.BillingTask, outcome persistence.BillingPageOutcome) {
	key := positionKey(task.AccountID, task.Model, task.Day)
	w.posMu.Lock()
	defer w.posMu.Unlock()
	if outcome.Task.Page > 1 && outcome.LastPosition != nil {
		w.lastPositions[key] = *outcome.LastPosition
		return
	}
	delete(w.lastPositions, key)
}

func positionKey(accountID int64, model, day string) string {
	return fmt.Sprintf("%d\x00%s\x00%s", accountID, model, day)
}

// jitterDuration 返回本次分页的随机抖动（0..PageJitter）；测试可注入 jitter。
func (w *Worker) jitterDuration(max time.Duration) time.Duration {
	if w.jitter != nil {
		return w.jitter()
	}
	if max <= 0 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max)+1))
	if err != nil {
		return 0
	}
	return time.Duration(n.Int64())
}

// newReadID 生成一次分页读的关联 ID（只用于日志串联，不含任何敏感信息）。
func newReadID() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%016x", uint64(time.Now().UnixNano()))
	}
	return hex.EncodeToString(buf)
}

// billingRef 把账本关联 ID（client:<id>）折成日志用的短哈希，不打印原始关联 ID
// （FR-BILL-012：billing_ref 是哈希）。
func billingRef(upstreamID string) string {
	sum := sha256.Sum256([]byte(upstreamID))
	return hex.EncodeToString(sum[:8])
}

// logMatched 在事务提交后记录匹配事件（FR-BILL-012）。金额不写日志，只记是否取到；
// 原始 client 关联 ID 只输出哈希。
func (w *Worker) logMatched(matches []persistence.BillingMatch, probes []persistence.ProbeBillingMatch) {
	for _, m := range matches {
		args := []any{
			"requestId", m.RequestID,
			"sequence", m.Sequence,
			"accountId", m.AccountID,
			"billingRef", billingRef(m.UpstreamID),
			"costSource", m.CostSource,
			"costPresent", m.CostPresent,
		}
		if m.InputTokens != nil {
			args = append(args, "inputTokens", *m.InputTokens)
		}
		if m.OutputTokens != nil {
			args = append(args, "outputTokens", *m.OutputTokens)
		}
		if m.CacheRead != nil {
			args = append(args, "cacheReadTokens", *m.CacheRead)
		}
		if m.CacheCreation != nil {
			args = append(args, "cacheWriteTokens", *m.CacheCreation)
		}
		w.logger.Info("billing.request_matched", args...)
	}
	for _, p := range probes {
		w.logger.Info("billing.probe_matched",
			"eventId", p.EventID,
			"accountId", p.AccountID,
			"tokenId", p.TokenID,
			"model", p.Model,
			"billingRef", billingRef(domain.Sub2APIBillingRequestID(p.ExternalID)),
			"costPresent", p.CostPresent)
	}
}

// logTimeText 输出日志用的 RFC3339 时间文本；零值输出空串（不伪造时间）。
func logTimeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
