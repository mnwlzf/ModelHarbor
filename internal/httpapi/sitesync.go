package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/persistence"
)

// errBillingUnsupported marks a platform without an automated billing ledger.
var errBillingUnsupported = errors.New("billing inspection unsupported for this platform")

type syncOutcome struct {
	AccountID int64  `json:"accountId"`
	Name      string `json:"name"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
	Billing   int    `json:"billingConfirmed"`
}

// syncAccounts performs the manual "sync now" action for a list of accounts: it
// refreshes the management snapshot (identity, balance, groups, keys) and then
// re-confirms billing for every key that lacks valid evidence. Without this the
// operator had to open each account and each key one by one.
func (s *Server) syncAccounts(ctx context.Context, accounts []accountRef, confirmBilling bool) []syncOutcome {
	out := make([]syncOutcome, 0, len(accounts))
	for _, account := range accounts {
		if ctx.Err() != nil {
			out = append(out, syncOutcome{AccountID: account.ID, Name: account.Name, Error: "cancelled"})
			continue
		}
		item := syncOutcome{AccountID: account.ID, Name: account.Name}
		if err := s.SyncManagement(ctx, account.ID); err != nil {
			item.Error = syncErrorLabel(err)
			out = append(out, item)
			continue
		}
		item.OK = true
		if confirmBilling {
			item.Billing = s.confirmAccountBilling(ctx, account.ID)
		}
		out = append(out, item)
	}
	return out
}

type accountRef struct {
	ID   int64
	Name string
}

// confirmAccountBilling re-confirms every key of the account whose billing evidence
// is missing or expired. Failures are counted, not fatal: the sync itself already
// succeeded.
func (s *Server) confirmAccountBilling(ctx context.Context, accountID int64) int {
	tokens, err := s.Store.AccountTokens(ctx, accountID)
	if err != nil {
		return 0
	}
	confirmed := 0
	now := time.Now()
	for _, token := range tokens {
		if ctx.Err() != nil {
			break
		}
		settings, settingsErr := s.Store.TokenGatewaySettings(ctx, token.ID)
		if settingsErr == nil {
			until, parseErr := time.Parse(time.RFC3339, settings.ValidUntil)
			if parseErr == nil && now.Before(until) && settings.BillingMode == "balance" {
				continue // already valid
			}
		}
		if _, inspectErr := s.inspectTokenBilling(ctx, token.ID, token.UpstreamID); inspectErr == nil {
			confirmed++
		} else if s.Logger != nil {
			s.Logger.With("request_id", diagnostics.RequestID(ctx)).Warn("admin.billing_confirm_failed", "account_id", accountID, "token_id", token.ID, "error_class", diagnostics.ErrorClass(inspectErr))
		}
	}
	return confirmed
}

// syncSite handles POST /sites/{id}/sync: one click refreshes every account of the
// site. ?billing=false skips the billing confirmation.
func (s *Server) syncSite(w http.ResponseWriter, r *http.Request) {
	siteID, ok := parseID(w, r)
	if !ok {
		return
	}
	accounts, err := s.Store.Accounts(r.Context(), siteID)
	if err != nil {
		s.internal(w, err)
		return
	}
	refs := make([]accountRef, 0, len(accounts))
	for _, account := range accounts {
		refs = append(refs, accountRef{ID: account.ID, Name: account.Name})
	}
	s.writeSyncOutcome(w, r, refs)
}

// syncAll handles POST /sync: the same action across every account on every site.
func (s *Server) syncAll(w http.ResponseWriter, r *http.Request) {
	sites, err := s.Store.Sites(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	refs := []accountRef{}
	for _, site := range sites {
		accounts, listErr := s.Store.Accounts(r.Context(), site.ID)
		if listErr != nil {
			s.internal(w, listErr)
			return
		}
		for _, account := range accounts {
			refs = append(refs, accountRef{ID: account.ID, Name: site.Name + " / " + account.Name})
		}
	}
	s.writeSyncOutcome(w, r, refs)
}

func (s *Server) writeSyncOutcome(w http.ResponseWriter, r *http.Request, refs []accountRef) {
	confirmBilling := r.URL.Query().Get("billing") != "false"
	// Leave room for the billing calls of every key; each individual sync already
	// bounds itself, the outer deadline only stops a runaway batch.
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(60+len(refs)*30)*time.Second)
	defer cancel()
	results := s.syncAccounts(ctx, refs, confirmBilling)
	succeeded, failed := 0, 0
	for _, item := range results {
		if item.OK {
			succeeded++
		} else {
			failed++
		}
	}
	write(w, 200, map[string]any{"accounts": len(refs), "synced": succeeded, "failed": failed, "results": results})
}

// syncErrorLabel maps an internal sync error to a short operator-facing label; the
// detailed mapping stays in managementError for the single-account endpoint.
func syncErrorLabel(err error) string {
	switch {
	case errors.Is(err, errSyncBusy):
		return "sync_busy"
	case errors.Is(err, errSyncDisabled):
		return "sync_disabled"
	case errors.Is(err, errSyncUnsupported):
		return "sync_unsupported"
	case errors.Is(err, persistence.ErrManagementIdentity):
		return "management_identity_changed"
	}
	return "sync_failed"
}
