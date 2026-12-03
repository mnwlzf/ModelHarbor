package gateway

import (
	"io"
	"net/http"
	"testing"
)

func TestInvalidEnvelopeCannotReleaseUnknownReservation(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}`)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	d := lastDetail(t, e)
	if w.Code != 502 || d.Request.Status != "outcome_unknown" || d.Request.CostMicro != nil || d.Request.ReservedMicro <= 0 || d.Attempts[0].Usage.Input != nil {
		t.Fatalf("%d %+v %+v", w.Code, d.Request, d.Attempts)
	}
}
