package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/catalog"
	"modelharbor/internal/domain"
	protocolpkg "modelharbor/internal/protocol"
)

// catalogClients is the client dialect set the catalog and the draft preview
// evaluate: the four protocols the gateway can carry. It mirrors
// gateway.listingClients, which is unexported.
var catalogClients = []string{"chat", "messages", "responses", "gemini"}

var errCatalogUnavailable = errors.New("catalog: no store configured")

// catalogFacts returns the shared catalog snapshot. The holder is created on first
// use so a Server assembled outside Handler() (tests, tooling) still works.
func (s *Server) catalogFacts(ctx context.Context) (*catalog.Facts, error) {
	holder := s.catalogHolder()
	if holder == nil {
		return nil, errCatalogUnavailable
	}
	return holder.Current(ctx)
}

// bumpCatalog invalidates the snapshot after a write that changes the routing
// catalog. A nil holder means nothing is cached yet, so there is nothing to drop.
func (s *Server) bumpCatalog() {
	if s.catalog != nil {
		s.catalog.Bump()
	}
}

// catalogSourceView is one upstream (token, model) path of a catalog model. Every
// static fact the visibility rules read is exposed, so the client can re-evaluate
// "why did this model match / not match my draft" locally instead of asking per
// model.
type catalogSourceView struct {
	TokenID        int64    `json:"tokenId"`
	AccountID      int64    `json:"accountId"`
	SiteID         int64    `json:"siteId"`
	TokenName      string   `json:"tokenName"`
	AccountName    string   `json:"accountName"`
	SiteName       string   `json:"siteName"`
	Enabled        bool     `json:"enabled"`
	HasKey         bool     `json:"hasKey"`
	ModelEnabled   bool     `json:"modelEnabled"`
	ModelAvailable bool     `json:"modelAvailable"`
	BillingValid   bool     `json:"billingValid"`
	EffectiveRate  *float64 `json:"effectiveRate"`
	// WindowRate is the rate a rate window judges this source by, and
	// WindowRateSource says where it came from. The client re-evaluates its draft
	// locally with the same yardstick the preview uses, so the two can only
	// disagree for reasons the catalog cannot see.
	WindowRate       *float64 `json:"windowRate"`
	WindowRateSource string   `json:"windowRateSource"`
	Protocols        []string `json:"protocols"`
	Streaming        bool     `json:"streaming"`
}

type catalogModelView struct {
	Name    string              `json:"name"`
	RouteID int64               `json:"routeId"`
	Enabled bool                `json:"enabled"`
	Sources []catalogSourceView `json:"sources"`
}

type modelCatalogResponse struct {
	Version uint64             `json:"version"`
	BuiltAt string             `json:"builtAt"`
	Models  []catalogModelView `json:"models"`
}

// modelCatalog lists the whole routing catalog: every model, every source behind
// it, and the static facts that decide visibility. Disabled routes are included on
// purpose — the client needs them to explain why a pattern matched nothing.
func (s *Server) modelCatalog(w http.ResponseWriter, r *http.Request) {
	facts, err := s.catalogFacts(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, buildModelCatalog(r.Context(), facts))
}

func buildModelCatalog(ctx context.Context, facts *catalog.Facts) modelCatalogResponse {
	now := time.Now()
	out := modelCatalogResponse{
		Version: facts.Version,
		BuiltAt: facts.BuiltAt.Format(time.RFC3339),
		Models:  make([]catalogModelView, 0, len(facts.Routes)),
	}
	for _, route := range facts.Routes {
		if !grantableRoute(route) {
			continue
		}
		view := catalogModelView{Name: route.Name, RouteID: route.ID, Enabled: route.Enabled, Sources: make([]catalogSourceView, 0, len(route.Channels))}
		settings, allowConversion := routeChannelSettings(route)
		for _, channel := range route.Channels {
			setting := settings[channel.ID]
			source := catalogSourceView{
				TokenID:     channel.TokenID,
				AccountID:   channel.AccountID,
				SiteID:      channel.SiteID,
				TokenName:   channel.TokenName,
				AccountName: channel.AccountName,
				SiteName:    channel.SiteName,
				HasKey:      channel.HasKey,
				Protocols:   channelProtocols(setting),
			}
			// A source is usable only when the whole chain is switched on: the
			// channel itself, its site, its account and the key it carries.
			source.Enabled = channel.SiteEnabled && channel.AccountEnabled && channel.TokenEnabled && !channel.Disabled && channel.HasKey
			if model, err := facts.ModelSetting(ctx, channel.TokenID, channel.UpstreamModel); err == nil {
				source.ModelEnabled = model.Enabled
				source.ModelAvailable = model.Available
			}
			if tokenSettings, err := facts.TokenSettings(ctx, channel.TokenID); err == nil {
				source.EffectiveRate = tokenSettings.EffectiveRate
				source.WindowRate, source.WindowRateSource = tokenSettings.WindowRate(now)
				source.BillingValid = billingValid(tokenSettings, now)
			}
			source.Streaming = streamingProven(ctx, facts, channel.TokenID, channel.UpstreamModel, catalogClients, setting, allowConversion)
			view.Sources = append(view.Sources, source)
		}
		out.Models = append(out.Models, view)
	}
	return out
}

// routeChannelSettings indexes one route's channel settings by channel id and
// reports whether protocol conversion is allowed for it. A route captured without
// settings (a hand-written legacy row) simply has no protocols.
func routeChannelSettings(route domain.Route) (map[int64]domain.ChannelGatewaySettings, bool) {
	settings := map[int64]domain.ChannelGatewaySettings{}
	if route.Gateway == nil {
		return settings, false
	}
	for _, setting := range route.Gateway.Channels {
		settings[setting.ChannelID] = setting
	}
	return settings, route.Gateway.AllowConversion
}

// channelProtocols returns the protocols a channel accepts, falling back to the
// single declared protocol the same way the route-settings endpoint does.
func channelProtocols(setting domain.ChannelGatewaySettings) []string {
	if len(setting.Protocols) > 0 {
		return setting.Protocols
	}
	if setting.Protocol != "" {
		return []string{setting.Protocol}
	}
	return []string{}
}

// billingValid reports the catalog's "may this source be billed per token"
// answer: a balance account whose validity window has not lapsed. An unreadable
// or missing window is invalid, never "assume fine".
func billingValid(settings domain.TokenGatewaySettings, now time.Time) bool {
	if settings.BillingMode != "balance" {
		return false
	}
	until, err := time.Parse(time.RFC3339, settings.ValidUntil)
	return err == nil && now.Before(until)
}

// channelSupportsProtocol mirrors gateway.supportsProtocol: a channel's protocol
// list is authoritative, and an empty list falls back to its declared protocol.
func channelSupportsProtocol(setting domain.ChannelGatewaySettings, protocol string) bool {
	if len(setting.Protocols) == 0 {
		return setting.Protocol == protocol
	}
	for _, p := range setting.Protocols {
		if p == protocol {
			return true
		}
	}
	return false
}

// candidateUpstreams mirrors the planner's protocol choice: the client's own
// dialect when the channel speaks it, plus every other declared protocol when
// conversion is allowed.
func candidateUpstreams(setting domain.ChannelGatewaySettings, client string, allowConversion bool) []string {
	protocols := []string{}
	if channelSupportsProtocol(setting, client) {
		protocols = append(protocols, client)
	}
	if allowConversion {
		for _, p := range channelProtocols(setting) {
			if p != client && protocolpkg.Supported(p) {
				protocols = append(protocols, p)
			}
		}
	}
	return protocols
}

// usableUpstreams reports whether any requested client dialect has at least one
// protocol path on this channel.
func usableUpstreams(setting domain.ChannelGatewaySettings, clients []string, allowConversion bool) bool {
	for _, client := range clients {
		if len(candidateUpstreams(setting, client, allowConversion)) > 0 {
			return true
		}
	}
	return false
}

// streamingProven reports whether any client dialect reached this upstream model
// with a passed streaming proof. It answers the "can a streaming client use this
// source" question the Gemini listing and the preview both derive from evidence.
func streamingProven(ctx context.Context, facts *catalog.Facts, tokenID int64, upstreamModel string, clients []string, setting domain.ChannelGatewaySettings, allowConversion bool) bool {
	for _, client := range clients {
		for _, upstream := range candidateUpstreams(setting, client, allowConversion) {
			evidence, ok := facts.Evidence(ctx, catalog.EvidenceKey{TokenID: tokenID, Model: upstreamModel, Client: client, Upstream: upstream, Feature: "streaming"})
			if ok && evidence.Status == "passed" {
				return true
			}
		}
	}
	return false
}

// Hidden-model reason codes. They are a closed set: the client renders an
// explanation per code, so a new code must ship with a new label.
const (
	reasonKeyDisabled         = "key_disabled"
	reasonKeyExpired          = "key_expired"
	reasonRouteDisabled       = "route_disabled"
	reasonModelDisallowed     = "model_disallowed"
	reasonNoEnabledSource     = "no_enabled_source"
	reasonModelDisabled       = "model_disabled"
	reasonModelUnavailable    = "model_unavailable"
	reasonBillingInvalid      = "billing_invalid"
	reasonRateOutOfRange      = "rate_out_of_range"
	reasonProtocolUnsupported = "protocol_unsupported"
)

type previewVisibleModel struct {
	Name      string  `json:"name"`
	RouteID   int64   `json:"routeId"`
	Tokens    []int64 `json:"tokens"`
	Streaming bool    `json:"streaming"`
}

type previewHiddenModel struct {
	Name    string `json:"name"`
	RouteID int64  `json:"routeId"`
	Reason  string `json:"reason"`
}

type previewResponse struct {
	Version  uint64                `json:"version"`
	Visible  []previewVisibleModel `json:"visible"`
	Hidden   []previewHiddenModel  `json:"hidden"`
	Warnings []string              `json:"warnings"`
}

// previewDownstreamKey evaluates a draft policy that does not exist yet: the
// server answers what the key would see, and why every other model is out of
// reach. It exists so the editor can show the authoritative answer without
// issuing a key, and so the preview can never disagree with /v1/models.
func (s *Server) previewDownstreamKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		domain.KeyPolicy
		Clients []string `json:"clients"`
	}
	if !decode(w, r, &in) {
		return
	}
	clients, ok := normalizePreviewClients(in.Clients)
	if !ok {
		problem(w, 400, "invalid_clients", "协议应为 chat、messages、responses 或 gemini")
		return
	}
	if !validRate(in.MinRate) || !validRate(in.MaxRate) {
		problem(w, 400, "invalid_key_policy", keyPolicyMessage)
		return
	}
	scope, err := draftScope(in.KeyPolicy)
	if err != nil {
		problem(w, 400, "invalid_scope_models", err.Error())
		return
	}
	// A draft is never disabled, revoked or expired: the preview describes what
	// the policy would grant once saved, and the lifecycle states of an existing
	// key are not part of the draft.
	draft := domain.KeyPolicy{
		Enabled:     true,
		Scope:       &scope,
		SiteIDs:     in.SiteIDs,
		AccountIDs:  in.AccountIDs,
		TokenIDs:    in.TokenIDs,
		SourceRules: in.SourceRules,
		MinRate:     in.MinRate,
		MaxRate:     in.MaxRate,
		MaxRpm:      in.MaxRpm,
		MaxInflight: in.MaxInflight,
		Strategy:    in.Strategy,
	}
	facts, err := s.catalogFacts(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	listed, err := s.Gateway.VisibleModels(r.Context(), draft, clients)
	if err != nil {
		s.internal(w, err)
		return
	}
	out := previewResponse{
		Version:  facts.Version,
		Visible:  make([]previewVisibleModel, 0, len(listed)),
		Hidden:   []previewHiddenModel{},
		Warnings: []string{},
	}
	visible := make(map[int64]bool, len(listed))
	for _, model := range listed {
		tokens := model.Tokens
		if tokens == nil {
			tokens = []int64{}
		}
		out.Visible = append(out.Visible, previewVisibleModel{Name: model.Name, RouteID: model.RouteID, Tokens: tokens, Streaming: model.Streaming})
		visible[model.RouteID] = true
	}
	for _, route := range facts.Routes {
		if visible[route.ID] || !grantableRoute(route) {
			continue
		}
		out.Hidden = append(out.Hidden, previewHiddenModel{Name: route.Name, RouteID: route.ID, Reason: s.hiddenReason(r.Context(), facts, draft, route, clients)})
	}
	out.Warnings = append(out.Warnings, scopeWarnings(scope, grantableRoutes(facts.Routes))...)
	write(w, 200, out)
}

// normalizePreviewClients validates the optional dialect filter and defaults to
// every dialect the gateway can carry.
func normalizePreviewClients(in []string) ([]string, bool) {
	if len(in) == 0 {
		return catalogClients, true
	}
	if len(in) > len(catalogClients) {
		return nil, false
	}
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, raw := range in {
		client := strings.TrimSpace(raw)
		valid := false
		for _, known := range catalogClients {
			if client == known {
				valid = true
				break
			}
		}
		if !valid || seen[client] {
			return nil, false
		}
		seen[client] = true
		out = append(out, client)
	}
	return out, true
}

// draftScope reads the model authorization of a draft policy the way the write
// path would store it. A draft that only carries the legacy exact-name list is
// read as an allow list of those names; a draft with neither means "everything",
// which is what an empty policy has always meant.
func draftScope(p domain.KeyPolicy) (domain.ModelScope, error) {
	if p.Scope != nil {
		if strings.TrimSpace(p.Scope.Mode) == "" && len(p.Scope.Allow) == 0 && len(p.Scope.Exclude) == 0 {
			// An empty object is the shape an untouched editor form posts; it can
			// only mean "no restriction".
			return domain.ModelScope{Mode: domain.ModelScopeAll}, nil
		}
		return p.Scope.Normalize()
	}
	allow := make([]string, 0, len(p.Models))
	for _, raw := range p.Models {
		if name := strings.TrimSpace(raw); name != "" {
			allow = append(allow, name)
		}
	}
	if len(allow) == 0 {
		return domain.ModelScope{Mode: domain.ModelScopeAll}, nil
	}
	legacy := domain.ModelScope{Mode: domain.ModelScopeAllow, Allow: allow}
	return legacy.Normalize()
}

// scopeWarnings reports allow patterns that match no model in the catalog. An
// operator who typed a pattern and sees an empty result needs to know whether the
// pattern or the catalog is the problem.
// grantableRoute reports whether a route can serve a request at all. A route
// with no channels is a shell left behind by a retired pool: no key can reach it,
// so listing it would only inflate "this rule matched N models" and bury the real
// reason a pattern finds nothing usable.
func grantableRoute(route domain.Route) bool { return len(route.Channels) > 0 }

func grantableRoutes(routes []domain.Route) []domain.Route {
	out := make([]domain.Route, 0, len(routes))
	for _, route := range routes {
		if grantableRoute(route) {
			out = append(out, route)
		}
	}
	return out
}

func scopeWarnings(scope domain.ModelScope, routes []domain.Route) []string {
	warnings := []string{}
	for _, pattern := range scope.Allow {
		matches := false
		single := domain.ModelScope{Mode: domain.ModelScopeAllow, Allow: []string{pattern}}
		for _, route := range routes {
			if single.Allows(route.Name) {
				matches = true
				break
			}
		}
		if !matches {
			warnings = append(warnings, "规则「"+pattern+"」当前没有命中任何模型")
		}
	}
	return warnings
}

// channelVerdict is how far one channel got towards being usable. A larger stage
// means the channel passed more checks, so the reason of the furthest channel is
// the one worth reporting: it names the actual blocker instead of a first-match
// guess from a channel the policy excluded anyway.
type channelVerdict struct {
	stage  int
	reason string
}

const (
	stageSourceUnusable = iota
	stageModelDisabled
	stageModelUnavailable
	stageBillingInvalid
	stageRateOutOfRange
	stageProtocolUnsupported
	stageUsable
)

// hiddenReason explains, for one route the draft cannot reach, which static
// condition stopped it.
func (s *Server) hiddenReason(ctx context.Context, facts *catalog.Facts, draft domain.KeyPolicy, route domain.Route, clients []string) string {
	switch {
	case !draft.Enabled || draft.Revoked:
		return reasonKeyDisabled
	case draft.ExpiresAt != "" && !unexpired(draft.ExpiresAt):
		return reasonKeyExpired
	case !route.Enabled:
		return reasonRouteDisabled
	case !draft.AllowsModel(route.Name):
		return reasonModelDisallowed
	}
	settings, allowConversion := routeChannelSettings(route)
	now := time.Now()
	best := channelVerdict{stage: stageSourceUnusable}
	for _, channel := range route.Channels {
		verdict := channelStage(ctx, facts, draft, channel, settings[channel.ID], allowConversion, clients, now)
		if verdict.stage > best.stage {
			best = verdict
		}
	}
	if best.stage == stageUsable {
		// Every static condition this endpoint can see is satisfied, yet the
		// authoritative listing excluded the model. Report the one dimension the
		// listing reads through evidence rather than guessing "usable".
		return reasonProtocolUnsupported
	}
	if best.reason == "" {
		return reasonNoEnabledSource
	}
	return best.reason
}

// channelStage walks the static eligibility checks of one channel in the order the
// listing applies them and reports the first one it fails.
func channelStage(ctx context.Context, facts *catalog.Facts, draft domain.KeyPolicy, channel domain.Channel, setting domain.ChannelGatewaySettings, allowConversion bool, clients []string, now time.Time) channelVerdict {
	if !draft.AllowsSource(channel.SiteID, channel.AccountID, channel.TokenID, channel.SiteName, channel.AccountName, channel.TokenName) {
		return channelVerdict{stage: stageSourceUnusable}
	}
	if !channel.SiteEnabled || !channel.AccountEnabled || !channel.TokenEnabled || !channel.HasKey || channel.Disabled {
		return channelVerdict{stage: stageSourceUnusable}
	}
	model, err := facts.ModelSetting(ctx, channel.TokenID, channel.UpstreamModel)
	if err != nil || !model.Enabled {
		return channelVerdict{stage: stageModelDisabled, reason: reasonModelDisabled}
	}
	if !model.Available {
		return channelVerdict{stage: stageModelUnavailable, reason: reasonModelUnavailable}
	}
	tokenSettings, err := facts.TokenSettings(ctx, channel.TokenID)
	if err != nil || !billingValid(tokenSettings, now) {
		return channelVerdict{stage: stageBillingInvalid, reason: reasonBillingInvalid}
	}
	// Same basis as the planner and the listing (TokenGatewaySettings.WindowRate):
	// a fresh ledger rate, else the snapshot, else a confirmed effective rate.
	windowRate, _ := tokenSettings.WindowRate(now)
	if !rateWithin(draft, windowRate) {
		return channelVerdict{stage: stageRateOutOfRange, reason: reasonRateOutOfRange}
	}
	if !usableUpstreams(setting, clients, allowConversion) {
		return channelVerdict{stage: stageProtocolUnsupported, reason: reasonProtocolUnsupported}
	}
	return channelVerdict{stage: stageUsable}
}

// rateWithin applies the draft's rate window to a source. A source without a
// confirmed rate cannot satisfy a window: unknown is not "in range".
func rateWithin(draft domain.KeyPolicy, rate *float64) bool {
	if draft.MinRate == nil && draft.MaxRate == nil {
		return true
	}
	if rate == nil {
		return false
	}
	if draft.MinRate != nil && *rate < *draft.MinRate {
		return false
	}
	if draft.MaxRate != nil && *rate > *draft.MaxRate {
		return false
	}
	return true
}

// unexpired reports whether an RFC3339 timestamp is in the future.
func unexpired(until string) bool {
	t, err := time.Parse(time.RFC3339, until)
	return err == nil && time.Now().Before(t)
}
