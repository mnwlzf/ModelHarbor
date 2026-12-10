package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
)

// credentialRotation records what a new management credential proved about the
// upstream user behind it. The distinction matters because a re-issued JWT is
// the same account and must keep its snapshot, sessions, key ids and bills,
// while an unproven credential may not inherit any of them.
type credentialRotation int

const (
	// rotationNoop means there is nothing to verify: no new credential, or the
	// same secret is being written back.
	rotationNoop credentialRotation = iota
	// rotationRenew means the credential verified as the bound upstream user.
	rotationRenew
	// rotationUnproven means the credential could not be tied to the bound user,
	// so nothing of the old identity may be inherited by the new one.
	rotationUnproven
	// rotationLegacy means the site has no upstream management identity to
	// compare, so the historical credential write path still applies.
	rotationLegacy
)

// ensureCredentialIdentity decides whether a replacement management credential
// belongs to the account's bound upstream user.
//
// It refuses a credential that verifiably belongs to a *different* upstream
// user, because the account's existing keys belong to the old identity;
// accepting a new one would mix two upstream users (and their keys, balances and
// cooldowns) inside one local account. A credential that cannot be verified at
// all is reported as unproven rather than accepted: only the caller's write path
// decides what an unproven credential may replace.
//
// The returned string is the credential the decision was based on. A renewal must
// pass it back as its CAS condition, otherwise a credential replaced between this
// verification and the write would be overwritten by a decision made on the old
// secret. The returned id is the upstream user the replacement verified as (0
// unless the rotation is a renewal); a credential set writes its refresh token
// only together with that identity.
func (s *Server) ensureCredentialIdentity(ctx context.Context, id int64, credential string) (credentialRotation, string, int64, error) {
	// AccountConnection loads the site's proxy and custom headers. Verifying
	// without them fails on proxied or WAF-protected sites, and a failed check
	// must never be mistaken for "not a different user".
	site, _, current, err := s.Store.AccountConnection(ctx, id)
	if err != nil {
		return rotationNoop, "", 0, err
	}
	if credential == "" || credential == current {
		return rotationNoop, current, 0, nil
	}
	if site.Platform != "sub2api" {
		return rotationLegacy, current, 0, nil
	}
	// The bound identity is the upstream profile recorded by the last
	// management snapshot; session-based accounts additionally bind it on the
	// session row. Prefer the snapshot because management credentials do not
	// always have a session.
	identity := int64(0)
	if state, stateErr := s.Store.ManagementState(ctx, id); stateErr == nil && state.Snapshot != nil {
		identity = state.Snapshot.Profile.ID
	}
	if identity <= 0 {
		session, sessionErr := s.Store.AccountSession(ctx, id)
		switch {
		case errors.Is(sessionErr, sql.ErrNoRows):
		case sessionErr != nil:
			return rotationNoop, current, 0, sessionErr
		case session.UpstreamUserID != nil:
			identity = *session.UpstreamUserID
		}
	}
	if identity <= 0 {
		// A previous rotation clears the snapshot, so learn the current identity
		// from the credential being replaced instead of skipping the check.
		if currentProfile, currentErr := platform.VerifySub2APISession(ctx, site, current); currentErr == nil {
			identity = currentProfile.ID
		}
	}
	profile, verifyErr := platform.VerifySub2APISession(ctx, site, credential)
	if verifyErr != nil {
		return rotationUnproven, current, 0, nil
	}
	// One upstream user must not be connected twice on the same site: that would
	// split one credential across two balance, cooldown and concurrency domains.
	// This holds even when the local account has no recorded identity yet.
	bound, err := s.Store.IdentityBoundElsewhere(ctx, site.ID, profile.ID, id)
	if err != nil {
		return rotationNoop, current, 0, err
	}
	if bound {
		return rotationNoop, current, 0, persistence.ErrSessionAccountDuplicate
	}
	if identity <= 0 {
		// Nothing local proves who the account belonged to, so the credential
		// cannot be accepted as a renewal; the caller may still apply it to an
		// account that has no keys to inherit.
		return rotationUnproven, current, 0, nil
	}
	if profile.ID != identity {
		return rotationNoop, current, 0, persistence.ErrManagementIdentity
	}
	return rotationRenew, current, profile.ID, nil
}

var errCredentialSetUnverified = errors.New("credential set needs a verifiable access token")
var errCredentialSetUnsupported = errors.New("credential set is not supported on this platform")

// replaceAccountCredential applies a replacement management credential together
// with the refresh token that belongs to it. Upstream hands out the access token
// and the refresh token as one set, so the operator submits them as one set:
// rotating the access token alone drops the old refresh token, and a refresh
// token is never stored for a credential whose upstream identity could not be
// verified (it could not be refreshed and would only look configured).
//
// It reports what happened to the refresh token: "stored", "cleared" (the access
// token rotated without a replacement) or "unchanged" (the access token is the
// stored one, so only the refresh half was patched).
func (s *Server) replaceAccountCredential(ctx context.Context, id int64, name, credential, refresh string, expiresAt *int64) (string, error) {
	rotation, verified, userID, err := s.ensureCredentialIdentity(ctx, id, credential)
	if err != nil {
		return "", err
	}
	switch rotation {
	case rotationRenew:
		if err = s.Store.RenewAccountCredentialSet(ctx, id, name, credential, verified, persistence.RenewedSession{UpstreamUserID: userID, RefreshToken: refresh, ExpiresAt: expiresAt}); err != nil {
			return "", err
		}
		if refresh != "" {
			return "stored", nil
		}
		return "cleared", nil
	case rotationUnproven:
		if refresh != "" {
			return "", errCredentialSetUnverified
		}
		if err = s.Store.UpdateAccountDetails(ctx, id, name, &credential); err != nil {
			return "", err
		}
		return "cleared", nil
	case rotationLegacy:
		if refresh != "" {
			return "", errCredentialSetUnsupported
		}
		if err = s.Store.ResetAccountCredential(ctx, id, name, credential); err != nil {
			return "", err
		}
		return "cleared", nil
	default:
		// The stored access token is being written back, so nothing proves an
		// identity here; the session endpoint verifies it before binding a
		// refresh token.
		if refresh != "" || expiresAt != nil {
			if s.Auth == nil {
				s.Auth = managementauth.New(s.Store)
			}
			patchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			var next *string
			if refresh != "" {
				next = &refresh
			}
			if err = s.Auth.PatchSession(patchCtx, id, next, expiresAt, false); err != nil {
				return "", err
			}
			if refresh != "" {
				return "stored", nil
			}
		}
		if err = s.Store.UpdateAccountDetails(ctx, id, name, nil); err != nil {
			return "", err
		}
		return "unchanged", nil
	}
}

// credentialSetError maps the identity and session rules that every
// credential-set write shares onto HTTP and reports whether it answered the
// request. Callers add their own write-side rules when it does not.
func (s *Server) credentialSetError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, persistence.ErrManagementIdentity):
		problem(w, http.StatusConflict, "management_identity_mismatch", "新凭证属于另一个上游用户，请先删除该账号下已有的调用 Key 或改用原账号凭证")
	case errors.Is(err, persistence.ErrSessionAccountDuplicate):
		problem(w, http.StatusConflict, "duplicate_session_account", "同站点已存在绑定此上游用户的账号，不能重复接入")
	case errors.Is(err, errCredentialSetUnverified):
		problem(w, http.StatusConflict, "credential_set_unverified", "新的 Access Token 无法验证上游身份，不能同时写入 Refresh Token；请确认 Access Token 有效后重试，或先只更新 Access Token")
	case errors.Is(err, errCredentialSetUnsupported):
		problem(w, http.StatusBadRequest, "credential_set_unsupported", "该站点平台不支持托管 Refresh Token，只能更新 Access Token")
	case errors.Is(err, managementauth.ErrReauthRequired), errors.Is(err, managementauth.ErrRefreshBackoff), errors.Is(err, managementauth.ErrDisabled), errors.Is(err, managementauth.ErrUnsupported):
		s.sessionError(w, err)
	default:
		return false
	}
	return true
}

func (s *Server) credentialEditError(w http.ResponseWriter, err error) {
	if s.credentialSetError(w, err) {
		return
	}
	s.accountEditError(w, err)
}
