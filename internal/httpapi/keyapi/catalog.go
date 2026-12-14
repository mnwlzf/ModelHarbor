package keyapi

import (
	"net/http"
	"sort"

	"modelharbor/internal/catalog"
	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
)

// ----------------------------- 预览（FR-DK-033） -----------------------------

// previewHidden 是预览里被排除的模型与原因码（FR-DK-032 模型侧封闭集合）。
type previewHidden struct {
	Model  string `json:"model"`
	Reason string `json:"reason"`
}

type previewResponse struct {
	Visible  []string        `json:"visible"`
	Hidden   []previewHidden `json:"hidden"`
	Warnings []string        `json:"warnings"`
}

// preview 对一份还没保存的草稿策略求值（FR-DK-033）：由服务端裁决，
// 避免浏览器预览与网关实际放行不一致（FR-DK-016）；只给出静态事实的结论，
// 冷却/探测失败不参与（FR-DK-031）。响应里的 visible 按字典序升序。
func (a *api) preview(w http.ResponseWriter, r *http.Request) {
	var req keyRequest
	if !a.decodeJSON(w, r, &req) {
		return
	}
	draft, err := a.policy(&req)
	if err != nil {
		a.fail(w, "preview_key", err)
		return
	}
	// 草稿只表达授权范围：生命周期字段（启用/吊销/到期）不属于草稿，
	// 保存时才会被真正校验（FR-DK-033）。
	if !rateProblem(draft) {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidKeyPolicy, keyPolicyMessage)
		return
	}
	scope, scopeErr := draftScope(draft)
	if scopeErr != nil {
		a.fail(w, "preview_key", scopeErr)
		return
	}
	// 来源名称规则在这里编译一次；非法规则直接 400（与保存路径一致）。
	draft.SourceRules.Site = domain.TrimSpaceAll(draft.SourceRules.Site)
	draft.SourceRules.Account = domain.TrimSpaceAll(draft.SourceRules.Account)
	draft.SourceRules.Token = domain.TrimSpaceAll(draft.SourceRules.Token)
	evaluated := domain.KeyPolicy{
		Enabled:     true,
		Scope:       &scope,
		SiteIDs:     draft.SiteIDs,
		AccountIDs:  draft.AccountIDs,
		TokenIDs:    draft.TokenIDs,
		SourceRules: draft.SourceRules,
		MinRate:     draft.MinRate,
		MaxRate:     draft.MaxRate,
		MaxRPM:      draft.MaxRPM,
		MaxInflight: draft.MaxInflight,
		Strategy:    draft.Strategy,
	}
	facts, err := a.snapshot(r.Context())
	if err != nil {
		a.fail(w, "preview_key", err)
		return
	}
	evaluator, err := facts.Evaluator(evaluated, a.now())
	if err != nil {
		a.fail(w, "preview_key", err)
		return
	}
	out := previewResponse{
		Visible:  make([]string, 0, len(facts.Routes)),
		Hidden:   make([]previewHidden, 0),
		Warnings: scopeWarnings(scope, facts.Routes),
	}
	for _, route := range facts.Routes {
		visible, reason := evaluator.Explain(route.Name)
		if visible {
			out.Visible = append(out.Visible, route.Name)
			continue
		}
		out.Hidden = append(out.Hidden, previewHidden{Model: route.Name, Reason: catalog.PreviewReason(reason)})
	}
	sort.Strings(out.Visible)
	sort.Slice(out.Hidden, func(i, j int) bool { return out.Hidden[i].Model < out.Hidden[j].Model })
	write(w, http.StatusOK, out)
}

// rateProblem 校验倍率窗口字段（FR-DK-023/028），与写入路径规则一致。
func rateProblem(p domain.KeyPolicy) bool {
	if p.MinRate != nil && *p.MinRate < 0 {
		return false
	}
	if p.MaxRate != nil && *p.MaxRate < 0 {
		return false
	}
	if p.MinRate != nil && p.MaxRate != nil && *p.MinRate > *p.MaxRate {
		return false
	}
	return true
}

// draftScope 把草稿读成"保存后会存的"模型授权（FR-DK-011/013）：
// scope 存在则 scope 说了算；否则旧版 models 精确名单等价于 allow 模式；
// 两者都没有 = 不限。
func draftScope(p domain.KeyPolicy) (domain.ModelScope, error) {
	if p.Scope != nil {
		scope := p.Scope.Normalize()
		if err := scope.Validate(); err != nil {
			return scope, err
		}
		return scope, nil
	}
	allow := normalizeModelList(p.Models)
	if len(allow) == 0 {
		return domain.ModelScope{Mode: "all"}, nil
	}
	scope := domain.ModelScope{Mode: "allow", Allow: allow}
	if err := scope.Validate(); err != nil {
		return scope, err
	}
	return scope.Normalize(), nil
}

// scopeWarnings 报告"一条都没命中"的 allow 规则（FR-DK-015）：规则可以先写好，
// 等模型被发现后自动生效；零命中只是告警，不是拒绝保存。
func scopeWarnings(scope domain.ModelScope, routes []domain.Route) []string {
	warnings := make([]string, 0)
	for _, rule := range scope.Allow {
		single := domain.ModelScope{Mode: "allow", Allow: []string{rule}}
		matched := false
		for _, route := range routes {
			if single.Allows(route.Name) {
				matched = true
				break
			}
		}
		if !matched {
			warnings = append(warnings, "规则「"+rule+"」当前没有命中任何模型")
		}
	}
	return warnings
}

// ----------------------------- 目录快照（FR-DK-034） -----------------------------

// catalogModelView 是目录快照里的一行；前端一次拉取后在本地求值规则。
type catalogModelView struct {
	Name    string `json:"name"`
	RouteID int64  `json:"routeId"`
	Enabled bool   `json:"enabled"`
	Sources int    `json:"sources"`
}

type modelCatalogResponse struct {
	Models  []catalogModelView `json:"models"`
	Version int64              `json:"version"`
}

// modelCatalog 返回完整目录快照 + 版本（FR-DK-034）。停用路由也返回：
// 前端需要它解释"为什么这条规则什么都没匹配到"。
func (a *api) modelCatalog(w http.ResponseWriter, r *http.Request) {
	facts, err := a.snapshot(r.Context())
	if err != nil {
		a.fail(w, "model_catalog", err)
		return
	}
	models := make([]catalogModelView, 0, len(facts.Routes))
	for _, route := range facts.Routes {
		models = append(models, catalogModelView{
			Name:    route.Name,
			RouteID: route.ID,
			Enabled: route.Enabled,
			Sources: len(route.Channels),
		})
	}
	write(w, http.StatusOK, modelCatalogResponse{Models: models, Version: facts.CatalogVersion})
}

// ----------------------------- 来源树（FR-DK-035） -----------------------------

// keySourcesToken 是一把上游 Key 及其模型计数与倍率判定依据。
type keySourcesToken struct {
	ID               int64    `json:"id"`
	Name             string   `json:"name"`
	Enabled          bool     `json:"enabled"`
	HasKey           bool     `json:"hasKey"`
	ModelCount       int      `json:"modelCount"`
	WindowRate       *float64 `json:"windowRate"`
	WindowRateSource string   `json:"windowRateSource"`
}

type keySourcesAccount struct {
	ID      int64             `json:"id"`
	Name    string            `json:"name"`
	Enabled bool              `json:"enabled"`
	Tokens  []keySourcesToken `json:"tokens"`
}

type keySourcesSite struct {
	ID       int64               `json:"id"`
	Name     string              `json:"name"`
	Platform string              `json:"platform"`
	Enabled  bool                `json:"enabled"`
	Accounts []keySourcesAccount `json:"accounts"`
}

type keySourcesResponse struct {
	Sites []keySourcesSite `json:"sites"`
}

// keySources 一次返回"站点 → 账号 → 上游 Key"扁平树，每把 Key 带模型计数与
// 倍率判定依据，替代 N+1 拉取（FR-DK-035）。未知倍率输出 null（不是 0）。
func (a *api) keySources(w http.ResponseWriter, r *http.Request) {
	facts, err := a.snapshot(r.Context())
	if err != nil {
		a.fail(w, "key_sources", err)
		return
	}
	tokensByAccount := make(map[int64][]int64)
	for _, tokenID := range facts.TokenIDs {
		token, ok := facts.Token(tokenID)
		if !ok {
			continue
		}
		tokensByAccount[token.Token.AccountID] = append(tokensByAccount[token.Token.AccountID], tokenID)
	}
	accountsBySite := make(map[int64][]domain.Account)
	for _, account := range facts.Accounts {
		accountsBySite[account.SiteID] = append(accountsBySite[account.SiteID], account)
	}
	out := keySourcesResponse{Sites: make([]keySourcesSite, 0, len(facts.Sites))}
	for _, site := range facts.Sites {
		siteView := keySourcesSite{
			ID:       site.ID,
			Name:     site.Name,
			Platform: site.Platform,
			Enabled:  site.Enabled,
			Accounts: make([]keySourcesAccount, 0, len(accountsBySite[site.ID])),
		}
		accounts := accountsBySite[site.ID]
		sort.Slice(accounts, func(i, j int) bool { return accounts[i].ID < accounts[j].ID })
		for _, account := range accounts {
			accountView := keySourcesAccount{
				ID:      account.ID,
				Name:    account.Name,
				Enabled: account.Enabled,
				Tokens:  make([]keySourcesToken, 0, len(tokensByAccount[account.ID])),
			}
			for _, tokenID := range tokensByAccount[account.ID] {
				token, _ := facts.Token(tokenID)
				rate, source := facts.WindowRate(tokenID)
				accountView.Tokens = append(accountView.Tokens, keySourcesToken{
					ID:               tokenID,
					Name:             token.Token.Name,
					Enabled:          token.Token.Enabled,
					HasKey:           token.HasCredential,
					ModelCount:       facts.ModelCount(tokenID),
					WindowRate:       rate,
					WindowRateSource: source,
				})
			}
			siteView.Accounts = append(siteView.Accounts, accountView)
		}
		out.Sites = append(out.Sites, siteView)
	}
	write(w, http.StatusOK, out)
}
