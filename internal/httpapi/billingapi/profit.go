package billingapi

import (
	"context"
	"math/big"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/profit"
)

func (h *handlers) handleProfitSettings(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	view, _, err := h.store.ProfitSettings(r.Context())
	if err != nil {
		h.writeFailure(w, r, "management.profit_settings_failed", err)
		return
	}
	h.writeJSON(w, view)
}

func (h *handlers) handlePutProfitSettings(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	var in struct {
		DSN *string `json:"dsn"`
		domain.ProfitRules
	}
	if err := httpx.Decode(w, r, &in, 128<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidFilter, "盈亏设置格式无效")
		return
	}
	rules, ok := normalizeProfitRules(in.ProfitRules)
	if in.DSN != nil {
		*in.DSN = strings.TrimSpace(*in.DSN)
	}
	if !ok || (in.DSN != nil && *in.DSN != "" && !profit.ValidateDSN(*in.DSN)) {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidFilter, "下游连接或分组/用户 ID 无效")
		return
	}
	view, err := h.store.PutProfitSettings(r.Context(), rules, in.DSN)
	if err != nil {
		h.writeFailure(w, r, "management.profit_settings_write_failed", err)
		return
	}
	h.writeJSON(w, view)
}

func normalizeProfitRules(in domain.ProfitRules) (domain.ProfitRules, bool) {
	const limit = 1000
	if len(in.GroupIDs) > limit || len(in.ExcludedGroupIDs) > limit || len(in.ExcludedUsers) > limit {
		return domain.ProfitRules{}, false
	}
	id := func(raw string) string {
		n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || n <= 0 {
			return ""
		}
		return strconv.FormatInt(n, 10)
	}
	ids := func(values []string) ([]string, bool) {
		out := make([]string, 0, len(values))
		seen := make(map[string]bool)
		for _, raw := range values {
			v := id(raw)
			if v == "" {
				return nil, false
			}
			if !seen[v] {
				out = append(out, v)
				seen[v] = true
			}
		}
		return out, true
	}
	groups, ok := ids(in.GroupIDs)
	if !ok {
		return domain.ProfitRules{}, false
	}
	excluded, ok := ids(in.ExcludedGroupIDs)
	if !ok {
		return domain.ProfitRules{}, false
	}
	out := domain.ProfitRules{GroupIDs: groups, ExcludedGroupIDs: excluded, ExcludedUsers: []domain.ProfitGroupUser{}}
	seen := make(map[domain.ProfitGroupUser]bool)
	for _, row := range in.ExcludedUsers {
		key := domain.ProfitGroupUser{GroupID: id(row.GroupID), UserID: id(row.UserID)}
		if key.GroupID == "" || key.UserID == "" {
			return domain.ProfitRules{}, false
		}
		if !seen[key] {
			out.ExcludedUsers = append(out.ExcludedUsers, key)
			seen[key] = true
		}
	}
	return out, true
}

func (h *handlers) handleProfit(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	loc := h.clock.Location
	f, err := (persistence.ReportFilter{Start: r.URL.Query().Get("start"), End: r.URL.Query().Get("end")}).Normalize(h.clock.Now(), loc)
	if err != nil {
		h.writeReportError(w, r, "management.profit_failed", err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	settings, cipher, err := h.store.ProfitSettings(ctx)
	if err != nil {
		h.writeFailure(w, r, "management.profit_failed", err)
		return
	}
	costs, err := h.store.ProfitCosts(ctx, f, loc)
	if err != nil {
		h.writeFailure(w, r, "management.profit_costs_failed", err)
		return
	}
	start, _ := time.ParseInLocation(time.DateOnly, f.Start, loc)
	end, _ := time.ParseInLocation(time.DateOnly, f.End, loc)
	end = end.AddDate(0, 0, 1)
	var rows []profit.RevenueRow
	status := "unconfigured"
	if settings.Configured && len(settings.GroupIDs) == 0 {
		status = "scope_required"
	} else if settings.Configured {
		status = "unavailable"
		if dsn, err := h.store.OpenProfitDSN(cipher); err == nil {
			if result, err := profit.LoadRevenue(ctx, dsn, start, end, loc); err == nil {
				rows, status = result, "ok"
			}
		}
	}
	report := buildProfitReport(settings.ProfitRules, status, start, end, costs, rows)
	h.writeJSON(w, report)
}

var profitMoney = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?$`)

type profitSum struct {
	sum     big.Rat
	scale   int
	unknown bool
}

func (s *profitSum) add(text *string) {
	if text == nil || len(*text) > 256 || !profitMoney.MatchString(*text) {
		s.unknown = true
		return
	}
	v, ok := new(big.Rat).SetString(*text)
	if !ok {
		s.unknown = true
		return
	}
	s.sum.Add(&s.sum, v)
	if _, frac, ok := strings.Cut(*text, "."); ok {
		s.scale = max(s.scale, len(frac))
	}
}

func profitText(value *big.Rat, scale int) *string {
	text := value.FloatString(scale)
	if scale > 0 {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	return &text
}

func (s *profitSum) text() *string {
	if s.unknown {
		return nil
	}
	return profitText(&s.sum, s.scale)
}

func profitAmounts(revenue, cost *profitSum) domain.ProfitAmounts {
	view := domain.ProfitAmounts{RevenueUSD: revenue.text(), CostUSD: cost.text()}
	if !revenue.unknown && !cost.unknown {
		view.ProfitUSD = profitText(new(big.Rat).Sub(&revenue.sum, &cost.sum), max(revenue.scale, cost.scale))
	}
	return view
}

// FR-BILL-036: 整组排除优先；两类排除金额不重复计入，不会改变成本。
func buildProfitReport(rules domain.ProfitRules, status string, start, end time.Time, costs map[string]*string, rows []profit.RevenueRow) domain.ProfitReport {
	report := domain.ProfitReport{Status: status, Days: []domain.ProfitDay{}, Groups: []domain.ProfitGroup{}}
	report.Window = domain.ConsumptionWindow{Start: start.Format(time.DateOnly), End: end.AddDate(0, 0, -1).Format(time.DateOnly), TimeZone: start.Location().String()}
	byDay := map[string]*profitSum{}
	for day := start; day.Before(end); day = day.AddDate(0, 0, 1) {
		key := day.Format(time.DateOnly)
		report.Days = append(report.Days, domain.ProfitDay{Day: key})
		byDay[key] = &profitSum{unknown: status != "ok"}
	}
	report.Window.Days = len(report.Days)
	totalRevenue := profitSum{unknown: status != "ok"}
	var totalCost, excludedGroup, excludedUser profitSum
	if status == "ok" {
		type group struct {
			view domain.ProfitGroup
			sum  profitSum
		}
		groups := map[string]*group{}
		whole := map[string]bool{}
		pairs := map[domain.ProfitGroupUser]bool{}
		for _, id := range rules.ExcludedGroupIDs {
			whole[id] = true
		}
		for _, pair := range rules.ExcludedUsers {
			pairs[pair] = true
		}
		ids := append([]string{}, rules.GroupIDs...)
		sort.Slice(ids, func(i, j int) bool {
			if len(ids[i]) != len(ids[j]) {
				return len(ids[i]) < len(ids[j])
			}
			return ids[i] < ids[j]
		})
		for _, id := range ids {
			groups[id] = &group{view: domain.ProfitGroup{GroupID: id, Excluded: whole[id]}}
		}
		for _, row := range rows {
			entry, day := groups[row.GroupID], byDay[row.Day]
			if entry == nil || day == nil {
				continue
			}
			if row.GroupName != "" {
				entry.view.GroupName = row.GroupName
			}
			switch {
			case whole[row.GroupID]:
				excludedGroup.add(row.Amount)
			case pairs[domain.ProfitGroupUser{GroupID: row.GroupID, UserID: row.UserID}]:
				excludedUser.add(row.Amount)
			default:
				entry.sum.add(row.Amount)
				day.add(row.Amount)
				totalRevenue.add(row.Amount)
			}
		}
		for _, id := range ids {
			entry := groups[id]
			entry.view.RevenueUSD = entry.sum.text()
			report.Groups = append(report.Groups, entry.view)
		}
		report.ExcludedByGroupUSD, report.ExcludedByUserUSD = excludedGroup.text(), excludedUser.text()
	}
	for i := range report.Days {
		day := &report.Days[i]
		var cost profitSum
		cost.add(costs[day.Day])
		totalCost.add(costs[day.Day])
		day.ProfitAmounts = profitAmounts(byDay[day.Day], &cost)
	}
	report.ProfitAmounts = profitAmounts(&totalRevenue, &totalCost)
	return report
}
