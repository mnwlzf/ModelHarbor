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

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	protocolpkg "modelharbor/internal/protocol"
)

type Engine struct {
	Client          *http.Client
	Logger          *slog.Logger
	Store           *persistence.Store
	mu              sync.Mutex
	keyInflight     map[int64]int
	accountInflight map[int64]int
	tokenInflight   map[int64]int
	rotation        map[string]int
	clients         sync.Map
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
func restricted(ids []int64, id int64) bool { return len(ids) > 0 && !contains(ids, id) }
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

func (e *Engine) Plan(ctx context.Context, p domain.KeyPolicy, route domain.Route, cfg domain.RouteGatewaySettings, protocol string, input, output int64, excluded map[int64]bool, prepared ...*protocolpkg.PreparedRequest) (domain.GatewayDecision, error) {
	var request *protocolpkg.PreparedRequest
	if len(prepared) > 0 {
		request = prepared[0]
	}
	strategy := cfg.Strategy
	if p.Strategy != "" {
		strategy = p.Strategy
	}
	d := domain.GatewayDecision{RouteID: route.ID, RouteVersion: route.Version, Model: route.Name, Protocol: protocol, Strategy: strategy, CapturedAt: time.Now().UTC().Format(time.RFC3339Nano), Candidates: []domain.GatewayCandidate{}}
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
		v.UpstreamProtocol, protocolReason, err = e.candidateProtocol(ctx, c, s, protocol, cfg.AllowConversion, request)
		if err != nil {
			return d, err
		}
		v.Conversion = v.UpstreamProtocol != "" && v.UpstreamProtocol != protocol
		rate := ts.EffectiveRate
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
		case restricted(p.SiteIDs, c.SiteID):
			v.Reason = "site_not_allowed"
		case restricted(p.AccountIDs, c.AccountID):
			v.Reason = "account_not_allowed"
		case restricted(p.TokenIDs, c.TokenID):
			v.Reason = "upstream_key_not_allowed"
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
	return d, nil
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
