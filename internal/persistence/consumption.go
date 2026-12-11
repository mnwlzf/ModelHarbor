package persistence

import (
	"context"
	"fmt"
	"math/big"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
)

// ConsumptionWindowDays bounds an on-demand aggregation. The provider ledger is
// read page by page in the background; this page only queries local rows.
const ConsumptionWindowDays = 31

// ConsumptionTargetSeconds is the documented reconciliation target: one sweep
// every five minutes, plus the per-page read gate.
const ConsumptionTargetSeconds = 300

type ConsumptionFilter struct {
	Start     string
	End       string
	Model     string
	SiteID    int64
	AccountID int64
	TokenID   int64
	KeyID     int64
}

// Normalize validates an operator-supplied window against business days, which
// is the timezone used for every provider usage query and for the day key of
// every ledger row. Instants stay UTC; only the day boundary moves.
func (f ConsumptionFilter) Normalize(now time.Time) (ConsumptionFilter, time.Time, error) {
	today := bizclock.DayStart(now)
	start, err := bizclock.ParseDayKey(f.Start)
	if err != nil {
		return f, today, fmt.Errorf("invalid start day")
	}
	end, err := bizclock.ParseDayKey(f.End)
	if err != nil {
		return f, today, fmt.Errorf("invalid end day")
	}
	if start.After(end) {
		return f, today, fmt.Errorf("start day is after end day")
	}
	// A browser is not necessarily on the server's business day: a client east of
	// the configured zone (or merely a day ahead) legitimately asks for "today"
	// before the server has rolled over. Accept one day of slack and clamp the
	// window into what the ledger can answer, instead of failing the whole page.
	slack := 24 * time.Hour
	// The window is inclusive, so the oldest answerable day is today-(N-1) and the
	// range holds exactly N days. Deriving it from -N made the accepted range one
	// day wider than the check below, which then rejected a day it had just
	// clamped into the window.
	oldest := today.AddDate(0, 0, -(ConsumptionWindowDays - 1))
	if end.After(today.Add(slack)) {
		return f, today, fmt.Errorf("end day is in the future")
	}
	if start.Before(oldest.Add(-slack)) {
		return f, today, fmt.Errorf("window starts before the allowed range")
	}
	if end.After(today) {
		end = today
	}
	if start.Before(oldest) {
		start = oldest
	}
	if start.After(end) {
		// The requested day had not happened yet on the server; the clamped
		// window collapses onto the newest day the ledger can answer.
		start = end
	}
	// Defensive: after the clamps above this can no longer trigger, which is what
	// makes "allowed" and "rejected" describe the same window. Counting by date
	// rather than by 24h keeps it exact in a zone with a DST transition.
	if daysInclusive(start, end) > ConsumptionWindowDays {
		return f, today, fmt.Errorf("window exceeds %d days", ConsumptionWindowDays)
	}
	if f.SiteID < 0 || f.AccountID < 0 || f.TokenID < 0 || f.KeyID < 0 {
		return f, today, fmt.Errorf("invalid identifier filter")
	}
	if len(f.Model) > 200 {
		return f, today, fmt.Errorf("model filter is too long")
	}
	f.Start, f.End = bizclock.DayKey(start), bizclock.DayKey(end)
	return f, today, nil
}

// daysInclusive counts the calendar days from start through end.
func daysInclusive(start, end time.Time) int {
	days := 0
	for day := bizclock.DayStart(start); !day.After(end); day = day.AddDate(0, 0, 1) {
		days++
		if days > 400 {
			break
		}
	}
	return days
}

// The select deliberately keeps provider JSON as the only amount source and
// never joins a local price estimate into a provider amount. Site and account
// names fall back to the attempt snapshot: the live rows are gone once an account
// is deleted, and the ledger must still say which upstream produced the row.
const consumptionSelect = `SELECT p.day,p.model,p.account_id,p.site_id,
 COALESCE(a.token_id,0),COALESCE(r.key_id,0),
 p.status,
 COALESCE(json_extract(p.billing,'$.costSource'),''),
 COALESCE(json_extract(p.billing,'$.actualCostUsd'),json_extract(p.billing,'$.ActualCostUSD')),
 COALESCE(json_extract(p.billing,'$.listedCostUsd'),json_extract(p.billing,'$.ListedCostUSD')),
 COALESCE(json_extract(p.billing,'$.inputCostUsd'),json_extract(p.billing,'$.InputCostUSD')),
 COALESCE(json_extract(p.billing,'$.outputCostUsd'),json_extract(p.billing,'$.OutputCostUSD')),
 COALESCE(json_extract(p.billing,'$.cacheReadCostUsd'),json_extract(p.billing,'$.CacheReadCostUSD')),
 COALESCE(json_extract(p.billing,'$.cacheCreationCostUsd'),json_extract(p.billing,'$.CacheCreationCostUSD')),
 COALESCE(json_extract(p.billing,'$.rateMultiplier'),json_extract(p.billing,'$.RateMultiplier')),
 COALESCE(json_extract(p.billing,'$.costCheck'),''),
 COALESCE(json_extract(p.billing,'$.quotaUnits'),json_extract(p.billing,'$.QuotaUnits')),
 COALESCE(json_extract(p.billing,'$.input'),json_extract(p.billing,'$.Input')),
 COALESCE(json_extract(p.billing,'$.output'),json_extract(p.billing,'$.Output')),
 COALESCE(json_extract(p.billing,'$.cacheRead'),json_extract(p.billing,'$.CacheRead')),
 COALESCE(json_extract(p.billing,'$.cacheCreation'),json_extract(p.billing,'$.CacheCreation')),
 COALESCE(json_extract(p.billing,'$.matchedAt'),''),
 p.request_id,p.sequence,
 COALESCE(NULLIF(s.name,''),json_extract(a.data,'$.siteName'),''),
 COALESCE(NULLIF(ac.name,''),json_extract(a.data,'$.accountName'),''),
 COALESCE(t.name,''),
 COALESCE(json_extract(k.policy,'$.name'),''),COALESCE(json_extract(k.policy,'$.prefix'),'')
 FROM billing_pending p
 LEFT JOIN proxy_requests r ON r.id=p.request_id
 LEFT JOIN proxy_attempts a ON a.request_id=p.request_id AND a.sequence=p.sequence
 LEFT JOIN sites s ON s.id=p.site_id
 LEFT JOIN accounts ac ON ac.id=p.account_id
 LEFT JOIN account_tokens t ON t.id=a.token_id
 LEFT JOIN downstream_keys k ON k.id=r.key_id
 WHERE `

func (f ConsumptionFilter) where() (string, []any) {
	parts := []string{"p.day>=?", "p.day<=?"}
	args := []any{f.Start, f.End}
	if f.SiteID != 0 {
		parts = append(parts, "p.site_id=?")
		args = append(args, f.SiteID)
	}
	if f.AccountID != 0 {
		parts = append(parts, "p.account_id=?")
		args = append(args, f.AccountID)
	}
	if f.TokenID != 0 {
		parts = append(parts, "a.token_id=?")
		args = append(args, f.TokenID)
	}
	if f.KeyID != 0 {
		parts = append(parts, "r.key_id=?")
		args = append(args, f.KeyID)
	}
	if f.Model != "" {
		parts = append(parts, "p.model=?")
		args = append(args, f.Model)
	}
	return strings.Join(parts, " AND "), args
}

type consumptionRow struct {
	actual, listed                                          *big.Rat
	inputCost, outputCost, cacheReadCost, cacheCreationCost *big.Rat
	rate                                                    *big.Rat
	quota                                                   *int64
	input, output, cacheRead, cacheCreation                 *int64
	day, model, status, costSource                          string
	costCheck, matchedAt, requestID                         string
	siteName, accountName, tokenName                        string
	keyName, keyPrefix                                      string
	siteID, accountID, tokenID, keyID                       int64
	sequence                                                int
}

type consumptionAccumulator struct {
	actual, listed                                          *big.Rat
	inputCost, outputCost, cacheReadCost, cacheCreationCost *big.Rat
	quota                                                   int64
	matched, quotaDerived, pending, unknown                 int
	notApplicable                                           int
	input, output, cacheRead, cacheCreation                 int64
	requests                                                map[string]struct{}
}

// billable reports whether the row is a settled provider bill. Only a "matched"
// row has a provider amount that reconciliation confirmed; "not_applicable" is an
// explicit rejection and every other status is still outstanding. "Has an amount"
// must not stand in for "is settled", or a pending row with a provisional amount
// would be reported as a confirmed charge.
func (row consumptionRow) billable() bool {
	return row.status == "matched" && row.actual != nil
}

func (a *consumptionAccumulator) apply(row consumptionRow) {
	if row.status == "not_applicable" {
		a.notApplicable++
		return
	}
	if row.billable() {
		a.matched++
		a.actual = addRat(a.actual, row.actual)
		a.listed = addRat(a.listed, row.listed)
		a.inputCost = addRat(a.inputCost, row.inputCost)
		a.outputCost = addRat(a.outputCost, row.outputCost)
		a.cacheReadCost = addRat(a.cacheReadCost, row.cacheReadCost)
		a.cacheCreationCost = addRat(a.cacheCreationCost, row.cacheCreationCost)
		if row.quota != nil {
			a.quota += *row.quota
		}
		if row.costSource == "quota_derived" {
			// A quota-derived amount is an estimate the page must label, not a
			// provider-reported USD charge: it stays in the sum (it is the only
			// amount the ledger has) but is counted separately so the "上游实报"
			// figure never claims it as an exact charge.
			a.quotaDerived++
		}
		a.input += intValue(row.input)
		a.output += intValue(row.output)
		a.cacheRead += intValue(row.cacheRead)
		a.cacheCreation += intValue(row.cacheCreation)
		return
	}
	if row.status == "pending" {
		a.pending++
		return
	}
	// expired, unmatchable, detached and any future terminal state stay unknown;
	// a missing provider amount is never counted as zero.
	a.unknown++
}

func addRat(sum *big.Rat, v *big.Rat) *big.Rat {
	if v == nil {
		return sum
	}
	if sum == nil {
		return new(big.Rat).Set(v)
	}
	return sum.Add(sum, v)
}

func intValue(v *int64) int64 {
	if v == nil || *v < 0 {
		return 0
	}
	return *v
}

// ratText keeps the provider's precision; display trimming happens in the UI.
func ratText(v *big.Rat) *string {
	if v == nil {
		return nil
	}
	s := v.FloatString(18)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" || s == "-0" {
		s = "0"
	}
	return &s
}

func decimalFrom(v any) *big.Rat {
	switch x := v.(type) {
	case nil:
		return nil
	case int64:
		return validAmount(new(big.Rat).SetInt64(x))
	case float64:
		if r, ok := new(big.Rat).SetString(strconv.FormatFloat(x, 'f', -1, 64)); ok {
			return validAmount(r)
		}
	case string:
		if r, ok := new(big.Rat).SetString(strings.TrimSpace(x)); ok {
			return validAmount(r)
		}
	case []byte:
		return decimalFrom(string(x))
	}
	return nil
}

// validAmount rejects a negative provider amount. A negative cost is never a real
// bill, and summing it would silently reduce the window total, so it is reported
// as missing (unknown) exactly like an absent amount. Every numeric source goes
// through this check instead of only the string one.
func validAmount(v *big.Rat) *big.Rat {
	if v == nil || v.Sign() < 0 {
		return nil
	}
	return v
}

func countFrom(v any) *int64 {
	switch x := v.(type) {
	case nil:
		return nil
	case int64:
		if x < 0 {
			return nil
		}
		return &x
	case float64:
		n := int64(x)
		if n < 0 || float64(n) != x {
			return nil
		}
		return &n
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil && n >= 0 {
			return &n
		}
	case []byte:
		return countFrom(string(x))
	}
	return nil
}

func scanConsumptionRow(scan func(...any) error) (consumptionRow, error) {
	var row consumptionRow
	var actual, listed, inputCost, outputCost, cacheReadCost, cacheCreationCost, rate any
	var quota, input, output, cacheRead, cacheCreation any
	err := scan(&row.day, &row.model, &row.accountID, &row.siteID, &row.tokenID, &row.keyID,
		&row.status, &row.costSource, &actual, &listed,
		&inputCost, &outputCost, &cacheReadCost, &cacheCreationCost, &rate, &row.costCheck,
		&quota, &input, &output, &cacheRead, &cacheCreation,
		&row.matchedAt, &row.requestID, &row.sequence, &row.siteName, &row.accountName, &row.tokenName, &row.keyName, &row.keyPrefix)
	if err != nil {
		return row, err
	}
	row.actual, row.listed = decimalFrom(actual), decimalFrom(listed)
	row.inputCost, row.outputCost = decimalFrom(inputCost), decimalFrom(outputCost)
	row.cacheReadCost, row.cacheCreationCost = decimalFrom(cacheReadCost), decimalFrom(cacheCreationCost)
	row.rate = decimalFrom(rate)
	row.quota, row.input, row.output = countFrom(quota), countFrom(input), countFrom(output)
	row.cacheRead, row.cacheCreation = countFrom(cacheRead), countFrom(cacheCreation)
	return row, nil
}

type consumptionGroup struct {
	acc    *consumptionAccumulator
	probe  *probeSpend
	name   string
	detail string
	siteID int64
}

// groupAmounts keeps the two views apart: the business amount stays what
// downstream traffic cost, and combined adds probe spend so the table agrees
// with the window total.
func groupAmounts(acc *consumptionAccumulator, probe *probeSpend) (actual, listed, combinedActual, combinedListed *string) {
	return ratText(acc.actual), ratText(acc.listed), ratText(probe.combined(acc.actual)), ratText(probe.combinedListed(acc.listed))
}

// ConsumptionReport aggregates the reconciled provider ledger over the window.
// Every amount is summed as an exact rational, never as a float.
func (s *Store) ConsumptionReport(ctx context.Context, f ConsumptionFilter, now time.Time) (domain.ConsumptionReport, error) {
	f, today, err := f.Normalize(now)
	if err != nil {
		return domain.ConsumptionReport{}, err
	}
	report := domain.ConsumptionReport{
		Window:      domain.ConsumptionWindow{Start: f.Start, End: f.End, TimeZone: bizclock.Name()},
		Days:        []domain.ConsumptionDay{},
		Models:      []domain.ConsumptionGroup{},
		Sites:       []domain.ConsumptionGroup{},
		Accounts:    []domain.ConsumptionGroup{},
		Tokens:      []domain.ConsumptionGroup{},
		Keys:        []domain.ConsumptionGroup{},
		GeneratedAt: bizclock.Stamp(now),
	}
	where, args := f.where()
	rows, err := s.DB.QueryContext(ctx, consumptionSelect+where, args...)
	if err != nil {
		return report, err
	}
	defer rows.Close()

	totals := &consumptionAccumulator{requests: map[string]struct{}{}}
	days := map[string]*consumptionAccumulator{}
	dayRequests := map[string]map[string]struct{}{}
	sites, accounts, tokens, keys := map[int64]*consumptionGroup{}, map[int64]*consumptionGroup{}, map[int64]*consumptionGroup{}, map[int64]*consumptionGroup{}
	models := map[string]*consumptionGroup{}
	ensure := func(target map[int64]*consumptionGroup, id, siteID int64, name, detail, fallback string) *consumptionGroup {
		entry := target[id]
		if entry == nil {
			if name == "" {
				name = fallback
			}
			entry = &consumptionGroup{acc: &consumptionAccumulator{}, name: name, detail: detail, siteID: siteID}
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
			days[row.day] = &consumptionAccumulator{}
		}
		days[row.day].apply(row)
		if row.billable() {
			totals.requests[row.requestID] = struct{}{}
			if dayRequests[row.day] == nil {
				dayRequests[row.day] = map[string]struct{}{}
			}
			dayRequests[row.day][row.requestID] = struct{}{}
		}
		siteLabel := "站点 #" + strconv.FormatInt(row.siteID, 10)
		accountLabel := "账号 #" + strconv.FormatInt(row.accountID, 10)
		tokenLabel := "上游 Key #" + strconv.FormatInt(row.tokenID, 10)
		keyLabel := "分发 Key #" + strconv.FormatInt(row.keyID, 10)
		// Join the two halves only when both exist: a deleted account used to leave
		// the detail as "站点 / ", and the page's filter(Boolean) cannot drop a
		// non-empty string like that.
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
			models[row.model] = &consumptionGroup{acc: &consumptionAccumulator{}, name: row.model}
		}
		models[row.model].acc.apply(row)
	}
	if err = rows.Err(); err != nil {
		return report, err
	}

	// Probe calls cost real money at the same provider, so they join the window
	// total and every dimension; they stay out of Requests/Matched/Pending
	// because those describe downstream traffic and the bill sweep.
	probe, err := s.probeConsumption(ctx, f)
	if err != nil {
		return report, err
	}

	report.Totals = domain.ConsumptionTotals{
		ActualUSD: ratText(totals.actual), ListedUSD: ratText(totals.listed),
		CombinedActualUSD: ratText(probe.totals.combined(totals.actual)), CombinedListedUSD: ratText(probe.totals.combinedListed(totals.listed)),
		Probe:        probe.totals.view(),
		InputCostUSD: ratText(totals.inputCost), OutputCostUSD: ratText(totals.outputCost),
		CacheReadCostUSD: ratText(totals.cacheReadCost), CacheCreationCostUSD: ratText(totals.cacheCreationCost),
		Requests: len(totals.requests), Matched: totals.matched, QuotaDerived: totals.quotaDerived,
		Pending: totals.pending, Unknown: totals.unknown, NotApplicable: totals.notApplicable,
		Input: totals.input, Output: totals.output, CacheRead: totals.cacheRead, CacheCreation: totals.cacheCreation,
	}
	if totals.quota != 0 {
		quota := totals.quota
		report.Totals.QuotaUnits = &quota
	}

	// One row per day so the trend can show a gap instead of a zero. The walk is
	// over business days, the same keys the ledger rows carry.
	start, _ := bizclock.ParseDayKey(f.Start)
	end, _ := bizclock.ParseDayKey(f.End)
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		key := bizclock.DayKey(day)
		item := domain.ConsumptionDay{Day: key}
		dayProbe := probe.days[key]
		item.Probe = dayProbe.view()
		if acc := days[key]; acc != nil {
			item.ActualUSD, item.ListedUSD = ratText(acc.actual), ratText(acc.listed)
			item.InputCostUSD, item.OutputCostUSD = ratText(acc.inputCost), ratText(acc.outputCost)
			item.CacheReadCostUSD, item.CacheCreationCostUSD = ratText(acc.cacheReadCost), ratText(acc.cacheCreationCost)
			item.Requests, item.Matched, item.QuotaDerived = len(dayRequests[key]), acc.matched, acc.quotaDerived
			item.Pending, item.Unknown, item.NotApplicable = acc.pending, acc.unknown, acc.notApplicable
			item.Input, item.Output, item.CacheRead, item.CacheCreation = acc.input, acc.output, acc.cacheRead, acc.cacheCreation
		}
		var businessActual, businessListed *big.Rat
		if acc := days[key]; acc != nil {
			businessActual, businessListed = acc.actual, acc.listed
		}
		item.CombinedActualUSD = ratText(dayProbe.combined(businessActual))
		item.CombinedListedUSD = ratText(dayProbe.combinedListed(businessListed))
		switch {
		case key == bizclock.DayKey(today):
			item.State = "today"
		case item.Pending > 0 || item.Unknown > 0:
			item.State = "partial"
		case item.Matched == 0 && item.NotApplicable == 0 && item.Probe.Calls == 0:
			// A day with only probe spend is not empty: the provider did bill it.
			item.State = "empty"
		default:
			item.State = "settled"
		}
		report.Days = append(report.Days, item)
	}
	report.Window.Days = len(report.Days)

	attachProbeToGroups(sites, probe.sites)
	attachProbeToGroups(accounts, probe.accounts)
	attachProbeToGroups(tokens, probe.tokens)
	// A key never owns a probe call, so the key dimension stays business-only.
	attachProbeToModels(models, probe.models)

	report.Sites = buildConsumptionGroups("site", sites)
	report.Accounts = buildConsumptionGroups("account", accounts)
	report.Tokens = buildConsumptionGroups("token", tokens)
	report.Keys = buildConsumptionGroups("key", keys)
	report.Models = buildModelGroups(models)

	freshness, err := s.consumptionFreshness(ctx, now)
	if err != nil {
		return report, err
	}
	report.Freshness = freshness
	return report, nil
}

func buildConsumptionGroups(kind string, source map[int64]*consumptionGroup) []domain.ConsumptionGroup {
	out := make([]domain.ConsumptionGroup, 0, len(source))
	for id, entry := range source {
		acc := entry.acc
		actual, listed, combinedActual, combinedListed := groupAmounts(acc, entry.probe)
		item := domain.ConsumptionGroup{Kind: kind, Name: entry.name, Detail: entry.detail,
			ActualUSD: actual, ListedUSD: listed, CombinedActualUSD: combinedActual, CombinedListedUSD: combinedListed,
			Probe:        entry.probe.view(),
			InputCostUSD: ratText(acc.inputCost), OutputCostUSD: ratText(acc.outputCost),
			CacheReadCostUSD: ratText(acc.cacheReadCost), CacheCreationCostUSD: ratText(acc.cacheCreationCost),
			Matched: acc.matched, QuotaDerived: acc.quotaDerived, Pending: acc.pending,
			Unknown: acc.unknown, NotApplicable: acc.notApplicable,
			Input: acc.input, Output: acc.output, CacheRead: acc.cacheRead, CacheCreation: acc.cacheCreation}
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
		// Every dimension is reached from a ledger row that carries its site, so an
		// account or key row can be filtered by site without another lookup.
		item.SiteID = entry.siteID
		out = append(out, item)
	}
	sortGroups(out)
	return out
}

// Model groups are keyed by the provider model name, not by a local id.
func buildModelGroups(source map[string]*consumptionGroup) []domain.ConsumptionGroup {
	out := make([]domain.ConsumptionGroup, 0, len(source))
	for name, entry := range source {
		acc := entry.acc
		actual, listed, combinedActual, combinedListed := groupAmounts(acc, entry.probe)
		out = append(out, domain.ConsumptionGroup{Kind: "model", Name: name,
			ActualUSD: actual, ListedUSD: listed, CombinedActualUSD: combinedActual, CombinedListedUSD: combinedListed,
			Probe:        entry.probe.view(),
			InputCostUSD: ratText(acc.inputCost), OutputCostUSD: ratText(acc.outputCost),
			CacheReadCostUSD: ratText(acc.cacheReadCost), CacheCreationCostUSD: ratText(acc.cacheCreationCost),
			Matched: acc.matched, QuotaDerived: acc.quotaDerived, Pending: acc.pending,
			Unknown: acc.unknown, NotApplicable: acc.notApplicable,
			Input: acc.input, Output: acc.output, CacheRead: acc.cacheRead, CacheCreation: acc.cacheCreation})
	}
	sortGroups(out)
	return out
}

// sortGroups orders by what the page shows. Combined includes probe spend, so a
// site whose bill is mostly probes still sorts by its real cost instead of
// sinking to the bottom behind a nil business amount.
func sortGroups(items []domain.ConsumptionGroup) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i].CombinedActualUSD, items[j].CombinedActualUSD
		if a == nil {
			a = items[i].ActualUSD
		}
		if b == nil {
			b = items[j].ActualUSD
		}
		if a != nil || b != nil {
			ra, rb := new(big.Rat), new(big.Rat)
			if a != nil {
				ra, _ = new(big.Rat).SetString(*a)
			}
			if b != nil {
				rb, _ = new(big.Rat).SetString(*b)
			}
			if c := ra.Cmp(rb); c != 0 {
				return c > 0
			}
		}
		if items[i].Matched != items[j].Matched {
			return items[i].Matched > items[j].Matched
		}
		return items[i].Name < items[j].Name
	})
}

func (s *Store) consumptionFreshness(ctx context.Context, now time.Time) (domain.ConsumptionFreshness, error) {
	v := domain.ConsumptionFreshness{TargetSeconds: ConsumptionTargetSeconds}
	var matched, collection, oldest, next int64
	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(matched_at),0) FROM billing_pending WHERE status='matched'`).Scan(&matched); err != nil {
		return v, err
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(last_at),0) FROM billing_tasks`).Scan(&collection); err != nil {
		return v, err
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MIN(queued_at),0) FROM billing_pending WHERE status='pending'`).Scan(&v.Pending, &oldest); err != nil {
		return v, err
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(MIN(t.next_at),0) FROM billing_tasks t WHERE t.next_at>?
 AND (t.active_until>? OR t.head_id>0 OR EXISTS(SELECT 1 FROM billing_pending p WHERE p.account_id=t.account_id AND p.model=t.model AND p.day=t.day AND p.status='pending'))`, now.Unix(), now.Unix()).Scan(&next); err != nil {
		return v, err
	}
	paused, err := s.pausedAccountCount(ctx)
	if err != nil {
		return v, err
	}
	v.PausedAccounts = paused
	stamp := func(n int64) string {
		if n <= 0 {
			return ""
		}
		return bizclock.Stamp(time.Unix(n, 0))
	}
	v.LastMatchedAt, v.LastCollectionAt = stamp(matched), stamp(collection)
	v.OldestPendingAt, v.NextAttemptAt = stamp(oldest), stamp(next)
	return v, nil
}

// pausedAccountCount reports how many accounts are currently stopped by billing
// pauses: an account-scoped gate covers its own account, while an origin-scoped
// gate (provider defenses/WAF stop every account on the origin) covers every
// account whose site resolves to that origin. Only accounts that take part in
// ledger collection (Sub2API sites) are counted; paused gates for deleted
// accounts or deleted sites are stale scopes, not active pauses.
func (s *Store) pausedAccountCount(ctx context.Context) (int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT a.id,s.base_url FROM accounts a JOIN sites s ON s.id=a.site_id WHERE s.platform='sub2api'`)
	if err != nil {
		return 0, err
	}
	accounts := map[int64]struct{}{}
	byOrigin := map[string][]int64{}
	for rows.Next() {
		var id int64
		var base string
		if err = rows.Scan(&id, &base); err != nil {
			rows.Close()
			return 0, err
		}
		accounts[id] = struct{}{}
		u, err := url.Parse(base)
		if err != nil || u.Host == "" {
			continue
		}
		origin := u.Scheme + "://" + u.Host
		byOrigin[origin] = append(byOrigin[origin], id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	gates, err := s.DB.QueryContext(ctx, `SELECT scope FROM billing_gates WHERE paused<>0`)
	if err != nil {
		return 0, err
	}
	defer gates.Close()
	paused := map[int64]struct{}{}
	for gates.Next() {
		var scope string
		if err = gates.Scan(&scope); err != nil {
			return 0, err
		}
		if id, ok := strings.CutPrefix(scope, "account:"); ok {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil {
				if _, live := accounts[n]; live {
					paused[n] = struct{}{}
				}
			}
			continue
		}
		if origin, ok := strings.CutPrefix(scope, "origin:"); ok {
			for _, id := range byOrigin[origin] {
				paused[id] = struct{}{}
			}
		}
	}
	if err = gates.Err(); err != nil {
		return 0, err
	}
	return len(paused), nil
}

// ConsumptionRecords returns individual reconciled rows for the drill-down.
func (s *Store) ConsumptionRecords(ctx context.Context, f ConsumptionFilter, now time.Time, page, size int) (domain.ConsumptionRecordPage, error) {
	out := domain.ConsumptionRecordPage{Items: []domain.ConsumptionRecord{}, Page: page, PageSize: size}
	if page < 1 || page > 1000000 || size < 1 || size > 100 {
		return out, fmt.Errorf("invalid pagination")
	}
	f, _, err := f.Normalize(now)
	if err != nil {
		return out, err
	}
	where, args := f.where()
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_pending p
 LEFT JOIN proxy_requests r ON r.id=p.request_id
 LEFT JOIN proxy_attempts a ON a.request_id=p.request_id AND a.sequence=p.sequence
 WHERE `+where, args...).Scan(&out.Total); err != nil {
		return out, err
	}
	rows, err := s.DB.QueryContext(ctx, consumptionSelect+where+` ORDER BY p.day DESC,p.matched_at DESC,p.queued_at DESC,p.request_id DESC,p.sequence DESC LIMIT ? OFFSET ?`,
		append(args, size, (page-1)*size)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		row, err := scanConsumptionRow(rows.Scan)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, domain.ConsumptionRecord{
			RequestID: row.requestID, Day: row.day, MatchedAt: row.matchedAt, Model: row.model,
			SiteName: row.siteName, AccountName: row.accountName, TokenName: row.tokenName, KeyName: row.keyName,
			Status: row.status, CostSource: row.costSource, CostCheck: row.costCheck,
			ActualUSD: ratText(row.actual), ListedUSD: ratText(row.listed),
			InputCostUSD: ratText(row.inputCost), OutputCostUSD: ratText(row.outputCost),
			CacheReadCostUSD: ratText(row.cacheReadCost), CacheCreationCostUSD: ratText(row.cacheCreationCost),
			RateMultiplier: ratText(row.rate), QuotaUnits: row.quota,
			Input: row.input, Output: row.output, CacheRead: row.cacheRead, CacheCreation: row.cacheCreation,
			SiteID: row.siteID, AccountID: row.accountID, TokenID: row.tokenID, KeyID: row.keyID, Sequence: row.sequence,
		})
	}
	return out, rows.Err()
}

// migrateConsumption adds the matched timestamp used for freshness reporting and
// an index for day-range aggregation. Existing matched rows are backfilled from
// their stored bill so no provider call is needed.
func (s *Store) migrateConsumption() error {
	if err := s.requireColumns("billing_pending", map[string]string{"matched_at": "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`CREATE INDEX IF NOT EXISTS billing_pending_day_idx ON billing_pending(day,status)`); err != nil {
		return err
	}
	// The page aggregates the whole window every 30 seconds and then joins the
	// drill-down by site/account/token. Leading those lookups with the day range
	// keeps the scan on the smallest slice the filter allows.
	if _, err = tx.Exec(`CREATE INDEX IF NOT EXISTS billing_pending_site_day_idx ON billing_pending(site_id,day)`); err != nil {
		return err
	}
	if _, err = tx.Exec(`CREATE INDEX IF NOT EXISTS billing_pending_account_day_idx ON billing_pending(account_id,day)`); err != nil {
		return err
	}
	// The freshness probe and the matched_at backfill below filter by status only,
	// which neither the day- nor the scope-leading index can serve; without a
	// status prefix they scan the whole queue table on every page load.
	if _, err = tx.Exec(`CREATE INDEX IF NOT EXISTS billing_pending_matched_idx ON billing_pending(status,matched_at)`); err != nil {
		return err
	}
	var applied int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name='consumption_matched_at_v1'`).Scan(&applied); err != nil {
		return err
	}
	if applied == 0 {
		rows, err := tx.Query(`SELECT rowid,COALESCE(json_extract(billing,'$.matchedAt'),'') FROM billing_pending WHERE status='matched' AND matched_at=0`)
		if err != nil {
			return err
		}
		type item struct {
			rowid int64
			at    string
		}
		items := []item{}
		for rows.Next() {
			var v item
			if err = rows.Scan(&v.rowid, &v.at); err != nil {
				rows.Close()
				return err
			}
			items = append(items, v)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, v := range items {
			at, err := time.Parse(time.RFC3339Nano, v.at)
			if err != nil {
				continue
			}
			if _, err = tx.Exec(`UPDATE billing_pending SET matched_at=? WHERE rowid=?`, at.Unix(), v.rowid); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(`INSERT INTO schema_migrations(name) VALUES('consumption_matched_at_v1')`); err != nil {
			return err
		}
	}
	return tx.Commit()
}
