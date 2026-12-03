package httpapi

import (
 "net/http"
 "net/http/httptest"
 "strings"
 "testing"

 "modelharbor/internal/qqbot"
 "modelharbor/internal/secure"
)

func TestQQBotAdminRoutes(t *testing.T) {
 h, _ := handler(t)
 for _, endpoint := range []struct{ method, path string }{{"GET", "/api/v1/admin/qqbot"}, {"POST", "/api/v1/admin/qqbot/discover"}} {
  if w := call(h, endpoint.method, endpoint.path, "", ""); w.Code != http.StatusUnauthorized { t.Fatal(w.Code) }
 }
 if w := call(h, "GET", "/api/v1/admin/qqbot", "", "test-admin-token"); w.Code != 200 || !strings.Contains(w.Body.String(), `"enabled":false`) { t.Fatal(w.Code, w.Body.String()) }
 if w := call(h, "POST", "/api/v1/admin/qqbot/discover", "", "test-admin-token"); w.Code != 409 { t.Fatal(w.Code) }
}

func TestQQBotDiscoveryAPI(t *testing.T) {
 calls := 0
 upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
  calls++
  switch r.URL.Path {
  case "/get_login_info": _, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"user_id":123,"nickname":"bot"}}`))
  case "/get_friend_list", "/get_group_list": _, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":[]}`))
  default: t.Error("unexpected action", r.URL.Path)
  }
 }))
 defer upstream.Close()
 bot, _ := qqbot.New(upstream.URL, "super-secret")
 h := (&Server{QQBot:bot, TokenHash:secure.Hash("admin")}).Handler()
 w := call(h, "POST", "/api/v1/admin/qqbot/discover", "", "admin")
 if w.Code != 200 || calls != 3 || strings.Contains(w.Body.String(), "super-secret") { t.Fatal(w.Code, calls, w.Body.String()) }
}

func TestQQBotDiscoveryErrorRedacted(t *testing.T) {
 upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
  _, _ = w.Write([]byte(`{"status":"failed","retcode":1,"message":"super-secret"}`))
 }))
 defer upstream.Close()
 bot, _ := qqbot.New(upstream.URL, "super-secret")
 h := (&Server{QQBot:bot, TokenHash:secure.Hash("admin")}).Handler()
 w := call(h, "POST", "/api/v1/admin/qqbot/discover", "", "admin")
 if w.Code != 502 || strings.Contains(w.Body.String(), "super-secret") { t.Fatal(w.Code, w.Body.String()) }
}
