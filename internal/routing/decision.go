package routing

import (
	"modelharbor/internal/domain"
	"sort"
)

// Explain is the shared pure eligibility and ordering function for routing.
func Explain(route domain.Route, sites []domain.Site) domain.Decision {
	d := domain.Decision{RouteID: route.ID, Model: route.Name, Strategy: route.Strategy, Candidates: []domain.Candidate{}}
	byID := make(map[int64]domain.Site, len(sites))
	for _, s := range sites {
		byID[s.ID] = s
	}
	for _, c := range route.Channels {
		s, exists := byID[c.SiteID]
		v := domain.Candidate{SiteID: c.SiteID, SiteName: s.Name, Platform: s.Platform, UpstreamModel: c.UpstreamModel, Priority: c.Priority, Eligible: true, Reason: "可参与路由"}
		switch {
		case !route.Enabled:
			v.Eligible = false
			v.Reason = "路由已停用"
		case !exists:
			v.Eligible = false
			v.Reason = "站点不存在"
		case !s.Enabled:
			v.Eligible = false
			v.Reason = "站点已停用"
		case !s.HasCredential:
			v.Eligible = false
			v.Reason = "未配置调用凭证"
		case c.UpstreamModel == "":
			v.Eligible = false
			v.Reason = "未配置上游模型"
		}
		d.Candidates = append(d.Candidates, v)
	}
	sort.SliceStable(d.Candidates, func(i, j int) bool { return d.Candidates[i].Priority < d.Candidates[j].Priority })
	return d
}
