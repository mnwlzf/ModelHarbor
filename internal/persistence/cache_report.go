package persistence

import (
	"context"
	"math/big"
	"sort"
	"strconv"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
)

// cacheAccumulator folds one scope's reconciled ledger rows into cache figures.
// It reuses the consumption row reader and filter, so the cache page and the
// money page always describe the same set of provider rows.
type cacheAccumulator struct {
	matched, unpriced, pending, unknown, notApplicable, unreported int
	input, cacheRead, cacheCreation, output                        int64

	inputCost, outputCost, cacheReadCost, cacheCreationCost, listed *big.Rat
	grossSaved, writePremium, netSaved                              *big.Rat
	savingsRows                                                     int
}

// apply mirrors the consumption state machine but keeps the token classes of a
// settled row even when the provider attached no amount to it: the call did
// happen and its cache usage is a fact, so it must not vanish from the cache
// picture just because reconciliation could not price it.
func (a *cacheAccumulator) apply(row consumptionRow) {
	switch row.status {
	case "not_applicable":
		a.notApplicable++
		return
	case "pending":
		a.pending++
		return
	case "matched":
		if row.actual != nil {
			a.matched++
		} else {
			a.unpriced++
		}
		if row.input == nil || row.cacheRead == nil || row.cacheCreation == nil {
			// A settled row that omits a prompt-side class cannot be read as "no
			// cache"; it is counted so the page can disclose partial reporting
			// instead of letting a missing field look like a real zero.
			a.unreported++
		}
		a.input += intValue(row.input)
		a.cacheRead += intValue(row.cacheRead)
		a.cacheCreation += intValue(row.cacheCreation)
		a.output += intValue(row.output)
		a.inputCost = addRat(a.inputCost, row.inputCost)
		a.outputCost = addRat(a.outputCost, row.outputCost)
		a.cacheReadCost = addRat(a.cacheReadCost, row.cacheReadCost)
		a.cacheCreationCost = addRat(a.cacheCreationCost, row.cacheCreationCost)
		a.listed = addRat(a.listed, row.listed)
		a.saved(row)
		return
	default:
		// expired, unmatchable, detached and any future terminal state stay
		// unknown; a missing provider row is never counted as zero usage.
		a.unknown++
	}
}

// saved prices the cache classes against the provider's own input price for the
// same row. Rows without an input price (no input tokens, or the provider did
// not report the components) are skipped and counted through savingsRows, so the
// page can say which share of settled rows the savings figures rest on.
func (a *cacheAccumulator) saved(row consumptionRow) {
	if row.input == nil || *row.input <= 0 || row.inputCost == nil ||
		row.cacheReadCost == nil || row.cacheCreationCost == nil {
		return
	}
	unit := new(big.Rat).Quo(row.inputCost, new(big.Rat).SetInt64(*row.input))
	readAtInput := new(big.Rat).Mul(unit, new(big.Rat).SetInt64(intValue(row.cacheRead)))
	writeAtInput := new(big.Rat).Mul(unit, new(big.Rat).SetInt64(intValue(row.cacheCreation)))
	gross := new(big.Rat).Sub(readAtInput, row.cacheReadCost)
	premium := new(big.Rat).Sub(row.cacheCreationCost, writeAtInput)
	net := new(big.Rat).Sub(gross, premium)
	// addRat copies on the first contribution and never rejects a negative value:
	// a losing cache is a real outcome, unlike a negative provider amount.
	a.grossSaved = addRat(a.grossSaved, gross)
	a.writePremium = addRat(a.writePremium, premium)
	a.netSaved = addRat(a.netSaved, net)
	a.savingsRows++
}

func (a *cacheAccumulator) stats() domain.CacheStats {
	stats := domain.CacheStats{
		Matched: a.matched, Unpriced: a.unpriced, Pending: a.pending,
		Unknown: a.unknown, NotApplicable: a.notApplicable, Unreported: a.unreported,
		Input: a.input, CacheRead: a.cacheRead, CacheCreation: a.cacheCreation,
		Output: a.output, Prompt: a.input + a.cacheRead + a.cacheCreation,
		InputCostUSD: ratText(a.inputCost), OutputCostUSD: ratText(a.outputCost),
		CacheReadCostUSD: ratText(a.cacheReadCost), CacheCreationCostUSD: ratText(a.cacheCreationCost),
		ListedCostUSD: ratText(a.listed),
		GrossSavedUSD: ratText(a.grossSaved), WritePremiumUSD: ratText(a.writePremium),
		NetSavedUSD: ratText(a.netSaved), SavingsRows: a.savingsRows,
	}
	// CacheCostUSD is a view, not a provider field: only report it when at least
	// one cache class carries an amount, and copy rather than alias so later
	// accumulation into the parts can never rewrite this value.
	if cacheCost := addRat(addRat(nil, a.cacheReadCost), a.cacheCreationCost); cacheCost != nil {
		stats.CacheCostUSD = ratText(cacheCost)
	}
	return stats
}

type cacheGroup struct {
	acc    *cacheAccumulator
	name   string
	detail string
	siteID int64
}

// CacheReport aggregates the cache picture of the reconciled provider ledger.
// It only reads local rows and shares the consumption filter, so the window and
// every scope filter mean exactly what they mean on the money page.
func (s *Store) CacheReport(ctx context.Context, f ConsumptionFilter, now time.Time) (domain.CacheReport, error) {
	f, today, err := f.Normalize(now)
	if err != nil {
		return domain.CacheReport{}, err
	}
	report := domain.CacheReport{
		Window:      domain.ConsumptionWindow{Start: f.Start, End: f.End, TimeZone: bizclock.Name()},
		Days:        []domain.CacheDay{},
		Models:      []domain.CacheGroup{},
		Sites:       []domain.CacheGroup{},
		Accounts:    []domain.CacheGroup{},
		Tokens:      []domain.CacheGroup{},
		Keys:        []domain.CacheGroup{},
		GeneratedAt: bizclock.Stamp(now),
	}
	where, args := f.where()
	rows, err := s.DB.QueryContext(ctx, consumptionSelect+where, args...)
	if err != nil {
		return report, err
	}
	defer rows.Close()

	totals := &cacheAccumulator{}
	days := map[string]*cacheAccumulator{}
	sites, accounts, tokens, keys := map[int64]*cacheGroup{}, map[int64]*cacheGroup{}, map[int64]*cacheGroup{}, map[int64]*cacheGroup{}
	models := map[string]*cacheGroup{}
	ensure := func(target map[int64]*cacheGroup, id, siteID int64, name, detail, fallback string) *cacheGroup {
		entry := target[id]
		if entry == nil {
			if name == "" {
				name = fallback
			}
			entry = &cacheGroup{acc: &cacheAccumulator{}, name: name, detail: detail, siteID: siteID}
			target[id] = entry
		}
		return entry
	}
	for rows.Next() {
		row, err := scanConsumptionRow(rows.Scan)
		if err != nil {
			return report, err
		}
		totals.apply(row)
		if days[row.day] == nil {
			days[row.day] = &cacheAccumulator{}
		}
		days[row.day].apply(row)

		siteLabel := "站点 #" + strconv.FormatInt(row.siteID, 10)
		accountLabel := "账号 #" + strconv.FormatInt(row.accountID, 10)
		tokenLabel := "上游 Key #" + strconv.FormatInt(row.tokenID, 10)
		keyLabel := "分发 Key #" + strconv.FormatInt(row.keyID, 10)
		tokenDetail := row.siteName
		if row.accountName != "" {
			if tokenDetail == "" {
				tokenDetail = row.accountName
			} else {
				tokenDetail += " / " + row.accountName
			}
		}
		ensure(sites, row.siteID, row.siteID, row.siteName, "", siteLabel).acc.apply(row)
		ensure(accounts, row.accountID, row.siteID, row.accountName, row.siteName, accountLabel).acc.apply(row)
		ensure(tokens, row.tokenID, row.siteID, row.tokenName, tokenDetail, tokenLabel).acc.apply(row)
		ensure(keys, row.keyID, row.siteID, row.keyName, row.keyPrefix, keyLabel).acc.apply(row)
		if models[row.model] == nil {
			models[row.model] = &cacheGroup{acc: &cacheAccumulator{}, name: row.model}
		}
		models[row.model].acc.apply(row)
	}
	if err = rows.Err(); err != nil {
		return report, err
	}

	report.Totals = totals.stats()

	// One row per business day, the same day keys the ledger rows carry. A day
	// without a settled row keeps a gap in the trend instead of a zero.
	start, _ := bizclock.ParseDayKey(f.Start)
	end, _ := bizclock.ParseDayKey(f.End)
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		key := bizclock.DayKey(day)
		item := domain.CacheDay{Day: key}
		if acc := days[key]; acc != nil {
			item.CacheStats = acc.stats()
		}
		switch {
		case key == bizclock.DayKey(today):
			item.State = "today"
		case item.Pending > 0 || item.Unknown > 0:
			item.State = "partial"
		case item.Matched == 0 && item.Unpriced == 0 && item.NotApplicable == 0:
			item.State = "empty"
		default:
			item.State = "settled"
		}
		report.Days = append(report.Days, item)
	}
	report.Window.Days = len(report.Days)

	report.Sites = buildCacheGroups("site", sites)
	report.Accounts = buildCacheGroups("account", accounts)
	report.Tokens = buildCacheGroups("token", tokens)
	report.Keys = buildCacheGroups("key", keys)
	report.Models = buildCacheModelGroups(models)

	freshness, err := s.consumptionFreshness(ctx, now)
	if err != nil {
		return report, err
	}
	report.Freshness = freshness
	return report, nil
}

func buildCacheGroups(kind string, source map[int64]*cacheGroup) []domain.CacheGroup {
	out := make([]domain.CacheGroup, 0, len(source))
	for id, entry := range source {
		item := domain.CacheGroup{
			CacheStats: entry.acc.stats(),
			Kind:       kind, Name: entry.name, Detail: entry.detail,
			// Every dimension is reached from a ledger row that carries its site,
			// so an account or key row can be filtered by site without a lookup.
			SiteID: entry.siteID,
		}
		switch kind {
		case "site":
			item.ID, item.SiteID = id, id
		case "account":
			item.ID, item.AccountID = id, id
		case "token":
			item.ID, item.TokenID = id, id
		case "key":
			item.ID, item.KeyID = id, id
		}
		out = append(out, item)
	}
	sortCacheGroups(out)
	return out
}

// Model groups are keyed by the provider model name, not by a local id.
func buildCacheModelGroups(source map[string]*cacheGroup) []domain.CacheGroup {
	out := make([]domain.CacheGroup, 0, len(source))
	for name, entry := range source {
		out = append(out, domain.CacheGroup{CacheStats: entry.acc.stats(), Kind: "model", Name: name})
	}
	sortCacheGroups(out)
	return out
}

// sortCacheGroups puts the biggest prompt-side traffic first: the page exists to
// explain cache reuse, and a scope with no cache hits but a large denominator is
// exactly the one an operator needs to see near the top. Cache read and name
// break ties deterministically.
func sortCacheGroups(items []domain.CacheGroup) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Prompt != items[j].Prompt {
			return items[i].Prompt > items[j].Prompt
		}
		if items[i].CacheRead != items[j].CacheRead {
			return items[i].CacheRead > items[j].CacheRead
		}
		return items[i].Name < items[j].Name
	})
}
