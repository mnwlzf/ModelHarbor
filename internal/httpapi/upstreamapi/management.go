// 账号管理同步设置、上游分组批量创建与计费现场核验端点（M4 Wave C）：
// MH-SPEC-02 FR-UP-013~018/026/031/032/042；docs/plan-m4.md §7。
//
// 约定：
//   - 快照/设置读取只读本地库，不联网、不输出密钥（快照 Key 的 Secret 为 json:"-"）；
//   - 写操作只在显式请求时发生，响应不携带上游原文/URL/凭证；
//   - 所有端点 no-store，错误信封 `{error:{code,message}}`。
package upstreamapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
)

// ----------------------------- 管理同步设置与快照 -----------------------------

// managementStateResponse 是 GET/PUT /accounts/{id}/management 的响应：
// ManagementState 的既有字段 + 可计算时给出的只读时间点（RFC3339 字符串）。
type managementStateResponse struct {
	domain.ManagementState
	// SnapshotExpiresAt = 快照 syncedAt + SnapshotTTLForInterval(interval)；无快照/无法解析时省略。
	SnapshotExpiresAt *string `json:"snapshotExpiresAt,omitempty"`
	// NextAttemptAt = lastAttemptAt + interval + SyncJitter(accountID)；从未尝试时省略。
	NextAttemptAt *string `json:"nextAttemptAt,omitempty"`
}

// parseStoredTime 解析持久层的 RFC3339Nano 时间文本；空/非法返回 false（未知不猜测）。
func parseStoredTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

// snapshotExpiresAtFor 计算账号级快照有效期（FR-UP-016）：syncedAt + 2×间隔（clamp [15m,24h]）。
// 无快照或 syncedAt 不可解析 → nil（未知不伪造）。
func snapshotExpiresAtFor(state domain.ManagementState) *string {
	if state.Snapshot == nil {
		return nil
	}
	synced, ok := parseStoredTime(state.Snapshot.SyncedAt)
	if !ok {
		return nil
	}
	ttl := domain.SnapshotTTLForInterval(state.Settings.Normalize().IntervalMinutes)
	value := synced.Add(ttl).UTC().Format(time.RFC3339Nano)
	return &value
}

// nextAttemptAtFor 计算下一次到期同步时间（FR-UP-014）：lastAttemptAt + interval + 确定性抖动。
// 从未尝试或 lastAttemptAt 不可解析 → nil（由调度器视为立即到期，不在页面伪造时间）。
func nextAttemptAtFor(accountID int64, state domain.ManagementState) *string {
	last, ok := parseStoredTime(state.LastAttemptAt)
	if !ok {
		return nil
	}
	interval := state.Settings.Normalize().IntervalMinutes
	next := last.Add(time.Duration(interval)*time.Minute + domain.SyncJitter(accountID))
	value := next.UTC().Format(time.RFC3339Nano)
	return &value
}

func defaultManagementState() domain.ManagementState {
	return domain.ManagementState{Settings: domain.DefaultManagementSettings()}
}

func writeManagementState(w http.ResponseWriter, accountID int64, state domain.ManagementState) {
	httpx.WriteJSON(w, http.StatusOK, managementStateResponse{
		ManagementState:   state,
		SnapshotExpiresAt: snapshotExpiresAtFor(state),
		NextAttemptAt:     nextAttemptAtFor(accountID, state),
	})
}

// managementStateError 映射管理状态读取/写入的存储错误。
func (h *handler) managementStateError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		h.fail(w, http.StatusBadRequest, validation.Code, validation.Message)
	case errors.Is(err, persistence.ErrNotFound):
		h.fail(w, http.StatusNotFound, domain.CodeAccountNotFound, "账号不存在")
	default:
		h.logger().Error("upstreamapi.management_state_failed", "errorCode", domain.CodeStorageError)
		h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "管理状态读取失败")
	}
}

// getAccountManagement 实现 GET /accounts/{id}/management（FR-UP-013/014/016）：
// 返回设置、最近快照、最近一次尝试与可计算的过期/下次同步时间。非 Sub2API → 200 默认状态。
func (h *handler) getAccountManagement(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	account, err := h.deps.Store.GetAccount(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	site, err := h.deps.Store.GetSite(r.Context(), account.SiteID)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	if site.Platform != domain.PlatformSub2API {
		// New API 不提供管理同步：返回默认状态而不是错误（页面据此显示"不支持"）。
		writeManagementState(w, id, defaultManagementState())
		return
	}
	state, err := h.deps.Store.ManagementState(r.Context(), id)
	if err != nil {
		h.managementStateError(w, err)
		return
	}
	writeManagementState(w, id, state)
}

// managementUpdateRequest 是 PUT /accounts/{id}/management 的请求体：
// `{intervalMinutes, notes}`；同时容忍 GET 对象原样回传（只读字段忽略）。
type managementUpdateRequest struct {
	IntervalMinutes *int    `json:"intervalMinutes,omitempty"`
	Notes           *string `json:"notes,omitempty"`

	// 只读回显字段（MH-SPEC-10 §7：允许 GET 对象原样回传）。
	Settings          *domain.ManagementSettings `json:"settings,omitempty"`
	Snapshot          json.RawMessage            `json:"snapshot,omitempty"`
	LastAttemptAt     *string                    `json:"lastAttemptAt,omitempty"`
	LastError         *string                    `json:"lastError,omitempty"`
	SnapshotExpiresAt *string                    `json:"snapshotExpiresAt,omitempty"`
	NextAttemptAt     *string                    `json:"nextAttemptAt,omitempty"`
}

// putAccountManagement 实现 PUT /accounts/{id}/management（FR-UP-014）：
// 间隔 5–1440 分钟、备注 ≤2000 字节；非 Sub2API 不落库、返回 200 默认状态。
func (h *handler) putAccountManagement(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	var req managementUpdateRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	account, err := h.deps.Store.GetAccount(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	site, err := h.deps.Store.GetSite(r.Context(), account.SiteID)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	current, err := h.deps.Store.ManagementState(r.Context(), id)
	if err != nil {
		h.managementStateError(w, err)
		return
	}
	interval := current.Settings.Normalize().IntervalMinutes
	notes := current.Settings.Notes
	if req.IntervalMinutes != nil {
		interval = *req.IntervalMinutes
	} else if req.Settings != nil {
		interval = req.Settings.IntervalMinutes
	}
	if req.Notes != nil {
		notes = *req.Notes
	} else if req.Settings != nil {
		notes = req.Settings.Notes
	}
	if interval < domain.ManagementMinIntervalMinutes || interval > domain.ManagementMaxIntervalMinutes {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidSyncSettings,
			"同步间隔应为 5–1440 分钟")
		return
	}
	if len(notes) > domain.ManagementMaxNotesBytes {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidSyncSettings,
			"备注不能超过 2000 字节")
		return
	}
	if site.Platform != domain.PlatformSub2API {
		writeManagementState(w, id, defaultManagementState())
		return
	}
	settings := domain.ManagementSettings{IntervalMinutes: interval, Notes: notes}
	if err := h.deps.Store.SetManagementSettings(r.Context(), id, settings, h.now()); err != nil {
		h.managementStateError(w, err)
		return
	}
	h.bump(r.Context())
	state, err := h.deps.Store.ManagementState(r.Context(), id)
	if err != nil {
		h.managementStateError(w, err)
		return
	}
	writeManagementState(w, id, state)
}

// ----------------------------- 上游分组（key-groups / keys/bulk） -----------------------------

// keyGroupInfo 是 GET /accounts/{id}/key-groups 的单个分组（与 T6 KeyGroupInfo 对齐）。
type keyGroupInfo struct {
	GroupID          int64    `json:"groupId"`
	Name             string   `json:"name"`
	Platform         string   `json:"platform"`
	Status           string   `json:"status"`
	Rate             *float64 `json:"rate"`
	SubscriptionType string   `json:"subscriptionType"`
	KeyCount         int      `json:"keyCount"`
}

type keyGroupsResponse struct {
	Groups       []keyGroupInfo `json:"groups"`
	RequiresSync bool           `json:"requiresSync"`
	SyncedAt     string         `json:"syncedAt"`
}

// accountKeyGroups 实现 GET /accounts/{id}/key-groups（FR-UP-026/042）：
// 只读管理快照得出分组、倍率（用户覆盖优先）与已有 Key 数；无快照 → requiresSync=true。
func (h *handler) accountKeyGroups(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	account, err := h.deps.Store.GetAccount(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	site, err := h.deps.Store.GetSite(r.Context(), account.SiteID)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	if site.Platform != domain.PlatformSub2API {
		h.fail(w, http.StatusConflict, domain.CodeUnsupportedPlatform, "按分组创建仅适配 Sub2API；当前平台请手动录入 Key")
		return
	}
	state, err := h.deps.Store.ManagementState(r.Context(), id)
	if err != nil {
		h.managementStateError(w, err)
		return
	}
	out := keyGroupsResponse{Groups: []keyGroupInfo{}, RequiresSync: true}
	if state.Snapshot == nil {
		httpx.WriteJSON(w, http.StatusOK, out)
		return
	}
	counts := map[int64]int{}
	for _, key := range state.Snapshot.Keys {
		if key.GroupID != nil {
			counts[*key.GroupID]++
		}
	}
	for _, group := range state.Snapshot.Groups {
		rate := group.Rate
		if group.UserRate != nil {
			rate = group.UserRate
		}
		out.Groups = append(out.Groups, keyGroupInfo{
			GroupID:          group.ID,
			Name:             group.Name,
			Platform:         group.Platform,
			Status:           group.Status,
			Rate:             rate,
			SubscriptionType: group.SubscriptionType,
			KeyCount:         counts[group.ID],
		})
	}
	out.RequiresSync = false
	out.SyncedAt = state.Snapshot.SyncedAt
	httpx.WriteJSON(w, http.StatusOK, out)
}

type bulkCreateKeysRequest struct {
	GroupIDs      []int64 `json:"groupIds"`
	CreateMissing bool    `json:"createMissing"`
	NamePrefix    string  `json:"namePrefix"`
}

type bulkCreatedKey struct {
	GroupID    int64  `json:"groupId"`
	GroupName  string `json:"groupName"`
	UpstreamID int64  `json:"upstreamId"`
}

type bulkFailedKey struct {
	GroupName string `json:"groupName"`
	Reason    string `json:"reason"`
}

type bulkCreateKeysResult struct {
	Created      []bulkCreatedKey `json:"created"`
	Failed       []bulkFailedKey  `json:"failed"`
	Skipped      []string         `json:"skipped"`
	EnabledLocal int              `json:"enabledLocal"`
	SyncWarning  string           `json:"syncWarning,omitempty"`
}

// validUpstreamKeyName 校验上游 Key 名称（≤200 字节、非空、无控制字符），与 platform 写回校验一致。
func validUpstreamKeyName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || len(trimmed) > 200 {
		return false
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// bulkFailureReason 把上游创建失败归一为稳定错误码（不写上游原文，NFR-SEC-010）。
func bulkFailureReason(err error) string {
	switch {
	case errors.Is(err, platform.ErrManagementForbidden):
		return domain.CodeUpstreamForbidden
	case errors.Is(err, platform.ErrKeyGone):
		return domain.CodeUpstreamKeyGone
	default:
		return domain.CodeUpstreamWriteFailed
	}
}

// bulkCreateKeys 实现 POST /accounts/{id}/keys/bulk（FR-UP-026/042）：
//
//   - 前置：Sub2API、启用站点/账号且有管理凭证、已有快照（否则 409 sync_required）；
//   - 目标：createMissing 创建无 Key 的分组；否则按 groupIds 显式选择（已有 Key 的分组进 skipped）；
//   - 在 managementauth.Manager.Do 内逐个调 platform.CreateSub2APIKey；401 由 Do 续期后重试一次，
//     已 created/failed 的分组不重复尝试（避免上游出现重复 Key）；
//   - 创建成功后调用 Management.SyncAccount（导入新 Key）并 EnableTokensByUpstream 启用；
//     部分失败/同步失败都不丢已上游创建的 Key，失败以稳定码报告。
func (h *handler) bulkCreateKeys(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	accountID, ok := h.pathID(w, r)
	if !ok {
		return
	}
	var req bulkCreateKeysRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	prefix := strings.TrimSpace(req.NamePrefix)
	if len([]rune(prefix)) > 60 || strings.ContainsAny(prefix, "\r\n") || containsControl(prefix) {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidPrefix, "名称前缀过长或包含非法字符")
		return
	}
	if !req.CreateMissing && len(req.GroupIDs) == 0 {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidSelection, "请选择要创建的分组，或使用一键创建缺失")
		return
	}
	if len(req.GroupIDs) > 20 {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidSelection, "单次最多创建 20 个分组")
		return
	}

	ctx := r.Context()
	account, err := h.deps.Store.GetAccount(ctx, accountID)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	site, err := h.deps.Store.GetSite(ctx, account.SiteID)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	if site.Platform != domain.PlatformSub2API {
		h.fail(w, http.StatusConflict, domain.CodeUnsupportedPlatform, "按分组创建仅适配 Sub2API")
		return
	}
	if !site.Enabled || !account.Enabled || !account.HasManagementCredential {
		h.fail(w, http.StatusConflict, domain.CodeManagementSessionRequired, "请启用站点与账号并配置管理凭证")
		return
	}
	state, err := h.deps.Store.ManagementState(ctx, accountID)
	if err != nil {
		h.managementStateError(w, err)
		return
	}
	if state.Snapshot == nil {
		h.fail(w, http.StatusConflict, domain.CodeSyncRequired, "请先同步上游数据，读取分组与已有 Key 后再创建")
		return
	}

	counts := map[int64]int{}
	for _, key := range state.Snapshot.Keys {
		if key.GroupID != nil {
			counts[*key.GroupID]++
		}
	}
	byID := make(map[int64]domain.ManagementGroup, len(state.Snapshot.Groups))
	for _, group := range state.Snapshot.Groups {
		byID[group.ID] = group
	}
	targets := make([]domain.ManagementGroup, 0, len(state.Snapshot.Groups))
	if req.CreateMissing {
		for _, group := range state.Snapshot.Groups {
			if counts[group.ID] > 0 {
				continue
			}
			targets = append(targets, group)
		}
	} else {
		seen := map[int64]bool{}
		for _, groupID := range req.GroupIDs {
			group, exists := byID[groupID]
			if !exists || seen[groupID] {
				h.fail(w, http.StatusBadRequest, domain.CodeInvalidSelection, "分组不存在或重复")
				return
			}
			seen[groupID] = true
			targets = append(targets, group)
		}
	}

	result := bulkCreateKeysResult{
		Created: []bulkCreatedKey{},
		Failed:  []bulkFailedKey{},
		Skipped: []string{},
	}
	if len(targets) == 0 {
		httpx.WriteJSON(w, http.StatusOK, result)
		return
	}
	auth := h.auth()
	if auth == nil {
		h.fail(w, http.StatusInternalServerError, domain.CodeInternalError, "会话服务未配置")
		return
	}
	createdIDs := make([]int64, 0, len(targets))
	createdGroups := map[int64]bool{}
	failedGroups := map[int64]bool{}
	skippedSeen := map[int64]bool{}
	failedSeen := map[int64]bool{}
	authErr := auth.Do(ctx, accountID, func(managementSite domain.Site, access string) error {
		for _, group := range targets {
			if createdGroups[group.ID] {
				// 401 续期后的重试轮次：本轮已创建的分组不再重复创建/上报。
				continue
			}
			if counts[group.ID] > 0 {
				if !skippedSeen[group.ID] {
					skippedSeen[group.ID] = true
					result.Skipped = append(result.Skipped, group.Name)
				}
				continue
			}
			if failedGroups[group.ID] {
				// 已失败的分组不重试：上游可能已创建成功，重试会造出重复 Key。
				continue
			}
			name := group.Name
			if prefix != "" {
				name = prefix + "-" + group.Name
			}
			if !validUpstreamKeyName(name) {
				failedGroups[group.ID] = true
				if !failedSeen[group.ID] {
					failedSeen[group.ID] = true
					result.Failed = append(result.Failed, bulkFailedKey{GroupName: group.Name, Reason: domain.CodeInvalidTokenName})
				}
				continue
			}
			created, createErr := platform.CreateSub2APIKey(ctx, managementSite, access, name, group.ID)
			if createErr != nil {
				if errors.Is(createErr, platform.ErrManagementUnauthorized) {
					// 交回 Manager.Do：可续期时刷新后重试一次；已 created/failed 的分组不会被重复处理。
					return createErr
				}
				failedGroups[group.ID] = true
				if !failedSeen[group.ID] {
					failedSeen[group.ID] = true
					result.Failed = append(result.Failed, bulkFailedKey{GroupName: group.Name, Reason: bulkFailureReason(createErr)})
				}
				continue
			}
			createdIDs = append(createdIDs, created.ID)
			createdGroups[group.ID] = true
			result.Created = append(result.Created, bulkCreatedKey{GroupID: group.ID, GroupName: group.Name, UpstreamID: created.ID})
		}
		return nil
	})

	// 上游已创建的 Key 必须尽量导入并启用：即使本次 Auth.Do 后面失败/收到 401，也不丢已创建结果。
	if len(createdIDs) > 0 {
		h.importBulkCreatedKeys(ctx, accountID, createdIDs, &result)
	}
	if authErr != nil {
		h.tokenWriteError(w, authErr)
		return
	}
	if len(createdIDs) > 0 {
		h.bump(ctx)
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

// importBulkCreatedKeys 把上游已创建的 Key 同步导入本地并启用（FR-UP-019/026）；
// 失败只写 syncWarning（稳定码），不回滚已创建结果。
func (h *handler) importBulkCreatedKeys(ctx context.Context, accountID int64, upstreamIDs []int64, result *bulkCreateKeysResult) {
	mgmt := h.management()
	if mgmt == nil {
		result.SyncWarning = domain.CodeManagementSyncFailed
		return
	}
	syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotRefreshTimeout)
	defer cancel()
	syncResult, syncErr := mgmt.SyncAccount(syncCtx, accountID, false)
	if syncErr != nil || !syncResult.OK {
		code := syncFailureCode(syncErr)
		if code == "" {
			code = syncResult.Error
		}
		if code == "" {
			code = domain.CodeManagementSyncFailed
		}
		result.SyncWarning = code
		return
	}
	if _, enableErr := h.deps.Store.EnableTokensByUpstream(syncCtx, accountID, upstreamIDs); enableErr != nil {
		result.SyncWarning = "sync_failed"
		return
	}
	// enabledLocal 统计本次创建且当前已启用的本地 Key（快照导入默认启用，Enable 只补停用项）。
	createdSet := make(map[int64]bool, len(upstreamIDs))
	for _, id := range upstreamIDs {
		createdSet[id] = true
	}
	tokens, listErr := h.deps.Store.ListTokens(syncCtx, accountID)
	if listErr != nil {
		return
	}
	enabled := 0
	for _, token := range tokens {
		if token.Enabled && createdSet[token.UpstreamID] {
			enabled++
		}
	}
	result.EnabledLocal = enabled
}

// containsControl 报告字符串是否包含控制字符（名称/前缀输入校验）。
func containsControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// ----------------------------- 计费现场核验 -----------------------------

type inspectBillingRequest struct {
	UpstreamID int64 `json:"upstreamId"`
}

// inspectTokenBilling 实现 POST /tokens/{id}/inspect-billing（FR-UP-031/032）：
//   - 非 Sub2API → 400 unsupported_billing_inspection；无管理凭证 → 409 management_session_required；
//   - upstreamId<=0 或与本地已绑定编号不一致 → 400 invalid_billing；
//   - 核验写回由 upstreamsync.ManagementService.InspectTokenBilling 在代次基线内原子完成；
//   - 成功返回最新 TokenGatewaySettings + 只读 windowRate/windowRateSource。
func (h *handler) inspectTokenBilling(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	tokenID, ok := h.pathID(w, r)
	if !ok {
		return
	}
	var req inspectBillingRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	token, err := h.deps.Store.GetToken(ctx, tokenID)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	site, account, err := h.deps.Store.TokenOwner(ctx, tokenID)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			h.fail(w, http.StatusNotFound, domain.CodeTokenNotFound, "账号 Key 不存在")
			return
		}
		h.logger().Error("upstreamapi.billing_owner_failed", "errorCode", domain.CodeStorageError)
		h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "账号 Key 读取失败")
		return
	}
	if site.Platform != domain.PlatformSub2API {
		h.fail(w, http.StatusBadRequest, domain.CodeUnsupportedBillingInspection, "仅 Sub2API 支持自动计费核验")
		return
	}
	if !account.HasManagementCredential {
		h.fail(w, http.StatusConflict, domain.CodeManagementSessionRequired, "账号未配置管理凭证，无法现场核验计费")
		return
	}
	if req.UpstreamID <= 0 || (token.UpstreamID > 0 && req.UpstreamID != token.UpstreamID) {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidBilling, "upstreamId 非法或与本地绑定不一致")
		return
	}
	mgmt := h.management()
	if mgmt == nil {
		h.fail(w, http.StatusInternalServerError, domain.CodeInternalError, "管理同步服务未配置")
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, snapshotRefreshTimeout)
	defer cancel()
	settings, err := mgmt.InspectTokenBilling(opCtx, tokenID, req.UpstreamID)
	if err != nil {
		h.billingInspectionError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, newGatewaySettingsResponse(settings, h.now()))
}
