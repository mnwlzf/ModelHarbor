package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/persistence"
)

// The console has no way to know the server's business zone, so /status must
// publish it. These three fields are the contract the web bootstrap reads: the
// name for labels, the current offset for rendering, and "today" so a browser
// in another zone cannot open the page on the wrong day.
func TestStatusPublishesTheBusinessZone(t *testing.T) {
	h, _ := handler(t)
	w := call(h, http.MethodGet, "/api/v1/admin/status", "", "test-admin-token")
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		TimeZone struct {
			Name          string `json:"name"`
			OffsetMinutes int    `json:"offsetMinutes"`
			Today         string `json:"today"`
		} `json:"timeZone"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	now := time.Now()
	require.Equal(t, bizclock.Name(), body.TimeZone.Name)
	require.Equal(t, bizclock.OffsetMinutes(now), body.TimeZone.OffsetMinutes)
	// The day may roll over between the handler and this assertion, so accept
	// either side of the boundary instead of flaking at midnight.
	today := bizclock.DayKey(now)
	if body.TimeZone.Today != today {
		require.Equal(t, bizclock.DayKey(now.Add(-time.Second)), body.TimeZone.Today, "today must be the business day")
	}
}

// The overview prints "存储就绪" from this field, so it has to describe the
// storage instead of asserting it: a probe that fails must say so, while the
// endpoint keeps answering 200 so the page can still render.
func TestStatusReportsTheRealStorageState(t *testing.T) {
	h, store := handler(t)
	database := func() string {
		t.Helper()
		w := call(h, http.MethodGet, "/api/v1/admin/status", "", "test-admin-token")
		require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
		var body struct {
			Name     string `json:"name"`
			Version  string `json:"version"`
			Database string `json:"database"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, "ModelHarbor", body.Name)
		require.Equal(t, "0.1.0-dev", body.Version)
		return body.Database
	}
	require.Equal(t, "ready", database(), "an open store that answers a ping is ready")

	// A closed handle fails the probe the way an unreachable database does.
	require.NoError(t, store.DB.Close())
	require.Equal(t, "unavailable", database(), "a failed probe must not report ready")
}

// A server without storage has nothing to probe, which is "unavailable" rather
// than a panic or a 500.
func TestStatusReportsUnavailableWithoutStorage(t *testing.T) {
	for name, server := range map[string]*Server{"no store": {}, "no handle": {Store: &persistence.Store{}}} {
		w := httptest.NewRecorder()
		server.status(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/status", nil))
		require.EqualValues(t, http.StatusOK, w.Code, name)
		var body struct {
			Database string `json:"database"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, "unavailable", body.Database, name)
	}
}
