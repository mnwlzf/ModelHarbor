package platform

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/jsonsafe"
)

// KeyPatch is a partial Sub2API key update. Nil fields are omitted so unrelated
// upstream settings (IP lists, rate windows, group) are preserved.
type KeyPatch struct {
	Name      *string
	Status    *string
	Quota     *float64
	ExpiresAt *string
}

// VerifySub2APIKeyIdentity checks the actual secret immediately before a write;
// numeric key IDs alone are not an ownership proof after management rebinding.
func VerifySub2APIKeyIdentity(ctx context.Context, site domain.Site, access string, id int64, secret string) error {
	raw, err := sub2apiKeyRequest(ctx, site, access, http.MethodGet, "/api/v1/keys/"+strconv.FormatInt(id, 10), nil)
	if err != nil {
		return err
	}
	var key struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}
	if jsonsafe.Unmarshal(raw, &key) != nil || key.ID != id || secret == "" || subtle.ConstantTimeCompare([]byte(key.Key), []byte(secret)) != 1 {
		return errors.New("upstream key identity mismatch")
	}
	return nil
}

// validate normalizes and checks the patch in place. A pointer receiver is
// required: the trimmed name must reach payload(), not a discarded copy.
func (p *KeyPatch) validate() error {
	if p.Name == nil && p.Status == nil && p.Quota == nil && p.ExpiresAt == nil {
		return errors.New("no key change requested")
	}
	if p.Name != nil {
		name := strings.TrimSpace(*p.Name)
		if name == "" || len(name) > 200 || strings.ContainsAny(name, "\r\n") {
			return errors.New("invalid key name")
		}
		p.Name = &name
	}
	if p.Status != nil && *p.Status != "active" && *p.Status != "inactive" {
		return errors.New("invalid key status")
	}
	if p.Quota != nil && (*p.Quota < 0 || *p.Quota > 1e9) {
		return errors.New("invalid key quota")
	}
	if p.ExpiresAt != nil && *p.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339, *p.ExpiresAt); err != nil {
			return errors.New("invalid key expiry")
		}
	}
	return nil
}

func (p KeyPatch) payload() map[string]any {
	body := map[string]any{}
	if p.Name != nil {
		body["name"] = *p.Name
	}
	if p.Status != nil {
		body["status"] = *p.Status
	}
	if p.Quota != nil {
		body["quota"] = *p.Quota
	}
	if p.ExpiresAt != nil {
		body["expires_at"] = *p.ExpiresAt
	}
	return body
}

// UpdateSub2APIKey writes one key change through the management session.
// Errors never contain the credential or the upstream response body.
func UpdateSub2APIKey(ctx context.Context, site domain.Site, access string, upstreamID int64, patch KeyPatch) error {
	if upstreamID <= 0 {
		return errors.New("invalid upstream key")
	}
	if err := patch.validate(); err != nil {
		return err
	}
	return sub2apiKeyWrite(ctx, site, access, upstreamID, http.MethodPut, patch.payload())
}

// DeleteSub2APIKey removes the key upstream. The local record is deleted by the
// caller only after this succeeds.
func DeleteSub2APIKey(ctx context.Context, site domain.Site, access string, upstreamID int64) error {
	if upstreamID <= 0 {
		return errors.New("invalid upstream key")
	}
	return sub2apiKeyWrite(ctx, site, access, upstreamID, http.MethodDelete, nil)
}

// CreateSub2APIKey creates one key bound to an upstream group. The returned id
// lets the caller bind the local import; the secret is stored only by the vault.
func CreateSub2APIKey(ctx context.Context, site domain.Site, access, name string, groupID int64) (CreatedKey, error) {
	created := CreatedKey{}
	name = strings.TrimSpace(name)
	if groupID <= 0 || name == "" || len(name) > 200 || strings.ContainsAny(name, "\r\n") {
		return created, errors.New("invalid key creation request")
	}
	data, err := sub2apiKeyRequest(ctx, site, access, http.MethodPost, "/api/v1/keys", map[string]any{"name": name, "group_id": groupID})
	if err != nil {
		return created, err
	}
	var body struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}
	if json.Unmarshal(data, &body) != nil || body.ID <= 0 || !ValidSessionSecret(body.Key) {
		return created, errors.New("upstream did not confirm the created key")
	}
	created.ID = body.ID
	created.Secret = body.Key
	return created, nil
}

// ErrKeyGone means the upstream already removed the key (404) or rejected the
// delete as a conflict because it no longer exists. It is safe to finish the
// local deletion instead of leaving a permanently disabled ghost key.
var ErrKeyGone = errors.New("upstream key no longer exists")

// ErrManagementForbidden means the credential is valid but the upstream user may
// not perform this action (HTTP 403). Reporting it as an expired credential sent
// operators to re-authenticate an account that was merely missing a permission.
var ErrManagementForbidden = errors.New("upstream management permission denied")

// CreatedKey is the upstream identity of a freshly created invocation key.
type CreatedKey struct {
	ID     int64
	Secret string
}

func sub2apiKeyWrite(ctx context.Context, site domain.Site, access string, upstreamID int64, method string, body map[string]any) error {
	_, err := sub2apiKeyRequest(ctx, site, access, method, "/api/v1/keys/"+strconv.FormatInt(upstreamID, 10), body)
	return err
}

func sub2apiKeyRequest(ctx context.Context, site domain.Site, access, method, path string, body map[string]any) (json.RawMessage, error) {
	if !ValidSessionSecret(access) {
		return nil, errors.New("invalid management credential")
	}
	base, err := NormalizeURL(site.BaseURL)
	if err != nil {
		return nil, errors.New("invalid site address")
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return nil, errors.New("invalid site address")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + path
	var raw []byte
	if body != nil {
		if raw, err = json.Marshal(body); err != nil {
			return nil, errors.New("invalid key request")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, parsed.String(), bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("invalid key request")
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := ManagementClient(site)
	defer client.CloseIdleConnections()
	res, err := diagnosticDo(client, req, "key_management")
	if err != nil {
		return nil, errors.New("upstream key request failed or timed out")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusUnauthorized:
		return nil, ErrManagementUnauthorized
	case http.StatusForbidden:
		// 401 means the credential is no longer accepted; 403 means it is accepted
		// but this user may not create/change keys. They must not share one error,
		// or a permission problem is reported as "credential expired".
		return nil, ErrManagementForbidden
	case http.StatusNoContent:
		return nil, nil
	case http.StatusNotFound:
		// A 404 on a call that addresses one existing key means the key is gone
		// upstream. On the collection endpoint it means the API path itself is wrong
		// (an older or different deployment), so reporting "key no longer exists"
		// there hid a configuration problem behind a nonsense message.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64*1024))
		if strings.HasSuffix(strings.TrimRight(path, "/"), "/keys") {
			return nil, fmt.Errorf("upstream key API not found (HTTP 404); check the site address and version")
		}
		return nil, ErrKeyGone
	case http.StatusConflict:
		if method == http.MethodDelete {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64*1024))
			return nil, ErrKeyGone
		}
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64*1024))
		return nil, fmt.Errorf("upstream key request rejected (HTTP %d)", res.StatusCode)
	}
	payload, err := io.ReadAll(io.LimitReader(res.Body, 1024*1024+1))
	if err != nil || len(payload) > 1024*1024 {
		return nil, errors.New("upstream key response unreadable")
	}
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(payload, &envelope) != nil || envelope.Code == nil || *envelope.Code != 0 {
		return nil, errors.New("upstream key action was not confirmed")
	}
	return envelope.Data, nil
}
