package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"math"
	"modelharbor/internal/diagnostics"
	"net/http"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	protocolpkg "modelharbor/internal/protocol"
)

// validUntil reports whether a deadline is a future instant within the next 31
// days. It accepts the operator forms ("2027-01-01 00:00:00", read in the
// configured business zone) as
// well as RFC3339, so a form filled in by hand is not rejected for lacking a zone.
func validUntil(s string) bool {
	normalized, err := NormalizeOperatorTime(s)
	if err != nil || normalized == "" {
		return false
	}
	t, e := time.Parse(time.RFC3339, normalized)
	return e == nil && t.After(time.Now()) && t.Before(time.Now().Add(31*24*time.Hour))
}
func nonnegative(v *int64) bool { return v == nil || *v >= 0 && *v <= 1000000000000000 }
func validRate(v *float64) bool {
	return v == nil || !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0 && *v <= 100000
}

// downstreamKeyView is the list row: the policy plus what the operator needs to
// hand the key out again and to see how much of the budget is taken. The extra
// fields answer "where does this key draw from, and what can it actually reach"
// without one request per key.
type downstreamKeyView struct {
	domain.KeyPolicy
	// Version shadows the embedded field so a legacy policy that never advanced
	// past 0 still reports its version instead of omitting the key.
	Version           int                `json:"version"`
	HasSecret         bool               `json:"hasSecret"`
	RequestCount      int64              `json:"requestCount"`
	UsedMicro         int64              `json:"usedMicro"`
	LastUsedAt        string             `json:"lastUsedAt"`
	VisibleModelCount int                `json:"visibleModelCount"`
	ModelsSummary     string             `json:"modelsSummary"`
	SourcesSummary    sourcesSummaryView `json:"sourcesSummary"`
}

func (s *Server) downstreamKeys(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.DownstreamKeys(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	usage, err := s.Store.DownstreamKeyUsage(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	// One aggregate for "last used" and one read of the source tree: neither may
	// become a per-row query, which is what made this list slow.
	lastUsed, err := s.Store.DownstreamKeyLastUsed(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	sources, err := s.Store.KeySources(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	// Warm the catalog snapshot once, outside the loop: VisibleModels reads the
	// holder itself, and rebuilding per key would turn the list into a stampede.
	facts, factsErr := s.catalogFacts(r.Context())
	if factsErr != nil {
		s.Logger.Warn("admin.model_catalog_unavailable", "error_class", diagnostics.ErrorClass(factsErr))
	}
	items := make([]downstreamKeyView, 0, len(rows))
	for _, row := range rows {
		u := usage[row.Policy.ID]
		view := downstreamKeyView{
			KeyPolicy:      row.Policy,
			Version:        row.Policy.Version,
			HasSecret:      row.HasSecret,
			RequestCount:   u.RequestCount,
			UsedMicro:      u.UsedMicro,
			LastUsedAt:     lastUsed[row.Policy.ID],
			ModelsSummary:  modelsSummary(row.Policy),
			SourcesSummary: summarizeSources(row.Policy, sources),
		}
		if facts != nil && s.Gateway != nil {
			listed, listErr := s.Gateway.VisibleModels(r.Context(), row.Policy, catalogClients)
			if listErr != nil {
				s.Logger.Warn("admin.visible_models_failed", "key_id", row.Policy.ID, "error_class", diagnostics.ErrorClass(listErr))
			} else {
				view.VisibleModelCount = len(listed)
			}
		}
		items = append(items, view)
	}
	write(w, 200, items)
}

// downstreamKeySecret returns a stored client key so it can be copied again.
// The response must never be cached: it is the credential itself.
func (s *Server) downstreamKeySecret(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	plain, err := s.Store.RevealDownstreamKey(r.Context(), id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		problem(w, 404, "key_not_found", "分发 Key 不存在或已删除")
		return
	case errors.Is(err, persistence.ErrKeySecretUnavailable):
		problem(w, 409, "secret_unavailable", "该 Key 签发时没有保存密钥，无法找回；请轮换后重新分发")
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	diagnostics.Log(r.Context(), slog.LevelInfo, "admin.downstream_key_revealed", "key_id", id)
	w.Header().Set("Cache-Control", "no-store")
	write(w, 200, map[string]string{"secret": plain})
}

// rotateDownstreamKey replaces the secret of an existing key. The old secret
// stops working at once, so the caller must hand the new one to the tool.
func (s *Server) rotateDownstreamKey(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	updated, plain, err := s.Store.RotateDownstreamKey(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "key_not_found", "分发 Key 不存在或已删除")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	diagnostics.Log(r.Context(), slog.LevelInfo, "admin.downstream_key_rotated", "key_id", id)
	w.Header().Set("Cache-Control", "no-store")
	write(w, 200, map[string]any{"key": updated, "secret": plain})
}

const keyPolicyMessage = "请配置名称、非负限流（0 表示无限制）和有效的来源/倍率/金额范围"

// keyPolicyLimitProblem validates the mutable part of a client-key policy:
// name, limits, rates, amounts and expiry. Create and update share it so the two
// entry points cannot drift apart.
func keyPolicyLimitProblem(v *domain.KeyPolicy) (string, string) {
	if v.Name == "" || len(v.Name) > 200 || len(v.RouteIDs) > 1000 || v.MaxRpm < 0 || v.MaxRpm > 100000 || v.MaxInflight < 0 || v.MaxInflight > 1000 || !validRate(v.MinRate) || !validRate(v.MaxRate) || v.MinRate != nil && v.MaxRate != nil && *v.MinRate > *v.MaxRate || !nonnegative(v.BudgetMicro) || !nonnegative(v.MaxRequestMicro) || v.Strategy != "" && !gateway.StrategyValid(v.Strategy) {
		return "invalid_key_policy", keyPolicyMessage
	}
	if v.ExpiresAt != "" {
		normalized, err := NormalizeOperatorTime(v.ExpiresAt)
		if err != nil {
			return "invalid_expiry", "到期时间无效：请使用 2027-01-01 00:00:00（" + operatorZoneSuffix() + "）"
		}
		until, e := time.Parse(time.RFC3339, normalized)
		if e != nil || !until.After(time.Now()) {
			return "invalid_expiry", "到期时间无效"
		}
		// Store the canonical instant: the operator typed a wall clock, the policy
		// keeps an absolute one.
		v.ExpiresAt = normalized
	}
	return "", ""
}

// normalizeKeyModels trims and deduplicates an allow-list of model names and
// bounds it like a token's model list. An empty result means unrestricted.
func normalizeKeyModels(models []string) ([]string, string, string) {
	clean := make([]string, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, raw := range models {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, "invalid_models", "模型名称不能为空"
		}
		if !domain.ValidModelName(name) {
			// Echo the rejected value, but never an unbounded one: the body limit
			// allows far more than a model name.
			if runes := []rune(name); len(runes) > 64 {
				name = string(runes[:64]) + "…"
			}
			return nil, "invalid_models", "模型名称无效：" + name
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		clean = append(clean, name)
	}
	if len(clean) > domain.MaxTokenModels {
		return nil, "invalid_models", "授权模型过多，一个 Key 最多 1000 个"
	}
	return clean, "", ""
}

// keyModels authorizes the model allow-list of a policy. Every name must belong
// to an existing route; a route that is currently disabled is accepted so an
// operator can scope a key before the model it grants goes live.
func (s *Server) keyModels(r *http.Request, models []string) ([]string, string, string, error) {
	clean, code, message := normalizeKeyModels(models)
	if code != "" || len(clean) == 0 {
		return clean, code, message, nil
	}
	routes, err := s.Store.Routes(r.Context())
	if err != nil {
		return nil, "", "", err
	}
	known := make(map[string]bool, len(routes))
	for _, route := range routes {
		known[route.Name] = true
	}
	for _, name := range clean {
		if !known[name] {
			return nil, "invalid_models", "模型「" + name + "」不存在于任何路由，请先在路由中配置该模型", nil
		}
	}
	return clean, "", "", nil
}

// keyScopeProblem checks that every site/account/token a policy restricts to
// exists and appears once, normalizes the name rules, and canonicalizes the id
// lists. Both entry points use it, so a scope cannot be smuggled in through the
// one that forgot a rule.
//
// Canonicalization removes the ids a selected parent already covers: "site A"
// authorizes every account and key below it, so listing those children again
// would store a scope that grows stale the moment the site gains a key. The
// pruning never changes the authorized set — it only keeps the stored policy
// honest about what it actually grants.
func (s *Server) keyScopeProblem(r *http.Request, v *domain.KeyPolicy) (string, string, error) {
	sites, err := s.Store.Sites(r.Context())
	if err != nil {
		return "", "", err
	}
	siteIDs, accountIDs, tokenIDs := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	accountSite := map[int64]int64{}
	tokenAccount := map[int64]int64{}
	for _, site := range sites {
		siteIDs[site.ID] = true
		accounts, err := s.Store.Accounts(r.Context(), site.ID)
		if err != nil {
			return "", "", err
		}
		for _, account := range accounts {
			accountIDs[account.ID] = true
			accountSite[account.ID] = site.ID
			tokens, err := s.Store.AccountTokens(r.Context(), account.ID)
			if err != nil {
				return "", "", err
			}
			for _, token := range tokens {
				tokenIDs[token.ID] = true
				tokenAccount[token.ID] = account.ID
			}
		}
	}
	for _, check := range []struct {
		ids   []int64
		valid map[int64]bool
	}{{v.SiteIDs, siteIDs}, {v.AccountIDs, accountIDs}, {v.TokenIDs, tokenIDs}} {
		seen := map[int64]bool{}
		if len(check.ids) > 1000 {
			return "invalid_scope", "权限范围过大", nil
		}
		for _, id := range check.ids {
			if !check.valid[id] || seen[id] {
				return "invalid_scope", "权限范围包含不存在或重复的记录", nil
			}
			seen[id] = true
		}
	}
	rules, err := v.SourceRules.Normalize()
	if err != nil {
		return "invalid_scope", err.Error(), nil
	}
	v.SourceRules = rules
	// A selected site covers its accounts and their keys; a selected account
	// covers its keys.
	siteSet, accountSet := map[int64]bool{}, map[int64]bool{}
	for _, id := range v.SiteIDs {
		siteSet[id] = true
	}
	keptAccounts := make([]int64, 0, len(v.AccountIDs))
	for _, id := range v.AccountIDs {
		if siteSet[accountSite[id]] {
			continue
		}
		accountSet[id] = true
		keptAccounts = append(keptAccounts, id)
	}
	keptTokens := make([]int64, 0, len(v.TokenIDs))
	for _, id := range v.TokenIDs {
		account := tokenAccount[id]
		if siteSet[accountSite[account]] || accountSet[account] {
			continue
		}
		keptTokens = append(keptTokens, id)
	}
	v.AccountIDs, v.TokenIDs = keptAccounts, keptTokens
	return "", "", nil
}

// keyModelAuthorization applies the model authorization of a policy: a scope
// object when one was posted, otherwise the legacy exact-name list. The two are
// never stored together — KeyPolicy.AllowsModel reads Scope first, so a leftover
// list would silently disagree with the patterns that actually decide access.
//
// Scope patterns are not required to match an existing route: an operator may
// prepare `deepseek-*` before the model is discovered, and the preview reports the
// zero-match case as a warning instead of refusing the save.
func (s *Server) keyModelAuthorization(r *http.Request, v *domain.KeyPolicy) (string, string, error) {
	if v.Scope != nil {
		scope, err := v.Scope.Normalize()
		if err != nil {
			return "invalid_scope_models", err.Error(), nil
		}
		v.Scope = &scope
		// Keep the legacy field a decode-compatible empty array, not null.
		v.Models = []string{}
		return "", "", nil
	}
	models, code, message, err := s.keyModels(r, v.Models)
	if err != nil {
		return "", "", err
	}
	if code != "" {
		return code, message, nil
	}
	v.Models = models
	return "", "", nil
}

func (s *Server) createDownstreamKey(w http.ResponseWriter, r *http.Request) {
	var v domain.KeyPolicy
	if !decode(w, r, &v) {
		return
	}
	v.Name = strings.TrimSpace(v.Name)
	if v.ID != 0 || v.Prefix != "" || v.Revoked || v.CreatedAt != "" {
		problem(w, 400, "invalid_key_policy", keyPolicyMessage)
		return
	}
	if code, message := keyPolicyLimitProblem(&v); code != "" {
		problem(w, 400, code, message)
		return
	}
	// Retain decoding compatibility for older clients, but route bindings no
	// longer participate in authorization or require existing route records.
	v.RouteIDs = []int64{}
	v.FollowModelPool = false
	if code, message, err := s.keyScopeProblem(r, &v); err != nil {
		s.internal(w, err)
		return
	} else if code != "" {
		problem(w, 400, code, message)
		return
	}
	if code, message, err := s.keyModelAuthorization(r, &v); err != nil {
		s.internal(w, err)
		return
	} else if code != "" {
		problem(w, 400, code, message)
		return
	}
	created, plain, err := s.Store.CreateDownstreamKey(r.Context(), v)
	if err != nil {
		s.internal(w, err)
		return
	}
	// A new key changes what a listing may return; drop the catalog snapshot so
	// the memoized model listing cannot answer with the previous policy set.
	s.bumpCatalog()
	w.Header().Set("Cache-Control", "no-store")
	write(w, 201, map[string]any{"key": created, "secret": plain})
}

// updateDownstreamKey replaces the policy of an existing key. The credential,
// lifecycle state and request history are untouched, so narrowing a key to a
// set of models neither forces the downstream tool to be reconfigured nor
// revives a key the operator disabled.
//
// A request that echoes the loaded version is guarded: if another page saved in
// between, the write is refused with 409 instead of silently discarding the other
// edit. A request without a version keeps the historical last-write-wins behaviour
// so older clients (and their tests) continue to work.
func (s *Server) updateDownstreamKey(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var v domain.KeyPolicy
	if !decode(w, r, &v) {
		return
	}
	v.Name = strings.TrimSpace(v.Name)
	// Identity and lifecycle belong to the stored row: ignore whatever an echoed
	// form posted back so a stale payload cannot rewrite them. Version is kept: it
	// is the caller's claim about which revision it edited.
	v.ID, v.Prefix, v.Revoked, v.CreatedAt = 0, "", false, ""
	if code, message := keyPolicyLimitProblem(&v); code != "" {
		problem(w, 400, code, message)
		return
	}
	v.RouteIDs = []int64{}
	v.FollowModelPool = false
	if code, message, err := s.keyScopeProblem(r, &v); err != nil {
		s.internal(w, err)
		return
	} else if code != "" {
		problem(w, 400, code, message)
		return
	}
	if code, message, err := s.keyModelAuthorization(r, &v); err != nil {
		s.internal(w, err)
		return
	} else if code != "" {
		problem(w, 400, code, message)
		return
	}
	v.ID = id
	updated, err := s.Store.UpdateDownstreamKeyPolicy(r.Context(), v)
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "key_not_found", "分发 Key 不存在或已删除")
		return
	}
	if errors.Is(err, persistence.ErrKeyVersionConflict) {
		problem(w, 409, "version_conflict", "这个 Key 已被别人修改，请刷新后重试")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	s.bumpCatalog()
	diagnostics.Log(r.Context(), slog.LevelInfo, "admin.downstream_key_updated", "key_id", id, "models", len(updated.Models), "version", updated.Version)
	write(w, 200, map[string]any{"key": updated})
}
func (s *Server) downstreamState(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
		Revoke  bool  `json:"revoke"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Enabled == nil && !in.Revoke {
		problem(w, 400, "invalid_state", "请提供启停或吊销操作")
		return
	}
	if err := s.Store.SetDownstreamState(r.Context(), id, in.Enabled, in.Revoke); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			problem(w, 404, "key_not_found", "分发 Key 不存在")
		} else {
			problem(w, 409, "key_state_conflict", "已吊销的 Key 无法恢复")
		}
		return
	}
	s.bumpCatalog()
	write(w, 200, map[string]bool{"ok": true})
}
func (s *Server) deleteDownstreamKey(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if err := s.Store.DeleteDownstreamKey(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			problem(w, 404, "key_not_found", "分发 Key 不存在或已删除")
			return
		}
		s.internal(w, err)
		return
	}
	s.bumpCatalog()
	write(w, 200, map[string]bool{"ok": true})
}

// tokenSecret returns one upstream key for an explicit reveal request. It is
// never part of a list response, and the response must not be cached: it is the
// credential itself.
func (s *Server) tokenSecret(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	plain, err := s.Store.TokenSecret(r.Context(), id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		problem(w, 404, "key_not_found", "上游 Key 不存在")
		return
	case errors.Is(err, persistence.ErrTokenSecretEmpty):
		problem(w, 409, "secret_unavailable", "该 Key 没有保存密钥")
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	diagnostics.Log(r.Context(), slog.LevelInfo, "admin.token_secret_revealed", "token_id", id)
	w.Header().Set("Cache-Control", "no-store")
	write(w, 200, map[string]string{"secret": plain})
}

func (s *Server) tokenGateway(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	_, _, _, _, err := s.Store.TokenCredential(r.Context(), id)
	if err != nil {
		problem(w, 404, "key_not_found", "上游 Key 不存在")
		return
	}
	if r.Method == "GET" {
		v, err := s.Store.TokenGatewaySettings(r.Context(), id)
		if err != nil {
			s.internal(w, err)
			return
		}
		write(w, 200, v)
		return
	}
	var v domain.TokenGatewaySettings
	if !decode(w, r, &v) {
		return
	}
	// The deadline is typed as a wall clock in the business zone, or pasted as
	// RFC3339; either way the stored value is the canonical instant.
	if normalized, err := NormalizeOperatorTime(v.ValidUntil); err != nil {
		problem(w, 400, "invalid_billing_settings", err.Error())
		return
	} else {
		v.ValidUntil = normalized
	}
	if v.BillingMode != "balance" && v.BillingMode != "subscription" && v.BillingMode != "unknown" || !validRate(v.GroupRate) || !validRate(v.EffectiveRate) || v.MaxAccountInflight < 0 || v.MaxAccountInflight > 1000 || v.MaxKeyInflight < 0 || v.MaxKeyInflight > 1000 || !validUntil(v.ValidUntil) || len(v.GroupID) > 200 || v.BillingMode == "balance" && v.EffectiveRate == nil {
		problem(w, 400, "invalid_billing_settings", "请设置有效计费类型、倍率、并发限制及未来 30 天内的有效期")
		return
	}
	// An operator assertion remains visibly manual, never represented as discovery.
	v.BillingSource = "manual"
	// Evidence is never accepted from the request body: the snapshot price and
	// the ledger rate are read from storage. A form that echoes a fetched
	// settings object must not be able to write either one.
	v.SnapshotRate = nil
	v.LogRate, v.LogRateAt, v.LogRateMatchedAt = nil, "", ""
	if err = s.Store.SetTokenGatewaySettings(r.Context(), id, v); err != nil {
		s.internal(w, err)
		return
	}
	// Billing mode and rate are part of a source's visibility, so the snapshot that
	// caches them must not survive this write.
	s.bumpCatalog()
	stored, err := s.Store.TokenGatewaySettings(r.Context(), id)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, stored)
}
func (s *Server) routeGateway(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	routes, err := s.Store.Routes(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	var route domain.Route
	for _, v := range routes {
		if v.ID == id {
			route = v
			break
		}
	}
	if route.ID == 0 {
		problem(w, 404, "route_not_found", "路由不存在")
		return
	}
	if r.Method == "GET" {
		v := *route.Gateway
		for i := range v.Channels {
			if len(v.Channels[i].Protocols) == 0 && v.Channels[i].Protocol != "" {
				v.Channels[i].Protocols = []string{v.Channels[i].Protocol}
			}
		}
		write(w, 200, v)
		return
	}
	if !route.Managed {
		s.routeWriteError(w, persistence.ErrPoolManaged)
		return
	}
	var v domain.RouteGatewaySettings
	if !decode(w, r, &v) {
		return
	}
	if v.MaxContextTokens < 0 || v.MaxContextTokens > 20000000 {
		problem(w, 400, "invalid_context_limit", "续接上下文上限须为0至2000万Token")
		return
	}
	if v.MaxContextTokens == 0 {
		v.MaxContextTokens = 20000000
	}
	if v.Version < 1 {
		problem(w, 400, "route_version_required", "请先加载路由配置后再保存")
		return
	}
	if v.Version != route.Version {
		s.routeWriteError(w, persistence.ErrRouteConflict)
		return
	}
	if !gateway.StrategyValid(v.Strategy) || v.MaxAttempts < 1 || v.MaxAttempts > 10 || v.TimeoutSeconds < 10 || v.TimeoutSeconds > 1800 || len(v.Channels) != len(route.Channels) {
		problem(w, 400, "invalid_gateway_settings", "请配置策略、1–10 次尝试、10–1800 秒超时及全部候选")
		return
	}
	known := map[int64]bool{}
	for _, c := range route.Channels {
		known[c.ID] = true
	}
	seen := map[int64]bool{}
	for i := range v.Channels {
		c := &v.Channels[i]
		if normalized, err := NormalizeOperatorTime(c.PriceValidUntil); err != nil {
			problem(w, 400, "invalid_channel_settings", err.Error())
			return
		} else {
			c.PriceValidUntil = normalized
		}
		protocolsValid := len(c.Protocols) <= 4
		if len(c.Protocols) == 0 {
			c.Protocols = []string{c.Protocol}
		}
		ps := map[string]bool{}
		for _, p := range c.Protocols {
			if ps[p] || p != "chat" && p != "messages" && p != "responses" && p != "gemini" {
				protocolsValid = false
			}
			ps[p] = true
		}
		if !known[c.ChannelID] || seen[c.ChannelID] || !protocolsValid || math.IsNaN(c.Weight) || math.IsInf(c.Weight, 0) || c.Weight <= 0 || c.Weight > 100 || !nonnegative(c.InputPriceMicro) || !nonnegative(c.OutputPriceMicro) || !nonnegative(c.CacheReadPriceMicro) || !nonnegative(c.CacheWritePriceMicro) || c.PriceValidUntil != "" && !validUntil(c.PriceValidUntil) {
			problem(w, 400, "invalid_channel_settings", "候选协议、权重、最终价格或有效期无效")
			return
		}
		seen[c.ChannelID] = true
		c.Protocol = c.Protocols[0]
		c.PriceSource = "manual_final"
	}
	if err = s.Store.SetRouteGatewaySettings(r.Context(), id, v); err != nil {
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Warn("admin.route_settings_rejected", "route_id", id, "loaded_version", v.Version, "error_class", routeErrorClass(err))
		s.routeWriteError(w, err)
		return
	}
	s.bumpCatalog()
	v.Version++
	s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Info("admin.route_settings_updated", "route_id", id, "version", v.Version, "strategy", v.Strategy, "candidate_count", len(v.Channels), "allow_conversion", v.AllowConversion, "allow_continuation", v.AllowContinuation, "max_context_tokens", v.MaxContextTokens, "max_attempts", v.MaxAttempts, "timeout_seconds", v.TimeoutSeconds)
	write(w, 200, v)
}
func (s *Server) requestQuery(w http.ResponseWriter, r *http.Request) (page, size int, keyID int64, status string, filter persistence.RequestFilter, ok bool) {
	page, size = 1, 20
	if q := r.URL.Query().Get("page"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > 1000000 {
			problem(w, 400, "invalid_page", "页码无效")
			return 0, 0, 0, "", persistence.RequestFilter{}, false
		}
		page = n
	}
	if q := r.URL.Query().Get("pageSize"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > 100 {
			problem(w, 400, "invalid_page_size", "每页条数应为 1–100")
			return 0, 0, 0, "", persistence.RequestFilter{}, false
		}
		size = n
	}
	keyID = 0
	if q := r.URL.Query().Get("keyId"); q != "" {
		n, err := strconv.ParseInt(q, 10, 64)
		if err != nil || n < 1 {
			problem(w, 400, "invalid_key_id", "Key 编号无效")
			return 0, 0, 0, "", persistence.RequestFilter{}, false
		}
		keyID = n
	}
	status = r.URL.Query().Get("status")
	// status accepts one value or a comma-separated list, so a page can ask for
	// "the recent failures" in one request instead of one call per status. Every
	// value goes through the same allow-list a single status always did; blank
	// items are skipped and duplicates collapse, so the store receives a
	// canonical list.
	if status != "" {
		validStatuses := map[string]bool{"running": true, "succeeded": true, "upstream_error": true, "outcome_unknown": true, "stream_interrupted": true, "cancelled": true, "no_candidate": true, "rejected": true, "interrupted": true}
		clean := make([]string, 0, len(validStatuses))
		seen := map[string]bool{}
		for _, raw := range strings.Split(status, ",") {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			if !validStatuses[raw] {
				problem(w, 400, "invalid_status", "状态无效")
				return 0, 0, 0, "", persistence.RequestFilter{}, false
			}
			if seen[raw] {
				continue
			}
			seen[raw] = true
			clean = append(clean, raw)
		}
		status = strings.Join(clean, ",")
	}
	filter = persistence.RequestFilter{Model: r.URL.Query().Get("model"), Switched: r.URL.Query().Get("switched") == "true"}
	if filter.Model != "" && !domain.ValidModelName(filter.Model) {
		problem(w, 400, "invalid_model", "模型名称无效")
		return 0, 0, 0, "", persistence.RequestFilter{}, false
	}
	if vendor := strings.TrimSpace(r.URL.Query().Get("vendor")); vendor != "" {
		if !domain.ValidVendor(vendor) {
			problem(w, 400, "invalid_vendor", "平台类型无效")
			return 0, 0, 0, "", persistence.RequestFilter{}, false
		}
		filter.Vendor = vendor
	}
	query := r.URL.Query()
	for _, item := range []struct {
		name   string
		code   string
		label  string
		target *int64
	}{{"siteId", "invalid_site_id", "站点编号", &filter.SiteID}, {"accountId", "invalid_account_id", "账号编号", &filter.AccountID}, {"tokenId", "invalid_token_id", "上游 Key 编号", &filter.TokenID}} {
		if raw := strings.TrimSpace(query.Get(item.name)); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 1 || n > 1<<31 {
				problem(w, 400, item.code, item.label+"无效")
				return 0, 0, 0, "", persistence.RequestFilter{}, false
			}
			*item.target = n
		}
	}
	if raw := strings.TrimSpace(query.Get("protocol")); raw != "" {
		switch raw {
		case "chat", "messages", "responses", "gemini":
			filter.Protocol = raw
		default:
			problem(w, 400, "invalid_protocol", "协议无效")
			return 0, 0, 0, "", persistence.RequestFilter{}, false
		}
	}
	if raw := strings.TrimSpace(query.Get("stream")); raw != "" {
		switch raw {
		case "true":
			yes := true
			filter.Stream = &yes
		case "false":
			no := false
			filter.Stream = &no
		default:
			problem(w, 400, "invalid_stream", "流式参数无效")
			return 0, 0, 0, "", persistence.RequestFilter{}, false
		}
	}
	if raw := strings.TrimSpace(query.Get("errorCode")); raw != "" {
		if len(raw) > 100 || strings.IndexFunc(raw, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') }) >= 0 {
			problem(w, 400, "invalid_error_code", "原因码无效")
			return 0, 0, 0, "", persistence.RequestFilter{}, false
		}
		filter.ErrorCode = raw
	}
	if raw := strings.TrimSpace(query.Get("billing")); raw != "" {
		switch raw {
		case "matched", "pending", "paused", "expired", "detached", "unmatchable", "none":
			filter.Billing = raw
		default:
			problem(w, 400, "invalid_billing", "账单状态无效")
			return 0, 0, 0, "", persistence.RequestFilter{}, false
		}
	}
	if raw := strings.TrimSpace(query.Get("q")); raw != "" {
		// Request IDs and upstream IDs are printable ASCII; anything else is a
		// mistyped value and must not reach the query as a search term.
		if len(raw) > 200 || strings.IndexFunc(raw, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
			problem(w, 400, "invalid_query", "搜索内容无效")
			return 0, 0, 0, "", persistence.RequestFilter{}, false
		}
		filter.Query = raw
	}
	for _, name := range []string{"from", "to"} {
		if value := r.URL.Query().Get(name); value != "" {
			t, err := time.Parse(time.RFC3339, value)
			if err != nil {
				problem(w, 400, "invalid_time_range", "时间范围无效")
				return 0, 0, 0, "", persistence.RequestFilter{}, false
			}
			stamp := t.UTC().Format("2006-01-02T15:04:05.000000000Z")
			if name == "from" {
				filter.From = stamp
			} else {
				filter.To = stamp
			}
		}
	}
	if filter.From != "" && filter.To != "" && filter.From >= filter.To {
		problem(w, 400, "invalid_time_range", "开始时间必须早于结束时间")
		return 0, 0, 0, "", persistence.RequestFilter{}, false
	}
	return page, size, keyID, status, filter, true
}

// proxyRequests is the table view of the same query the summary describes.
func (s *Server) proxyRequests(w http.ResponseWriter, r *http.Request) {
	page, size, keyID, status, filter, ok := s.requestQuery(w, r)
	if !ok {
		return
	}
	v, err := s.Store.ProxyRequestPage(r.Context(), page, size, keyID, status, filter)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, v)
}

// proxyRequestSummary answers "how did this window behave" over exactly the
// filter the table is showing, so the numbers above the list always describe
// the rows below it. It reads local rows only and never calls an upstream.
func (s *Server) proxyRequestSummary(w http.ResponseWriter, r *http.Request) {
	_, _, keyID, status, filter, ok := s.requestQuery(w, r)
	if !ok {
		return
	}
	v, err := s.Store.ProxyRequestSummary(r.Context(), keyID, status, filter)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, v)
}
func (s *Server) proxyDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if len(id) > 100 {
		problem(w, 400, "invalid_request_id", "请求编号无效")
		return
	}
	v, err := s.Store.ProxyRequestDetail(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "request_not_found", "请求不存在")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, v)
}
func (s *Server) gatewayPreview(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		KeyID              int64   `json:"keyId"`
		Protocol           string  `json:"protocol"`
		Input              int64   `json:"input"`
		Output             int64   `json:"output"`
		Stream             bool    `json:"stream"`
		Tools              bool    `json:"tools"`
		Reasoning          bool    `json:"reasoning"`
		ExcludedChannelIDs []int64 `json:"excludedChannelIds"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Protocol != "chat" && in.Protocol != "messages" && in.Protocol != "responses" && in.Protocol != "gemini" || in.Input < 0 || in.Input > 20000000 || in.Output < 1 || in.Output > 1000000 {
		problem(w, 400, "invalid_preview", "请选择协议及有效输入/输出 Token 上限")
		return
	}
	p, err := s.Store.DownstreamKey(r.Context(), in.KeyID)
	if err != nil {
		problem(w, 404, "key_not_found", "分发 Key 不存在")
		return
	}
	routes, err := s.Store.Routes(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	for _, route := range routes {
		if route.ID == id {
			excluded := map[int64]bool{}
			known := map[int64]bool{}
			for _, c := range route.Channels {
				known[c.ID] = true
			}
			if len(in.ExcludedChannelIDs) > 100 {
				problem(w, 400, "invalid_preview_exclusions", "模拟排除候选过多")
				return
			}
			for _, id := range in.ExcludedChannelIDs {
				if !known[id] || excluded[id] {
					problem(w, 400, "invalid_preview_exclusions", "模拟排除包含不存在或重复的候选")
					return
				}
				excluded[id] = true
			}
			cfg := *route.Gateway
			prepared := protocolpkg.RequirementPreview(in.Protocol, protocolpkg.Requirements{Streaming: in.Stream, Tools: in.Tools, Reasoning: in.Reasoning})
			decision, err := s.Gateway.Plan(r.Context(), p, route, cfg, in.Protocol, in.Input, in.Output, excluded, prepared)
			if err != nil {
				s.internal(w, err)
				return
			}
			write(w, 200, map[string]any{"decision": decision, "selected": s.Gateway.Select(decision, false)})
			return
		}
	}
	problem(w, 404, "route_not_found", "路由不存在")
}

// inspectTokenBilling confirms the upstream billing mode of one key and stores it,
// keeping the operator's concurrency limits. Shared by the single-key endpoint and
// the site-wide manual sync.
//
// The validity window follows the account's own sync cadence (see
// persistence.BillingWindowFor) instead of a hard-coded hour, is capped by the
// upstream key's own expiry, and the merge is one transaction: reading the
// settings, inspecting upstream and writing them back as separate statements let a
// concurrent confirmation drop a concurrency limit and let an inspection overwrite
// a manual billing mode.
//
// The write is additionally guarded by the account state the window was derived
// from. Taking LockAccount only after Auth.Do returned left a gap in which a
// management sync could commit a newer snapshot; without the guard this write then
// overwrote that snapshot's evidence with a window derived from the older one.
//
// The guard is read inside the callback, not before Auth.Do: the manager rotates the
// management credential itself (a preventive refresh, or a 401 retry), so a guard
// taken before the call carries ciphertext that is already gone by the time the
// result is stored, and every inspection of a refreshable account was refused as
// stale. Inside the callback the credential is the one the inspection actually used,
// and Auth.Do still holds LockAccount, so no concurrent sync can move the snapshot
// between the read and the upstream call.
func (s *Server) inspectTokenBilling(ctx context.Context, tokenID, upstreamID int64) (domain.TokenGatewaySettings, error) {
	site, account, _, key, err := s.Store.TokenCredential(ctx, tokenID)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	if site.Platform != "sub2api" {
		return domain.TokenGatewaySettings{}, errBillingUnsupported
	}
	var guard persistence.BillingInspectionGuard
	var window time.Duration
	var expiresAt time.Time
	var v domain.TokenGatewaySettings
	err = s.Auth.Do(ctx, account.ID, func(managementSite domain.Site, credential string) error {
		var guardErr error
		guard, guardErr = s.Store.BillingInspectionGuard(ctx, account.ID)
		if guardErr != nil {
			return guardErr
		}
		// The window is read under the same lock as the guard: both describe the
		// policy the result is derived from, and a policy change in between would
		// make the stored window disagree with the snapshot the guard protects.
		window, expiresAt = s.billingWindowFor(ctx, account.ID, tokenID, upstreamID)
		var inspectErr error
		v, inspectErr = platform.InspectSub2APIBillingForSite(ctx, managementSite, credential, key, upstreamID)
		return inspectErr
	})
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	now := time.Now()
	until := now.Add(window)
	// The upstream key stops working at its own expiry whatever the sync policy
	// says, so the confirmation must never outlive it.
	if !expiresAt.IsZero() && expiresAt.Before(until) {
		until = expiresAt
	}
	v.ValidUntil = until.UTC().Format(time.RFC3339)
	// The merge is one transaction, but a management sync rewrites the same row
	// from its own snapshot while holding the account lock. Taking that lock here
	// keeps an inspection from being overwritten by a sync that read the settings
	// before this write. It is taken only after Auth.Do returned: Auth.Do already
	// holds the same lock for the upstream call, so holding it across the
	// inspection would deadlock.
	unlock, lockErr := s.Store.LockAccount(ctx, account.ID)
	if lockErr != nil {
		return domain.TokenGatewaySettings{}, lockErr
	}
	defer unlock()
	return s.Store.ApplyBillingInspection(ctx, tokenID, v, guard)
}

// billingWindowFor reports how long a fresh inspection of one key may be trusted
// and, when the management snapshot knows it, when the upstream key itself
// expires.
//
// persistence.BillingConfirmWindow now falls back to the conservative hour when it
// cannot read the account policy, but it reads the policy inside a separate
// transaction; reading it here keeps the window and the key expiry from the same
// ManagementState read, and a window that cannot be derived (or that is implausible
// for any policy) is downgraded to the conservative one hour instead of being
// trusted.
//
// An expiry that cannot be parsed is not "no expiry": treating it as absent dropped
// the only cap on the window and trusted a key for the whole manual month. It is
// fail-closed to the same conservative hour the import path uses for an unreadable
// expiry.
func (s *Server) billingWindowFor(ctx context.Context, accountID, tokenID, upstreamID int64) (time.Duration, time.Time) {
	window, expires := time.Hour, time.Time{}
	state, err := s.Store.ManagementState(ctx, accountID)
	if err != nil {
		return window, expires
	}
	window = persistence.BillingWindowFor(state.Settings.IntervalMinutes)
	if state.Snapshot == nil {
		return window, expires
	}
	for _, key := range state.Snapshot.Keys {
		if key.LocalTokenID != tokenID && (upstreamID <= 0 || key.ID != upstreamID) {
			continue
		}
		if parsed, parseErr := time.Parse(time.RFC3339, key.ExpiresAt); parseErr == nil {
			expires = parsed
		} else if key.ExpiresAt != "" {
			window = min(window, time.Hour)
		}
		break
	}
	return window, expires
}

func (s *Server) inspectBilling(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		UpstreamID int64 `json:"upstreamId"`
	}
	if !decode(w, r, &in) {
		return
	}
	v, err := s.inspectTokenBilling(r.Context(), id, in.UpstreamID)
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, persistence.ErrBillingTokenGone):
		problem(w, 404, "key_not_found", "上游 Key 不存在")
		return
	case errors.Is(err, errBillingUnsupported):
		problem(w, 400, "unsupported_billing_inspection", "当前自动核验仅支持 Sub2API；New API 请手动确认")
		return
	case errors.Is(err, persistence.ErrBillingManual):
		// The operator pinned this key's billing mode and price. Reporting a failure
		// would suggest the upstream is broken; the answer is that nothing was changed.
		problem(w, 409, "billing_manual_locked", "此 Key 的计费配置由人工设定，自动核验不会覆盖；如需自动核验请先改回自动来源")
		return
	case errors.Is(err, persistence.ErrBillingInspectionStale):
		// The evidence was gathered before a sync (or a credential change) moved the
		// account. Nothing was written; the operator only has to retry, and the
		// newer snapshot already carries fresher evidence.
		problem(w, 409, "billing_inspection_stale", "核验期间账号快照或管理凭证已更新，本次结果未写入，请重试")
		return
	case err != nil:
		problem(w, 502, "billing_inspection_failed", err.Error())
		return
	}
	// A confirmed billing mode and window are part of a source's visibility.
	s.bumpCatalog()
	write(w, 200, v)
}
