package gateway

import (
	"context"

	"modelharbor/internal/domain"
)

// VisibleModel is one model a key policy can reach, together with the route that
// serves it and the upstream keys that carry it. It is the preview shape: an
// operator picks a scope in the admin UI and the answer is computed with the same
// static check /v1/models runs, so the preview and the key's real catalog can
// never disagree.
type VisibleModel struct {
	Name      string
	RouteID   int64
	Streaming bool
	// Tokens lists the upstream keys that passed every static check and can carry
	// this model for at least one of the requested client dialects. The list is
	// de-duplicated and ascending.
	Tokens []int64
}

// VisibleModels answers "which models would this policy see" for a policy that is
// not necessarily stored yet — a scope the operator is still editing. The
// judgement is the one /v1/models uses: the same route filter, the same channel
// switches, the same token settings and the same protocol paths. The result is in
// Store.Routes order, which is what /v1/models returns as well.
//
// clients selects the client dialects to consider; an empty list means every
// dialect /v1/models advertises. Passing []string{"gemini"} reproduces the
// /v1beta/models subset.
func (e *Engine) VisibleModels(ctx context.Context, p domain.KeyPolicy, clients []string) ([]VisibleModel, error) {
	if len(clients) == 0 {
		clients = listingClients
	}
	// One catalog snapshot for the whole preview, exactly like one listing.
	facts := e.facts(ctx)
	routes, err := e.Store.Routes(ctx)
	if err != nil {
		return nil, err
	}
	models := []VisibleModel{}
	for _, route := range routes {
		if !route.Enabled || !p.RouteAllowed(route) {
			continue
		}
		visibility := e.modelVisibility(ctx, p, route, *route.Gateway, clients, facts, true)
		if !visibility.Visible {
			continue
		}
		models = append(models, VisibleModel{Name: route.Name, RouteID: route.ID, Streaming: visibility.Streaming, Tokens: visibility.Tokens})
	}
	return models, nil
}
