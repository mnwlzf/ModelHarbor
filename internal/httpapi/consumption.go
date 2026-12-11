package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/persistence"
)

// consumptionFilter reads the operator's window from the query string. The
// provider ledger is queried per business-zone day (bizclock), so the day an
// operator sees on the page is the day the report is bucketed by. Nothing here
// triggers a provider request.
func consumptionFilter(w http.ResponseWriter, r *http.Request) (persistence.ConsumptionFilter, time.Time, bool) {
	now := time.Now()
	q := r.URL.Query()
	f := persistence.ConsumptionFilter{Start: q.Get("start"), End: q.Get("end"), Model: strings.TrimSpace(q.Get("model"))}
	if f.Start == "" {
		f.Start = bizclock.DayKey(now)
	}
	if f.End == "" {
		f.End = f.Start
	}
	normalized, _, err := f.Normalize(now)
	if err != nil {
		problem(w, 400, "invalid_range", "日期范围无效：请选择最近 31 天内且不晚于今天（"+bizclock.Name()+"）的日期")
		return f, now, false
	}
	f = normalized
	for _, item := range []struct {
		name   string
		target *int64
	}{{"siteId", &f.SiteID}, {"accountId", &f.AccountID}, {"tokenId", &f.TokenID}, {"keyId", &f.KeyID}} {
		raw := q.Get(item.name)
		if raw == "" {
			continue
		}
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			problem(w, 400, "invalid_filter", "筛选条件无效：记录编号必须是正整数")
			return f, now, false
		}
		*item.target = id
	}
	return f, now, true
}

func (s *Server) consumption(w http.ResponseWriter, r *http.Request) {
	f, now, ok := consumptionFilter(w, r)
	if !ok {
		return
	}
	report, err := s.Store.ConsumptionReport(r.Context(), f, now)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, report)
}

func (s *Server) consumptionRecords(w http.ResponseWriter, r *http.Request) {
	f, now, ok := consumptionFilter(w, r)
	if !ok {
		return
	}
	page, size := 1, 20
	for _, p := range []struct {
		name   string
		target *int
		max    int
	}{{"page", &page, 1000000}, {"pageSize", &size, 100}} {
		if raw := r.URL.Query().Get(p.name); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > p.max {
				problem(w, 400, "invalid_pagination", "分页参数无效")
				return
			}
			*p.target = n
		}
	}
	items, err := s.Store.ConsumptionRecords(r.Context(), f, now, page, size)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, items)
}
