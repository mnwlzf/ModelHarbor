package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// errBillingUnsupported marks a platform without an automated billing ledger.
var errBillingUnsupported = errors.New("billing inspection unsupported for this platform")

type syncOutcome struct {
	AccountID int64  `json:"accountId"`
	Name      string `json:"name"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
	// BillingConfirmed counts the keys this run proved are token-billed (balance
	// mode, a real effective rate, a live window). It is not implied by ok: a sync
	// can succeed while confirming nothing.
	BillingConfirmed int `json:"billingConfirmed"`
	// BillingFailed counts the keys this run could not confirm as token-billed:
	// subscription groups (no per-token price), unknown modes, inspections that
	// produced no usable evidence, and keys without an upstream id that cannot be
	// verified at all. It is additive: clients that only read billingConfirmed keep
	// working, and once the run reached confirmation billingConfirmed + billingFailed
	// is the number of keys examined (a failed sync, or ?billing=false, reports 0/0
	// with ok=false). Both fields are always present (no omitempty), so a client can
	// tell "0" from "not reported" and must show billingFailed, not only
	// billingConfirmed.
	BillingFailed int `json:"billingFailed"`
}

// syncConfirmGates serializes the "sync then confirm billing" pair of one account.
//
// persistence.Store.LockAccount cannot be reused for the pair: managementauth.Do
// already takes it for the whole upstream sync and for the inspection call, so
// holding it around the pair would deadlock the same goroutine. A dedicated gate
// gives the pair the exclusivity the sync itself already has, without nesting that
// lock. It is keyed by store so independent servers (tests, several databases)
// never wait on each other.
//
// Lock order: this gate is always taken before s.syncing. syncAccounts takes the
// gate and then calls SyncManagement, which LoadOrStores s.syncing; the cascade
// deletes (deleteAccount, deleteSite) take the same two layers in the same order.
// Taking s.syncing first and then waiting for this gate would deadlock against a
// syncAccounts that already owns the gate and is about to take s.syncing.
//
// A cascade delete must hold this gate, not only s.syncing: otherwise it could
// slip into the window between the sync and its confirmation, and the confirmation
// would write billing evidence for an account (and keys) that no longer exist.
//
// The paths that do not take this gate are still guarded by s.syncing: a single or
// background SyncManagement only LoadOrStores the account there. It cannot take
// this gate as well, because syncAccounts already holds it when it calls
// SyncManagement (a nested take would wait for itself). A single or background
// sync can therefore still commit between this pair's sync and its confirmation;
// that narrower window is closed by the credential+snapshot guard inside
// ApplyBillingInspection, which refuses to store evidence derived from the older
// snapshot instead of overwriting the newer one.
var syncConfirmGates = struct {
	mu    sync.Mutex
	gates map[syncConfirmGateKey]*syncConfirmGate
}{gates: map[syncConfirmGateKey]*syncConfirmGate{}}

type syncConfirmGateKey struct {
	store   *persistence.Store
	account int64
}

// syncConfirmGate is a one-slot semaphore plus the number of goroutines that hold
// or wait for it. The count is what makes deleting the map entry safe: an entry is
// only removed when nobody can still reach it.
type syncConfirmGate struct {
	slot chan struct{}
	refs int
}

// acquireSyncConfirm registers one reference to the gate of (store, accountID) and
// returns that gate together with the refcounted release of the reference. The
// caller must call the release exactly once, whether or not it gets the slot: the
// map entry may only be deleted when no holder or waiter can still reach it.
func acquireSyncConfirm(store *persistence.Store, accountID int64) (*syncConfirmGate, func()) {
	key := syncConfirmGateKey{store: store, account: accountID}
	syncConfirmGates.mu.Lock()
	gate := syncConfirmGates.gates[key]
	if gate == nil {
		gate = &syncConfirmGate{slot: make(chan struct{}, 1)}
		syncConfirmGates.gates[key] = gate
	}
	gate.refs++
	syncConfirmGates.mu.Unlock()
	return gate, func() {
		syncConfirmGates.mu.Lock()
		gate.refs--
		// Deleting the entry once nobody holds or waits for it is what keeps the
		// process-wide map from growing one entry per account (and from keeping
		// every closed test store alive) forever.
		if gate.refs == 0 && syncConfirmGates.gates[key] == gate {
			delete(syncConfirmGates.gates, key)
		}
		syncConfirmGates.mu.Unlock()
	}
}

// lockSyncConfirm waits for the pair gate of one account. It is the form the sync
// batch uses: waiting is the whole point there, and the request deadline bounds it.
func lockSyncConfirm(ctx context.Context, store *persistence.Store, accountID int64) (func(), error) {
	gate, release := acquireSyncConfirm(store, accountID)
	select {
	case gate.slot <- struct{}{}:
		return func() {
			<-gate.slot
			release()
		}, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

// tryLockSyncConfirm is the non-blocking form of lockSyncConfirm: it reports
// ok=false instead of waiting when another goroutine owns the pair. There is no
// error return because contention is the only way it can fail, and callers that
// must not hang an HTTP request turn ok=false into a 409.
//
// A failed attempt leaves nothing behind: the reference it registered is dropped
// again, so the refcount still reaches zero once the real holder releases.
func tryLockSyncConfirm(store *persistence.Store, accountID int64) (release func(), ok bool) {
	gate, releaseRef := acquireSyncConfirm(store, accountID)
	select {
	case gate.slot <- struct{}{}:
		return func() {
			<-gate.slot
			releaseRef()
		}, true
	default:
		releaseRef()
		return nil, false
	}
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
		// Sync and confirmation form one exclusive unit per account. Without the
		// gate a second request could commit a fresh snapshot between the first
		// request's sync and its confirmation, so the confirmation would rewrite
		// billing evidence derived from the older snapshot. The closure keeps the
		// release in a defer: a panic in one account must not lock it forever.
		func() {
			unlock, lockErr := lockSyncConfirm(ctx, s.Store, account.ID)
			if lockErr != nil {
				item.Error = "cancelled"
				return
			}
			defer unlock()
			if err := s.SyncManagement(ctx, account.ID); err != nil {
				item.Error = syncErrorLabel(err)
				return
			}
			item.OK = true
			if confirmBilling {
				item.BillingConfirmed, item.BillingFailed = s.confirmAccountBilling(ctx, account.ID)
			}
		}()
		out = append(out, item)
	}
	return out
}

type accountRef struct {
	ID   int64
	Name string
}

// confirmAccountBilling re-confirms every key of the account whose billing evidence
// is missing, unusable or expired. Failures are counted, not fatal: the sync itself
// already succeeded.
//
// Four kinds of key are skipped or classified without an upstream call: a locally
// disabled key (calling the upstream for it spends management quota on something
// the gateway will never route), a key the operator pinned by hand (manual settings
// are authority, not evidence, so they are neither a confirmation nor a failure of
// this run), and a key whose evidence is already usable. A balance key without an
// effective rate counts as unusable: the mode alone does not price a request.
//
// Only a balance key with an effective rate and a live window is reported as
// confirmed. A subscription group has no per-token price and an unknown mode has no
// evidence at all, so both are reported as failed instead of being folded into the
// confirmed count. A key without an upstream id cannot be inspected, so it is
// skipped upstream and reported as failed rather than silently looking confirmed.
func (s *Server) confirmAccountBilling(ctx context.Context, accountID int64) (confirmed, failed int) {
	tokens, err := s.Store.AccountTokens(ctx, accountID)
	if err != nil {
		return 0, 0
	}
	now := time.Now()
	for _, token := range tokens {
		if ctx.Err() != nil {
			break
		}
		if !token.Enabled {
			continue
		}
		settings, settingsErr := s.Store.TokenGatewaySettings(ctx, token.ID)
		if settingsErr == nil && settings.BillingSource == "manual" {
			continue
		}
		if settingsErr == nil && persistence.BillingConfirmed(settings, now) {
			// Already usable: do not spend upstream quota again, but classify what
			// the evidence actually says. A subscription key is usable yet still
			// not a token-billed confirmation.
			if tokenBillingConfirmed(settings, now) {
				confirmed++
			} else {
				failed++
			}
			continue
		}
		if token.UpstreamID <= 0 {
			// No upstream identity means no endpoint to verify against. Reporting it
			// as confirmed would be an assumption, so it stays unconfirmed. The
			// check matches pushTokenChange/pushTokenDelete, which already treat a
			// negative id as "not bound" instead of only an exact zero.
			failed++
			continue
		}
		v, inspectErr := s.inspectTokenBilling(ctx, token.ID, token.UpstreamID)
		switch {
		case inspectErr == nil && tokenBillingConfirmed(v, now):
			confirmed++
		case inspectErr == nil:
			failed++
		case errors.Is(inspectErr, persistence.ErrBillingManual):
			// The operator pinned the settings between the read and the merge;
			// nothing was confirmed or failed by this run.
		case errors.Is(inspectErr, persistence.ErrBillingInspectionStale):
			// A sync (or a credential change) moved the account between this
			// inspection's read and its write, so its evidence was dropped instead of
			// overwriting the newer one. Count it as unconfirmed so that
			// billingConfirmed + billingFailed still adds up to the keys examined.
			failed++
		default:
			failed++
			if s.Logger != nil {
				s.Logger.With("request_id", diagnostics.RequestID(ctx)).Warn("admin.billing_confirm_failed", "account_id", accountID, "token_id", token.ID, "error_class", diagnostics.ErrorClass(inspectErr))
			}
		}
	}
	return confirmed, failed
}

// tokenBillingConfirmed reports whether settings price this key per token: a
// balance mode with an effective rate and an unexpired window. A subscription
// group is priced by the plan, not by tokens, so it is never a token confirmation.
func tokenBillingConfirmed(settings domain.TokenGatewaySettings, now time.Time) bool {
	if settings.BillingMode != "balance" || settings.EffectiveRate == nil {
		return false
	}
	until, err := time.Parse(time.RFC3339, settings.ValidUntil)
	return err == nil && now.Before(until)
}

// syncSite handles POST /sites/{id}/sync: one click refreshes every account of the
// site. ?billing=false skips the billing confirmation.
func (s *Server) syncSite(w http.ResponseWriter, r *http.Request) {
	siteID, ok := parseID(w, r)
	if !ok {
		return
	}
	// A missing site is a 404, not an empty success: the button reported "0
	// accounts synced" for an id that never existed.
	sites, err := s.Store.Sites(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	var target *domain.Site
	for i := range sites {
		if sites[i].ID == siteID {
			target = &sites[i]
			break
		}
	}
	if target == nil {
		problem(w, 404, "site_not_found", "站点不存在")
		return
	}
	// The web button is disabled for these states, but the endpoint stayed callable:
	// a disabled site or a platform without a management API was "synced" into a
	// failed attempt (and a last_error) instead of being refused up front.
	if !target.Enabled {
		s.managementError(w, errSyncDisabled)
		return
	}
	if target.Platform != "sub2api" {
		s.managementError(w, errSyncUnsupported)
		return
	}
	accounts, err := s.Store.Accounts(r.Context(), siteID)
	if err != nil {
		s.internal(w, err)
		return
	}
	refs := make([]accountRef, 0, len(accounts))
	for _, account := range accounts {
		if !account.Enabled {
			continue
		}
		refs = append(refs, accountRef{ID: account.ID, Name: account.Name})
	}
	s.writeSyncOutcome(w, r, refs)
}

// syncAll handles POST /sync: the same action across every account on every site.
// Only accounts the sync can actually reach are included: a New API site has no
// Sub2API management snapshot, and a disabled site or account must not be woken up
// (the attempt used to write last_error='sync_failed' on every one of them).
func (s *Server) syncAll(w http.ResponseWriter, r *http.Request) {
	sites, err := s.Store.Sites(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	refs := []accountRef{}
	for _, site := range sites {
		if site.Platform != "sub2api" || !site.Enabled {
			continue
		}
		accounts, listErr := s.Store.Accounts(r.Context(), site.ID)
		if listErr != nil {
			s.internal(w, listErr)
			return
		}
		for _, account := range accounts {
			if !account.Enabled {
				continue
			}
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
	// Billing confirmation and snapshot commits both move catalog facts; each
	// account's sync already bumps, but the batch can also have confirmed billing
	// for keys whose snapshot did not change.
	s.bumpCatalog()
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
