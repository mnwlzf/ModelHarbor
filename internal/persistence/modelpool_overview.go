package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
)

type PoolSourceSummary struct {
	SiteID        int64  `json:"siteId"`
	AccountID     int64  `json:"accountId"`
	TokenID       int64  `json:"tokenId"`
	TokenName     string `json:"tokenName"`
	SiteName      string `json:"siteName"`
	AccountName   string `json:"accountName"`
	Active        bool   `json:"active"`
	HasKey        bool   `json:"hasKey"`
	Enabled       bool   `json:"enabled"`
	AutoProbe     bool   `json:"autoProbe"`
	BillingReady  bool   `json:"billingReady"`
	RuntimeReason string `json:"runtimeReason"`
	ModelCount    int    `json:"modelCount"`
	LastRefresh   string `json:"lastRefresh"`
	LastError     string `json:"lastError"`
}
type PoolSourceModel struct {
	TokenID   int64 `json:"tokenId"`
	Enabled   bool  `json:"enabled"`
	Available bool  `json:"available"`
	// Holds is true only when this key currently carries the model: the row is
	// listed by its latest catalog and the operator did not exclude it. Keys
	// that never listed the model, lost it upstream or excluded it are still
	// returned for the "why" explanation, but they are not part of the pool's
	// key count, because "1/2 keys usable" must mean "1 of the 2 keys that have
	// this model can serve it".
	Holds     bool                    `json:"holds"`
	Protocols []domain.ModelPoolProbe `json:"protocols"`
}
type PoolModelSummary struct {
	RouteVersion  int64             `json:"routeVersion"`
	Strategy      string            `json:"strategy"`
	Name          string            `json:"name"`
	RouteID       int64             `json:"routeId"`
	RouteEnabled  bool              `json:"routeEnabled"`
	State         string            `json:"state"`
	ReadySources  int               `json:"readySources"`
	HolderSources int               `json:"holderSources"`
	Sources       []PoolSourceModel `json:"sources"`
}
type PoolOverview struct {
	Sources []PoolSourceSummary `json:"sources"`
	Models  []PoolModelSummary  `json:"models"`
	// Total counts the models of the requested reach under the same search, so
	// the page can paginate the tab it is showing.
	Total int `json:"total"`
	// Reachable / Unreachable split every catalog model by whether at least one
	// key can serve it right now. They always describe the whole search result,
	// whichever reach the page asked for, so both tabs can show their own count.
	Reachable     int `json:"reachable"`
	Unreachable   int `json:"unreachable"`
	ManagedModels int `json:"managedModels"`
	// StateCounts counts the models of each state over the same set Total
	// describes — after the reach split, before the page is cut — so a page can
	// show how many models are ready / unverified / blocked without counting the
	// at most one page of models it received. The keys are the raw model states
	// (ready, pending, blocked, failed, conflict, retired); grouping them into
	// the console's buckets is the caller's decision. An empty result is an
	// empty object, never null.
	StateCounts map[string]int `json:"stateCounts"`
	Page        int            `json:"page"`
	PageSize    int            `json:"pageSize"`
}

// Reach selects which models a page may list. The split is decided by
// ReadySources, which only exists after the per-protocol verdicts below, so it
// cannot be expressed as a WHERE clause on the catalog.
const (
	// PoolReachAll lists every model some usable key's catalog still carries.
	PoolReachAll = "all"
	// PoolReachReady lists only models at least one key can reach.
	PoolReachReady = "ready"
	// PoolReachUnreachable lists only models no key can reach right now.
	PoolReachUnreachable = "unreachable"
)

func ValidPoolReach(reach string) bool {
	return reach == PoolReachAll || reach == PoolReachReady || reach == PoolReachUnreachable
}

// poolNameChunk bounds the IN list of the evidence query. Loading every
// candidate name at once (the reach split needs all of them) must not trip
// SQLite's bound-parameter budget on a large catalog.
const poolNameChunk = 400

// Overview reads local state in one snapshot. Only selected model names load
// detailed evidence; visiting this page never contacts an upstream service.
// ReachableModels returns the model names that at least one usable key still
// carries. A route for a name outside this set cannot be served by anybody, so
// the routing page must not list it even when stale channels remain.
func (s *Store) ReachableModels(ctx context.Context) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT m.name
		FROM token_models m
		JOIN account_tokens t ON t.id=m.token_id
		JOIN accounts a ON a.id=t.account_id
		JOIN sites s ON s.id=a.site_id
		WHERE m.enabled=1 AND m.available=1 AND m.manual_disabled=0
		  AND t.enabled=1 AND t.credential<>'' AND a.enabled=1 AND s.enabled=1
		  AND `+modelModalityClause("m.name"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

func (s *Store) ModelPoolOverview(ctx context.Context, page, size int, search string) (PoolOverview, error) {
	return s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: page, Size: size, Search: search, Reach: PoolReachAll})
}

// PoolOverviewQuery selects one page of the overview.
type PoolOverviewQuery struct {
	Page   int
	Size   int
	Search string
	Reach  string
	// SiteID keeps only the models a key of that site lists, so a page about one
	// site can be paged correctly. 0 means every site.
	SiteID int64
}

// ModelPoolOverviewReach pages one reach of the overview. An unknown reach is
// rejected instead of silently falling back to "all": a typo must not put
// unreachable models back on the main tab.
func (s *Store) ModelPoolOverviewReach(ctx context.Context, q PoolOverviewQuery) (PoolOverview, error) {
	page, size, search, reach := q.Page, q.Size, q.Search, q.Reach
	out := PoolOverview{Sources: []PoolSourceSummary{}, Models: []PoolModelSummary{}, StateCounts: map[string]int{}, Page: page, PageSize: size}
	if page < 1 || page > 1000000 || size < 1 || size > 50 || len(search) > 200 || q.SiteID < 0 || !ValidPoolReach(reach) {
		return out, ErrInvalidModels
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	// 最近一次真实流量（每个 Key × 模型 × 上游协议一条）。探测证据回答"探针看到了
	// 什么"，它回答"真实请求看到了什么"，两者允许不一致，卡片两个都要展示。
	traffic, err := latestTrafficOutcomes(ctx, tx)
	if err != nil {
		return out, err
	}
	now := time.Now()
	stamp := func(v int64) string {
		if v <= 0 {
			return ""
		}
		return bizclock.Stamp(time.Unix(v, 0))
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.name,s.id,a.id,s.name,a.name,s.enabled AND a.enabled AND t.enabled,t.credential<>'',COALESCE(c.config,''),COALESCE(c.last_refresh,0),COALESCE(c.last_error,''),COALESCE(g.settings,''),(SELECT COUNT(*) FROM token_models m WHERE m.token_id=t.id AND m.available=1)
 FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id LEFT JOIN model_pool_config c ON c.token_id=t.id LEFT JOIN token_gateway_settings g ON g.token_id=t.id ORDER BY s.id,a.id,t.id`)
	if err != nil {
		return out, err
	}
	configs := map[int64]domain.ModelPoolConfig{}
	sourceIndex := map[int64]int{}
	for rows.Next() {
		var v PoolSourceSummary
		var config, billing string
		var last int64
		if err = rows.Scan(&v.TokenID, &v.TokenName, &v.SiteID, &v.AccountID, &v.SiteName, &v.AccountName, &v.Active, &v.HasKey, &config, &last, &v.LastError, &billing, &v.ModelCount); err != nil {
			rows.Close()
			return out, err
		}
		cfg := defaultPoolConfig()
		if config != "" {
			if err = json.Unmarshal([]byte(config), &cfg); err != nil {
				rows.Close()
				return out, err
			}
		}
		configs[v.TokenID] = cfg
		v.Enabled, v.AutoProbe = cfg.Enabled, cfg.AutoProbe
		v.LastRefresh = stamp(last)
		var bill domain.TokenGatewaySettings
		if billing != "" {
			if err = json.Unmarshal([]byte(billing), &bill); err != nil {
				rows.Close()
				return out, err
			}
		}
		until, _ := time.Parse(time.RFC3339, bill.ValidUntil)
		v.BillingReady = bill.BillingMode == "balance" && now.Before(until)
		sourceIndex[v.TokenID] = len(out.Sources)
		out.Sources = append(out.Sources, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	for i := range out.Sources {
		reason, e := upstreamStatusReason(ctx, tx, out.Sources[i].TokenID, now)
		if e != nil {
			return out, e
		}
		out.Sources[i].RuntimeReason = reason
	}
	// A model belongs on the main page only when at least one key's catalog still
	// carries it and that key can actually be used: token enabled with a
	// credential, account and site enabled, model enabled/available and not
	// manually excluded. A leftover route or a retired channel is not a source —
	// it would render as "0 / 0 Key 可用（没有 Key 目录含此模型）", which is exactly
	// the noise this filter removes. Non-text models are excluded as well: they are
	// never probed or routed, so they can never be served.
	//
	// The unreachable tab asks a wider question — "which models can nobody
	// reach?" — so it starts from every model a catalog still lists, even when
	// the key is disabled, has no credential or excluded the model. A model that
	// vanished from the main tab must be explainable, not gone. Models the
	// upstream dropped (available=0) stay out of both tabs: they are history.
	usable := `m.enabled=1 AND m.manual_disabled=0 AND t.enabled=1 AND t.credential<>'' AND a.enabled=1 AND s.enabled=1`
	if reach == PoolReachUnreachable {
		usable = `1=1`
	}
	siteClause := ``
	nameArgs := []any{search}
	if q.SiteID > 0 {
		siteClause = ` AND s.id=?`
		nameArgs = []any{q.SiteID, search}
	}
	names := `WITH reachable AS (
	SELECT DISTINCT m.name AS name
	FROM token_models m
	JOIN account_tokens t ON t.id=m.token_id
	JOIN accounts a ON a.id=t.account_id
	JOIN sites s ON s.id=a.site_id
	WHERE m.available=1 AND ` + usable + siteClause + `
	  AND ` + modelModalityClause("m.name") + `
), names AS (SELECT name FROM reachable) `
	// Managed models are the routes that still have at least one servable channel;
	// a route whose candidates all lost their catalog row must not be counted.
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM routes r WHERE r.managed=1 AND r.deleted_at='' AND EXISTS(
		SELECT 1 FROM route_channels rc
		JOIN token_models m ON m.token_id=rc.token_id AND m.name=rc.upstream_model
		JOIN account_tokens t ON t.id=rc.token_id
		JOIN accounts a ON a.id=t.account_id
		JOIN sites s ON s.id=a.site_id
		WHERE rc.route_id=r.id AND rc.retired=0 AND rc.disabled=0
		  AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0
		  AND t.enabled=1 AND t.credential<>'' AND a.enabled=1 AND s.enabled=1
		  AND `+modelModalityClause("m.name")+`
	)`).Scan(&out.ManagedModels); err != nil {
		return out, err
	}
	// Every candidate name is loaded, not just the requested page: whether a model
	// is reachable is only known after the per-protocol verdicts below, so the
	// reach split and both tab counts must be computed before the page is cut.
	rows, err = tx.QueryContext(ctx, names+`SELECT n.name,COALESCE(r.id,0),COALESCE(r.managed,0),COALESCE(r.enabled,0),COALESCE(r.deleted_at,''),COALESCE(r.version,0),COALESCE(NULLIF(r.scheduling_strategy,''),r.strategy,'') FROM names n LEFT JOIN routes r ON r.name=n.name WHERE instr(lower(n.name),lower(?))>0 ORDER BY n.name`, nameArgs...)
	if err != nil {
		return out, err
	}
	index := map[string]int{}
	conflicts := map[string]bool{}
	args := []any{}
	for rows.Next() {
		var m PoolModelSummary
		var managed bool
		var deleted string
		if err = rows.Scan(&m.Name, &m.RouteID, &managed, &m.RouteEnabled, &deleted, &m.RouteVersion, &m.Strategy); err != nil {
			rows.Close()
			return out, err
		}
		conflicts[m.Name] = m.RouteID > 0 && (!managed || deleted != "")
		if conflicts[m.Name] {
			m.RouteID = 0
			m.RouteVersion = 0
			m.Strategy = ""
			m.RouteEnabled = false
		}
		m.Sources = []PoolSourceModel{}
		index[m.Name] = len(out.Models)
		out.Models = append(out.Models, m)
		args = append(args, m.Name)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	if len(args) == 0 {
		return out, tx.Commit()
	}
	const evidenceQuery = `SELECT m.name,m.token_id,m.enabled,m.available,COALESCE(p.protocol,''),COALESCE(p.status,'pending'),COALESCE(p.tested_at,0),COALESCE(p.valid_until,0),COALESCE(p.next_at,0),COALESCE(p.error_code,''),COALESCE(p.usage,'{}'),COALESCE(p.credential=t.credential,0),COALESCE(p.endpoint,''),EXISTS(SELECT 1 FROM route_channels rc JOIN routes r ON r.id=rc.route_id WHERE r.managed=1 AND r.deleted_at='' AND r.name=m.name AND rc.token_id=m.token_id AND rc.upstream_model=m.name AND rc.auto_managed=1 AND rc.retired=0 AND rc.disabled=0)
 FROM token_models m JOIN account_tokens t ON t.id=m.token_id LEFT JOIN model_pool_probes p ON p.token_id=m.token_id AND p.model=m.name WHERE m.name IN (`
	allowedEndpoints := map[int64]map[string]bool{}
	allowedFor := func(token int64) (map[string]bool, error) {
		if set, ok := allowedEndpoints[token]; ok {
			return set, nil
		}
		hashes, e := protocolEndpointHashes(ctx, tx, token)
		if e != nil {
			return nil, e
		}
		set := map[string]bool{"": true}
		for _, h := range hashes {
			set[h] = true
		}
		allowedEndpoints[token] = set
		return set, nil
	}
	// Names are read in chunks so a large catalog cannot exceed SQLite's
	// bound-parameter budget; each chunk is a whole set of model names, so the
	// rows of one (model, key) stay contiguous and the grouping below holds.
	for start := 0; start < len(args); start += poolNameChunk {
		chunk := args[start:min(start+poolNameChunk, len(args))]
		rows, err = tx.QueryContext(ctx, evidenceQuery+strings.Repeat("?,", len(chunk)-1)+"?) ORDER BY m.name,m.token_id,p.protocol", chunk...)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var model string
			var token int64
			var enabled, available, current, joined bool
			var p domain.ModelPoolProbe
			var tested, valid, next int64
			var raw, endpoint string
			if err = rows.Scan(&model, &token, &enabled, &available, &p.Protocol, &p.Status, &tested, &valid, &next, &p.ErrorCode, &raw, &current, &endpoint, &joined); err != nil {
				rows.Close()
				return out, err
			}
			set, e := allowedFor(token)
			if e != nil {
				rows.Close()
				return out, e
			}
			// A probe recorded against a different endpoint proves nothing about the
			// current target, but the source itself still exists: dropping the row here
			// made the card claim "没有 Key 目录含此模型" for keys that do hold it.
			endpointCurrent := set[endpoint]
			m := &out.Models[index[model]]
			list := m.Sources
			if len(list) == 0 || list[len(list)-1].TokenID != token {
				m.Sources = append(list, PoolSourceModel{TokenID: token, Enabled: enabled, Available: available, Protocols: []domain.ModelPoolProbe{}})
			}
			src := out.Sources[sourceIndex[token]]
			cfg := configs[token]
			if p.Protocol == "" {
				continue
			}
			p.Model = model
			p.TestedAt, p.ValidUntil, p.NextAt = stamp(tested), stamp(valid), stamp(next)
			if t, ok := traffic[trafficKey{token: token, model: model, protocol: p.Protocol}]; ok {
				p.TrafficAt, p.TrafficHTTPStatus, p.TrafficStatus = t.at, t.http, t.status
				p.TrafficDurationMs, p.TrafficErrorCode = t.duration, t.reason
			}
			var evidence struct {
				domain.Usage
				domain.PoolObservation
			}
			if err = json.Unmarshal([]byte(raw), &evidence); err != nil {
				rows.Close()
				return out, err
			}
			p.Input, p.Output = evidence.Input, evidence.Output
			p.PoolObservation = evidence.PoolObservation
			switch {
			case !src.Active || !src.HasKey:
				p.RouteState = "source_disabled"
			case !enabled:
				p.RouteState = "model_disabled"
			case !available:
				p.RouteState = "model_missing"
			case !cfg.Enabled:
				p.RouteState = "pool_disabled"
			case !slices.Contains(cfg.Protocols, p.Protocol):
				p.RouteState = "protocol_disabled"
			case conflicts[model]:
				p.RouteState = "name_conflict"
			case !endpointCurrent || !current:
				// A verdict earned against a different credential or endpoint describes a
				// target that no longer exists, so it must read as "probe again" instead of
				// "probe failed": the previous failure may have been the old address.
				p.RouteState = "probe_required"
			case p.Status == "failed":
				p.RouteState = "probe_failed"
			case valid <= now.Unix() || p.Status != "passed" && p.Status != "retry":
				p.RouteState = "probe_required"
			case !m.RouteEnabled && m.RouteID > 0:
				p.RouteState = "route_disabled"
			case !src.BillingReady:
				p.RouteState = "billing_required"
			case !joined:
				p.RouteState = "awaiting_join"
			default:
				p.RouteState = "ready"
			}
			n := len(m.Sources) - 1
			m.Sources[n].Protocols = append(m.Sources[n].Protocols, p)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
	}
	views := map[int64]evidenceView{}
	// Cooldowns depend on the key and the model, never on the protocol, so one
	// lookup per (key, model) answers every protocol row of that pair.
	type recoveryKey struct {
		token int64
		model string
	}
	type recoveryState struct {
		scopes  []domain.GatewayCooldown
		blocked bool
	}
	recoveries := map[recoveryKey]recoveryState{}
	modelNames := make([]string, len(out.Models))
	for i, m := range out.Models {
		modelNames[i] = m.Name
	}
	for i := range out.Models {
		m := &out.Models[i]
		m.State = "blocked"
		pending, failed, blocked, conflict := false, false, false, conflicts[m.Name]
		for j := range m.Sources {
			source := &m.Sources[j]
			src := out.Sources[sourceIndex[source.TokenID]]
			// Catalog-listed and not operator-excluded is the only combination
			// that means "this key has the model". Everything else is history:
			// available=0 means the last refresh dropped it and enabled=0 means
			// the operator took it out of this key's pool.
			//
			// A key that cannot serve at all (disabled key, account or site, or no
			// credential) is not a holder either: counting it inflated the "N / M Key
			// 可用" denominator with models nobody can call.
			source.Holds = source.Available && source.Enabled && src.Active && src.HasKey
			if source.Holds {
				m.HolderSources++
			}
			view, loaded := views[source.TokenID]
			if !loaded {
				snapshot, e := protocolSnapshot(ctx, tx, source.TokenID)
				if e != nil {
					return out, e
				}
				view, e = loadEvidenceView(ctx, tx, source.TokenID, modelNames, snapshot, now)
				if e != nil {
					return out, e
				}
				views[source.TokenID] = view
			}
			cfg := configs[source.TokenID]
			// Show configured protocols even before the first catalog/probe job exists.
			for _, protocol := range cfg.Protocols {
				found := false
				for _, p := range source.Protocols {
					if p.Protocol == protocol {
						found = true
						break
					}
				}
				if !found {
					state := "probe_required"
					switch {
					case !src.Active || !src.HasKey:
						state = "source_disabled"
					case !source.Enabled:
						state = "model_disabled"
					case !source.Available:
						state = "model_missing"
					case !cfg.Enabled:
						state = "pool_disabled"
					case conflict:
						state = "name_conflict"
					}
					source.Protocols = append(source.Protocols, domain.ModelPoolProbe{Model: m.Name, Protocol: protocol, Status: "pending", RouteState: state})
				}
			}
			ready := false
			for k := range source.Protocols {
				switch {
				case source.Protocols[k].RouteState == "probe_required":
					// The probe is stale, credential-changed or was never run.
					// A key-level runtime reason explains the obstacle but must
					// not make the probe look verified: attachPoolCapabilities
					// only withholds basic=passed for "probe_required", so the
					// state stays "未验证" until a fresh probe proves the
					// capability on the current credential.
				case src.RuntimeReason != "":
					source.Protocols[k].RouteState = src.RuntimeReason
				case source.Protocols[k].RouteState == "ready":
					key := recoveryKey{token: source.TokenID, model: m.Name}
					state, loaded := recoveries[key]
					if !loaded {
						scopes, blocked, e := recoveryScopes(ctx, tx, PoolWork{TokenID: source.TokenID, Model: m.Name}, now)
						if e != nil {
							return out, e
						}
						state = recoveryState{scopes: scopes, blocked: blocked}
						recoveries[key] = state
					}
					if state.blocked {
						source.Protocols[k].RouteState = "upstream_cooldown"
					} else if cfg.Enabled && cfg.AutoProbe && len(state.scopes) > 0 {
						source.Protocols[k].RouteState = "upstream_recovery_pending"
					}
				}
				attachPoolCapabilities(&source.Protocols[k], view, now)
				p := source.Protocols[k]
				// Only a key that carries the model, and only a protocol the operator
				// actually checked, may speak for the model. Counting an unchecked
				// protocol row (protocol_disabled) or a non-holder's history marked
				// healthy unverified models "blocked" for every key that selects one
				// or two protocols; those rows stay in the source detail instead.
				if !source.Holds || !slices.Contains(cfg.Protocols, p.Protocol) {
					continue
				}
				// The model-level state must agree with what the detail modal shows for
				// each protocol. Only genuinely missing evidence counts as "pending";
				// a decision (pool switched off, source disabled, ...) is "blocked", and
				// an unverified upstream snapshot is still missing evidence.
				switch p.RouteState {
				case "ready":
					ready = true
				case "probe_required", "awaiting_join", "billing_required", "upstream_recovery_pending",
					"upstream_status_unverified", "upstream_status_expired", "upstream_key_identity_unverified",
					"request_capability_unverified":
					pending = true
				case "probe_failed":
					failed = true
				case "name_conflict":
					conflict = true
				default:
					// pool_disabled, source_disabled, protocol_disabled, model_disabled,
					// model_missing, route_disabled, upstream_* blocked reasons.
					blocked = true
				}
			}
			// A source that no longer carries the model can never be ready, but
			// keep the invariant readySources <= holderSources explicit anyway so
			// the card can never print "2 / 1".
			if ready && source.Holds {
				m.ReadySources++
			}
		}
		switch {
		case m.ReadySources > 0:
			m.State = "ready"
		case conflict:
			m.State = "conflict"
		case failed:
			m.State = "failed"
		case blocked:
			m.State = "blocked"
		case pending:
			m.State = "pending"
		case len(m.Sources) == 0:
			m.State = "retired"
		}
	}
	// The reach split is the page's whole point: a model at least one key can
	// serve belongs on the main tab, and everything else moves to the
	// unreachable tab. Both counts describe the full search result so the tabs
	// can show their own total whichever one is open.
	for i := range out.Models {
		if out.Models[i].ReadySources > 0 {
			out.Reachable++
		} else {
			out.Unreachable++
		}
	}
	if reach != PoolReachAll {
		selected := make([]PoolModelSummary, 0, len(out.Models))
		for _, m := range out.Models {
			if (reach == PoolReachReady) == (m.ReadySources > 0) {
				selected = append(selected, m)
			}
		}
		out.Models = selected
	}
	out.Total = len(out.Models)
	// The state counts describe the same set as Total: the reach split already
	// happened, the page below has not been cut yet.
	for _, m := range out.Models {
		out.StateCounts[m.State]++
	}
	// Paging happens after the split, so a page never mixes reachable models
	// with unreachable ones and every page is full.
	page1 := []PoolModelSummary{}
	if offset := (page - 1) * size; offset < len(out.Models) {
		page1 = out.Models[offset:min(offset+size, len(out.Models))]
	}
	out.Models = page1
	if err = tx.Commit(); err != nil {
		return out, fmt.Errorf("read model pool overview: %w", err)
	}
	return out, nil
}

// trafficKey / trafficOutcome 描述"这条 Key 的这个模型用这个上游协议最近一次
// 真实请求"的结果，用来在模型池卡片的"来源与协议详情"里与探测证据并列展示。
type trafficKey struct {
	token    int64
	model    string
	protocol string
}

type trafficOutcome struct {
	at       string
	http     int
	status   string
	duration int64
	reason   string
}

// latestTrafficOutcomes 取每个 (Key, 模型, 上游协议) 的最新一次真实尝试。
//
// proxy_attempts 把整条尝试存成 JSON（列只有 request_id/sequence/token_id/
// channel_id/status/data），所以分组与投影都走 json_extract；rowid 自增，
// MAX(rowid) 就是"最新一次"。
//
// 读失败时返回空表而不是错误：观测字段缺失不应让整个模型池页面 500。
func latestTrafficOutcomes(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (map[trafficKey]trafficOutcome, error) {
	out := map[trafficKey]trafficOutcome{}
	rows, err := q.QueryContext(ctx, `SELECT json_extract(a.data,'$.tokenId'),json_extract(a.data,'$.upstreamModel'),json_extract(a.data,'$.upstreamProtocol'),json_extract(a.data,'$.httpStatus'),json_extract(a.data,'$.status'),json_extract(a.data,'$.durationMs'),json_extract(a.data,'$.finishedAt'),json_extract(a.data,'$.reason')
FROM proxy_attempts a JOIN (SELECT MAX(rowid) AS rid FROM proxy_attempts GROUP BY json_extract(data,'$.tokenId'),json_extract(data,'$.upstreamModel'),json_extract(data,'$.upstreamProtocol')) g ON g.rid=a.rowid`)
	if err != nil {
		return out, nil
	}
	defer rows.Close()
	for rows.Next() {
		var token sql.NullInt64
		var model, protocol, status, at, reason sql.NullString
		var http, duration sql.NullInt64
		if err := rows.Scan(&token, &model, &protocol, &http, &status, &duration, &at, &reason); err != nil {
			continue
		}
		if !token.Valid {
			continue
		}
		out[trafficKey{token: token.Int64, model: model.String, protocol: protocol.String}] = trafficOutcome{
			at: at.String, http: int(http.Int64), status: status.String, duration: duration.Int64, reason: reason.String,
		}
	}
	return out, rows.Err()
}
