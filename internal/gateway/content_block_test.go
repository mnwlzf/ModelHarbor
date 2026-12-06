package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// useGeminiProtocol points every channel of the fixture route at the Gemini
// protocol, so a Gemini request is forwarded and answered without conversion.
func useGeminiProtocol(t *testing.T, e *Engine, route domain.Route) {
	t.Helper()
	ctx := context.Background()
	cfg, err := e.Store.RouteGatewaySettings(ctx, route)
	require.NoError(t, err)
	for i := range cfg.Channels {
		cfg.Channels[i].Protocol, cfg.Channels[i].Protocols = "gemini", []string{"gemini"}
	}
	require.NoError(t, e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg))
}

// C3: a prompt-level block (promptFeedback.blockReason with no candidate at all)
// is the provider's content decision, not a broken channel. It used to be read as
// an invalid envelope: 502 to the client, a 15s channel cooldown and the
// reservation kept as an unknown charge.
func TestGeminiPromptBlockIsAContentBlock(t *testing.T) {
	var calls atomic.Int32
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, `{"promptFeedback":{"blockReason":"SAFETY"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`)
	}, 1)
	useGeminiProtocol(t, e, route)
	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	w := invoke(e, key, "/v1beta/models/public:generateContent", body)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "%d %s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "内容被上游安全策略拦截", "readable message missing: %s", w.Body.String())
	var envelope struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope), w.Body.String())
	require.EqualValues(t, http.StatusBadRequest, envelope.Error.Code, w.Body.String())
	require.EqualValues(t, "INVALID_ARGUMENT", envelope.Error.Status, w.Body.String())

	d := lastDetail(t, e)
	require.EqualValues(t, "content_blocked", d.Request.ErrorCode, "%+v", d.Request)
	require.EqualValues(t, "rejected", d.Request.Status, "%+v", d.Request)
	// Nothing was generated, so the pre-charge is released instead of being kept
	// as an unknown cost.
	require.Zero(t, d.Request.ReservedMicro, "%+v", d.Request)
	require.NotNil(t, d.Request.CostMicro, "%+v", d.Request)
	require.Zero(t, *d.Request.CostMicro, "%+v", d.Request)
	require.EqualValues(t, "explicit_rejection", d.Request.CostSource, "%+v", d.Request)
	// The provider's own verdict stays in the internal record.
	require.EqualValues(t, http.StatusOK, d.Attempts[0].HTTPStatus, "%+v", d.Attempts[0])

	// The channel is healthy: no cooldown was written and the next request is
	// served by it.
	until, _, err := e.Store.Cooldown(context.Background(), fmt.Sprintf("channel:%d", route.Channels[0].ID))
	require.NoError(t, err)
	require.Empty(t, until, "a content block cooled the channel")
	next := invoke(e, key, "/v1beta/models/public:generateContent", body)
	require.EqualValues(t, http.StatusOK, next.Code, "%d %s", next.Code, next.Body.String())
	require.Contains(t, next.Body.String(), "OK", next.Body.String())
	require.EqualValues(t, int32(2), calls.Load(), "the channel was not reused")
}

// C3: an empty candidate list next to the block reason is the same prompt-level
// block, not an invalid envelope.
func TestGeminiPromptBlockWithEmptyCandidatesIsAContentBlock(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[],"promptFeedback":{"blockReason":"OTHER","blockReasonMessage":"blocked"}}`)
	}, 1)
	useGeminiProtocol(t, e, route)
	w := invoke(e, key, "/v1beta/models/public:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "%d %s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "内容被上游安全策略拦截", w.Body.String())
}

// C4: `"content": null` carries no answer. The previous `content != nil` test
// accepted the JSON null and released the body as a complete reply.
func TestGeminiNullContentIsNotAValidAnswer(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":null,"finishReason":"STOP"}]}`)
	}, 1)
	useGeminiProtocol(t, e, route)
	w := invoke(e, key, "/v1beta/models/public:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	require.EqualValues(t, http.StatusBadGateway, w.Code, "%d %s", w.Code, w.Body.String())
	d := lastDetail(t, e)
	require.EqualValues(t, "upstream_invalid_envelope", d.Attempts[0].Reason, "%+v", d.Attempts[0])
}

// A candidate-level SAFETY block carries no content, so the provider omits
// candidatesTokenCount. Output then stayed nil, ActualCost needs both counts and
// the reservation of a request that generated nothing was kept as an unknown
// charge forever. The reported prompt count still prices the prompt.
func TestGeminiSafetyBlockWithoutCandidateTokensSettlesTheReservation(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"finishReason":"SAFETY","safetyRatings":[{"category":"HARM_CATEGORY_HATE_SPEECH","probability":"HIGH"}]}],"usageMetadata":{"promptTokenCount":10,"cachedContentTokenCount":0}}`)
	}, 1)
	useGeminiProtocol(t, e, route)
	w := invoke(e, key, "/v1beta/models/public:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "%d %s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "SAFETY", w.Body.String())
	d := lastDetail(t, e)
	require.EqualValues(t, "succeeded", d.Request.Status, "%+v", d.Request)
	require.NotNil(t, d.Attempts[0].Usage.Output, "missing candidate tokens were not read as zero: %+v", d.Attempts[0].Usage)
	require.Zero(t, *d.Attempts[0].Usage.Output, "%+v", d.Attempts[0].Usage)
	require.Zero(t, d.Request.ReservedMicro, "the pre-charge of an empty answer was kept: %+v", d.Request)
	require.NotNil(t, d.Request.CostMicro, "cost stayed unknown: %+v", d.Request)
	require.Positive(t, *d.Request.CostMicro, "the reported prompt tokens were not priced: %+v", d.Request)
}
