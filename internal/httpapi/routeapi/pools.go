package routeapi

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
)

// ----------------------------- 模型池分页 -----------------------------

type poolSourceView struct {
	SiteID      int64      `json:"siteId"`
	SiteName    string     `json:"siteName"`
	AccountID   int64      `json:"accountId"`
	AccountName string     `json:"accountName"`
	TokenID     int64      `json:"tokenId"`
	TokenName   string     `json:"tokenName"`
	Protocol    string     `json:"protocol"`
	Status      string     `json:"status"`
	ValidUntil  *time.Time `json:"validUntil"`
	ErrorCode   string     `json:"errorCode,omitempty"`
}

type poolModelView struct {
	Model     string           `json:"model"`
	Total     int              `json:"total"`
	Healthy   int              `json:"healthy"`
	Reachable bool             `json:"reachable"`
	State     string           `json:"state"` // available | pending | blocked
	States    map[string]int   `json:"states"`
	Protocols map[string]int   `json:"protocols"` // 每个协议已通过的证据条数
	Sources   []poolSourceView `json:"sources"`
}

// handleModelPools 按模型聚合探测证据（FR-POOL-035：只读本地记录，不请求上游）。
func (d Deps) handleModelPools(w http.ResponseWriter, r *http.Request) {
	page, err := httpx.QueryInt(r, "page", 1)
	if err != nil || page < 1 {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidPagination, "page 必须是从 1 开始的正整数")
		return
	}
	pageSize, err := httpx.QueryInt(r, "pageSize", 50)
	if err != nil || pageSize < 1 || pageSize > 50 {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidPagination, "pageSize 必须在 1–50 之间")
		return
	}
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	reach := strings.TrimSpace(r.URL.Query().Get("reach"))
	switch reach {
	case "", "reachable", "unreachable":
	default:
		writeError(w, http.StatusBadRequest, domain.CodeInvalidFilter, "reach 只能是 reachable 或 unreachable")
		return
	}
	siteID, err := httpx.QueryInt(r, "siteId", 0)
	if err != nil || siteID < 0 {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidFilter, "siteId 非法")
		return
	}

	ctx := r.Context()
	now := d.now()
	resolver, err := d.Store.ModelNameResolver(ctx)
	if err != nil {
		d.logger().Error("load model mappings failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取模型名称映射失败")
		return
	}
	probes, err := d.Store.ListAllProbes(ctx)
	if err != nil {
		d.logger().Error("list probes failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取探测证据失败")
		return
	}

	grouped := map[string]*poolModelView{}
	for _, probe := range probes {
		if siteID > 0 && probe.SiteID != int64(siteID) {
			continue
		}
		// FR-POOL-036：模型池按规范名聚合，探测证据行仍保留原始上游模型名。
		canonical := resolver.Canonical(probe.Model)
		if search != "" && !strings.Contains(strings.ToLower(canonical), strings.ToLower(search)) {
			continue
		}
		view, ok := grouped[canonical]
		if !ok {
			view = &poolModelView{
				Model:     canonical,
				States:    map[string]int{},
				Protocols: map[string]int{},
			}
			grouped[canonical] = view
		}
		view.Total++
		view.States[probe.Status]++
		if probe.EvidenceValid(now) {
			view.Healthy++
			view.Protocols[probe.Protocol]++
		}
		view.Sources = append(view.Sources, poolSourceView{
			SiteID: probe.SiteID, SiteName: probe.SiteName,
			AccountID: probe.AccountID, AccountName: probe.AccountName,
			TokenID: probe.TokenID, TokenName: probe.TokenName,
			Protocol: probe.Protocol, Status: probe.Status,
			ValidUntil: probe.ValidUntil, ErrorCode: probe.ErrorCode,
		})
	}

	all := make([]poolModelView, 0, len(grouped))
	reachableCount := 0
	for _, view := range grouped {
		view.Reachable = view.Healthy > 0
		switch {
		case view.Reachable:
			view.State = "available"
			reachableCount++
		case view.States[domain.ProbePending] > 0:
			view.State = "pending"
		default:
			view.State = "blocked"
		}
		sort.Slice(view.Sources, func(i, j int) bool {
			if view.Sources[i].TokenID != view.Sources[j].TokenID {
				return view.Sources[i].TokenID < view.Sources[j].TokenID
			}
			return view.Sources[i].Protocol < view.Sources[j].Protocol
		})
		all = append(all, *view)
	}
	if reach == "reachable" {
		all = filterModels(all, true)
	} else if reach == "unreachable" {
		all = filterModels(all, false)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Model < all[j].Model })

	total := len(all)
	start := (page - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	writeOK(w, map[string]any{
		"total":       total,
		"reachable":   reachableCount,
		"unreachable": len(grouped) - reachableCount,
		"page":        page,
		"pageSize":    pageSize,
		"models":      all[start:end],
	})
}

func filterModels(models []poolModelView, reachable bool) []poolModelView {
	out := make([]poolModelView, 0, len(models))
	for _, model := range models {
		if model.Reachable == reachable {
			out = append(out, model)
		}
	}
	return out
}

// ----------------------------- 探测配置 -----------------------------

func (d Deps) handleGetTokenModelPool(w http.ResponseWriter, r *http.Request) {
	tokenID, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	if _, err := d.Store.GetToken(ctx, tokenID); err != nil {
		if writeStoreError(w, err, domain.CodeTokenNotFound) {
			return
		}
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取上游 Key 失败")
		return
	}
	state, err := d.Store.GetPoolState(ctx, tokenID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取探测配置失败")
		return
	}
	probes, err := d.Store.ListProbesByToken(ctx, tokenID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取探测证据失败")
		return
	}
	passed := 0
	for _, probe := range probes {
		if probe.EvidenceValid(d.now()) {
			passed++
		}
	}
	discoveryUsed, err := d.Store.CountOriginReads(ctx, tokenOriginKey(tokenID), "discovery", d.clockStartOfToday())
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取发现额度失败")
		return
	}
	limit := state.Config.DiscoveryDailyLimit
	if limit <= 0 {
		limit = 12
	}
	writeOK(w, map[string]any{
		"tokenId":        tokenID,
		"version":        state.Version,
		"config":         state.Config,
		"nextRefresh":    state.NextRefresh,
		"lastRefresh":    state.LastRefresh,
		"lastError":      state.LastError,
		"catalogVersion": state.CatalogVersion,
		"leaseUntil":     state.LeaseUntil,
		"usage": map[string]any{
			"discoveryToday": discoveryUsed,
			"discoveryLimit": limit,
			"probes":         len(probes),
			"passed":         passed,
		},
	})
}

func (d Deps) handlePutTokenModelPool(w http.ResponseWriter, r *http.Request) {
	tokenID, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var body struct {
		Version int `json:"version"`
		domain.ModelPoolConfig
	}
	if !decodeBody(w, r, &body) {
		return
	}
	ctx := r.Context()
	if _, err := d.Store.GetToken(ctx, tokenID); err != nil {
		if writeStoreError(w, err, domain.CodeTokenNotFound) {
			return
		}
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取上游 Key 失败")
		return
	}
	config := body.ModelPoolConfig.Normalize()
	if err := validatePoolConfig(body.ModelPoolConfig); err != nil {
		writeValidationError(w, err)
		return
	}
	version, err := d.Store.PutPoolState(ctx, tokenID, config, nil, body.Version)
	if err != nil {
		if errors.Is(err, persistence.ErrVersionConflict) {
			// 探测配置的版本冲突用专属错误码（MH-SPEC-10 §5.1）。
			writeError(w, http.StatusConflict, domain.CodePoolVersionConflict, "探测配置已被修改，请刷新后重试")
			return
		}
		if writeStoreError(w, err, domain.CodeTokenNotFound) {
			return
		}
		d.logger().Error("put pool state failed", "tokenId", tokenID, "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "保存探测配置失败")
		return
	}
	writeOK(w, map[string]any{"tokenId": tokenID, "version": version, "config": config})
}

// validatePoolConfig 校验探测配置边界（MH-SPEC-04 §3.1；0 表示取默认）。
func validatePoolConfig(cfg domain.ModelPoolConfig) error {
	if cfg.RefreshMinutes != 0 && (cfg.RefreshMinutes < 5 || cfg.RefreshMinutes > 1440) {
		return domain.Invalid(domain.CodeInvalidPoolConfig, "refreshMinutes 必须在 5–1440 之间")
	}
	if cfg.ProbeValidityHours != 0 && (cfg.ProbeValidityHours < 1 || cfg.ProbeValidityHours > 168) {
		return domain.Invalid(domain.CodeInvalidPoolConfig, "probeValidityHours 必须在 1–168 之间")
	}
	if cfg.ProbeRatePerMinute != 0 && (cfg.ProbeRatePerMinute < 1 || cfg.ProbeRatePerMinute > 60) {
		return domain.Invalid(domain.CodeInvalidPoolConfig, "probeRatePerMinute 必须在 1–60 之间")
	}
	if cfg.DiscoveryDailyLimit != 0 && (cfg.DiscoveryDailyLimit < 1 || cfg.DiscoveryDailyLimit > 1000) {
		return domain.Invalid(domain.CodeInvalidPoolConfig, "discoveryDailyLimit 必须在 1–1000 之间")
	}
	if cfg.TrafficFreshMinutes > 1440 {
		return domain.Invalid(domain.CodeInvalidPoolConfig, "trafficFreshMinutes 必须在 0–1440 之间，或负数表示关闭")
	}
	if cfg.ProbeDailyLimit < 0 || cfg.RevalidateBeforeHours < 0 {
		return domain.Invalid(domain.CodeInvalidPoolConfig, "probeDailyLimit / revalidateBeforeHours 不能为负")
	}
	switch cfg.ProbeProfile {
	case "", "basic", "coding":
	default:
		return domain.Invalid(domain.CodeInvalidPoolConfig, "probeProfile 只能是 basic 或 coding")
	}
	for _, protocol := range cfg.Protocols {
		if !validProtocol(protocol) {
			return domain.Invalid(domain.CodeInvalidPoolConfig, "protocols 含非法协议：%s", protocol)
		}
	}
	return nil
}

// ----------------------------- 重探与目标 -----------------------------

func (d Deps) handleProbeReset(w http.ResponseWriter, r *http.Request) {
	tokenID, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	if _, err := d.Store.GetToken(ctx, tokenID); err != nil {
		if writeStoreError(w, err, domain.CodeTokenNotFound) {
			return
		}
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取上游 Key 失败")
		return
	}
	// FR-POOL-033：人工"重新探测"清空证据与协议结论，然后重建 pending。
	if err := d.Store.DeleteProbesByToken(ctx, tokenID); err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "清空探测证据失败")
		return
	}
	// FR-POOL-038：首探队列行一并清空，重建后重新入队。
	if err := d.Store.DeleteFirstQueueByToken(ctx, tokenID); err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "清空首探队列失败")
		return
	}
	targets, err := d.rebuildPendingProbes(ctx, tokenID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "重建探测目标失败")
		return
	}
	// 人工触发按 manual 档调度（FR-POOL-016）。
	if d.Worker != nil {
		d.Worker.Trigger()
	}
	if d.First != nil {
		d.First.Trigger()
	}
	writeOK(w, map[string]any{"reset": true, "tokenId": tokenID, "targets": targets})
}

// rebuildPendingProbes 为 available 模型 × 配置协议重建 pending 证据行并入首探队列（FR-POOL-038）。
func (d Deps) rebuildPendingProbes(ctx context.Context, tokenID int64) (int, error) {
	state, err := d.Store.GetPoolState(ctx, tokenID)
	if err != nil {
		return 0, err
	}
	protocols := state.Config.Protocols
	if len(protocols) == 0 {
		protocols = domain.DefaultModelPoolConfig().Protocols
	}
	models, err := d.Store.ListTokenModels(ctx, tokenID)
	if err != nil {
		return 0, err
	}
	settings, err := d.Store.GetProbeSettings(ctx)
	if err != nil {
		return 0, err
	}
	ttl := time.Duration(settings.FirstQueueTTLHours) * time.Hour
	now := d.now()
	count := 0
	for _, model := range models {
		if !model.Available {
			continue
		}
		for _, protocol := range protocols {
			if err := d.Store.EnsureFirstProbe(ctx, tokenID, model.Name, protocol, now, ttl); err != nil {
				return count, err
			}
			count++
		}
	}
	return count, nil
}

func tokenOriginKey(tokenID int64) string { return "token:" + strconv.FormatInt(tokenID, 10) }
