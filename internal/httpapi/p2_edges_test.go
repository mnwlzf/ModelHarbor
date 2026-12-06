package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/platform"
)

// A key that is gone upstream but still present locally must say so. The generic
// 502 "upstream write failed" told the operator the write was broken, when the
// answer was to delete or re-import the local record.
func TestTokenWriteReportsGoneUpstreamKey(t *testing.T) {
	w := httptest.NewRecorder()
	(&Server{}).tokenWriteError(w, platform.ErrKeyGone)
	require.EqualValues(t, http.StatusNotFound, w.Code, "body=%s", w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "upstream_key_gone"), "body=%s", w.Body.String())
}
