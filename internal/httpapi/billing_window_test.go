package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// The confirmation window must never outlive the upstream key itself. A manually
// synced account would otherwise trust the inspection for 30 days after the key
// already stopped working.
func TestBillingInspectionCapsWindowAtKeyExpiry(t *testing.T) {
	var inspected int64
	expires := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	upstream := billingUpstream(t, &inspected, expires.Format(time.RFC3339))
	h := testHandler(t)
	createSyncedSite(t, h, upstream.URL)
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"balance","apiKey":"sk-balance","isDefault":true}`).Code)
	// Import and bind the key first; the account has no background sync, so its
	// policy window alone would be the 30-day manual one.
	require.EqualValues(t, http.StatusOK, post(h, "/api/v1/admin/sites/1/sync", "").Code)

	w := post(h, "/api/v1/admin/tokens/1/inspect-billing", `{"upstreamId":11}`)
	require.EqualValues(t, http.StatusOK, w.Code, "inspect=%d %s", w.Code, w.Body.String())
	var settings domain.TokenGatewaySettings
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &settings))
	until, err := time.Parse(time.RFC3339, settings.ValidUntil)
	require.NoError(t, err)
	require.False(t, until.After(expires.Add(time.Second)), "the window outlived the upstream key: %s > %s", settings.ValidUntil, expires.Format(time.RFC3339))
	require.True(t, until.After(time.Now().Add(time.Hour)), "the window collapsed instead of following the key expiry: %s", settings.ValidUntil)
}

// An account whose policy cannot be read must fall back to the conservative hour.
// persistence.BillingConfirmWindow reports the 30-day manual window on a read
// failure, which would pin a key as "confirmed" for a month.
func TestBillingWindowForFailsSafeOnUnreadablePolicy(t *testing.T) {
	v, err := secure.New(bytes.Repeat([]byte{9}, 32))
	require.NoError(t, err)
	store, err := persistence.Open(filepath.Join(t.TempDir(), "window.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	srv := &Server{Store: store}
	window, expires := srv.billingWindowFor(context.Background(), 999, 1, 0)
	require.Equal(t, time.Hour, window, "an unreadable policy produced a long trust window")
	require.True(t, expires.IsZero())
}

// The window follows the account policy, and the key expiry is read from the
// management snapshot rather than guessed.
func TestBillingWindowForUsesPolicyAndKeyExpiry(t *testing.T) {
	v, err := secure.New(bytes.Repeat([]byte{9}, 32))
	require.NoError(t, err)
	store, err := persistence.Open(filepath.Join(t.TempDir(), "window.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "management")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "k", "sk-window", true)
	require.NoError(t, err)
	groupID := int64(2)
	expires := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	snapshot := domain.ManagementSnapshot{
		Source:  "sub2api-management",
		Profile: domain.ManagementProfile{ID: 7, Status: "active"},
		Groups:  []domain.ManagementGroup{{ID: groupID, Status: "active", SubscriptionType: "standard"}},
		Keys:    []domain.ManagementKey{{ID: 11, Name: "k", Secret: "sk-window", GroupID: &groupID, Status: "active", ExpiresAt: expires.Format(time.RFC3339)}},
	}
	require.NoError(t, store.SaveManagementSnapshot(ctx, account, snapshot, "management"))

	srv := &Server{Store: store}
	window, at := srv.billingWindowFor(ctx, account, token, 0)
	require.Equal(t, 30*24*time.Hour, window, "a manually synced account lost its long window")
	require.True(t, at.Equal(expires), "key expiry not read from the snapshot: %v != %v", at, expires)

	// The exported policy helper is the single source of truth, including its clamp.
	require.Equal(t, time.Hour, persistence.BillingWindowFor(30, true))
	require.Equal(t, 4*time.Hour, persistence.BillingWindowFor(120, true))
	require.Equal(t, 30*24*time.Hour, persistence.BillingWindowFor(30, false))
	require.Equal(t, time.Hour, persistence.BillingWindowFor(-1, true))
}

// The site-wide sync must not inspect a key that has no upstream identity: there is
// nothing to verify, and spending management quota on it cannot confirm anything.
func TestSiteSyncSkipsKeysWithoutUpstreamIdentity(t *testing.T) {
	upstream, inspected := syncUpstream(t)
	h := testHandler(t)
	createSyncedSite(t, h, upstream.URL)
	// The upstream reports no keys, so this local key can never be bound to one.
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"orphan","apiKey":"sk-orphan"}`).Code)
	w := post(h, "/api/v1/admin/sites/1/sync", "")
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	var body struct {
		Results []struct {
			BillingConfirmed int `json:"billingConfirmed"`
			BillingFailed    int `json:"billingFailed"`
		} `json:"results"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.EqualValues(t, 1, len(body.Results), "%s", w.Body.String())
	require.EqualValues(t, 0, body.Results[0].BillingConfirmed, "%s", w.Body.String())
	require.EqualValues(t, 1, body.Results[0].BillingFailed, "%s", w.Body.String())
	require.EqualValues(t, 0, atomic.LoadInt64(inspected), "a key without an upstream id was inspected")
}
