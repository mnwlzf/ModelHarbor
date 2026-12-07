package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	protocolpkg "modelharbor/internal/protocol"
)

// The site hint ranks a key between "proven here" and "never tried", and it never
// revives a key that refuted the capability itself: eligibility is decided before
// any ranking runs.
func TestSiteInheritedImageHintRanksAboveUnverified(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("planning contacted upstream")
	}, 2)
	ctx := context.Background()
	snapshot, err := e.Store.ProtocolSnapshot(ctx, tokens[0])
	require.NoError(t, err)
	require.NoError(t, e.Store.SaveProtocolEvidence(ctx, tokens[0], "actual", "chat", "chat", "multimodal", "passed", "", "business_request", snapshot, time.Now(), time.Hour))

	_, body := imageRequest("chat", "AAA")
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	request, err := protocolpkg.PrepareRequest("chat", payload)
	require.NoError(t, err)
	d := planWith(t, e, route, *route.Gateway, request)
	require.EqualValues(t, imageRankProven, candidateByToken(t, d, tokens[0]).ImageRank)
	require.EqualValues(t, imageRankSiteProven, candidateByToken(t, d, tokens[1]).ImageRank, "sibling pass did not hint: %+v", candidateByToken(t, d, tokens[1]))

	// The refuted key stays ineligible; the sibling hint cannot lift it.
	failureEvidence(t, e, tokens[1])
	d = planWith(t, e, route, *route.Gateway, request)
	c := candidateByToken(t, d, tokens[1])
	require.False(t, c.Eligible, "the site hint made a refuted key eligible: %+v", c)
	require.EqualValues(t, "request_capability_failed", c.Reason, "%+v", c)
}
