package routing

import (
	"modelharbor/internal/domain"
	"sort"
)

// Explain is the same candidate eligibility view used by the route preview.
func Explain(route domain.Route) domain.Decision {
	d := domain.Decision{RouteID: route.ID, Model: route.Name, Strategy: route.Strategy, Candidates: []domain.Candidate{}}
	for _, c := range route.Channels {
		v := domain.Candidate{TokenID: c.TokenID, AccountID: c.AccountID, SiteID: c.SiteID, SiteName: c.SiteName, AccountName: c.AccountName, TokenName: c.TokenName, Platform: c.Platform, UpstreamModel: c.UpstreamModel, Priority: c.Priority, Eligible: true, Reason: "账号和 Key 均已启用"}
		switch {
		case !route.Enabled:
			v.Eligible = false
			v.Reason = "路由已停用"
		case c.Disabled:
			v.Eligible = false
			v.Reason = "此路由候选已停用"
		case !c.SiteEnabled:
			v.Eligible = false
			v.Reason = "站点已停用"
		case !c.AccountEnabled:
			v.Eligible = false
			v.Reason = "账号已停用"
		case !c.TokenEnabled:
			v.Eligible = false
			v.Reason = "该账号 Key 已停用"
		case c.ModelDisabled:
			v.Eligible = false
			v.Reason = "该 Key 的模型已手动禁用"
		case !c.HasKey:
			v.Eligible = false
			v.Reason = "未配置有效的上游 Key"
		case c.UpstreamModel == "":
			v.Eligible = false
			v.Reason = "未配置上游模型"
		}
		d.Candidates = append(d.Candidates, v)
	}
	sort.SliceStable(d.Candidates, func(i, j int) bool { return d.Candidates[i].Priority < d.Candidates[j].Priority })
	return d
}
