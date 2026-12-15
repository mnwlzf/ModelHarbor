// 本文件实现管理快照同步服务与计费核验（M4 Wave C；docs/plan-m4.md §6.2/§6.3）。
//
// 职责：
//   - SyncAccount：在 managementauth.Manager.Do 提供的有效管理会话内拉取 Sub2API 管理快照
//     （platform.SyncSub2APIForSite）并事务落库（Store.SaveManagementSnapshot）；失败保留
//     旧快照并写入固定失败码（不写上游原文）；成功后回调 OnSnapshot、对新导入 Key 调
//     Discover（默认应为 Service.DiscoverToken）、按需逐 Key 核验计费；
//   - SyncAccounts/SyncSite/SyncAll：批量逐个同步，单账号失败不中断；
//   - SyncDue：按 Store.ManagementDue（间隔 + 确定性抖动）到期扫描，逐个 SyncAccount(true)；
//   - Run：每 60 秒 SyncDue，不做隐藏 goroutine（由 app.StartWorkers 启动）；
//   - InspectTokenBilling：单 Key 现场计费核验（同步后自动核验与手动端点共用），
//     在 Auth.Do 内调 platform.InspectSub2APIBilling，合并保留并发/RPM/人工倍率/快照倍率，
//     窗口 = min(now + SnapshotTTLForInterval(interval), Key 到期)，再以账号管理代次为基线
//     调 Store.ApplyBillingInspection 原子写回。
//
// 需求编号：MH-SPEC-02 FR-UP-013~020、FR-UP-031/032/040；NFR-SEC-010。
//
// 不负责：会话续期/401 重试（internal/managementauth）、目录刷新细节（Service.DiscoverToken）、
// 上游 HTTP 细节（internal/platform）、管理 API 响应形状（internal/httpapi/upstreamapi）。
package upstreamsync

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
)

var (
	// ErrSyncBusy 表示该账号已有一次管理同步在进行（单飞互斥；API 映射 409 sync_busy）。
	ErrSyncBusy = errors.New("account sync already running")
	// ErrSyncDisabled 表示站点/账号停用或未配置管理凭证（不是失败，不写 last_error）。
	// 与 managementauth.ErrDisabled 是同一错误值，便于调用方按任一名字 errors.Is。
	ErrSyncDisabled = managementauth.ErrDisabled
	// ErrSyncUnsupported 表示站点平台不提供管理同步（当前仅 Sub2API）。
	ErrSyncUnsupported = managementauth.ErrUnsupported
	// ErrBillingUnsupported 表示该 Key 所属平台不支持自动计费核验（API 映射 400 unsupported_billing_inspection）。
	ErrBillingUnsupported = errors.New("billing inspection unsupported for this platform")
)

const (
	// syncAccountTimeout 是单账号一次管理同步（快照 + 导入 + 可选核验）的整体上限。
	// 平台层内部另有 60s 快照上限与 15s 单请求上限（FR-UP-015）。
	syncAccountTimeout = 90 * time.Second
	// managementFailureRecordTimeout 是失败落库的独立超时：父 ctx 可能已超时/取消，
	// 仍要把固定失败码写进 account_management（不写上游原文）。
	managementFailureRecordTimeout = 5 * time.Second
	// managementRunInterval 是 Run 的扫描周期（每 60 秒）。
	managementRunInterval = time.Minute
)

// 批量结果里的稳定错误码（与 docs/plan-m4.md §7 的错误码表对齐，可被前端 errors.json 本地化）。
const (
	syncResultBusy            = "sync_busy"
	syncResultDisabled        = "sync_disabled"
	syncResultUnsupported     = "sync_unsupported"
	syncResultIdentityChanged = "sync_identity_changed"
	syncResultFailed          = "management_sync_failed"
	syncResultCancelled       = "cancelled"
	syncResultAccountNotFound = domain.CodeAccountNotFound
)

// SyncResult 是一次账号级管理同步的结果（docs/plan-m4.md §6.2；字段与前端
// ManagementSyncResult 对齐）。Error 是稳定错误码（不写上游原文/凭证/URL）；
// BillingConfirmed/BillingFailed 恒输出（0 也输出）。
type SyncResult struct {
	AccountID        int64  `json:"accountId"`
	Name             string `json:"name"`
	OK               bool   `json:"ok"`
	Error            string `json:"error,omitempty"`
	BillingConfirmed int    `json:"billingConfirmed"`
	BillingFailed    int    `json:"billingFailed"`
	ImportedTokens   int    `json:"importedTokens"`
	SnapshotSyncedAt string `json:"snapshotSyncedAt,omitempty"`
}

// ManagementService 是管理快照同步与计费核验的入口。依赖由集成层注入：
//   - Auth 必须与 httpapi 的 Deps.Auth 是同一个 *managementauth.Manager，保证 Do/Refresh
//     共用每账号互斥（会话续期与快照拉取串行）；
//   - OnSnapshot 在快照事务提交后回调（Bump 目录 + 唤醒探测）；
//   - Discover 用于新导入 Key 的目录刷新；app 接线应传入目录刷新服务的 DiscoverToken。
//
// 字段允许为 nil 的部分：Clock（UTC 真实时钟）、Logger（slog.Default()）、
// OnSnapshot/Discover（跳过）；Auth 为 nil 时 NewManagementService 会用同一 Store 构造
// 一个默认 Manager，但集成层必须传入共享实例以保持互斥。
type ManagementService struct {
	Store  *persistence.Store
	Clock  *bizclock.Clock
	Auth   *managementauth.Manager
	Logger *slog.Logger
	// OnSnapshot 在快照提交后回调（Bump 目录 + 唤醒探测）。
	OnSnapshot func(accountID int64)
	// Discover 用于新导入 Key 的目录刷新（默认复用 Service.DiscoverToken）。
	Discover func(ctx context.Context, tokenID int64) ([]domain.TokenModel, error)

	// syncing 是账号级单飞互斥：同一账号的管理同步不并发（手动/后台/批量共用）。
	syncing sync.Map // map[int64]struct{}
}

// NewManagementService 构造管理同步服务；clock/logger 为空时使用默认值，
// auth 为空且 store 非空时用同一 Store 构造默认 Manager（集成层仍应传入共享的 Auth）。
func NewManagementService(store *persistence.Store, clock *bizclock.Clock, auth *managementauth.Manager, logger *slog.Logger, onSnapshot func(int64), discover func(context.Context, int64) ([]domain.TokenModel, error)) *ManagementService {
	if clock == nil {
		clock = bizclock.New(time.UTC)
	}
	if logger == nil {
		logger = slog.Default()
	}
	if auth == nil && store != nil {
		auth = managementauth.New(store, clock, logger)
	}
	return &ManagementService{
		Store:      store,
		Clock:      clock,
		Auth:       auth,
		Logger:     logger,
		OnSnapshot: onSnapshot,
		Discover:   discover,
	}
}

func (m *ManagementService) now() time.Time {
	if m != nil && m.Clock != nil {
		return m.Clock.Now()
	}
	return time.Now().UTC()
}

func (m *ManagementService) logger() *slog.Logger {
	if m != nil && m.Logger != nil {
		return m.Logger
	}
	return slog.Default()
}

// SyncAccount 同步一个账号的管理快照（FR-UP-013/015/017/018/019/032）。
//
// 流程：
//  1. 加载账号（名称用于结果；不存在 → account_not_found + persistence.ErrNotFound）；
//  2. 单飞互斥（已在同步 → ErrSyncBusy / sync_busy，不落 last_error）；
//  3. 90s 超时；Auth.Do 内 platform.SyncSub2APIForSite → Store.SaveManagementSnapshot
//     （同一事务完成身份绑定、Key 导入、设置重算、快照落库与目录版本递增）；
//  4. 失败：禁用/不支持不计错误；其它按固定码 RecordManagementFailure（保留旧快照），
//     返回稳定结果码与底层错误（供 API 层精确映射）；
//  5. 成功：OnSnapshot → 新导入 Key 逐个 Discover（失败只记日志，不影响同步）→
//     confirmBilling 时逐 Key 核验（§6.3；失败只计数，不阻断同步）。
func (m *ManagementService) SyncAccount(ctx context.Context, accountID int64, confirmBilling bool) (SyncResult, error) {
	result := SyncResult{AccountID: accountID}
	if m == nil || m.Store == nil {
		result.Error = syncResultFailed
		return result, errors.New("upstreamsync: management service is not configured")
	}
	if err := ctx.Err(); err != nil {
		result.Error = syncResultCancelled
		return result, err
	}
	account, err := m.Store.GetAccount(ctx, accountID)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			result.Error = syncResultAccountNotFound
		} else {
			result.Error = syncResultFailed
		}
		return result, err
	}
	result.Name = account.Name

	if _, loaded := m.syncing.LoadOrStore(accountID, struct{}{}); loaded {
		result.Error = syncResultBusy
		return result, ErrSyncBusy
	}
	defer m.syncing.Delete(accountID)

	if m.Auth == nil {
		result.Error = syncResultFailed
		return result, errors.New("upstreamsync: management authentication service is not configured")
	}

	syncCtx, cancel := context.WithTimeout(ctx, syncAccountTimeout)
	defer cancel()

	var saved persistence.SnapshotSaveResult
	var savedAt string
	err = m.Auth.Do(syncCtx, accountID, func(site domain.Site, credential string) error {
		snapshot, fetchErr := platform.SyncSub2APIForSite(syncCtx, site, credential)
		if fetchErr != nil {
			return fetchErr
		}
		at := m.now()
		saveResult, saveErr := m.Store.SaveManagementSnapshot(syncCtx, accountID, snapshot, credential, at)
		if saveErr != nil {
			return saveErr
		}
		saved = saveResult
		savedAt = persistence.FormatTime(at)
		return nil
	})
	if err != nil {
		failure := classifySyncFailure(err)
		if failure.record {
			// 父 ctx 可能已超时/取消；失败落库用独立短超时，保证固定码仍然写入。
			failCtx, failCancel := context.WithTimeout(context.WithoutCancel(syncCtx), managementFailureRecordTimeout)
			_ = m.Store.RecordManagementFailure(failCtx, accountID, failure.storedCode, m.now())
			failCancel()
		}
		result.Error = failure.resultCode
		if failure.record {
			m.logger().Warn("management.sync_failed",
				"accountId", accountID,
				"errorClass", syncErrorClass(err),
				"failureCode", failure.storedCode)
		}
		return result, err
	}

	result.OK = true
	result.ImportedTokens = len(saved.ImportedTokenIDs)
	result.SnapshotSyncedAt = savedAt

	if m.OnSnapshot != nil {
		m.OnSnapshot(accountID)
	}
	m.discoverImported(syncCtx, accountID, saved.ImportedTokenIDs)
	if confirmBilling {
		result.BillingConfirmed, result.BillingFailed = m.confirmAccountBilling(syncCtx, accountID)
	}
	return result, nil
}

// discoverImported 对新导入的本地 Key 逐个刷新目录并排探（FR-UP-019）。
// 失败只记日志、不影响已提交的快照同步；Discover 为 nil 时跳过（集成层应传 Service.DiscoverToken）。
func (m *ManagementService) discoverImported(ctx context.Context, accountID int64, tokenIDs []int64) {
	if len(tokenIDs) == 0 {
		return
	}
	if m.Discover == nil {
		m.logger().Debug("management.discover_skipped", "accountId", accountID, "tokens", len(tokenIDs))
		return
	}
	for _, tokenID := range tokenIDs {
		if err := ctx.Err(); err != nil {
			m.logger().Warn("management.discover_failed", "accountId", accountID, "tokenId", tokenID, "errorClass", "cancelled")
			return
		}
		if _, err := m.Discover(ctx, tokenID); err != nil {
			m.logger().Warn("management.discover_failed",
				"accountId", accountID, "tokenId", tokenID, "errorClass", errorClass(err))
		}
	}
}

// SyncAccounts 逐个同步给定账号（单账号失败不中断，结果与输入一一对应）。
// 每个元素都带稳定错误码；传入不存在的账号得到 account_not_found 而不影响其它账号。
func (m *ManagementService) SyncAccounts(ctx context.Context, accountIDs []int64, confirmBilling bool) []SyncResult {
	results := make([]SyncResult, 0, len(accountIDs))
	for _, accountID := range accountIDs {
		if err := ctx.Err(); err != nil {
			results = append(results, SyncResult{AccountID: accountID, Error: syncResultCancelled})
			continue
		}
		result, _ := m.SyncAccount(ctx, accountID, confirmBilling)
		results = append(results, result)
	}
	return results
}

// SyncSite 同步一个站点下全部"可管理同步"的账号：sub2api + 启用站点 + 启用账号且有管理凭证。
// 停用站点 → ErrSyncDisabled；非 sub2api → ErrSyncUnsupported；站点不存在 → persistence.ErrNotFound。
// 被跳过的账号（停用/无管理凭证）不进入结果、不产生 last_error。
func (m *ManagementService) SyncSite(ctx context.Context, siteID int64, confirmBilling bool) ([]SyncResult, error) {
	if m == nil || m.Store == nil {
		return nil, errors.New("upstreamsync: management service is not configured")
	}
	site, err := m.Store.GetSite(ctx, siteID)
	if err != nil {
		return nil, err
	}
	if !site.Enabled {
		return nil, ErrSyncDisabled
	}
	if site.Platform != domain.PlatformSub2API {
		return nil, ErrSyncUnsupported
	}
	accounts, err := m.Store.ListAccounts(ctx, siteID)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(accounts))
	for _, account := range accounts {
		if !account.Enabled || !account.HasManagementCredential {
			continue
		}
		ids = append(ids, account.ID)
	}
	return m.SyncAccounts(ctx, ids, confirmBilling), nil
}

// SyncAll 同步全部启用 Sub2API 站点下的可管理账号（单账号失败不中断）。
// 非 sub2api 站点、停用站点/账号、无管理凭证账号被跳过（不产生 last_error）。
func (m *ManagementService) SyncAll(ctx context.Context, confirmBilling bool) ([]SyncResult, error) {
	if m == nil || m.Store == nil {
		return nil, errors.New("upstreamsync: management service is not configured")
	}
	sites, err := m.Store.ListSites(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0)
	for _, site := range sites {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !site.Enabled || site.Platform != domain.PlatformSub2API {
			continue
		}
		accounts, listErr := m.Store.ListAccounts(ctx, site.ID)
		if listErr != nil {
			return nil, listErr
		}
		for _, account := range accounts {
			if !account.Enabled || !account.HasManagementCredential {
				continue
			}
			ids = append(ids, account.ID)
		}
	}
	return m.SyncAccounts(ctx, ids, confirmBilling), nil
}

// SyncDue 执行一次到期扫描（FR-UP-014）：Store.ManagementDue 给出到期账号（间隔 + 确定性抖动），
// 逐个 SyncAccount(true)；单账号失败不影响其它账号。只有到期列表读取失败或 ctx 取消才返回错误。
func (m *ManagementService) SyncDue(ctx context.Context, now time.Time) error {
	if m == nil || m.Store == nil {
		return errors.New("upstreamsync: management service is not configured")
	}
	ids, err := m.Store.ManagementDue(ctx, now)
	if err != nil {
		return err
	}
	for _, accountID := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, syncErr := m.SyncAccount(ctx, accountID, true); syncErr != nil {
			if errors.Is(syncErr, ErrSyncBusy) || errors.Is(syncErr, ErrSyncDisabled) || errors.Is(syncErr, ErrSyncUnsupported) {
				// 该账号正在手动同步或状态刚变化：本轮跳过，下一 tick 仍会按到期窗口重试。
				continue
			}
			m.logger().Warn("management.sync_account_failed",
				"accountId", accountID, "errorClass", syncErrorClass(syncErr))
		}
	}
	return nil
}

// Run 启动管理同步循环：每 60 秒执行一次 SyncDue(now)；ctx 取消后退出。
// 不做隐藏 goroutine（由 app.StartWorkers 启动）；启动时不立即同步（首个 tick 在 60 秒后）。
func (m *ManagementService) Run(ctx context.Context) {
	ticker := time.NewTicker(managementRunInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = m.SyncDue(ctx, m.now())
		}
	}
}

// ---------------------------------------------------------------------------
// 计费核验（FR-UP-031/032；docs/plan-m4.md §6.3）
// ---------------------------------------------------------------------------

// InspectTokenBilling 现场核验一个本地 Key 的计费模式/倍率并原子写回（手动端点与同步后
// 自动核验共用）。
//
// 流程：
//  1. 前置：Key 存在（否则 persistence.ErrNotFound）、站点为 Sub2API（否则 ErrBillingUnsupported）、
//     当前计费来源不是人工（否则 persistence.ErrBillingManual，且不发起上游调用）；
//  2. 读取本地快照/同步间隔：窗口 = min(now + SnapshotTTLForInterval(interval), Key 到期)；
//  3. Auth.Do（有效管理会话）内：读取账号 management_epoch 作为基线 →
//     platform.InspectSub2APIBilling（GET /keys/{id} 校验完整密钥 + 可选 /v1/sub2api/billing）；
//  4. 合并保留 Concurrency/RPMLimit/ManualRate/SnapshotRate/MaxAccountInflight（人工/快照配置
//     不被核验覆盖），写 BillingValidUntil=窗口；
//  5. Store.ApplyBillingInspection(tokenID, merged, epoch) 原子写回：
//     ErrBillingManual / ErrBillingInspectionStale / ErrBillingTokenGone 由调用方映射。
//
// 错误不携带上游正文/凭证/URL；upstreamID 由调用方校验（<=0 返回 invalid_billing）。
func (m *ManagementService) InspectTokenBilling(ctx context.Context, tokenID, upstreamID int64) (domain.TokenGatewaySettings, error) {
	if m == nil || m.Store == nil || m.Auth == nil {
		return domain.TokenGatewaySettings{}, errors.New("upstreamsync: management service dependencies are not configured")
	}
	if upstreamID <= 0 {
		return domain.TokenGatewaySettings{}, domain.Invalid(domain.CodeInvalidBilling, "上游 Key 编号非法")
	}
	site, account, err := m.Store.TokenOwner(ctx, tokenID)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	if site.Platform != domain.PlatformSub2API {
		return domain.TokenGatewaySettings{}, ErrBillingUnsupported
	}
	current, err := m.Store.GetTokenSettings(ctx, tokenID)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	if current.BillingSource == domain.BillingSourceManual {
		// 人工配置是权威：不覆盖、也不浪费上游调用（FR-UP-017）。
		return domain.TokenGatewaySettings{}, persistence.ErrBillingManual
	}
	secret, err := m.Store.TokenSecret(ctx, tokenID)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}

	var inspected domain.TokenGatewaySettings
	var state domain.ManagementState
	var epoch int64
	if err := m.Auth.Do(ctx, account.ID, func(managementSite domain.Site, managementAccess string) error {
		// 代次基线与窗口策略都在 Auth.Do 回调内读取：与本次核验实际使用的管理凭证同代，
		// 且与其他需要账号互斥的快照同步串行。
		baseline, epochErr := m.Store.AccountEpoch(ctx, account.ID)
		if epochErr != nil {
			return epochErr
		}
		loaded, stateErr := m.Store.ManagementState(ctx, account.ID)
		if stateErr != nil {
			return stateErr
		}
		v, inspectErr := platform.InspectSub2APIBilling(ctx, managementSite, managementAccess, secret, upstreamID)
		if inspectErr != nil {
			return inspectErr
		}
		state = loaded
		epoch = baseline
		inspected = v
		return nil
	}); err != nil {
		return domain.TokenGatewaySettings{}, err
	}

	ttl := domain.SnapshotTTLForInterval(state.Settings.Normalize().IntervalMinutes)
	now := m.now()
	until := now.Add(ttl)
	if expiry, ok := snapshotKeyExpiry(state, tokenID, upstreamID, now); ok && expiry.Before(until) {
		until = expiry
	}
	merged := mergeInspectionSettings(current, inspected, until)
	return m.Store.ApplyBillingInspection(ctx, tokenID, merged, epoch)
}

// mergeInspectionSettings 把核验结果与操作员/快照配置合并：
// 核验只回答"计费模式与现在实际倍率是什么"；并发/RPM/人工倍率/快照倍率由当前设置保留
// （与 Store.ApplyBillingInspection 的合并规则一致，双保险；GAP-M4-06）。
func mergeInspectionSettings(current, inspected domain.TokenGatewaySettings, validUntil time.Time) domain.TokenGatewaySettings {
	until := validUntil
	next := domain.TokenGatewaySettings{
		BillingMode:        inspected.BillingMode,
		BillingSource:      inspected.BillingSource,
		BillingValidUntil:  &until,
		Concurrency:        current.Concurrency,
		RPMLimit:           current.RPMLimit,
		ManualRate:         current.ManualRate,
		GroupID:            inspected.GroupID,
		GroupRate:          inspected.GroupRate,
		EffectiveRate:      inspected.EffectiveRate,
		SnapshotRate:       current.SnapshotRate,
		MaxAccountInflight: current.MaxAccountInflight,
	}
	if next.BillingMode == "" {
		next.BillingMode = domain.BillingUnknown
	}
	if next.BillingSource == "" {
		next.BillingSource = domain.BillingSourceInspection
	}
	return next
}

// snapshotKeyExpiry 从本地快照查 Key 自己的到期时间（用于封顶计费窗口）：
//   - 快照没有该 Key 或 Key 未设到期 → (zero, false)；
//   - 到期时间无法解析 → 不构成有效证据：返回 (now, true)，窗口当场失效（fail-closed）；
//   - 否则返回解析后的到期时间。
func snapshotKeyExpiry(state domain.ManagementState, tokenID, upstreamID int64, now time.Time) (time.Time, bool) {
	if state.Snapshot == nil {
		return time.Time{}, false
	}
	for _, key := range state.Snapshot.Keys {
		if key.LocalTokenID != tokenID && (upstreamID <= 0 || key.ID != upstreamID) {
			continue
		}
		if key.ExpiresAt == "" {
			return time.Time{}, false
		}
		expiry, err := time.Parse(time.RFC3339, key.ExpiresAt)
		if err != nil {
			return now, true
		}
		return expiry, true
	}
	return time.Time{}, false
}

// tokenBillingConfirmed 报告计费设置是否构成"按 token 计费的确认"（GAP-M4-05）：
// 仅 balance 模式 + 有实际有效倍率 + 窗口存在且未过期；subscription/未知/无倍率/过期都不算。
func tokenBillingConfirmed(settings domain.TokenGatewaySettings, now time.Time) bool {
	if settings.BillingMode != domain.BillingBalance || settings.EffectiveRate == nil {
		return false
	}
	return settings.BillingValidUntil != nil && settings.BillingValidUntil.After(now)
}

// confirmAccountBilling 对账号下所有 Key 做一次自动核验并返回 (confirmed, failed) 计数
// （FR-UP-032；docs/plan-m4.md §6.3）。失败不阻断同步，只计数并记日志：
//   - 停用 Key / 人工来源 Key：跳过，既不算确认也不算失败；
//   - 已有可用证据（domain.BillingConfirmed）：不重复调用上游，按 token 计费口径归类
//     （subscription 等非 token 计费计失败）；
//   - 无上游 Key 编号：无法核验，计失败（不假设已确认）；
//   - 其余：调用 InspectTokenBilling；成功后仅 balance + EffectiveRate + 有效窗口计确认，
//     否则计失败；ErrBillingManual 跳过；ErrBillingInspectionStale 与其它错误计失败。
func (m *ManagementService) confirmAccountBilling(ctx context.Context, accountID int64) (confirmed, failed int) {
	tokens, err := m.Store.ListTokens(ctx, accountID)
	if err != nil {
		m.logger().Warn("management.billing_confirm_failed", "accountId", accountID, "errorClass", syncErrorClass(err))
		return 0, 0
	}
	for _, token := range tokens {
		if ctx.Err() != nil {
			break
		}
		if !token.Enabled {
			continue
		}
		settings, settingsErr := m.Store.GetTokenSettings(ctx, token.ID)
		if settingsErr != nil {
			failed++
			m.logger().Warn("management.billing_confirm_failed",
				"accountId", accountID, "tokenId", token.ID, "errorClass", syncErrorClass(settingsErr))
			continue
		}
		if settings.BillingSource == domain.BillingSourceManual {
			// 人工配置是权威：作为证据既不算确认也不算失败。
			continue
		}
		now := m.now()
		if domain.BillingConfirmed(settings, now) {
			// 已有可用证据：不再消耗上游配额，只按"是否按 token 计费"归类。
			if tokenBillingConfirmed(settings, now) {
				confirmed++
			} else {
				failed++
			}
			continue
		}
		upstreamID := token.UpstreamID
		if upstreamID <= 0 {
			// 兼容旧行：回退到最近快照的 localTokenId 绑定（只读本地，不联网）。
			if id, lookupErr := m.Store.TokenUpstreamID(ctx, token.ID); lookupErr == nil {
				upstreamID = id
			}
		}
		if upstreamID <= 0 {
			// 没有上游身份可核验：不能把"无法核验"当成已确认。
			failed++
			continue
		}
		inspected, inspectErr := m.InspectTokenBilling(ctx, token.ID, upstreamID)
		switch {
		case inspectErr == nil:
			if tokenBillingConfirmed(inspected, m.now()) {
				confirmed++
			} else {
				failed++
			}
		case errors.Is(inspectErr, persistence.ErrBillingManual):
			// 读取与写回之间被操作员锁定为人工：本次既不算确认也不算失败。
		case errors.Is(inspectErr, persistence.ErrBillingInspectionStale):
			// 账号代次/凭证在核验期间变化：证据已丢弃，计为未确认。
			failed++
			m.logger().Warn("management.billing_confirm_failed",
				"accountId", accountID, "tokenId", token.ID, "errorClass", "billing_inspection_stale")
		default:
			failed++
			m.logger().Warn("management.billing_confirm_failed",
				"accountId", accountID, "tokenId", token.ID, "errorClass", syncErrorClass(inspectErr))
		}
	}
	return confirmed, failed
}

// ---------------------------------------------------------------------------
// 失败分类（固定失败码；NFR-SEC-010：不写上游原文/URL/凭证）
// ---------------------------------------------------------------------------

// syncFailure 描述一次同步失败如何对外表达：
//   - resultCode 进入 SyncResult.Error（API 级稳定码，可被前端 errors.json 本地化）；
//   - storedCode 落 account_management.last_error（持久层允许的固定码集合）；
//   - record=false 表示这不是"失败"，不写 last_error（禁用/不支持/取消/忙）。
type syncFailure struct {
	resultCode string
	storedCode string
	record     bool
}

// classifySyncFailure 把同步/核验错误归一为固定码（docs/plan-m4.md §6.2）：
//
//	management_unauthorized / management_invalid_response / management_changed /
//	management_identity / sync_timeout / sync_failed
//
// 禁用（ErrDisabled）、不支持（ErrUnsupported）、父 ctx 取消与单飞忙不落 last_error。
func classifySyncFailure(err error) syncFailure {
	switch {
	case err == nil:
		return syncFailure{}
	case errors.Is(err, ErrSyncBusy):
		return syncFailure{resultCode: syncResultBusy}
	case errors.Is(err, managementauth.ErrDisabled):
		return syncFailure{resultCode: syncResultDisabled}
	case errors.Is(err, managementauth.ErrUnsupported):
		return syncFailure{resultCode: syncResultUnsupported}
	case errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded):
		// 调用方主动取消（非本服务 90s 超时）不是同步失败，不污染 last_error。
		return syncFailure{resultCode: syncResultCancelled}
	case errors.Is(err, context.DeadlineExceeded):
		return syncFailure{resultCode: syncResultFailed, storedCode: "sync_timeout", record: true}
	case errors.Is(err, persistence.ErrManagementChanged):
		return syncFailure{resultCode: syncResultIdentityChanged, storedCode: "management_changed", record: true}
	case errors.Is(err, persistence.ErrManagementIdentity), errors.Is(err, persistence.ErrSessionAccountDuplicate):
		return syncFailure{resultCode: syncResultIdentityChanged, storedCode: "management_identity", record: true}
	case errors.Is(err, platform.ErrManagementUnauthorized),
		errors.Is(err, platform.ErrManagementForbidden),
		errors.Is(err, platform.ErrSessionOutcomeUnknown),
		errors.Is(err, managementauth.ErrReauthRequired),
		errors.Is(err, managementauth.ErrRefreshBackoff):
		return syncFailure{resultCode: syncResultFailed, storedCode: "management_unauthorized", record: true}
	case isInvalidManagementResponse(err):
		return syncFailure{resultCode: syncResultFailed, storedCode: "management_invalid_response", record: true}
	default:
		return syncFailure{resultCode: syncResultFailed, storedCode: "sync_failed", record: true}
	}
}

// isInvalidManagementResponse 识别平台层"管理响应格式/分页数据非法"类错误。
//
// T1 偏差：platform 目前只导出 ErrManagementUnauthorized/ErrManagementForbidden/
// ErrKeyGone/ErrSessionOutcomeUnknown，errManagementInvalidResponse/errManagementInvalidData
// 等是包内私有错误；这里按平台层稳定的错误文案归类，未命中时由调用方落到 sync_failed
// （仍是合法固定码）。若后续 platform 导出 invalid-response 哨兵，应改为 errors.Is 优先。
func isInvalidManagementResponse(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, marker := range []string{
		"管理数据格式不完整或无效",
		"管理响应格式或状态无效",
		"列表数据无效",
		"分页元数据不完整",
		"分页元数据无效",
		"分页总数无效",
		"分页集合在同步期间发生变化",
		"分页不完整或重复",
		"分页超过安全上限",
		"管理响应过大或读取失败",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// syncErrorClass 返回同步失败的可日志分类（不输出上游原文/URL/凭证；NFR-SEC-010）。
func syncErrorClass(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrSyncBusy):
		return "sync_busy"
	case errors.Is(err, managementauth.ErrDisabled):
		return "disabled"
	case errors.Is(err, managementauth.ErrUnsupported):
		return "unsupported"
	case errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, persistence.ErrManagementChanged):
		return "management_changed"
	case errors.Is(err, persistence.ErrManagementIdentity):
		return "management_identity"
	case errors.Is(err, persistence.ErrSessionAccountDuplicate):
		return "session_account_duplicate"
	case errors.Is(err, managementauth.ErrReauthRequired):
		return "reauth_required"
	case errors.Is(err, managementauth.ErrRefreshBackoff):
		return "refresh_backoff"
	case errors.Is(err, platform.ErrManagementUnauthorized):
		return "management_unauthorized"
	case errors.Is(err, platform.ErrManagementForbidden):
		return "management_forbidden"
	case errors.Is(err, platform.ErrSessionOutcomeUnknown):
		return "session_outcome_unknown"
	case isInvalidManagementResponse(err):
		return "management_invalid_response"
	case errors.Is(err, persistence.ErrNotFound):
		return "not_found"
	case errors.Is(err, persistence.ErrBillingManual):
		return "billing_manual_locked"
	case errors.Is(err, persistence.ErrBillingInspectionStale):
		return "billing_inspection_stale"
	default:
		return "failed"
	}
}

// 编译期断言：ManagementService 方法集与 docs/plan-m4.md §6.2 契约一致（供 T4 依赖）。
var (
	_ func(*persistence.Store, *bizclock.Clock, *managementauth.Manager, *slog.Logger, func(int64), func(context.Context, int64) ([]domain.TokenModel, error)) *ManagementService = NewManagementService
	_ func(*ManagementService, context.Context, int64, bool) (SyncResult, error)                                                                                                  = (*ManagementService).SyncAccount
	_ func(*ManagementService, context.Context, []int64, bool) []SyncResult                                                                                                       = (*ManagementService).SyncAccounts
	_ func(*ManagementService, context.Context, int64, bool) ([]SyncResult, error)                                                                                                = (*ManagementService).SyncSite
	_ func(*ManagementService, context.Context, bool) ([]SyncResult, error)                                                                                                       = (*ManagementService).SyncAll
	_ func(*ManagementService, context.Context, time.Time) error                                                                                                                  = (*ManagementService).SyncDue
	_ func(*ManagementService, context.Context)                                                                                                                                   = (*ManagementService).Run
	_ func(*ManagementService, context.Context, int64, int64) (domain.TokenGatewaySettings, error)                                                                                = (*ManagementService).InspectTokenBilling
)
