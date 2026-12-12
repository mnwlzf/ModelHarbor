package httpapi

import "net/http"

// cacheReport answers the cache-and-reuse page. It shares consumptionFilter so
// the window, scope filters and the 400 codes are identical to the money page:
// both read the same reconciled provider ledger, and an operator comparing the
// two tabs must not have to relearn which date is rejected.
func (s *Server) cacheReport(w http.ResponseWriter, r *http.Request) {
	f, now, ok := consumptionFilter(w, r)
	if !ok {
		return
	}
	report, err := s.Store.CacheReport(r.Context(), f, now)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, report)
}
