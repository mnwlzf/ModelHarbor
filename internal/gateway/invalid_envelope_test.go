package gateway

import (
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
