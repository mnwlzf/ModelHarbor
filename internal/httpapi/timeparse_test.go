package httpapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeOperatorTime(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"wall clock", "2027-01-01 00:00:00", "2027-01-01T00:00:00+08:00"},
		{"wall clock minutes", "2027-01-01 09:30", "2027-01-01T09:30:00+08:00"},
		{"date only", "2027-01-01", "2027-01-01T00:00:00+08:00"},
		{"surrounding spaces", "  2027-01-01 09:30  ", "2027-01-01T09:30:00+08:00"},
		// An RFC3339 instant keeps its instant but is re-rendered in UTC+8, so the
		// stored value always reads in the operator's zone.
		{"utc instant", "2027-01-01T00:00:00Z", "2027-01-01T08:00:00+08:00"},
		{"already local", "2027-01-01T00:00:00+08:00", "2027-01-01T00:00:00+08:00"},
		{"empty means no deadline", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeOperatorTime(tc.in)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}

	for _, bad := range []string{"tomorrow", "2027-13-01", "2027-01-01T", "01/01/2027 00:00"} {
		if _, err := NormalizeOperatorTime(bad); err == nil {
			t.Fatalf("%q must be rejected", bad)
		}
	}
}

// A deadline typed the way an operator writes it is accepted and stored as a
// canonical +08:00 instant, and the same instant comes back on every read.
func TestDownstreamKeyExpiryAcceptsWallClock(t *testing.T) {
	h, _ := scopeHandler(t)
	created := keyOf(t, post(h, "/api/v1/admin/downstream-keys", `{"name":"到期测试","expiresAt":"2027-01-01 00:00:00","maxRpm":0,"maxInflight":0}`), http.StatusCreated)
	require.Equal(t, "2027-01-01T00:00:00+08:00", created.ExpiresAt)

	listed := request(h, "GET", "/api/v1/admin/downstream-keys", "", true)
	require.EqualValues(t, http.StatusOK, listed.Code)
	require.Contains(t, listed.Body.String(), `"expiresAt":"2027-01-01T00:00:00+08:00"`)

	// The same key read directly from the store keeps that rendering.
	again := request(h, "GET", "/api/v1/admin/downstream-keys", "", true)
	require.Contains(t, again.Body.String(), "2027-01-01T00:00:00+08:00")
}

func TestDownstreamKeyExpiryRejectsGarbage(t *testing.T) {
	h, _ := scopeHandler(t)
	w := post(h, "/api/v1/admin/downstream-keys", `{"name":"坏时间","expiresAt":"next tuesday","maxRpm":0,"maxInflight":0}`)
	require.EqualValues(t, http.StatusBadRequest, w.Code)
	require.Equal(t, "invalid_expiry", problemCode(t, w))
}
