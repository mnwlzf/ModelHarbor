package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInvalidConversationsNeverReachUpstream(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("invalid input reached upstream") }, 1)
	for _, tc := range []struct{ path, body string }{
		{"/v1/chat/completions", `{"model":"public","max_tokens":8}`},
		{"/v1/chat/completions", `{"model":"public","max_tokens":8,"messages":42}`},
		{"/v1/chat/completions", `{"model":"public","max_tokens":8,"messages":[{"role":"tool","tool_call_id":"orphan","content":"output"}]}`},
		{"/v1/messages", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"orphan","content":"output"}]}]}`},
		{"/v1/responses", `{"model":"public","max_output_tokens":8,"input":[{"type":"function_call_output","call_id":"orphan","output":"text"}]}`},
		{"/v1beta/models/public:generateContent", `{"contents":[{"parts":[{"functionResponse":{"name":"orphan","response":{}}}]}]}`},
		{"/v1/chat/completions", `{"model":"public","model":"public","max_tokens":8,"messages":[{"role":"user","content":"ok"}]}`},
		{"/v1/chat/completions", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"one","content":"two"}]}`},
	} {
		t.Run(tc.body, func(t *testing.T) {
			w := invoke(e, key, tc.path, tc.body)
			require.EqualValues(t, 400, w.Code, "%v %v", w.Code, w.Body.String())
		})
	}
}
func TestAmbiguousHeadersNeverLogOrRelay(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("ambiguous credentials reached upstream") }, 1)
	for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"ok"}]}`))
		value := key
		if name == "Authorization" {
			value = "Bearer " + key
		}
		r.Header[name] = []string{value, value}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		require.EqualValues(t, 401, w.Code, "%v %v", name, w.Code)
	}
	p, err := e.Store.ProxyRequestPage(t.Context(), 1, 20, 0, "")
	if err != nil || p.Total != 0 {
		raw, _ := json.Marshal(p)
		require.NoError(t, err, "%v %v", string(raw), err)
		require.EqualValues(t, 0, p.Total, "%v %v", string(raw), err)
	}
}
