package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/bizclock"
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
