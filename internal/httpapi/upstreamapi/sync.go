// 手动同步与同步任务端点（M4 Wave C）：
// MH-SPEC-02 FR-UP-020；docs/plan-m4.md §7。
//
// 同步语义：
//   - 对 sub2api 且启用站点/账号且有管理凭证的账号：先管理快照同步
//     （ManagementService.SyncAccount，confirmBilling 由 ?billing=false 决定），
//     再对账号下 Key 做目录刷新（DiscoverToken/DiscoverAccount/DiscoverSite/DiscoverAll）；
//   - 无管理凭证 / New API / 停用账号：仅做既有目录刷新（保持旧行为与 TestSyncEndpoints 兼容）；
//   - 单账号入口在管理同步失败时返回 §7 映射的 HTTP 错误（如 409 reauth_required）；
//     批次入口单账号失败不中断，错误以稳定码写入 management[].error；
//   - 响应保留逐 Key 的 results/total/failed 结构，并新增 accounts/synced/management[]；
//   - 目录刷新结果的 error 归一为稳定码（前端按 errors.json 本地化）。
package upstreamapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/upstreamsync"
)

// codeSyncFailed 是目录刷新失败且无法进一步归类时的稳定码（errors.json 有对应文案）。
const codeSyncFailed = "sync_failed"

// billingConfirmedQuery 解析 ?billing=false（缺省/其它值为 true）：跳过同步后的自动计费核验。
func billingConfirmedQuery(r *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("billing"))) {
	case "false", "0", "off", "no":
		return false
	default:
		return true
	}
}

// managementSyncable 报告账号是否应执行管理快照同步：
// Sub2API + 启用站点 + 启用账号 + 已配置管理凭证（FR-UP-013/014）。
func managementSyncable(site domain.Site, account domain.Account) bool {
	return site.Platform == domain.PlatformSub2API && site.Enabled && account.Enabled && account.HasManagementCredential
}

// syncAccount 实现 POST /accounts/{id}/sync（FR-UP-020）：
// 先管理快照同步（失败按 §7 映射 HTTP 错误），随后目录刷新该账号下全部 Key。
func (h *handler) syncAccount(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	account, err := h.deps.Store.GetAccount(ctx, id)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	site, err := h.deps.Store.GetSite(ctx, account.SiteID)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	if h.deps.Sync == nil {
		h.fail(w, http.StatusNotImplemented, codeNotImplemented, "目录同步未配置")
		return
	}
	confirmBilling := billingConfirmedQuery(r)
	management := make([]upstreamsync.SyncResult, 0, 1)
	if managementSyncable(site, account) {
		if mgmt := h.management(); mgmt != nil {
			result, syncErr := mgmt.SyncAccount(ctx, id, confirmBilling)
			if syncErr != nil {
				// 单账号同步失败：不返回半成品结构，按 §7 映射为 409/400/502 错误信封。
				h.syncError(w, syncErr)
				return
			}
			management = append(management, result)
		}
	}
	results, err := h.deps.Sync.DiscoverAccount(ctx, id)
	if err != nil {
		h.catalogSyncError(w, err)
		return
	}
	h.writeSyncResponse(w, results, management)
}

// syncSite 实现 POST /sites/{id}/sync：整站逐账号管理同步 + 整站目录刷新。
// 单账号失败不中断；非 Sub2API / 停用站点或账号仅做目录刷新（旧行为）。
func (h *handler) syncSite(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	site, err := h.deps.Store.GetSite(ctx, id)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	if h.deps.Sync == nil {
		h.fail(w, http.StatusNotImplemented, codeNotImplemented, "目录同步未配置")
		return
	}
	accounts, err := h.deps.Store.ListAccounts(ctx, id)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	confirmBilling := billingConfirmedQuery(r)
	management := make([]upstreamsync.SyncResult, 0)
	for _, account := range accounts {
		if !managementSyncable(site, account) {
			continue
		}
		management = append(management, h.syncOneManagement(ctx, account, confirmBilling))
	}
	results, err := h.deps.Sync.DiscoverSite(ctx, id)
	if err != nil {
		h.catalogSyncError(w, err)
		return
	}
	h.writeSyncResponse(w, results, management)
}

// syncAll 实现 POST /sync：全部站点逐账号管理同步 + 全部目录刷新。
func (h *handler) syncAll(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	if h.deps.Sync == nil {
		h.fail(w, http.StatusNotImplemented, codeNotImplemented, "目录同步未配置")
		return
	}
	ctx := r.Context()
	sites, err := h.deps.Store.ListSites(ctx)
	if err != nil {
		h.catalogSyncError(w, err)
		return
	}
	confirmBilling := billingConfirmedQuery(r)
	management := make([]upstreamsync.SyncResult, 0)
	for _, site := range sites {
		if ctx.Err() != nil {
			break
		}
		if site.Platform != domain.PlatformSub2API || !site.Enabled {
			continue
		}
		accounts, listErr := h.deps.Store.ListAccounts(ctx, site.ID)
		if listErr != nil {
			continue
		}
		for _, account := range accounts {
			if !account.Enabled || !account.HasManagementCredential {
				continue
			}
			management = append(management, h.syncOneManagement(ctx, account, confirmBilling))
		}
	}
	results, err := h.deps.Sync.DiscoverAll(ctx)
	if err != nil {
		h.catalogSyncError(w, err)
		return
	}
	h.writeSyncResponse(w, results, management)
}

// syncOneManagement 执行一次批量中的单账号管理同步：失败不中断，错误归一为稳定码。
func (h *handler) syncOneManagement(ctx context.Context, account domain.Account, confirmBilling bool) upstreamsync.SyncResult {
	mgmt := h.management()
	if mgmt == nil {
		return upstreamsync.SyncResult{
			AccountID: account.ID, Name: account.Name, Error: domain.CodeManagementSyncFailed,
		}
	}
	result, syncErr := mgmt.SyncAccount(ctx, account.ID, confirmBilling)
	if syncErr != nil {
		result.AccountID = account.ID
		if result.Name == "" {
			result.Name = account.Name
		}
		result.OK = false
		if code := syncFailureCode(syncErr); code != "" {
			result.Error = code
		}
		if result.Error == "" {
			result.Error = domain.CodeManagementSyncFailed
		}
	}
	return result
}

// syncResponse 是同步端点的响应：旧字段（逐 Key 结果）与 M4 账号级管理结果并存。
type syncResponse struct {
	Results    []upstreamsync.Result     `json:"results"`
	Total      int                       `json:"total"`
	Failed     int                       `json:"failed"`
	Accounts   int                       `json:"accounts"`
	Synced     int                       `json:"synced"`
	Management []upstreamsync.SyncResult `json:"management"`
	// 账号级计费核验/导入汇总（management 非空时输出；与 T6 SyncResponse 对齐）。
	BillingConfirmed int `json:"billingConfirmed,omitempty"`
	BillingFailed    int `json:"billingFailed,omitempty"`
	ImportedTokens   int `json:"importedTokens,omitempty"`
}

// writeSyncResponse 返回逐 Key 结果与账号级管理结果：
//   - total/failed 保持"目录刷新"口径（failed 只计目录刷新失败）；
//   - accounts/synced 是管理同步口径（accounts=len(management)）；
//   - 单个账号失败不影响其它（已在 management[] 中按稳定码给出）。
func (h *handler) writeSyncResponse(w http.ResponseWriter, results []upstreamsync.Result, management []upstreamsync.SyncResult) {
	results = normalizeCatalogResults(results)
	if results == nil {
		results = []upstreamsync.Result{}
	}
	if management == nil {
		management = []upstreamsync.SyncResult{}
	}
	failed := 0
	for _, result := range results {
		if result.Error != "" {
			failed++
		}
	}
	synced, confirmed, billingFailed, imported := 0, 0, 0, 0
	for _, item := range management {
		if item.OK {
			synced++
		}
		confirmed += item.BillingConfirmed
		billingFailed += item.BillingFailed
		imported += item.ImportedTokens
	}
	resp := syncResponse{
		Results:    results,
		Total:      len(results),
		Failed:     failed,
		Accounts:   len(management),
		Synced:     synced,
		Management: management,
	}
	if len(management) > 0 {
		resp.BillingConfirmed = confirmed
		resp.BillingFailed = billingFailed
		resp.ImportedTokens = imported
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// normalizeCatalogResults 把目录刷新的可读失败原因归一为稳定码（errors.json 可本地化）。
func normalizeCatalogResults(results []upstreamsync.Result) []upstreamsync.Result {
	if len(results) == 0 {
		return results
	}
	out := make([]upstreamsync.Result, len(results))
	for i, result := range results {
		if result.Error != "" {
			result.Error = catalogErrorCode(result.Error)
		}
		out[i] = result
	}
	return out
}

// catalogErrorCode 映射 upstreamsync.Result.Error 的可读中文原因（见 upstreamsync.describeError）
// 为稳定错误码；未知文本归一为 sync_failed，不把上游原文透传到页面。
func catalogErrorCode(message string) string {
	switch message {
	case "上游模型目录读取失败":
		return domain.CodeUpstreamModelsFailed
	case "上游 Key 缺少凭证":
		return codeAccountTokenDisabled
	case "记录不存在":
		return domain.CodeNotFound
	case "目录刷新失败", "读取账号下的上游 Key 失败", "读取站点账号失败":
		return domain.CodeStorageError
	default:
		return codeSyncFailed
	}
}

// catalogSyncError 映射目录刷新入口的整体错误（旧行为：404/500）。
func (h *handler) catalogSyncError(w http.ResponseWriter, err error) {
	if errors.Is(err, persistence.ErrNotFound) {
		h.fail(w, http.StatusNotFound, domain.CodeNotFound, "记录不存在")
		return
	}
	h.logger().Error("upstreamapi.sync_failed", "errorCode", "storage_error")
	h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "同步失败")
}

type syncJob struct {
	TokenID     int64      `json:"tokenId"`
	Version     int        `json:"version"`
	NextRefresh *time.Time `json:"nextRefresh"`
	LastRefresh *time.Time `json:"lastRefresh"`
	LastError   string     `json:"lastError,omitempty"`
}

// managementSyncJob 是 GET /sync-jobs 的管理快照同步行（与 T6 ManagementSyncJob 对齐）。
// 未知时间点输出 null（不伪造 0/空时间）。
type managementSyncJob struct {
	AccountID       int64   `json:"accountId"`
	Name            string  `json:"name"`
	LastAttemptAt   *string `json:"lastAttemptAt"`
	NextAttemptAt   *string `json:"nextAttemptAt"`
	ExpiresAt       *string `json:"expiresAt"`
	LastError       string  `json:"lastError"`
	IntervalMinutes int     `json:"intervalMinutes"`
	SyncedAt        *string `json:"syncedAt"`
}

// syncJobs 查询目录刷新游标（jobs/total）与管理同步任务（management/managementTotal）。
// 管理行由 sites/accounts/management state 与时钟计算：nextAttemptAt = lastAttemptAt + interval + jitter；
// expiresAt = snapshot.syncedAt + SnapshotTTLForInterval(interval)。
func (h *handler) syncJobs(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	ctx := r.Context()
	states, err := h.deps.Store.ListPoolStates(ctx)
	if err != nil {
		h.storeError(w, err, domain.CodeNotFound)
		return
	}
	jobs := make([]syncJob, 0, len(states))
	for _, state := range states {
		jobs = append(jobs, syncJob{
			TokenID:     state.TokenID,
			Version:     state.Version,
			NextRefresh: state.NextRefresh,
			LastRefresh: state.LastRefresh,
			LastError:   state.LastError,
		})
	}
	management, err := h.managementSyncJobs(ctx)
	if err != nil {
		h.storeError(w, err, domain.CodeNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"jobs":            jobs,
		"total":           len(jobs),
		"management":      management,
		"managementTotal": len(management),
	})
}

// managementSyncJobs 构造管理同步任务行：范围与自动同步一致
// （Sub2API + 启用站点 + 启用账号 + 已配置管理凭证）。
func (h *handler) managementSyncJobs(ctx context.Context) ([]managementSyncJob, error) {
	out := make([]managementSyncJob, 0)
	sites, err := h.deps.Store.ListSites(ctx)
	if err != nil {
		return nil, err
	}
	for _, site := range sites {
		if site.Platform != domain.PlatformSub2API || !site.Enabled {
			continue
		}
		accounts, listErr := h.deps.Store.ListAccounts(ctx, site.ID)
		if listErr != nil {
			continue
		}
		for _, account := range accounts {
			if !account.Enabled || !account.HasManagementCredential {
				continue
			}
			state, stateErr := h.deps.Store.ManagementState(ctx, account.ID)
			if stateErr != nil {
				continue
			}
			job := managementSyncJob{
				AccountID:       account.ID,
				Name:            account.Name,
				LastError:       state.LastError,
				IntervalMinutes: state.Settings.Normalize().IntervalMinutes,
				NextAttemptAt:   nextAttemptAtFor(account.ID, state),
				ExpiresAt:       snapshotExpiresAtFor(state),
			}
			if state.LastAttemptAt != "" {
				last := state.LastAttemptAt
				job.LastAttemptAt = &last
			}
			if state.Snapshot != nil && state.Snapshot.SyncedAt != "" {
				syncedAt := state.Snapshot.SyncedAt
				job.SyncedAt = &syncedAt
			}
			out = append(out, job)
		}
	}
	return out, nil
}
