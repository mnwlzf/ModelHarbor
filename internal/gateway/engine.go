package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/catalog"
	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	protocolpkg "modelharbor/internal/protocol"
)

type Engine struct {
	Client *http.Client
	Logger *slog.Logger
	Store  *persistence.Store
	// Catalog is the in-memory routing snapshot every reader prefers. It may be
	// nil — before the holder is wired, and in tests that exercise the database
	// path — in which case each reader falls back to Store unchanged.
	Catalog         *catalog.Holder
	mu              sync.Mutex
	keyInflight     map[int64]int
	accountInflight map[int64]int
	tokenInflight   map[int64]int
	rotation        map[string]int
	clients         sync.Map
	modelsMemo      modelsMemo
}

// facts returns the current catalog snapshot, or nil when there is no holder or
// its build failed. A nil snapshot is not an error for a reader: it means "read
// the store instead", which is exactly what this code did before the catalog
// existed, so a catalog outage can never fail a model listing.
func (e *Engine) facts(ctx context.Context) *catalog.Facts {
	if e.Catalog == nil {
		return nil
	}
	facts, err := e.Catalog.Current(ctx)
	if err != nil || facts == nil {
		return nil
	}
	return facts
}

type siteClientEntry struct {
	fingerprint string
	client      *http.Client
}

// SiteClientFor reuses one transport per site. Cloning a transport and closing
// its idle connections on every attempt forced a fresh TCP+TLS handshake into
// each request's time to first token.
func (e *Engine) SiteClientFor(site domain.Site) *http.Client {
	fingerprint := siteClientFingerprint(site)
	if cached, ok := e.clients.Load(site.ID); ok {
		if entry, ok := cached.(siteClientEntry); ok && entry.fingerprint == fingerprint {
			return entry.client
		}
	}
	base := e.Client
	if base == nil {
		base = NewHTTPClient()
	}
	client := platform.SiteClient(site, base)
	e.clients.Store(site.ID, siteClientEntry{fingerprint: fingerprint, client: client})
	return client
}

func siteClientFingerprint(site domain.Site) string {
	var b strings.Builder
	b.WriteString(site.BaseURL)
	b.WriteByte('|')
	b.WriteString(site.ProxyURL)
	for _, endpoint := range site.APIEndpoints {
		b.WriteByte('|')
		b.WriteString(endpoint.URL)
		if endpoint.Enabled {
			b.WriteString("#1")
		} else {
			b.WriteString("#0")
		}
	}
	for _, header := range site.CustomHeaders {
		b.WriteByte('|')
		b.WriteString(header.Key)
		b.WriteByte('=')
		b.WriteString(header.Value)
	}
	if site.CustomHeadersOverrideRequestHeaders {
		b.WriteString("|override")
	}
	return b.String()
}

func New(store *persistence.Store) *Engine {
	return &Engine{Store: store, Client: NewHTTPClient(), keyInflight: map[int64]int{}, accountInflight: map[int64]int{}, tokenInflight: map[int64]int{}, rotation: map[string]int{}}
}
func contains(ids []int64, id int64) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}
func fresh(until string) bool {
	v, err := time.Parse(time.RFC3339, until)
	return err == nil && time.Now().Before(v)
}
func StrategyValid(s string) bool {
	switch s {
	case "priority", "round_robin", "cost_first", "stable_first", "balanced", "fair_share":
		return true
	}
	return false
}
func supportsProtocol(s domain.ChannelGatewaySettings, protocol string) bool {
	if len(s.Protocols) == 0 {
		return s.Protocol == protocol
	}
	for _, v := range s.Protocols {
		if v == protocol {
			return true
		}
	}
	return false
}
func checkedCost(counts []int64, prices []*int64) (*int64, error) {
	total := new(big.Int)
	for i, n := range counts {
		if n == 0 {
			continue
		}
		if prices[i] == nil {
			return nil, nil
		}
		if n < 0 || *prices[i] < 0 {
			return nil, fmt.Errorf("negative usage or price")
		}
		part := new(big.Int).Mul(big.NewInt(n), big.NewInt(*prices[i]))
		total.Add(total, part)
	}
	total.Add(total, big.NewInt(999999))
	total.Div(total, big.NewInt(1000000))
	if !total.IsInt64() {
		return nil, fmt.Errorf("cost overflow")
	}
	v := total.Int64()
	return &v, nil
}
func EstimateCost(s domain.ChannelGatewaySettings, input, output int64) (*int64, error) {
	if !fresh(s.PriceValidUntil) {
		return nil, nil
	}
	// Reservation assumes no cache benefit and all input may be cache-written.
	in := s.InputPriceMicro
	if in == nil {
		return nil, nil
	}
	if s.CacheWritePriceMicro != nil && (in == nil || *s.CacheWritePriceMicro > *in) {
		in = s.CacheWritePriceMicro
	}
	if s.CacheReadPriceMicro != nil && *s.CacheReadPriceMicro > *in {
		in = s.CacheReadPriceMicro
	}
	return checkedCost([]int64{input, output}, []*int64{in, s.OutputPriceMicro})
}
func ActualCost(s domain.ChannelGatewaySettings, u domain.Usage) *int64 {
	if u.Input == nil || u.Output == nil || !fresh(s.PriceValidUntil) {
		return nil
	}
	read, write := int64(0), int64(0)
	if u.CacheRead != nil {
		read = *u.CacheRead
	}
	if u.CacheWrite != nil {
		write = *u.CacheWrite
	}
	v, err := checkedCost([]int64{*u.Input, *u.Output, read, write}, []*int64{s.InputPriceMicro, s.OutputPriceMicro, s.CacheReadPriceMicro, s.CacheWritePriceMicro})
	if err != nil {
		return nil
	}
	return v
}

// Image ranks for a request that carries inline images. Higher is preferred.
// Negative evidence is deliberately absent: a fresh multimodal failure already
// excluded the candidate during planning, and it must never out-rank anything.
const (
	imageRankUnverified = 0
	imageRankSiteProven = 1
	imageRankProven     = 2
)

// imageRank answers how much this gateway already knows about images on one
// (key, model, client, upstream) chain. `passed` is the only positive verdict:
// `unverified` and an aged `expired` both mean "no evidence", which the balanced
// gate treats as allowed.
//
// A site hint sits between the two: another key of the same site proved the same
// model accepts images, so this chain is a better bet than one nobody has tried.
// It is only ever a rank — the planner already turned this chain's own fresh
// failure into eligibility, before ranking runs at all.
func (e *Engine) imageRank(ctx context.Context, c domain.Channel, client, upstream string) (int, error) {
	v, err := e.Store.ProtocolEvidence(ctx, c.TokenID, c.UpstreamModel, client, upstream, "multimodal")
	if err != nil {
		return imageRankUnverified, err
	}
	if v.Status == "passed" {
		return imageRankProven, nil
	}
	inherited, err := e.Store.SiteImageEvidence(ctx, c.SiteID, c.TokenID, c.UpstreamModel, upstream, time.Now())
	if err != nil {
		return imageRankUnverified, err
	}
	if inherited {
		return imageRankSiteProven, nil
	}
	return imageRankUnverified, nil
}

// requiresMultimodal reports whether this decision was planned for a request
// that carries inline images, which is the only case where ImageRank applies.
func requiresMultimodal(d domain.GatewayDecision) bool {
	for _, feature := range d.RequiredCapabilities {
		if feature == "multimodal" {
			return true
		}
	}
	return false
}

func (e *Engine) Plan(ctx context.Context, p domain.KeyPolicy, route domain.Route, cfg domain.RouteGatewaySettings, protocol string, input, output int64, excluded map[int64]bool, prepared ...*protocolpkg.PreparedRequest) (domain.GatewayDecision, error) {
	var request *protocolpkg.PreparedRequest
	if len(prepared) > 0 {
		request = prepared[0]
	}
	strategy := cfg.Strategy
	if p.Strategy != "" {
		strategy = p.Strategy
	}
	// The admission policy is read once per planning pass, never per candidate.
	strict, capabilityWindow, err := e.Store.AdmissionPolicy(ctx)
	if err != nil {
		return domain.GatewayDecision{}, err
	}
	policy := gatePolicy{strict: strict, softTTL: capabilityWindow}
	// Per-candidate observability state for the gate.decision event (§2.2). It is
	// kept beside the decision instead of on the wire so the existing candidate
	// contract (web/src reasonLabels) keeps its vocabulary.
	traces := map[int64]candidateTrace{}
	// healthOnly marks candidates that were excluded by health or capacity: they
	// are the only ones the all-cooling fallback may admit (§3.7).
	healthOnly := map[int64]bool{}
	// lastSuccess feeds the fallback ranking "most recently succeeded first".
	lastSuccess := map[int64]time.Time{}
	d := domain.GatewayDecision{RouteID: route.ID, RouteVersion: route.Version, Model: route.Name, Protocol: protocol, Strategy: strategy, CapturedAt: time.Now().UTC().Format(time.RFC3339Nano), Candidates: []domain.GatewayCandidate{}}
	// 上下限随决策一起落库：调用日志要按"当时"的口径展示，之后改这把 Key 的策略
	// 不能改写历史请求的判定依据。
	d.RateBounds = &domain.RateBounds{Min: p.MinRate, Max: p.MaxRate}
	// Remaining total allowance: expensive candidates that no longer fit must be
	// filtered while planning, not discovered as ErrBudget after admission. The
	// boolean is the sentinel: an over-spent key has a negative remainder, and a
	// numeric sentinel let that case skip the filter entirely.
	remaining := int64(0)
	hasBudget := p.BudgetMicro != nil
	if hasBudget {
		used, err := e.Store.KeyBudgetUsed(ctx, p.ID)
		if err != nil {
			return d, err
		}
		remaining = *p.BudgetMicro - used
	}
	if request != nil {
		d.RequiredCapabilities = requestFeatures(request.Requirements, request.Continuation)
	}
	settings := map[int64]domain.ChannelGatewaySettings{}
	for _, v := range cfg.Channels {
		settings[v.ChannelID] = v
	}
	// Candidates sharing an account or site reuse one lookup per plan instead of
	// re-querying the same limits and options for every candidate.
	accountCaps := map[int64]int{}
	siteOptions := map[int64]domain.SiteOptions{}
	for _, c := range route.Channels {
		ts, err := e.Store.TokenGatewaySettings(ctx, c.TokenID)
		if err != nil {
			return d, err
		}
		s, ok := settings[c.ID]
		v := domain.GatewayCandidate{Channel: c, Settings: s, TokenSettings: ts, Eligible: true, Reason: "eligible"}
		var protocolReason string
		choice, err := e.planProtocol(ctx, nil, c, s, protocol, cfg.AllowConversion, request, policy)
		if err != nil {
			return d, err
		}
		v.UpstreamProtocol, protocolReason = choice.upstream, choice.reason
		if choice.evidence != "" {
			trace := candidateTrace{state: choice.evidence}
			if choice.evidence == "unknown" {
				// Admitted without proof: the new gate semantics, reported as such.
				trace.contract = reasonUnknownAllowed
			}
			traces[c.ID] = trace
		}
		v.Conversion = v.UpstreamProtocol != "" && v.UpstreamProtocol != protocol
		// Image capability ranking: the planner already turned a *fresh failure*
		// into eligibility, so what is left here is ordering. A chain that really
		// carried an image outranks one nobody has tried, because the prober sends
		// text only: "unverified" means "never attempted", not "suspected".
		if request != nil && request.Requirements.Multimodal && v.UpstreamProtocol != "" {
			rank, err := e.imageRank(ctx, c, protocol, v.UpstreamProtocol)
			if err != nil {
				return d, err
			}
			v.ImageRank = rank
		}
		// The window basis follows TokenGatewaySettings.WindowRate: a fresh ledger
		// rate first, the snapshot second, a confirmed effective rate last. The
		// chosen number is recorded on the candidate so the log shows what judged
		// this request, not what the key happens to look like now.
		rate, rateSource := ts.WindowRate(time.Now())
		v.WindowRate, v.WindowRateSource = rate, rateSource
		switch {
		case !p.Enabled || p.Revoked || p.ExpiresAt != "" && !fresh(p.ExpiresAt):
			v.Reason = "downstream_key_disabled"
		case !p.RouteAllowed(route):
			v.Reason = "route_not_allowed"
		case !route.Enabled:
			v.Reason = "route_disabled"
		case c.Disabled:
			v.Reason = "channel_disabled"
		case !c.SiteEnabled:
			v.Reason = "site_disabled"
		case !c.AccountEnabled:
			v.Reason = "account_disabled"
		case !c.TokenEnabled || !c.HasKey:
			v.Reason = "key_disabled"
		case c.ModelDisabled:
			v.Reason = "model_manually_disabled"
		case !p.AllowsSource(c.SiteID, c.AccountID, c.TokenID, c.SiteName, c.AccountName, c.TokenName):
			v.Reason = "source_not_allowed"
		case ts.BillingMode == "subscription":
			v.Reason = "subscription_not_supported"
		case ts.BillingMode != "balance":
			v.Reason = "billing_mode_unverified"
		case !fresh(ts.ValidUntil):
			v.Reason = "billing_metadata_expired"
		case !ok || v.UpstreamProtocol == "":
			v.Reason = protocolReason
		case excluded[c.ID]:
			v.Reason = "already_attempted"
		case (p.MinRate != nil || p.MaxRate != nil) && rate == nil:
			v.Reason = "effective_rate_unknown"
		case p.MinRate != nil && rate != nil && *rate < *p.MinRate:
			v.Reason = "effective_rate_below_minimum"
		case p.MaxRate != nil && rate != nil && *rate > *p.MaxRate:
			v.Reason = "effective_rate_above_maximum"
		}
		if v.Reason == "eligible" && request != nil && request.Continuation && (!cfg.AllowContinuation || v.Conversion || v.UpstreamProtocol != "responses") {
			v.Reason = "continuation_source_mismatch"
		}
		if v.Reason == "eligible" {
			reason, err := e.Store.UpstreamStatusReason(ctx, c.TokenID, time.Now())
			if err != nil {
				return d, err
			}
			if reason != "" {
				v.Reason = reason
			}
		}
		if v.Reason == "eligible" {
			model, err := e.Store.ModelSetting(ctx, c.TokenID, c.UpstreamModel)
			if errors.Is(err, sql.ErrNoRows) {
				v.Reason = "model_not_confirmed"
			} else if err != nil {
				return d, err
			} else if !model.Enabled || !model.Available {
				v.Reason = "model_not_available"
			}
		}
		v.ExpectedMicro, err = EstimateCost(s, input, output)
		if err != nil {
			return d, err
		}
		v.ReserveMicro = v.ExpectedMicro
		if v.Reason == "eligible" && p.MaxRequestMicro != nil && (v.ExpectedMicro == nil || *v.ExpectedMicro > *p.MaxRequestMicro) {
			v.Reason = "request_cost_limit"
		}
		if v.Reason == "eligible" && p.BudgetMicro != nil && v.ReserveMicro == nil {
			v.Reason = "budget_requires_known_price"
		}
		if v.Reason == "eligible" && hasBudget && remaining <= 0 {
			// No allowance left at all: even a zero-priced candidate must not pass,
			// because Admit rejects any request once the budget is consumed.
			v.Reason = "budget_exceeded"
		}
		if v.Reason == "eligible" && hasBudget && v.ReserveMicro != nil && *v.ReserveMicro > remaining {
			v.Reason = "budget_exceeded"
		}
		history, err := e.Store.ChannelHistoryStats(ctx, c.ID)
		if err != nil {
			return d, err
		}
		success, total, ttft, n := 0.0, 0.0, 0.0, 0.0
		for _, a := range history {
			if a.Protocol != protocol || a.UpstreamModel != c.UpstreamModel {
				continue
			}
			if a.Status == "upstream_error" && (a.HTTPStatus == 400 || a.HTTPStatus == 404 || a.HTTPStatus == 422) {
				continue
			}
			if a.Status == "succeeded" {
				success++
				total++
				if at, parseErr := time.Parse(time.RFC3339Nano, a.FinishedAt); parseErr == nil {
					if previous, seen := lastSuccess[c.ID]; !seen || at.After(previous) {
						lastSuccess[c.ID] = at
					}
				}
				if a.TTFTMs != nil {
					ttft += float64(*a.TTFTMs)
					n++
				}
			} else if a.Status == "network_error" || a.Status == "stream_interrupted" || a.Status == "upstream_error" || a.Status == "outcome_unknown" {
				total++
			}
		}
		v.Samples = int(total)
		v.SuccessRate = (success + 19) / (total + 20)
		if v.Reason == "eligible" && strategy == "cost_first" {
			if v.ExpectedMicro == nil {
				v.Reason = "cost_requires_known_price"
			} else if v.SuccessRate < .90 {
				v.Reason = "cost_reliability_below_floor"
			}
		}
		if n > 0 {
			v.AverageTTFTMs = ttft / n
		}
		for _, scope := range []string{fmt.Sprintf("account:%d", c.AccountID), fmt.Sprintf("token:%d", c.TokenID), fmt.Sprintf("channel:%d", c.ID)} {
			until, reason, err := e.Store.Cooldown(ctx, scope)
			if err != nil {
				return d, err
			}
			recoveryPending := false
			if until != "" && !fresh(until) {
				recoveryPending, err = e.Store.AutomaticRecovery(ctx, c.TokenID, c.UpstreamModel, v.UpstreamProtocol)
				if err != nil {
					return d, err
				}
			}
			if fresh(until) || recoveryPending {
				v.Cooldowns = append(v.Cooldowns, domain.GatewayCooldown{Scope: scope, Until: until, Reason: reason})
				// The candidate remains blocked until every applicable scope expires.
				previous, _ := time.Parse(time.RFC3339Nano, v.CooldownUntil)
				current, _ := time.Parse(time.RFC3339Nano, until)
				if current.After(previous) {
					v.CooldownUntil = until
				}
				if v.Reason == "eligible" {
					v.Reason = reason
					if recoveryPending {
						v.Reason = "upstream_recovery_pending"
					}
					// Excluded by health, not by permission, configuration or
					// quota: the only kind of candidate the fallback may admit.
					healthOnly[c.ID] = true
				}
			}
		}
		e.mu.Lock()
		accountLoad, keyLoad := e.accountInflight[c.AccountID], e.tokenInflight[c.TokenID]
		e.mu.Unlock()
		v.Inflight = keyLoad
		accountCap, cached := accountCaps[c.AccountID]
		if !cached {
			accountCap, err = e.Store.AccountConcurrencyLimit(ctx, c.AccountID)
			if err != nil {
				return d, err
			}
			accountCaps[c.AccountID] = accountCap
		}
		keyCap := ts.MaxKeyInflight
		if v.Reason == "eligible" && ((accountCap > 0 && accountLoad >= accountCap) || (keyCap > 0 && keyLoad >= keyCap)) {
			v.Reason = "upstream_concurrency_full"
			// Saturated capacity is a health-like reason: the fallback may hand it
			// one attempt, a quota or permission denial never is.
			healthOnly[c.ID] = true
		}
		load := 0.0
		if accountCap > 0 {
			load = float64(accountLoad) / float64(accountCap)
		}
		if keyCap > 0 {
			load = math.Max(load, float64(keyLoad)/float64(keyCap))
		}
		costScore := .4
		if v.ExpectedMicro != nil {
			costScore = 1 / (1 + float64(*v.ExpectedMicro)/20000)
		}
		latency := .5
		if v.AverageTTFTMs > 0 {
			latency = 1 / (1 + v.AverageTTFTMs/1000)
		}
		v.Score = .5*math.Pow(v.SuccessRate, 3) + .25*costScore + .10*latency + .15*math.Max(0, 1-load)
		options, cached := siteOptions[c.SiteID]
		if !cached {
			options, err = e.Store.SiteOptions(ctx, c.SiteID)
			if err != nil {
				return d, err
			}
			siteOptions[c.SiteID] = options
		}
		v.Settings.Weight *= options.GlobalWeight
		v.Eligible = v.Reason == "eligible"
		d.Candidates = append(d.Candidates, v)
	}
	// All-cooling fallback (§3.7): an empty decision is worse than one degraded
	// attempt. When every candidate was excluded, the healthiest one is admitted
	// with Degraded=true; only a route with no channel at all still reports
	// no_candidate. Structural denials (permission, disabled, budget, cost) are
	// never turned into a fallback.
	if !anyEligible(d.Candidates) {
		if index := pickFallback(d.Candidates, healthOnly, lastSuccess); index >= 0 {
			d.Candidates[index].Eligible = true
			d.Candidates[index].Reason = reasonAllCoolingFallback
			d.Degraded = true
			if e.Logger != nil {
				e.Logger.Warn("gateway.degraded_fallback", "route_id", d.RouteID, "token_id", d.Candidates[index].Channel.TokenID, "channel_id", d.Candidates[index].Channel.ID, "cooldown_until", d.Candidates[index].CooldownUntil, "excluded_reason", strings.Join(candidateReasons(d.Candidates), ","))
			}
		}
	}
	e.emitDecision(ctx, d, traces, healthOnly)
	return d, nil
}

// Contract reason codes for gate.decision (docs/probe-observability.md §2.2). The
// internal candidate reasons stay as they are: they are the admin API's
// vocabulary, while these codes are what the observability read side projects.
const (
	reasonEligible           = "eligible"
	reasonUnknownAllowed     = "unknown_allowed"
	reasonDegraded           = "degraded"
	reasonCooldownActive     = "cooldown_active"
	reasonEvidenceFailed     = "evidence_failed"
	reasonNoModel            = "no_model"
	reasonKeyNotAllowed      = "key_not_allowed"
	reasonRouteDisabled      = "route_disabled"
	reasonAllCoolingFallback = "all_cooling_fallback"
)

// candidateTrace is the observability-only verdict of one candidate: the evidence
// state behind the decision, never part of the API candidate contract.
type candidateTrace struct {
	state    string // healthy / unknown / failed
	contract string // contract reason when the candidate is admitted
}

func anyEligible(candidates []domain.GatewayCandidate) bool {
	for _, c := range candidates {
		if c.Eligible {
			return true
		}
	}
	return false
}

// PickFallback chooses the one candidate the all-cooling fallback admits (§3.7):
// most recently succeeded first, then the route's priority, then the score. Only
// candidates that were excluded by health or capacity may be chosen; a disabled
// channel, a key without access or an exhausted budget still fails. -1 means the
// route has nothing to fall back to and the caller keeps the 503.
func pickFallback(candidates []domain.GatewayCandidate, healthOnly map[int64]bool, lastSuccess map[int64]time.Time) int {
	best := -1
	for i, c := range candidates {
		if !healthOnly[c.Channel.ID] || c.Eligible {
			continue
		}
		if best < 0 || fallbackBetter(c, candidates[best], lastSuccess) {
			best = i
		}
	}
	return best
}

func fallbackBetter(a, b domain.GatewayCandidate, lastSuccess map[int64]time.Time) bool {
	aAt, aSeen := lastSuccess[a.Channel.ID]
	bAt, bSeen := lastSuccess[b.Channel.ID]
	if aSeen != bSeen {
		return aSeen
	}
	if aSeen && !aAt.Equal(bAt) {
		return aAt.After(bAt)
	}
	if a.Channel.Priority != b.Channel.Priority {
		return a.Channel.Priority < b.Channel.Priority
	}
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	return a.Channel.ID < b.Channel.ID
}

// contractReason maps the planner's internal verdict onto the observability
// contract's stable reason codes. Unknown internal reasons pass through unchanged
// so a future reason is visible instead of silently reported as "eligible".
func contractReason(c domain.GatewayCandidate, trace candidateTrace, healthOnly bool) string {
	if c.Eligible {
		if trace.contract == reasonAllCoolingFallback || trace.contract == reasonUnknownAllowed || trace.contract == reasonEligible {
			return trace.contract
		}
		// Admitted, but this path's recent record is poor: eligible and
		// deliberately down-weighted.
		if c.Samples > 0 && c.SuccessRate < .9 {
			return reasonDegraded
		}
		return reasonEligible
	}
	if healthOnly {
		return reasonCooldownActive
	}
	switch c.Reason {
	case "model_probe_required", "request_capability_unverified", "request_capability_failed":
		return reasonEvidenceFailed
	case "model_not_confirmed", "model_not_available", "model_manually_disabled":
		return reasonNoModel
	case "upstream_key_not_allowed", "source_not_allowed", "key_disabled", "downstream_key_disabled":
		return reasonKeyNotAllowed
	case "route_disabled", "route_not_allowed", "channel_disabled", "site_disabled", "account_disabled", "site_not_allowed", "account_not_allowed", "already_attempted":
		return reasonRouteDisabled
	}
	return c.Reason
}

// candidateState reports the health state behind one candidate. Only the outcome
// the planner actually observed is reported: a cooling candidate is failed, one
// admitted without proof is unknown, everything else is healthy.
func candidateState(c domain.GatewayCandidate, trace candidateTrace, healthOnly bool) string {
	if c.Reason == reasonAllCoolingFallback {
		return "failed"
	}
	if c.Eligible {
		if trace.state != "" {
			return trace.state
		}
		return "healthy"
	}
	if healthOnly || trace.state == "failed" {
		return "failed"
	}
	return "unknown"
}

func candidateReasons(candidates []domain.GatewayCandidate) []string {
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		out = append(out, fmt.Sprintf("%d:%s", c.Channel.ID, c.Reason))
	}
	return out
}

// emitDecision publishes the gate.decision event (observability contract §2.2):
// which candidate was chosen and why every other one was excluded. Emit never
// blocks and is a no-op without a registered sink, so planning stays independent
// of observability being configured.
func (e *Engine) emitDecision(ctx context.Context, d domain.GatewayDecision, traces map[int64]candidateTrace, healthOnly map[int64]bool) {
	items := make([]map[string]any, 0, len(d.Candidates))
	for _, c := range d.Candidates {
		trace := traces[c.Channel.ID]
		if c.Reason == reasonAllCoolingFallback {
			trace.contract = reasonAllCoolingFallback
		}
		item := map[string]any{
			"channelId": c.Channel.ID,
			"tokenId":   c.Channel.TokenID,
			"eligible":  c.Eligible,
			"reason":    contractReason(c, trace, healthOnly[c.Channel.ID]),
			"state":     candidateState(c, trace, healthOnly[c.Channel.ID]),
		}
		if c.CooldownUntil != "" {
			item["cooldownUntil"] = c.CooldownUntil
		}
		items = append(items, item)
	}
	fields := map[string]any{"routeId": d.RouteID, "routeVersion": d.RouteVersion, "strategy": d.Strategy, "candidates": items}
	outcome, reason, tokenID := "no_candidate", "", int64(0)
	// Select is read-only when it does not advance the rotation, so the event can
	// name the candidate the caller is about to use.
	if chosen := e.Select(d, false); chosen != nil {
		trace := traces[chosen.Channel.ID]
		if chosen.Reason == reasonAllCoolingFallback {
			trace.contract = reasonAllCoolingFallback
		}
		reason = contractReason(*chosen, trace, healthOnly[chosen.Channel.ID])
		outcome = "chosen"
		if d.Degraded {
			outcome = "degraded_fallback"
		}
		tokenID = chosen.Channel.TokenID
		fields["chosen"] = map[string]any{"channelId": chosen.Channel.ID, "tokenId": chosen.Channel.TokenID}
	}
	observability.Emit(ctx, observability.Event{
		Kind:      observability.KindGateDecision,
		At:        time.Now(),
		TokenID:   tokenID,
		Protocol:  d.Protocol,
		Model:     d.Model,
		RequestID: diagnostics.RequestID(ctx),
		Outcome:   outcome,
		Reason:    reason,
		Fields:    fields,
	})
}

func (e *Engine) Select(d domain.GatewayDecision, advance bool) *domain.GatewayCandidate {
	pool := []domain.GatewayCandidate{}
	// Native protocol candidates are a separate tier. Conversion is a fallback,
	// even when a translated channel has a better price or lower route priority.
	preferNative := false
	for _, v := range d.Candidates {
		if v.Eligible && !v.Conversion {
			preferNative = true
			break
		}
	}
	tier := int(^uint(0) >> 1)
	for _, v := range d.Candidates {
		if v.Eligible && (!preferNative || !v.Conversion) {
			if v.Channel.Priority < tier {
				tier = v.Channel.Priority
				pool = nil
			}
			if v.Channel.Priority == tier {
				pool = append(pool, v)
			}
		}
	}
	if len(pool) == 0 {
		return nil
	}
	sort.SliceStable(pool, func(i, j int) bool {
		if pool[i].Channel.Position != pool[j].Channel.Position {
			return pool[i].Channel.Position < pool[j].Channel.Position
		}
		return pool[i].Channel.ID < pool[j].Channel.ID
	})
	if requiresMultimodal(d) {
		// Ordering, not eligibility: when the request carries images, a key that
		// already carried one goes first, and the site hint (C) goes before a key
		// nobody has tried. The sort is stable, so each strategy's own order — the
		// operator's priority positions included — survives inside one rank.
		sort.SliceStable(pool, func(i, j int) bool { return pool[i].ImageRank > pool[j].ImageRank })
	}
	if d.Strategy == "cost_first" {
		sort.SliceStable(pool, func(i, j int) bool {
			a, b := pool[i], pool[j]
			if (a.ExpectedMicro == nil) != (b.ExpectedMicro == nil) {
				return a.ExpectedMicro != nil
			}
			if a.ExpectedMicro != nil && *a.ExpectedMicro != *b.ExpectedMicro {
				return *a.ExpectedMicro < *b.ExpectedMicro
			}
			return a.SuccessRate > b.SuccessRate
		})
		for _, v := range pool {
			if v.ExpectedMicro != nil && v.SuccessRate >= .90 {
				return &v
			}
		}
		return nil
	}
	if d.Strategy == "stable_first" {
		sort.SliceStable(pool, func(i, j int) bool {
			a, b := pool[i], pool[j]
			if a.SuccessRate != b.SuccessRate {
				return a.SuccessRate > b.SuccessRate
			}
			if a.Samples != b.Samples {
				return a.Samples > b.Samples
			}
			return a.Score > b.Score
		})
		return &pool[0]
	}
	if d.Strategy == "priority" {
		return &pool[0]
	}
	// Fair/round-robin and balanced select site then account then key; adding
	// sibling keys does not add site-level tickets.
	sites := map[int64][]domain.GatewayCandidate{}
	ids := []int64{}
	for _, v := range pool {
		if _, ok := sites[v.Channel.SiteID]; !ok {
			ids = append(ids, v.Channel.SiteID)
		}
		sites[v.Channel.SiteID] = append(sites[v.Channel.SiteID], v)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	e.mu.Lock()
	defer e.mu.Unlock()
	choose := func(key string, n int) int {
		pos := e.rotation[key] % n
		if advance {
			e.rotation[key]++
		}
		return pos
	}
	siteID := ids[choose(fmt.Sprintf("site:%d:%s", d.RouteID, d.Strategy), len(ids))]
	if d.Strategy == "balanced" {
		// Smooth weighted round robin with fixed-point accumulated credit.
		key := fmt.Sprintf("balanced:%d", d.RouteID)
		best := math.Inf(-1)
		total := 0
		for _, id := range ids {
			weight := 0.0
			for _, v := range sites[id] {
				weight = math.Max(weight, v.Score*math.Max(.1, v.Settings.Weight))
			}
			units := int(math.Max(1, weight*1000))
			total += units
			creditKey := fmt.Sprintf("%s:%d", key, id)
			credit := e.rotation[creditKey] + units
			if advance {
				e.rotation[creditKey] = credit
			}
			if float64(credit) > best {
				best = float64(credit)
				siteID = id
			}
		}
		if advance {
			e.rotation[fmt.Sprintf("%s:%d", key, siteID)] -= total
		}
	}
	accounts := map[int64][]domain.GatewayCandidate{}
	aids := []int64{}
	for _, v := range sites[siteID] {
		if _, ok := accounts[v.Channel.AccountID]; !ok {
			aids = append(aids, v.Channel.AccountID)
		}
		accounts[v.Channel.AccountID] = append(accounts[v.Channel.AccountID], v)
	}
	sort.Slice(aids, func(i, j int) bool { return aids[i] < aids[j] })
	aid := aids[choose(fmt.Sprintf("account:%d:%d", d.RouteID, siteID), len(aids))]
	keys := accounts[aid]
	if d.Strategy == "balanced" {
		sort.SliceStable(keys, func(i, j int) bool { return keys[i].Score > keys[j].Score })
	}
	v := keys[choose(fmt.Sprintf("token:%d:%d", d.RouteID, aid), len(keys))]
	return &v
}

// Admit reserves the downstream key slot. Database work stays outside the
// engine lock: holding it across SQLite round-trips serialised every request in
// the process (including unrelated keys and routes).
func (e *Engine) Admit(ctx context.Context, p domain.KeyPolicy, r domain.ProxyRequest) error {
	// A fully consumed (or zero) budget admits nothing, even when the request has
	// no known price and therefore reserves nothing.
	if p.BudgetMicro != nil {
		used, err := e.Store.KeyBudgetUsed(ctx, p.ID)
		if err != nil {
			return err
		}
		if used >= *p.BudgetMicro {
			return fmt.Errorf("key_budget_exhausted")
		}
	}
	// The rate window is checked inside BeginProxyRequest's transaction: a
	// pre-check here ran in a separate statement, so concurrent admissions all
	// observed the old count and could exceed MaxRpm together.
	e.mu.Lock()
	if p.MaxInflight > 0 && e.keyInflight[p.ID] >= p.MaxInflight {
		e.mu.Unlock()
		return fmt.Errorf("key_concurrency_limit")
	}
	e.keyInflight[p.ID]++
	e.mu.Unlock()
	if err := e.Store.BeginProxyRequest(ctx, r); err != nil {
		e.mu.Lock()
		if e.keyInflight[p.ID] > 0 {
			e.keyInflight[p.ID]--
		}
		e.mu.Unlock()
		return err
	}
	return nil
}
func (e *Engine) ReleaseKey(id int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.keyInflight[id] > 0 {
		e.keyInflight[id]--
	}
}
func (e *Engine) Acquire(v domain.GatewayCandidate, accountCap int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	keyCap := v.TokenSettings.MaxKeyInflight
	if (accountCap > 0 && e.accountInflight[v.Channel.AccountID] >= accountCap) || (keyCap > 0 && e.tokenInflight[v.Channel.TokenID] >= keyCap) {
		return false
	}
	e.accountInflight[v.Channel.AccountID]++
	e.tokenInflight[v.Channel.TokenID]++
	return true
}
func (e *Engine) Release(v domain.GatewayCandidate) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.accountInflight[v.Channel.AccountID] > 0 {
		e.accountInflight[v.Channel.AccountID]--
	}
	if e.tokenInflight[v.Channel.TokenID] > 0 {
		e.tokenInflight[v.Channel.TokenID]--
	}
}
