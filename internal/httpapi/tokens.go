package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// maskSecret keeps only a short prefix/suffix so the operator can identify a key
// without exposing the full credential in list responses or logs.
func maskSecret(secret string) string {
	if secret == "" {
		return ""
	}
	if len(secret) <= 12 {
		return secret[:1] + "****"
	}
	return secret[:6] + "****" + secret[len(secret)-4:]
}

// enrichAccountTokens adds masked hints plus the upstream group recorded by the
// last management snapshot. Nothing here contacts the upstream service.
func (s *Server) enrichAccountTokens(ctx context.Context, accountID int64, items []domain.AccountToken) {
	if len(items) == 0 {
		return
	}
	for i := range items {
		if _, _, _, secret, err := s.Store.TokenCredential(ctx, items[i].ID); err == nil {
			items[i].SecretHint = maskSecret(secret)
		}
	}
	state, err := s.Store.ManagementState(ctx, accountID)
	if err != nil || state.Snapshot == nil {
		return
	}
	groups := map[int64]domain.ManagementGroup{}
	for _, group := range state.Snapshot.Groups {
		groups[group.ID] = group
	}
	upstream := map[int64]domain.ManagementKey{}
	for _, key := range state.Snapshot.Keys {
		if key.LocalTokenID > 0 {
			upstream[key.LocalTokenID] = key
		}
	}
	for i := range items {
		key, ok := upstream[items[i].ID]
		if !ok {
			continue
		}
		if items[i].UpstreamID == 0 {
			items[i].UpstreamID = key.ID
		}
		if key.GroupID == nil {
			continue
		}
		items[i].GroupID = key.GroupID
		if group, ok := groups[*key.GroupID]; ok {
			items[i].GroupName = group.Name
			items[i].GroupPlatform = group.Platform
			rate := group.Rate
			if group.UserRate != nil {
				rate = group.UserRate
			}
			items[i].GroupRate = rate
		}
	}
}

// accountTokenSecret reveals one credential on explicit operator request.
// The response is never cached and the secret never reaches application logs.
func (s *Server) accountTokenSecret(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	secret, err := s.Store.TokenSecret(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "account_token_not_found", "账号 Key 不存在")
		return
	}
	if errors.Is(err, persistence.ErrTokenSecretEmpty) {
		problem(w, 409, "account_token_without_secret", "此 Key 尚未保存调用密钥")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	write(w, 200, map[string]string{"secret": secret})
}
