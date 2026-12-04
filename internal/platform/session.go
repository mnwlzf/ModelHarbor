package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"modelharbor/internal/domain"
	"modelharbor/internal/jsonsafe"
	"net/http"
	"strings"
	"time"
)

var ErrManagementUnauthorized = errors.New("management session unauthorized")
var ErrSessionOutcomeUnknown = errors.New("session request outcome unknown")

type SessionProfile struct {
	ID       int64    `json:"id"`
	Username string   `json:"username"`
	Balance  *float64 `json:"balance"`
	Status   string   `json:"status"`
}
type RefreshedSession struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	TokenType    string `json:"token_type"`
}

func sessionRequest(ctx context.Context, site domain.Site, path, token string, body any, out any) error {
	base, err := NormalizeURL(site.BaseURL)
	if err != nil {
		return errors.New("invalid session site")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var raw []byte
	method := "GET"
	if body != nil {
		raw, _ = json.Marshal(body)
		method = "POST"
	}
	req, err := http.NewRequestWithContext(ctx, method, base+"/api/v1"+path, bytes.NewReader(raw))
	if err != nil {
		return errors.New("invalid session request")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	client := ManagementClient(site)
	defer client.CloseIdleConnections()
	res, err := diagnosticDo(client, req, managementOperation(path))
	if err != nil {
		return ErrSessionOutcomeUnknown
	}
	defer res.Body.Close()
	if res.StatusCode == 401 {
		return ErrManagementUnauthorized
	}
	if res.StatusCode != 200 {
		if res.StatusCode >= 500 {
			return ErrSessionOutcomeUnknown
		}
		return errors.New("session request rejected")
	}
	raw, err = io.ReadAll(io.LimitReader(res.Body, 1024*1024+1))
	if err != nil || len(raw) > 1024*1024 {
		return ErrSessionOutcomeUnknown
	}
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if jsonsafe.Unmarshal(raw, &envelope) != nil || envelope.Code == nil || *envelope.Code != 0 || len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return ErrSessionOutcomeUnknown
	}
	if jsonsafe.Unmarshal(envelope.Data, out) != nil {
		return ErrSessionOutcomeUnknown
	}
	return nil
}
func VerifySub2APISession(ctx context.Context, site domain.Site, access string) (SessionProfile, error) {
	var p SessionProfile
	if !ValidSessionSecret(access) {
		return p, errors.New("invalid management credential")
	}
	if err := sessionRequest(ctx, site, "/auth/me", access, nil, &p); err != nil {
		return p, err
	}
	if p.ID <= 0 || len(p.Username) > 200 || p.Balance == nil || !finite(*p.Balance) || (p.Status != "active" && p.Status != "disabled") {
		return SessionProfile{}, errors.New("invalid session identity")
	}
	return p, nil
}
func ValidSessionSecret(s string) bool {
	return s != "" && len(s) <= 8192 && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\r\n\x00")
}
func RefreshSub2APISession(ctx context.Context, site domain.Site, refresh string) (RefreshedSession, error) {
	var v RefreshedSession
	if !ValidSessionSecret(refresh) {
		return v, errors.New("invalid refresh credential")
	}
	if err := sessionRequest(ctx, site, "/auth/refresh", "", map[string]string{"refresh_token": refresh}, &v); err != nil {
		return v, err
	}
	if !ValidSessionSecret(v.AccessToken) || !ValidSessionSecret(v.RefreshToken) || v.ExpiresIn < 1 || v.ExpiresIn > 365*86400 || !strings.EqualFold(v.TokenType, "Bearer") {
		return RefreshedSession{}, ErrSessionOutcomeUnknown
	}
	return v, nil
}
