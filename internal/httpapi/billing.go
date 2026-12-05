package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"modelharbor/internal/persistence"
)

func (s *Server) billingScopes(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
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
	v, err := s.Store.BillingScopes(r.Context(), id, page, size)
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "account_not_found", "账号不存在")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, v)
}

func (s *Server) billingStatus(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.BillingSyncAccounts(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, items)
}
func (s *Server) resumeBilling(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if err := s.Store.ResumeBillingAccount(r.Context(), id); err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, map[string]bool{"queued": true})
}
func (s *Server) billingOptions(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		PageSize int `json:"pageSize"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.PageSize != 20 && in.PageSize != 50 && in.PageSize != 100 {
		problem(w, 400, "invalid_page_size", "请选择每页 20、50 或 100 条")
		return
	}
	if err := s.Store.SetBillingPageSize(r.Context(), id, in.PageSize); err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, map[string]bool{"ok": true})
}
func (s *Server) managementCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		AccessToken string `json:"accessToken"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.AccessToken = strings.TrimSpace(in.AccessToken)
	if len(in.AccessToken) < 1 || len(in.AccessToken) > 8192 || strings.ContainsAny(in.AccessToken, "\r\n") {
		problem(w, 400, "invalid_credential", "请填写有效的账号管理凭证")
		return
	}
	if err := s.ensureCredentialIdentity(r.Context(), id, in.AccessToken); err != nil {
		if errors.Is(err, persistence.ErrManagementIdentity) {
			problem(w, http.StatusConflict, "management_identity_mismatch", "新凭证属于另一个上游用户，请先删除该账号下已有的调用 Key 或改用原账号凭证")
			return
		}
		s.managementError(w, err)
		return
	}
	err := s.Store.SetAccountManagementCredential(r.Context(), id, in.AccessToken)
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "account_not_found", "账号不存在")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, map[string]bool{"ok": true})
}
