package platform

import (
	"context"
	"encoding/json"
	"modelharbor/internal/domain"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestVerifyAndRefreshSub2APISession(t *testing.T) {
	var gotRefresh string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/me" {
			if r.Header.Get("Authorization") != "Bearer access-token" {
				t.Error("auth header")
			}
			w.Write([]byte(`{"code":0,"data":{"id":42,"username":"","balance":1.5,"status":"active"}}`))
			return
		}
		if r.URL.Path == "/api/v1/auth/refresh" {
			var req struct {
				Refresh string `json:"refresh_token"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			gotRefresh = req.Refresh
			w.Write([]byte(`{"code":0,"data":{"access_token":"next-access","refresh_token":"next-refresh","expires_in":3600,"token_type":"Bearer"}}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	site := domain.Site{BaseURL: srv.URL}
	p, err := VerifySub2APISession(context.Background(), site, "access-token")
	if err != nil || p.ID != 42 || p.Username != "" {
		t.Fatal(p, err)
	}
	next, err := RefreshSub2APISession(context.Background(), site, "refresh-token")
	if err != nil || gotRefresh != "refresh-token" || next.AccessToken != "next-access" || next.RefreshToken != "next-refresh" {
		t.Fatal(next, err, gotRefresh)
	}
}
func TestVerifyRejectsInvalidSessionIdentity(t *testing.T) {
	for _, body := range []string{`{"code":0,"data":{"id":0,"username":"u","balance":1,"status":"active"}}`, `{"code":0,"data":{"id":1,"username":"u","status":"active"}}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }))
		_, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: srv.URL}, "access-token")
		srv.Close()
		if err == nil {
			t.Fatal("accepted invalid identity", body)
		}
	}
}
