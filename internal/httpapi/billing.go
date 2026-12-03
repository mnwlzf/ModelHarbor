package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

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
	if in.PageSize != 200 && in.PageSize != 500 && in.PageSize != 1000 {
		problem(w, 400, "invalid_page_size", "请选择每页 200、500 或 1000 条")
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
