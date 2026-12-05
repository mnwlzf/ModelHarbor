package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A Gemini SDK calls /v1beta/models before generateContent, and reads that list
// as "what generateContent accepts". It must therefore be the dialect-scoped
// subset of /v1/models: a chat-only model would otherwise be offered and then
// rejected with no_eligible_upstream.
func TestGeminiModelListingIsDialectScopedAndPaginates(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("model listing reached generation") }, 1)
	ctx := context.Background()
	list := func(path, credential string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		if credential != "" {
			r.Header.Set("Authorization", "Bearer "+credential)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		return w
	}
	type openaiList struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	type geminiList struct {
		Models []struct {
			Name    string   `json:"name"`
			Display string   `json:"displayName"`
			Methods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
		Next string `json:"nextPageToken"`
	}
	decodeOpenAI := func(w *httptest.ResponseRecorder) openaiList {
		t.Helper()
		require.EqualValues(t, http.StatusOK, w.Code, "models=%d %s", w.Code, w.Body.String())
		var body openaiList
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), "body=%s", w.Body.String())
		return body
	}
	decodeGemini := func(w *httptest.ResponseRecorder) geminiList {
		t.Helper()
		require.EqualValues(t, http.StatusOK, w.Code, "gemini models=%d %s", w.Code, w.Body.String())
		var body geminiList
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), "body=%s", w.Body.String())
		return body
	}

	// Conversion off: the model is reachable natively through chat only, so the
	// OpenAI dialect lists it and the Gemini dialect must not.
	cfg, err := e.Store.RouteGatewaySettings(ctx, route)
	require.NoError(t, err)
	cfg.AllowConversion = false
	require.NoError(t, e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg))
	openai := decodeOpenAI(list("/v1/models", key))
	require.Len(t, openai.Data, 1, "openai catalog=%s", openai.Data)
	reachable := decodeGemini(list("/v1beta/models", key))
	require.Empty(t, reachable.Models, "chat-only model leaked into the gemini catalog: %+v", reachable.Models)

	// Conversion on: the chat upstream now serves the gemini client protocol, so
	// the same model is callable through generateContent and becomes visible.
	cfg, err = e.Store.RouteGatewaySettings(ctx, route)
	require.NoError(t, err)
	cfg.AllowConversion = true
	require.NoError(t, e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg))
	openai = decodeOpenAI(list("/v1/models", key))
	gemini := decodeGemini(list("/v1beta/models", key))
	require.EqualValues(t, len(openai.Data), len(gemini.Models), "catalog drifted: openai=%d gemini=%d",
		len(openai.Data), len(gemini.Models))
	for i, m := range gemini.Models {
		require.EqualValues(t, "models/"+openai.Data[i].ID, m.Name, "model %d misnamed: %+v", i, m)
		require.EqualValues(t, openai.Data[i].ID, m.Display, "model %d misnamed: %+v", i, m)
		require.EqualValues(t, "generateContent", m.Methods[0], "model %d methods: %+v", i, m)
		require.Contains(t, m.Methods, "streamGenerateContent", "model %d methods: %+v", i, m)
	}

	// Pagination is explicit: pageSize=1 must return one entry and a token that
	// yields the rest, so a client never silently sees a truncated catalog.
	first := list("/v1beta/models?pageSize=1", key)
	var firstPage struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
		Next string `json:"nextPageToken"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &firstPage); err != nil || len(firstPage.Models) != 1 {
		require.NoError(t, err, "page 1: %v %s", err, first.Body.String())
		require.EqualValues(t, 1, len(firstPage.Models), "page 1: %v %s", err, first.Body.String())
	}
	require.False(t, len(gemini.Models) > 1 && firstPage.Next == "", "pagination token missing: %s", first.Body.String())
	if firstPage.Next != "" {
		rest := list("/v1beta/models?pageSize=1&pageToken="+firstPage.Next, key)
		require.EqualValues(t, http.StatusOK, rest.Code, "page 2=%d %s", rest.Code, rest.Body.String())
		require.True(t, strings.Contains(rest.Body.String(), "models/"), "page 2=%d %s", rest.Code, rest.Body.String())
	}
	// Invalid client parameters are rejected as Gemini client errors, not as a
	// generic gateway outage.
	for _, path := range []string{"/v1beta/models?pageSize=0", "/v1beta/models?pageSize=1001", "/v1beta/models?pageToken=abc", "/v1beta/models?pageSize=abc"} {
		w := list(path, key)
		require.EqualValues(t, http.StatusBadRequest, w.Code, "%s=%d %s", path, w.Code, w.Body.String())
		var body struct {
			Error struct {
				Status string `json:"status"`
			} `json:"error"`
		}
		require.Nil(t, json.Unmarshal(w.Body.Bytes(), &body), "%s gemini error shape: %s", path, w.Body.String())
		require.EqualValues(t, "INVALID_ARGUMENT", body.Error.Status, "%s gemini error shape: %s", path, w.Body.String())
	}
	// The listing is authenticated like every other gateway route.
	if w := list("/v1beta/models", ""); w.Code != http.StatusUnauthorized {
		require.EqualValues(t, http.StatusUnauthorized, w.Code, "anonymous listing=%d %s", w.Code, w.Body.String())
	}
	if w := list("/v1beta/models", key+"x"); w.Code != http.StatusUnauthorized {
		require.EqualValues(t, http.StatusUnauthorized, w.Code, "forged key listing=%d %s", w.Code, w.Body.String())
	}
}
