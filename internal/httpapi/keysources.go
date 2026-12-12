package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// keySources answers the whole site/account/key tree in one request, with the size
// of each key's model catalog and the rate each key's rate window is judged by.
// The client used to fetch every account's keys and then every key's models to
// render the source picker, which is an N+1 storm that grows with the catalog; this
// endpoint is the single read that replaces it.
func (s *Server) keySources(w http.ResponseWriter, r *http.Request) {
	sites, err := s.Store.KeySources(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, map[string]any{"sites": keySourceView(sites, s.sourceRates(r.Context()))})
}

// sourceRate is the rate a downstream key's min/max window judges one upstream key
// by, and where that number came from (log, snapshot or effective). A nil rate means
// "unknown", which a window treats as out of range — unknown is not "in range".
type sourceRate struct {
	Rate   *float64
	Source string
}

// sourceRates reads every upstream key's rate basis once, with the same yardstick
// the planner uses (domain.TokenGatewaySettings.WindowRate) so the picker can only
// ever show the number a real request would be compared against.
//
// A storage failure is not fatal for the tree: the picker still answers which
// sources exist and which are switched off, and every key reads "rate unknown",
// which is exactly what a rate window would do with an unpriced key.
func (s *Server) sourceRates(ctx context.Context) map[int64]sourceRate {
	out := map[int64]sourceRate{}
	all, err := s.Store.TokenGatewaySettingsAll(ctx)
	if err != nil {
		return out
	}
	now := time.Now()
	for id, settings := range all {
		rate, source := settings.WindowRate(now)
		out[id] = sourceRate{Rate: rate, Source: source}
	}
	return out
}

// keySourceTokenView is one upstream key plus its rate basis. The rate fields are
// always present (null when unknown) so the client can tell "no evidence" from a
// field the server did not send.
type keySourceTokenView struct {
	persistence.KeySourceToken
	WindowRate       *float64 `json:"windowRate"`
	WindowRateSource string   `json:"windowRateSource"`
}

type keySourceAccountView struct {
	ID      int64                `json:"id"`
	Name    string               `json:"name"`
	Enabled bool                 `json:"enabled"`
	Tokens  []keySourceTokenView `json:"tokens"`
}

type keySourceSiteView struct {
	ID       int64                  `json:"id"`
	Name     string                 `json:"name"`
	Enabled  bool                   `json:"enabled"`
	Platform string                 `json:"platform"`
	Accounts []keySourceAccountView `json:"accounts"`
}

// keySourceView copies the stored tree and annotates every key with its rate basis.
// It is a copy rather than in-place mutation because the persistence struct is the
// contract of other readers (summarizeSources walks it), and rate facts belong to
// this endpoint alone.
func keySourceView(sites []persistence.KeySourceSite, rates map[int64]sourceRate) []keySourceSiteView {
	out := make([]keySourceSiteView, 0, len(sites))
	for _, site := range sites {
		view := keySourceSiteView{ID: site.ID, Name: site.Name, Enabled: site.Enabled, Platform: site.Platform, Accounts: make([]keySourceAccountView, 0, len(site.Accounts))}
		for _, account := range site.Accounts {
			accountView := keySourceAccountView{ID: account.ID, Name: account.Name, Enabled: account.Enabled, Tokens: make([]keySourceTokenView, 0, len(account.Tokens))}
			for _, token := range account.Tokens {
				rate := rates[token.ID]
				accountView.Tokens = append(accountView.Tokens, keySourceTokenView{KeySourceToken: token, WindowRate: rate.Rate, WindowRateSource: rate.Source})
			}
			view.Accounts = append(view.Accounts, accountView)
		}
		out = append(out, view)
	}
	return out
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
