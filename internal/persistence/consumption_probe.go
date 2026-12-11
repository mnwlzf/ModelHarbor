package persistence

import (
	"context"
	"math/big"
	"strconv"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
)

// probes are real upstream calls the provider bills, but they belong to no
// downstream request: they have no proxy attempt, hence no billing_pending row
// and no pending/unknown state machine. Their money therefore joins the window
// total through this side channel, while Requests/Matched/Pending keep counting
// business traffic only.
type probeSpend struct {
	actual, listed                          *big.Rat
	calls, unpriced                         int
	input, output, cacheRead, cacheCreation int64
}

func (p *probeSpend) add(cost, rate *big.Rat, input, output, cacheRead, cacheCreation int64) {
	p.calls++
	p.input += input
	p.output += output
	p.cacheRead += cacheRead
	p.cacheCreation += cacheCreation
	if cost == nil {
		// The ledger never matched this probe: it consumed tokens, but a missing
		// amount stays missing instead of turning into a zero charge.
		p.unpriced++
		return
	}
	p.actual = addRat(p.actual, cost)
	// The provider stores the billed (post-multiplier) amount; the pre-multiplier
	// list price is only recoverable while the multiplier is known and usable.
	listed := cost
	if rate != nil && rate.Sign() > 0 {
		listed = new(big.Rat).Quo(cost, rate)
	}
	p.listed = addRat(p.listed, listed)
}

func (p *probeSpend) view() domain.ConsumptionProbeSpend {
	if p == nil {
		return domain.ConsumptionProbeSpend{}
	}
	return domain.ConsumptionProbeSpend{
		ActualUSD: ratText(p.actual), ListedUSD: ratText(p.listed),
		Calls: p.calls, Unpriced: p.unpriced,
		Input: p.input, Output: p.output, CacheRead: p.cacheRead, CacheCreation: p.cacheCreation,
	}
}

// combined is business + probe. It never mutates the business total, because
// that sum is still the answer to "how much of this is downstream traffic?".
func (p *probeSpend) combined(base *big.Rat) *big.Rat {
	if p == nil || p.actual == nil {
		return base
	}
	if base == nil {
		return new(big.Rat).Set(p.actual)
	}
	return new(big.Rat).Add(base, p.actual)
}

func (p *probeSpend) combinedListed(base *big.Rat) *big.Rat {
	if p == nil || p.listed == nil {
		return base
	}
	if base == nil {
		return new(big.Rat).Set(p.listed)
	}
	return new(big.Rat).Add(base, p.listed)
}

type probeGroup struct {
	spend        *probeSpend
	name, detail string
	siteID       int64
}

// probeTotals is the probe slice of one window, already bucketed the same way
// the business ledger is, so both can fill the same report without the page
// doing decimal arithmetic.
type probeTotals struct {
	totals   *probeSpend
	days     map[string]*probeSpend
	sites    map[int64]*probeGroup
	accounts map[int64]*probeGroup
	tokens   map[int64]*probeGroup
	models   map[string]*probeGroup
}

func (p *probeTotals) ensureSite(id int64, name string) *probeGroup {
	entry := p.sites[id]
	if entry == nil {
		entry = &probeGroup{spend: &probeSpend{}, name: name, siteID: id}
		if entry.name == "" {
			entry.name = "站点 #" + strconv.FormatInt(id, 10)
		}
		p.sites[id] = entry
	}
	return entry
}

func (p *probeTotals) ensureAccount(id, siteID int64, name, siteName string) *probeGroup {
	entry := p.accounts[id]
	if entry == nil {
		entry = &probeGroup{spend: &probeSpend{}, name: name, detail: siteName, siteID: siteID}
		if entry.name == "" {
			entry.name = "账号 #" + strconv.FormatInt(id, 10)
		}
		p.accounts[id] = entry
	}
	return entry
}

func (p *probeTotals) ensureToken(id, siteID int64, name, detail string) *probeGroup {
	entry := p.tokens[id]
	if entry == nil {
		entry = &probeGroup{spend: &probeSpend{}, name: name, detail: detail, siteID: siteID}
		if entry.name == "" {
			entry.name = "上游 Key #" + strconv.FormatInt(id, 10)
		}
		p.tokens[id] = entry
	}
	return entry
}

func (p *probeTotals) ensureModel(name string) *probeGroup {
	entry := p.models[name]
	if entry == nil {
		entry = &probeGroup{spend: &probeSpend{}, name: name}
		p.models[name] = entry
	}
	return entry
}

const probeConsumptionSelect = `SELECT e.started_at,LOWER(TRIM(e.model)),e.site_id,e.account_id,e.token_id,
 COALESCE(e.cost_usd,''),COALESCE(e.rate_multiplier,''),
 COALESCE(e.input_tokens,0),COALESCE(e.output_tokens,0),COALESCE(e.cache_read_tokens,0),COALESCE(e.cache_write_tokens,0),
 COALESCE(s.name,''),COALESCE(ac.name,''),COALESCE(t.name,'')
 FROM model_pool_probe_events e
 LEFT JOIN sites s ON s.id=e.site_id
 LEFT JOIN accounts ac ON ac.id=e.account_id
 LEFT JOIN account_tokens t ON t.id=e.token_id
 WHERE e.started_at>=? AND e.started_at<?`

// probeConsumption reads the probe events inside the window. A downstream-key
// filter excludes probes entirely: a probe has no key, and attributing it to one
// would invent traffic that the key never caused.
func (s *Store) probeConsumption(ctx context.Context, f ConsumptionFilter) (*probeTotals, error) {
	out := &probeTotals{
		totals:   &probeSpend{},
		days:     map[string]*probeSpend{},
		sites:    map[int64]*probeGroup{},
		accounts: map[int64]*probeGroup{},
		tokens:   map[int64]*probeGroup{},
		models:   map[string]*probeGroup{},
	}
	if f.KeyID != 0 {
		return out, nil
	}
	start, err := bizclock.ParseDayKey(f.Start)
	if err != nil {
		return out, err
	}
	end, err := bizclock.ParseDayKey(f.End)
	if err != nil {
		return out, err
	}
	where := probeConsumptionSelect
	args := []any{start.Unix(), bizclock.NextDayStart(end).Unix()}
	if f.SiteID != 0 {
		where += " AND e.site_id=?"
		args = append(args, f.SiteID)
	}
	if f.AccountID != 0 {
		where += " AND e.account_id=?"
		args = append(args, f.AccountID)
	}
	if f.TokenID != 0 {
		where += " AND e.token_id=?"
		args = append(args, f.TokenID)
	}
	if f.Model != "" {
		// The ledger lowercases the model while probe events keep the catalogue's
		// spelling, so the filter has to compare case-insensitively or the same
		// model would filter itself out.
		where += " AND LOWER(TRIM(e.model))=LOWER(?)"
		args = append(args, f.Model)
	}
	rows, err := s.DB.QueryContext(ctx, where, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			startedAt                        int64
			model                            string
			siteID, accountID                int64
			tokenID                          int64
			costText, rateText               string
			input, output                    int64
			cacheRead, cacheWrite            int64
			siteName, accountName, tokenName string
		)
		if err = rows.Scan(&startedAt, &model, &siteID, &accountID, &tokenID,
			&costText, &rateText, &input, &output, &cacheRead, &cacheWrite,
			&siteName, &accountName, &tokenName); err != nil {
			return out, err
		}
		cost := decimalFrom(costText)
		rate := decimalFrom(rateText)
		tokenDetail := siteName
		if accountName != "" {
			if tokenDetail == "" {
				tokenDetail = accountName
			} else {
				tokenDetail += " / " + accountName
			}
		}
		out.totals.add(cost, rate, input, output, cacheRead, cacheWrite)
		day := bizclock.DayKey(time.Unix(startedAt, 0))
		if out.days[day] == nil {
			out.days[day] = &probeSpend{}
		}
		out.days[day].add(cost, rate, input, output, cacheRead, cacheWrite)
		out.ensureSite(siteID, siteName).spend.add(cost, rate, input, output, cacheRead, cacheWrite)
		out.ensureAccount(accountID, siteID, accountName, siteName).spend.add(cost, rate, input, output, cacheRead, cacheWrite)
		out.ensureToken(tokenID, siteID, tokenName, tokenDetail).spend.add(cost, rate, input, output, cacheRead, cacheWrite)
		out.ensureModel(model).spend.add(cost, rate, input, output, cacheRead, cacheWrite)
	}
	return out, rows.Err()
}

// attachProbeToGroups moves the probe buckets onto the business groups, creating
// a group for a dimension that only probes touched. Without this, totals would
// include probe money that no row in the tables accounted for.
func attachProbeToGroups(groups map[int64]*consumptionGroup, probe map[int64]*probeGroup) {
	for id, entry := range probe {
		target := groups[id]
		if target == nil {
			target = &consumptionGroup{acc: &consumptionAccumulator{}, name: entry.name, detail: entry.detail, siteID: entry.siteID}
			groups[id] = target
		}
		target.probe = entry.spend
	}
}

func attachProbeToModels(groups map[string]*consumptionGroup, probe map[string]*probeGroup) {
	for name, entry := range probe {
		target := groups[name]
		if target == nil {
			target = &consumptionGroup{acc: &consumptionAccumulator{}, name: name}
			groups[name] = target
		}
		target.probe = entry.spend
	}
}
