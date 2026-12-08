package httpapi

import (
	"fmt"
	"net/http"
	"strings"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// keySources answers the whole site/account/key tree in one request, with the size
// of each key's model catalog. The client used to fetch every account's keys and
// then every key's models to render the source picker, which is an N+1 storm that
// grows with the catalog; this endpoint is the single read that replaces it.
func (s *Server) keySources(w http.ResponseWriter, r *http.Request) {
	sites, err := s.Store.KeySources(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, map[string]any{"sites": sites})
}

// sourcesSummaryView is the per-key "where does this key draw from" counter shown
// in the list. It counts the sources the policy actually covers, so a key limited
// to one site with three keys reads 1 / 2 / 3 rather than the catalog totals.
type sourcesSummaryView struct {
	Sites    int `json:"sites"`
	Accounts int `json:"accounts"`
	Tokens   int `json:"tokens"`
}

// summarizeSources walks one already-read source tree and counts the sites,
// accounts and keys the policy covers. Authorization is the policy's own union
// rule (KeyPolicy.AllowsSource), so the counter can never disagree with the
// planner: a key counts when its triple is authorized, an account when it still
// covers at least one authorized key, a site when it covers one authorized
// account.
func summarizeSources(p domain.KeyPolicy, sites []persistence.KeySourceSite) sourcesSummaryView {
	out := sourcesSummaryView{}
	for _, site := range sites {
		siteUsed := false
		for _, account := range site.Accounts {
			tokens := 0
			for _, token := range account.Tokens {
				if !p.AllowsSource(site.ID, account.ID, token.ID, site.Name, account.Name, token.Name) {
					continue
				}
				tokens++
			}
			if tokens == 0 {
				continue
			}
			out.Tokens += tokens
			out.Accounts++
			siteUsed = true
		}
		if siteUsed {
			out.Sites++
		}
	}
	return out
}

// modelsSummary renders the model authorization of one policy as the short label
// the list shows next to the key, so an operator can tell an unrestricted key from
// a two-pattern one without opening it.
func modelsSummary(p domain.KeyPolicy) string {
	if p.Scope != nil {
		parts := make([]string, 0, 2)
		if p.Scope.Mode == domain.ModelScopeAll {
			parts = append(parts, "全部模型")
		} else {
			parts = append(parts, fmt.Sprintf("%d 条允许", len(p.Scope.Allow)))
		}
		if len(p.Scope.Exclude) > 0 {
			parts = append(parts, fmt.Sprintf("%d 条排除", len(p.Scope.Exclude)))
		}
		return strings.Join(parts, " · ")
	}
	// A policy written before scopes existed authorizes the exact names it lists,
	// and an empty list is unrestricted.
	if len(p.Models) == 0 {
		return "全部模型"
	}
	return fmt.Sprintf("%d 条允许", len(p.Models))
}
