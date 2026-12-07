package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// imageEvidence reads one chain's multimodal verdict.
func imageEvidence(t *testing.T, e *Engine, token int64) domain.ProtocolEvidence {
	t.Helper()
	v, err := e.Store.ProtocolEvidence(context.Background(), token, "actual", "chat", "chat", "multimodal")
	require.NoError(t, err)
	return v
}

// failureEvidence writes the verdict real traffic would have produced, for the
// cases that need the "already refuted" state without a second round trip.
func failureEvidence(t *testing.T, e *Engine, token int64) {
	t.Helper()
	ctx := context.Background()
	snapshot, err := e.Store.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	require.NoError(t, e.Store.SaveProtocolEvidence(ctx, token, "actual", "chat", "chat", "multimodal", "failed", "upstream_request_rejected", "business_request", snapshot, time.Now(), time.Hour))
}

// An image request is not gated on missing evidence: the prober sends text only,
// so "unverified" is the normal state of every new key and must reach upstream.
// The successful attempt then becomes the evidence ranking (B) reads.
func TestImageRequestIsNotBlockedByUnverifiedCapability(t *testing.T) {
	var calls atomic.Int32
	e, key, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		success(w)
	}, 1)
	path, body := imageRequest("chat", sampleImageBase64(t))
	w := invoke(e, key, path, body)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.EqualValues(t, 1, calls.Load(), "unverified image capability blocked the request: %v", w.Body.String())
	ev := imageEvidence(t, e, tokens[0])
	require.EqualValues(t, "passed", ev.Status, "real image traffic did not become evidence: %+v", ev)

	// The next image request must now rank this chain ahead of anything unproven.
	w = invoke(e, key, path, body)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	d := lastDetail(t, e).Request.Decision
	require.NotEmpty(t, d.Candidates, d)
	require.EqualValues(t, imageRankProven, d.Candidates[0].ImageRank, "proven chain was not ranked: %+v", d.Candidates[0])
}

// One attributable 400 is not proof: the evidence row is shared by every tenant
// of the chain, so the first rejection stays non-blocking and the second one
// corroborates it. Only then is the channel skipped.
func TestImageFailureNeedsCorroboration(t *testing.T) {
	var calls atomic.Int32
	e, key, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"this model does not support image input"}}`)
	}, 1)
	path, body := imageRequest("chat", sampleImageBase64(t))
	w := invoke(e, key, path, body)
	require.EqualValues(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.EqualValues(t, 1, calls.Load(), "first image request never reached upstream")
	require.EqualValues(t, "retry", imageEvidence(t, e, tokens[0]).Status, "one rejection must stay non-blocking")

	w = invoke(e, key, path, body)
	require.EqualValues(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.EqualValues(t, 2, calls.Load(), "the corroborating attempt was skipped")
	require.EqualValues(t, "failed", imageEvidence(t, e, tokens[0]).Status, "corroborated rejection was not recorded")

	w = invoke(e, key, path, body)
	require.EqualValues(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.EqualValues(t, 2, calls.Load(), "the refuted chain was sent the image again")
	require.Contains(t, w.Body.String(), "capability_unsupported", w.Body.String())
	require.Contains(t, w.Body.String(), "不支持图片输入", "readable message missing: %s", w.Body.String())
}

// The verdict is scoped to the capability, never to the channel: the same key
// keeps carrying plain-text requests.
func TestImageFailureIsAttributedToMultimodalOnly(t *testing.T) {
	var calls atomic.Int32
	e, key, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "image_url") {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			_, _ = io.WriteString(w, `{"error":{"message":"image input is not supported for this model"}}`)
			return
		}
		success(w)
	}, 1)
	path, body := imageRequest("chat", sampleImageBase64(t))
	// 415 names the representation itself, so it refutes in one attempt.
	w := invoke(e, key, path, body)
	require.EqualValues(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.EqualValues(t, "failed", imageEvidence(t, e, tokens[0]).Status)

	text := `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`
	w = invoke(e, key, "/v1/chat/completions", text)
	require.EqualValues(t, http.StatusOK, w.Code, "a failed image capability blocked a text request: %v", w.Body.String())
	require.EqualValues(t, 2, calls.Load())

	// And the image request itself is still skipped rather than forwarded.
	callsBefore := calls.Load()
	w = invoke(e, key, path, body)
	require.EqualValues(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.EqualValues(t, callsBefore, calls.Load(), "the refuted chain was sent the image again")
}

// Every candidate refuted for images is a 400 about the model, not a gateway
// outage, and it must not turn into a channel cooldown: the same keys keep
// answering text.
func TestAllChannelsWithoutImageReturnsCapabilityUnsupported(t *testing.T) {
	var calls atomic.Int32
	e, key, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "image_url") {
			t.Errorf("refuted chain was sent an image: %s", raw)
		}
		success(w)
	}, 2)
	for _, token := range tokens {
		failureEvidence(t, e, token)
	}
	path, body := imageRequest("chat", sampleImageBase64(t))
	w := invoke(e, key, path, body)
	require.EqualValues(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.EqualValues(t, 0, calls.Load(), "an image reached a refuted chain: %v", w.Body.String())
	require.Contains(t, w.Body.String(), "capability_unsupported", w.Body.String())
	require.Contains(t, w.Body.String(), "该模型的当前渠道不支持图片输入", "readable message missing: %s", w.Body.String())

	text := `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`
	w = invoke(e, key, "/v1/chat/completions", text)
	require.EqualValues(t, http.StatusOK, w.Code, "image evidence cooled the channel: %v", w.Body.String())
	require.EqualValues(t, 1, calls.Load())
}

// Ranking applies to image requests only, and it reorders candidates that are
// otherwise equal: it never makes an excluded candidate eligible.
func TestProvenImageEvidenceRanksFirst(t *testing.T) {
	e := New(nil)
	decision := func(features ...string) domain.GatewayDecision {
		return domain.GatewayDecision{
			Strategy:             "priority",
			RequiredCapabilities: features,
			Candidates: []domain.GatewayCandidate{
				{Channel: domain.Channel{ID: 1, Position: 1, SiteID: 1, AccountID: 1, TokenID: 1}, Eligible: true, Reason: "eligible", ImageRank: imageRankUnverified},
				{Channel: domain.Channel{ID: 2, Position: 2, SiteID: 1, AccountID: 1, TokenID: 2}, Eligible: true, Reason: "eligible", ImageRank: imageRankProven},
			},
		}
	}
	chosen := e.Select(decision("basic", "multimodal"), false)
	require.NotNil(t, chosen)
	require.EqualValues(t, 2, chosen.Channel.ID, "proven image chain was not preferred: %+v", chosen)
	chosen = e.Select(decision("basic"), false)
	require.NotNil(t, chosen)
	require.EqualValues(t, 1, chosen.Channel.ID, "text routing changed by image evidence: %+v", chosen)
}
