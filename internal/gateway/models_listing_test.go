package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A Gemini SDK calls /v1beta/models before generateContent. Without this
// dialect the client cannot start, so the route must answer with the same
// catalog /v1/models exposes, shaped as ListModels.
func TestGeminiModelListingSharesCatalogAndPaginates(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("model listing reached generation") }, 1)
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
	openai := list("/v1/models", key)
	if openai.Code != http.StatusOK {
		t.Fatalf("models=%d %s", openai.Code, openai.Body.String())
	}
	var openaiBody struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(openai.Body.Bytes(), &openaiBody); err != nil || len(openaiBody.Data) == 0 {
		t.Fatalf("decode=%v %s", err, openai.Body.String())
	}
	gemini := list("/v1beta/models", key)
	if gemini.Code != http.StatusOK {
		t.Fatalf("gemini models=%d %s", gemini.Code, gemini.Body.String())
	}
	var geminiBody struct {
		Models []struct {
			Name    string   `json:"name"`
			Display string   `json:"displayName"`
			Methods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
		Next string `json:"nextPageToken"`
	}
	if err := json.Unmarshal(gemini.Body.Bytes(), &geminiBody); err != nil {
		t.Fatalf("decode=%v %s", err, gemini.Body.String())
	}
	if len(geminiBody.Models) != len(openaiBody.Data) {
		t.Fatalf("catalog drifted: openai=%d gemini=%d", len(openaiBody.Data), len(geminiBody.Models))
	}
	for i, m := range geminiBody.Models {
		if m.Name != "models/"+openaiBody.Data[i].ID || !strings.HasPrefix(m.Name, "models/") || m.Display != openaiBody.Data[i].ID {
			t.Fatalf("model %d misnamed: %+v", i, m)
		}
		if len(m.Methods) != 2 || m.Methods[0] != "generateContent" {
			t.Fatalf("model %d methods: %+v", i, m)
		}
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
		t.Fatalf("page 1: %v %s", err, first.Body.String())
	}
	if len(openaiBody.Data) > 1 && firstPage.Next == "" {
		t.Fatalf("pagination token missing: %s", first.Body.String())
	}
	if firstPage.Next != "" {
		rest := list("/v1beta/models?pageSize=1&pageToken="+firstPage.Next, key)
		if rest.Code != http.StatusOK || !strings.Contains(rest.Body.String(), "models/") {
			t.Fatalf("page 2=%d %s", rest.Code, rest.Body.String())
		}
	}
	// Invalid client parameters are rejected as Gemini client errors, not as a
	// generic gateway outage.
	for _, path := range []string{"/v1beta/models?pageSize=0", "/v1beta/models?pageSize=1001", "/v1beta/models?pageToken=abc", "/v1beta/models?pageSize=abc"} {
		w := list(path, key)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s=%d %s", path, w.Code, w.Body.String())
		}
		var body struct {
			Error struct {
				Status string `json:"status"`
			} `json:"error"`
		}
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Status != "INVALID_ARGUMENT" {
			t.Fatalf("%s gemini error shape: %s", path, w.Body.String())
		}
	}
	// The listing is authenticated like every other gateway route.
	if w := list("/v1beta/models", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous listing=%d %s", w.Code, w.Body.String())
	}
	if w := list("/v1beta/models", key+"x"); w.Code != http.StatusUnauthorized {
		t.Fatalf("forged key listing=%d %s", w.Code, w.Body.String())
	}
}
