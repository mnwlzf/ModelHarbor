package httpapi

import (
	"net/http"
	"strconv"
)

// The pricing audit reads the same local ledger as the consumption report and
// accepts the same window and filters; nothing here triggers a provider request.
func (s *Server) pricing(w http.ResponseWriter, r *http.Request) {
	f, now, ok := consumptionFilter(w, r)
	if !ok {
		return
	}
	report, err := s.Store.PricingReport(r.Context(), f, now)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, report)
}

func (s *Server) pricingRecords(w http.ResponseWriter, r *http.Request) {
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
	items, err := s.Store.PricingRecords(r.Context(), f, now, page, size)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, items)
}

// pricingSeries needs a model: a day-by-day price across all models would put
// prices that have nothing to do with each other on one line.
func (s *Server) pricingSeries(w http.ResponseWriter, r *http.Request) {
	f, now, ok := consumptionFilter(w, r)
	if !ok {
		return
	}
	if f.Model == "" {
		problem(w, 400, "invalid_filter", "价格趋势需要指定模型")
		return
	}
	series, err := s.Store.PricingSeries(r.Context(), f, now)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, series)
}
