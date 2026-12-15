package routeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/routing"
)

// ----------------------------- 视图 -----------------------------

type cooldownView struct {
	Scope   string    `json:"scope"`
	UntilAt time.Time `json:"untilAt"`
	Reason  string    `json:"reason,omitempty"`
}

// channelHealthView 是单条渠道此刻能否被选中的静态摘要（FR-RT-023/024）。
type channelHealthView struct {
	ChannelID int64         `json:"channelId"`
	TokenID   int64         `json:"tokenId"`
	State     string        `json:"state"` // ready | cooling | disabled
	Cooldown  *cooldownView `json:"cooldown"`
}

type routeHealthView struct {
	Channels      int                 `json:"channels"`
	Enabled       int                 `json:"enabledChannels"`
	Cooling       int                 `json:"coolingChannels"`
	ChannelStates []channelHealthView `json:"channelStates"`
}

type routeView struct {
	domain.Route
	Health routeHealthView `json:"health"`
}

// ----------------------------- 路由列表 -----------------------------

func (d Deps) handleListRoutes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := d.now()
	routes, err := d.Store.ListRoutes(ctx)
	if err != nil {
		d.logger().Error("list routes failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取路由失败")
		return
	}
	active, err := d.activeCooldowns(ctx, now)
	if err != nil {
		d.logger().Error("list cooldowns failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取冷却记录失败")
		return
	}
	views := make([]routeView, 0, len(routes))
	for _, route := range routes {
		views = append(views, routeView{Route: route, Health: buildRouteHealth(route, active)})
	}
	writeOK(w, map[string]any{"routes": views, "total": len(views)})
}

// handleCreateRouteNotAllowed 显式拒绝人工创建路由（FR-POOL-003 / FR-RT-001）。
func (d Deps) handleCreateRouteNotAllowed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "GET")
	writeError(w, http.StatusMethodNotAllowed, "automatic_routes_only",
		"路由与渠道只能由探测结果自动生成；请调整已有渠道的优先级/顺序/启停")
}

func (d Deps) handlePutRoute(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var body domain.RouteGatewaySettings
	if !decodeBody(w, r, &body) {
		return
	}
	// FR-RT-006：保存必须携带版本，避免覆盖别人的修改。
	if body.Version <= 0 {
		writeError(w, http.StatusBadRequest, domain.CodeRouteVersionRequired, "缺少路由配置版本 version")
		return
	}
	settings := body.Normalize()
	if err := validateRouteSettings(settings); err != nil {
		writeValidationError(w, err)
		return
	}
	updated, err := d.Store.UpdateRouteSettings(r.Context(), id, settings, body.Version)
	if err != nil {
		if errors.Is(err, persistence.ErrVersionConflict) {
			writeError(w, http.StatusConflict, domain.CodeRouteVersionConflict, "路由配置已被修改，请刷新后重试")
			return
		}
		if writeStoreError(w, err, domain.CodeRouteNotFound) {
			return
		}
		d.logger().Error("update route settings failed", "routeId", id, "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "保存路由设置失败")
		return
	}
	writeOK(w, map[string]any{"routeId": id, "settings": updated})
}

func (d Deps) handlePatchRoute(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Enabled == nil {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidState, "缺少 enabled")
		return
	}
	if err := d.Store.SetRouteEnabled(r.Context(), id, *body.Enabled); err != nil {
		if writeStoreError(w, err, domain.CodeRouteNotFound) {
			return
		}
		d.logger().Error("set route enabled failed", "routeId", id, "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "更新路由状态失败")
		return
	}
	writeOK(w, map[string]any{"routeId": id, "enabled": *body.Enabled})
}

func (d Deps) handleDeleteRoute(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	// 删除写墓碑：下一轮自动维护不会重建（FR-RT-007 / FR-POOL-004）。
	if err := d.Store.DeleteRoute(r.Context(), id); err != nil {
		if writeStoreError(w, err, domain.CodeRouteNotFound) {
			return
		}
		d.logger().Error("delete route failed", "routeId", id, "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "删除路由失败")
		return
	}
	writeOK(w, map[string]any{"deleted": true, "routeId": id})
}

func (d Deps) handleGetRouteGateway(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	route, err := d.Store.GetRoute(r.Context(), id)
	if err != nil {
		if writeStoreError(w, err, domain.CodeRouteNotFound) {
			return
		}
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取路由失败")
		return
	}
	writeOK(w, map[string]any{
		"routeId":  route.ID,
		"version":  route.Settings.Version,
		"settings": route.Settings,
	})
}

// ----------------------------- 预演 -----------------------------

type gatewayPreviewRequest struct {
	KeyID    int64  `json:"keyId"`
	Protocol string `json:"protocol"`
	Input    int64  `json:"input"`
	Output   int64  `json:"output"`
	// Body 是可选的下游协议请求体（JSON 对象）：提供时按真实请求同一套算法做
	// 转换可行性判定；缺省时转换只按协议对/证据判定（plan-m3 §4.4 / GAP-M3-05）。
	Body json.RawMessage `json:"body,omitempty"`
}

// previewRequestBody 校验可选的预演请求体：必须是 JSON 对象；缺省或显式 null 返回 nil。
// 返回的字节交给 routing.Input.RequestBody（与真实请求体同形），保证预演与真实一致（FR-RT-020）。
func previewRequestBody(w http.ResponseWriter, raw json.RawMessage) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, true
	}
	if trimmed[0] != '{' {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "body 必须是 JSON 对象")
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "body 必须是 JSON 对象")
		return nil, false
	}
	return trimmed, true
}

// handleGatewayPreview 用真实规划器做预演（FR-RT-010/020：同一套算法，只读本地证据）。
func (d Deps) handleGatewayPreview(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	route, err := d.Store.GetRoute(r.Context(), id)
	if err != nil {
		if writeStoreError(w, err, domain.CodeRouteNotFound) {
			return
		}
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取路由失败")
		return
	}
	var body gatewayPreviewRequest
	if !decodeBody(w, r, &body) {
		return
	}
	if body.KeyID <= 0 {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidID, "缺少有效的 keyId")
		return
	}
	if body.Input < 0 || body.Output < 0 {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "input/output 不能为负")
		return
	}
	if !validProtocol(body.Protocol) {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "protocol 必须是 chat/messages/responses/gemini")
		return
	}
	requestBody, ok := previewRequestBody(w, body.Body)
	if !ok {
		return
	}
	key, err := d.Store.GetKey(r.Context(), body.KeyID)
	if err != nil {
		if writeStoreError(w, err, domain.CodeKeyNotFound) {
			return
		}
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取分发 Key 失败")
		return
	}
	if d.Planner == nil {
		writeError(w, http.StatusInternalServerError, domain.CodeInternalError, "规划器不可用")
		return
	}
	plan, err := d.Planner.Plan(r.Context(), routing.Input{
		Key:            key,
		KeyID:          key.ID,
		Model:          route.Name,
		ClientProtocol: body.Protocol,
		InputTokens:    body.Input,
		OutputTokens:   body.Output,
		RequestBody:    requestBody,
		// FR-RT-010：预演与真实请求共用同一套算法，但不占轮询位置（不推进轮转游标/站点信用）。
		Preview: true,
		Now:     d.now(),
	})
	if err != nil && !errors.Is(err, routing.ErrNoEligible) {
		d.logger().Error("gateway preview failed", "routeId", id, "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeInternalError, "预演失败")
		return
	}
	_, hasEligible := plan.First()
	writeOK(w, map[string]any{
		"routeId":            id,
		"routeVersion":       route.Settings.Version,
		"model":              route.Name,
		"protocol":           body.Protocol,
		"input":              body.Input,
		"output":             body.Output,
		"candidates":         plan.Candidates,
		"degraded":           plan.Degraded,
		"noEligibleUpstream": !hasEligible,
		"settings":           route.Settings,
	})
}

// handleRoutePreview 返回渠道静态资格摘要：只读本地事实，不请求上游（FR-RT-010）。
func (d Deps) handleRoutePreview(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	route, err := d.Store.GetRoute(ctx, id)
	if err != nil {
		if writeStoreError(w, err, domain.CodeRouteNotFound) {
			return
		}
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取路由失败")
		return
	}
	active, err := d.activeCooldowns(ctx, d.now())
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取冷却记录失败")
		return
	}
	channels := make([]map[string]any, 0, len(route.Channels))
	for _, channel := range route.Channels {
		facts, err := d.loadChannelFacts(ctx, channel.TokenID)
		if err != nil && !errors.Is(err, persistence.ErrNotFound) {
			writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取渠道事实失败")
			return
		}
		item := map[string]any{
			"channelId":         channel.ID,
			"tokenId":           channel.TokenID,
			"upstreamModel":     channel.UpstreamModel,
			"priority":          channel.Priority,
			"enabled":           channel.Enabled,
			"siteId":            channel.SiteID,
			"siteName":          channel.SiteName,
			"accountId":         channel.AccountID,
			"accountName":       channel.AccountName,
			"tokenName":         channel.TokenName,
			"declaredProtocols": channel.Settings.Protocols,
		}
		if facts != nil {
			item["siteEnabled"] = facts.site.Enabled
			item["accountEnabled"] = facts.account.Enabled
			item["tokenEnabled"] = facts.token.Enabled
			modelState := facts.models[channel.UpstreamModel]
			item["modelEnabled"] = modelState.Enabled
			item["modelAvailable"] = modelState.Available
			item["supportedProtocols"] = facts.supportedProtocols(channel.UpstreamModel)
			probes := make([]map[string]any, 0, 3)
			for _, probe := range facts.probes {
				if probe.Model != channel.UpstreamModel {
					continue
				}
				probes = append(probes, map[string]any{
					"protocol":   probe.Protocol,
					"status":     probe.Status,
					"validUntil": probe.ValidUntil,
					"nextAt":     probe.NextAt,
					"errorCode":  probe.ErrorCode,
				})
			}
			sort.Slice(probes, func(i, j int) bool {
				return probes[i]["protocol"].(string) < probes[j]["protocol"].(string)
			})
			item["probes"] = probes
		}
		if cooldown := cooldownForChannel(channel, active); cooldown != nil {
			item["cooldown"] = cooldown
		} else {
			item["cooldown"] = nil
		}
		channels = append(channels, item)
	}
	writeOK(w, map[string]any{
		"routeId":    route.ID,
		"model":      route.Name,
		"strategy":   route.Settings.Strategy,
		"enabled":    route.Enabled,
		"version":    route.Settings.Version,
		"channels":   channels,
		"capturedAt": d.now(),
	})
}

// ----------------------------- 健康与冷却 -----------------------------

func (d Deps) handleRouteHealth(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	route, err := d.Store.GetRoute(ctx, id)
	if err != nil {
		if writeStoreError(w, err, domain.CodeRouteNotFound) {
			return
		}
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取路由失败")
		return
	}
	active, err := d.activeCooldowns(ctx, d.now())
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取冷却记录失败")
		return
	}
	health := buildRouteHealth(route, active)
	writeOK(w, map[string]any{
		"routeId":  route.ID,
		"model":    route.Name,
		"health":   health,
		"channels": health.ChannelStates,
	})
}

func (d Deps) handleCooldownReset(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	route, err := d.Store.GetRoute(r.Context(), id)
	if err != nil {
		if writeStoreError(w, err, domain.CodeRouteNotFound) {
			return
		}
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取路由失败")
		return
	}
	var body struct {
		Scope     string `json:"scope"`
		ChannelID int64  `json:"channelId"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	scope := strings.TrimSpace(body.Scope)
	if scope != "" {
		if !validScope(scope) {
			// 只允许本系统写入的三类作用域（FR-RT-023）。
			writeError(w, http.StatusBadRequest, domain.CodeInvalidCooldownReset, "scope 必须是 token:/account:/channel: 加正整数")
			return
		}
	} else if body.ChannelID > 0 {
		found := false
		for _, channel := range route.Channels {
			if channel.ID == body.ChannelID {
				found = true
				break
			}
		}
		if !found {
			writeError(w, http.StatusBadRequest, domain.CodeInvalidCooldownReset, "该渠道不属于此路由")
			return
		}
		scope = "channel:" + strconv.FormatInt(body.ChannelID, 10)
	} else {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidCooldownReset, "需要提供 scope 或 channelId")
		return
	}
	if err := d.Store.ResetCooldown(r.Context(), scope); err != nil {
		d.logger().Error("reset cooldown failed", "scope", scope, "error", err.Error())
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "解除冷却失败")
		return
	}
	writeOK(w, map[string]any{"reset": true, "scope": scope})
}

// ----------------------------- 事实加载 -----------------------------

type channelFacts struct {
	token    domain.UpstreamToken
	account  domain.Account
	site     domain.Site
	models   map[string]domain.TokenModel
	probes   map[string]domain.Probe // key: model + "\x00" + protocol
	evidence map[string]map[string]bool
}

func (f *channelFacts) supportedProtocols(model string) []string {
	out := make([]string, 0, len(f.evidence[model]))
	for protocol := range f.evidence[model] {
		out = append(out, protocol)
	}
	sort.Strings(out)
	return out
}

func (d Deps) loadChannelFacts(ctx context.Context, tokenID int64) (*channelFacts, error) {
	token, err := d.Store.GetToken(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	facts := &channelFacts{token: token, models: map[string]domain.TokenModel{}, probes: map[string]domain.Probe{}, evidence: map[string]map[string]bool{}}
	if facts.site, err = d.Store.GetSite(ctx, token.SiteID); err != nil {
		return nil, err
	}
	if facts.account, err = d.Store.GetAccount(ctx, token.AccountID); err != nil {
		return nil, err
	}
	models, err := d.Store.ListTokenModels(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	for _, m := range models {
		facts.models[m.Name] = m
	}
	probes, err := d.Store.ListProbesByToken(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	for _, probe := range probes {
		facts.probes[probe.Model+"\x00"+probe.Protocol] = probe
	}
	evidence, err := d.Store.ListProtocolEvidence(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	now := d.now()
	for _, e := range evidence {
		if e.Feature != "basic" || e.ClientProtocol != e.UpstreamProtocol || !e.Supported(now) {
			continue
		}
		if facts.evidence[e.Model] == nil {
			facts.evidence[e.Model] = map[string]bool{}
		}
		facts.evidence[e.Model][e.ClientProtocol] = true
	}
	return facts, nil
}

func (d Deps) activeCooldowns(ctx context.Context, now time.Time) (map[string]domain.Cooldown, error) {
	list, err := d.Store.ListActiveCooldowns(ctx, now)
	if err != nil {
		return nil, err
	}
	out := make(map[string]domain.Cooldown, len(list))
	for _, item := range list {
		if item.UntilAt.After(now) {
			out[item.Scope] = item
		}
	}
	return out, nil
}

func buildRouteHealth(route domain.Route, active map[string]domain.Cooldown) routeHealthView {
	view := routeHealthView{Channels: len(route.Channels), ChannelStates: make([]channelHealthView, 0, len(route.Channels))}
	for _, channel := range route.Channels {
		state := channelHealthView{ChannelID: channel.ID, TokenID: channel.TokenID}
		if !channel.Enabled {
			state.State = "disabled"
		} else if cooldown := cooldownForChannel(channel, active); cooldown != nil {
			state.State = "cooling"
			state.Cooldown = cooldown
		} else {
			state.State = "ready"
		}
		if channel.Enabled {
			view.Enabled++
		}
		if state.State == "cooling" {
			view.Cooling++
		}
		view.ChannelStates = append(view.ChannelStates, state)
	}
	return view
}

// cooldownForChannel 按冷却作用域从宽到窄检查：token → account → channel（FR-RT-023）。
func cooldownForChannel(channel domain.RouteChannel, active map[string]domain.Cooldown) *cooldownView {
	scopes := []string{
		"token:" + strconv.FormatInt(channel.TokenID, 10),
		"account:" + strconv.FormatInt(channel.AccountID, 10),
		"channel:" + strconv.FormatInt(channel.ID, 10),
	}
	for _, scope := range scopes {
		item, ok := active[scope]
		if !ok {
			continue
		}
		return &cooldownView{Scope: item.Scope, UntilAt: item.UntilAt, Reason: item.Reason}
	}
	return nil
}

func validScope(scope string) bool {
	parts := strings.Split(scope, ":")
	if len(parts) != 2 {
		return false
	}
	switch parts[0] {
	case "token", "account", "channel":
	default:
		return false
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	return err == nil && id > 0
}

func validProtocol(protocol string) bool {
	switch protocol {
	case domain.ProtocolChat, domain.ProtocolMessages, domain.ProtocolResponses, domain.ProtocolGemini:
		return true
	}
	return false
}
