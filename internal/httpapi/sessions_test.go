package httpapi

import (
	"context"
	"encoding/json"
	"time"

	"modelharbor/internal/modelpool"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSub2APIAccountVerifyConnectAndSkip(t *testing.T) {
	var models atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any
		switch r.URL.Path {
		case "/api/v1/auth/me":
			if r.Header.Get("Authorization") != "Bearer session-secret" {
				w.WriteHeader(401)
				return
			}
			data = map[string]any{"id": 42, "username": "user", "status": "active", "balance": 5}
		case "/api/v1/groups/available":
			data = []any{map[string]any{"id": 5, "name": "group", "platform": "openai", "status": "active", "subscription_type": "standard", "rate_multiplier": 1}}
		case "/api/v1/groups/rates":
			data = map[string]any{}
		case "/api/v1/usage/dashboard/stats":
			data = map[string]any{"today_actual_cost": 0, "total_actual_cost": 0, "today_cost": 0, "total_cost": 0, "today_requests": 0, "total_requests": 0, "today_tokens": 0, "total_tokens": 0}
		case "/api/v1/keys":
			// A key without a group has no verifiable billing mode, so the worker
			// refuses to spend money on it; discovery therefore needs a real group.
			data = map[string]any{"items": []any{map[string]any{"id": 1, "user_id": 42, "name": "key", "key": "sk-import-secret", "status": "active", "group_id": 5, "quota": 0, "quota_used": 0}}, "total": 1, "page": 1, "page_size": 100, "pages": 1}
		case "/v1/models":
			models.Add(1)
			w.Write([]byte(`{"data":[{"id":"model"}]}`))
			return
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	defer upstream.Close()
	h, store := handler(t)
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": upstream.URL})
	post(h, "/api/v1/admin/sites", string(body))
	base := "/api/v1/admin/sites/1/accounts"
	if w := request(h, "POST", base+"/verify", `{"accessToken":"session-secret"}`, false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := post(h, base+"/verify", `{"accessToken":"session-secret"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"id":42`) || strings.Contains(w.Body.String(), "session-secret") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := post(h, base+"/connect", `{"accessToken":"bad-token","skipModelFetch":true}`); w.Code != 400 {
		t.Fatal("skip bypassed auth", w.Code)
	}
	if w := post(h, base+"/connect", `{"accessToken":"session-secret","skipModelFetch":true,"refreshToken":"refresh-secret","tokenExpiresAt":253402300799000}`); w.Code != 201 || !strings.Contains(w.Body.String(), `"initialized":true`) || !strings.Contains(w.Body.String(), `"modelInitialization":"skipped_first_check"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := modelpool.New(store).TickFirst(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if models.Load() != 0 {
		t.Fatal("skip fetched models through fast queue")
	}
	// A separate site permits a second connection to the same upstream user.
	post(h, "/api/v1/admin/sites", string(body))
	if w := post(h, "/api/v1/admin/sites/2/accounts/connect", `{"accessToken":"session-secret"}`); w.Code != 201 || !strings.Contains(w.Body.String(), `"modelInitialization":"background_first_check"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if models.Load() != 0 {
		t.Fatal("HTTP request synchronously fetched models")
	}
	if err := modelpool.New(store).TickFirst(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if models.Load() != 1 {
		t.Fatal("independent worker failed to fetch first catalog", models.Load())
	}
	if w := post(h, base+"/connect", `{"name":"duplicate","accessToken":"session-secret"}`); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request(h, "GET", "/api/v1/admin/accounts/1/session", "", true); w.Code != 200 || strings.Contains(w.Body.String(), "refresh-secret") || !strings.Contains(w.Body.String(), `"hasRefreshToken":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
}
