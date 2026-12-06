package gateway

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInvalidEnvelopeCannotReleaseUnknownReservation(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}`)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	d := lastDetail(t, e)
	require.EqualValues(t, 502, w.Code, "%d %+v %+v", w.Code, d.Request, d.Attempts)
	require.EqualValues(t, "outcome_unknown", d.Request.Status, "%d %+v %+v", w.Code, d.Request, d.Attempts)
	require.Nil(t, d.Request.CostMicro, "%d %+v %+v", w.Code, d.Request, d.Attempts)
	require.Positive(t, d.Request.ReservedMicro, "%d %+v %+v", w.Code, d.Request, d.Attempts)
	require.Nil(t, d.Attempts[0].Usage.Input, "%d %+v %+v", w.Code, d.Request, d.Attempts)
}

// A Gemini safety block is a normal response: the candidate carries no `content`
// at all, which used to be judged an invalid envelope and answered 502 (with a
// 15s cooldown) for a request the provider had handled correctly.
func TestGeminiSafetyBlockIsNotAnInvalidEnvelope(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"candidates":[{"finishReason":"SAFETY","safetyRatings":[{"category":"HARM_CATEGORY_HATE_SPEECH","probability":"HIGH"}]}],"promptFeedback":{"blockReason":"SAFETY"}}`)
	}, 1)
	// The channel must speak Gemini natively, so the response is not converted.
	ctx := context.Background()
	cfg, err := e.Store.RouteGatewaySettings(ctx, route)
	require.NoError(t, err)
	for i := range cfg.Channels {
		cfg.Channels[i].Protocol, cfg.Channels[i].Protocols = "gemini", []string{"gemini"}
	}
	require.NoError(t, e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg))
	w := invoke(e, key, "/v1beta/models/public:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "%d %s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "SAFETY", "safety verdict was not passed through: %s", w.Body.String())
	d := lastDetail(t, e)
	require.EqualValues(t, "succeeded", d.Request.Status, "%d %+v %+v", w.Code, d.Request, d.Attempts)
}
