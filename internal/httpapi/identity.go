package httpapi

import (
	"context"
	"database/sql"
	"errors"

	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
)

// ensureCredentialIdentity refuses to rotate an account's management credential
// onto a *different* upstream user. The account's existing keys belong to the old
// identity; accepting a new one would mix two upstream users (and their keys,
// balances and cooldowns) inside a single local account.
//
// The check is deliberately one-sided: only a successful verification that
// returns another user id blocks the rotation. If the new credential cannot be
// verified right now (expired, wrong, upstream unreachable), rotation still
// proceeds, because a dead credential is exactly what operators need to replace;
// the next sync reports the failure through last_error.
func (s *Server) ensureCredentialIdentity(ctx context.Context, id int64, credential string) error {
	site, _, current, err := s.Store.AccountConnection(ctx, id)
	if err != nil {
		return err
	}
	if credential == "" || credential == current || site.Platform != "sub2api" {
		return nil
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
			return nil
		case sessionErr != nil:
			return sessionErr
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
	if identity <= 0 {
		return nil
	}
	profile, verifyErr := platform.VerifySub2APISession(ctx, site, credential)
	if verifyErr != nil {
		return nil
	}
	if profile.ID != identity {
		return persistence.ErrManagementIdentity
	}
	return nil
}
