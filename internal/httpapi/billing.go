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
	s.bumpCatalog()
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
	rotation, verified, err := s.ensureCredentialIdentity(r.Context(), id, in.AccessToken)
	if err != nil {
		switch {
		case errors.Is(err, persistence.ErrManagementIdentity):
			problem(w, http.StatusConflict, "management_identity_mismatch", "新凭证属于另一个上游用户，请先删除该账号下已有的调用 Key 或改用原账号凭证")
		case errors.Is(err, persistence.ErrSessionAccountDuplicate):
			problem(w, http.StatusConflict, "duplicate_session_account", "同站点已存在绑定此上游用户的账号，不能重复接入")
		case errors.Is(err, sql.ErrNoRows):
			problem(w, 404, "account_not_found", "账号不存在")
		default:
			s.internal(w, err)
		}
		return
	}
	switch rotation {
	case rotationRenew:
		// The verified credential is the CAS baseline: a rotation that happened
		// after the upstream check must surface as a conflict, not be overwritten.
		// A pasted credential carries no expiry, so the stale one is cleared.
		err = s.Store.RenewAccountCredential(r.Context(), id, "", in.AccessToken, verified, nil)
	case rotationUnproven:
		// Not proven to be the same upstream user: only an account with nothing
		// to inherit may apply it.
		err = s.Store.UpdateAccountDetails(r.Context(), id, "", &in.AccessToken)
	case rotationLegacy:
		err = s.Store.SetAccountManagementCredential(r.Context(), id, in.AccessToken)
	default:
		// Writing back the current secret is a no-op.
	}
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "account_not_found", "账号不存在")
		return
	}
	if errors.Is(err, persistence.ErrAccountHasKeys) {
		problem(w, http.StatusConflict, "account_has_keys", "账号下已有调用 Key，不能直接更换上游身份；请用原身份凭证续期，或先删除该账号下的调用 Key")
		return
	}
	if errors.Is(err, persistence.ErrManagementChanged) {
		// The upstream verification and the write are not one transaction: another
		// writer replaced the credential in between, so nothing was written.
		problem(w, http.StatusConflict, "management_credential_changed", "管理凭证在验证期间已被更新，请重新提交")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	s.bumpCatalog()
	write(w, 200, map[string]bool{"ok": true})
}
