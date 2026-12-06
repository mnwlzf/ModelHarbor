package httpapi

import (
	"context"
	"database/sql"
	"errors"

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
// secret.
func (s *Server) ensureCredentialIdentity(ctx context.Context, id int64, credential string) (credentialRotation, string, error) {
	// AccountConnection loads the site's proxy and custom headers. Verifying
	// without them fails on proxied or WAF-protected sites, and a failed check
	// must never be mistaken for "not a different user".
	site, _, current, err := s.Store.AccountConnection(ctx, id)
	if err != nil {
		return rotationNoop, "", err
	}
	if credential == "" || credential == current {
		return rotationNoop, current, nil
	}
	if site.Platform != "sub2api" {
		return rotationLegacy, current, nil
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
			return rotationNoop, current, sessionErr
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
		return rotationUnproven, current, nil
	}
	// One upstream user must not be connected twice on the same site: that would
	// split one credential across two balance, cooldown and concurrency domains.
	// This holds even when the local account has no recorded identity yet.
	bound, err := s.Store.IdentityBoundElsewhere(ctx, site.ID, profile.ID, id)
	if err != nil {
		return rotationNoop, current, err
	}
	if bound {
		return rotationNoop, current, persistence.ErrSessionAccountDuplicate
	}
	if identity <= 0 {
		// Nothing local proves who the account belonged to, so the credential
		// cannot be accepted as a renewal; the caller may still apply it to an
		// account that has no keys to inherit.
		return rotationUnproven, current, nil
	}
	if profile.ID != identity {
		return rotationNoop, current, persistence.ErrManagementIdentity
	}
	return rotationRenew, current, nil
}
