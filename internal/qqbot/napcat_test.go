package qqbot

import (
 "context"
 "encoding/json"
 "errors"
 "net/http"
 "net/http/httptest"
 "strings"
 "testing"
)

func TestDisabledAndURLValidation(t *testing.T) {
 c, err := New("", "")
 if err != nil || c.Enabled() { t.Fatal("expected disabled channel", err) }
 if _, err := c.Discover(context.Background()); !errors.Is(err, ErrDisabled) { t.Fatal(err) }
 if _, err := c.SendText(context.Background(), Target{}, "hello"); !errors.Is(err, ErrDisabled) { t.Fatal(err) }
 for _, raw := range []string{"ws://localhost:3001", "http://user:pass@localhost", "http://localhost?token=x", "http://localhost#secret", "http://localhost?", "garbage"} {
  if _, err := New(raw, ""); err == nil { t.Errorf("accepted %q", raw) }
 }
 if _, err := New("http://localhost:3000", "bad\ntoken"); err == nil { t.Fatal("accepted token newline") }
}

func TestDiscoverAndSend(t *testing.T) {
 var actions []string
 srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
  if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer secret" { t.Error("wrong request headers/method") }
  actions = append(actions, r.URL.Path)
  switch r.URL.Path {
  case "/api/get_login_info": _, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"user_id":12345,"nickname":"bot"}}`))
  case "/api/get_friend_list": _, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":[{"user_id":67890,"nickname":"friend","remark":"test"}]}`))
  case "/api/get_group_list": _, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":[{"group_id":9988,"group_name":"group"}]}`))
  case "/api/send_private_msg", "/api/send_group_msg":
   var in map[string]any
   if err := json.NewDecoder(r.Body).Decode(&in); err != nil { t.Error(err) }
   if in["message"] != "[CQ:at,qq=all] hello" || in["auto_escape"] != true { t.Errorf("plain text protection missing: %v", in) }
   if r.URL.Path == "/api/send_private_msg" && in["user_id"] != float64(67890) { t.Error(in) }
   if r.URL.Path == "/api/send_group_msg" && in["group_id"] != float64(67890) { t.Error(in) }
   _, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"message_id":-42}}`))
  default: t.Error("unexpected action", r.URL.Path); w.WriteHeader(404)
  }
 }))
 defer srv.Close()
 c, err := New(srv.URL+"/api/", "secret")
 if err != nil { t.Fatal(err) }
 d, err := c.Discover(context.Background())
 if err != nil || d.Account.UserID != 12345 || len(d.Friends) != 1 || len(d.Groups) != 1 { t.Fatal(d, err) }
 if len(actions) != 3 { t.Fatal("discovery sent messages", actions) }
 for _, kind := range []string{"private", "group"} {
  receipt, err := c.SendText(context.Background(), Target{Type:kind, ID:"67890"}, "[CQ:at,qq=all] hello")
  if err != nil || receipt.MessageID != -42 { t.Fatal(receipt, err) }
 }
}

func TestSendValidation(t *testing.T) {
 c, _ := New("http://127.0.0.1:1", "")
 for _, target := range []Target{{"all", "123"}, {"group", "0"}, {"group", "-1"}, {"private", "001"}, {"private", "abc"}} {
  if _, err := c.SendText(context.Background(), target, "hi"); err == nil { t.Error(target) }
 }
 for _, text := range []string{"", " \n", strings.Repeat("x", 16001)} {
  if _, err := c.SendText(context.Background(), Target{"group", "123"}, text); err == nil { t.Fatal("accepted invalid message") }
 }
}

func TestBadResponsesAndNoRetry(t *testing.T) {
 for _, body := range []string{
  `{"status":"failed","retcode":100,"message":"secret"}`,
  `{"status":"async","retcode":1,"data":{"message_id":1}}`,
  `{"status":"ok","data":{"message_id":1}}`,
  `{"status":"ok","retcode":0,"data":null}`,
  `{"status":"ok","retcode":0,"data":{}}`,
  `{"status":"ok","retcode":0,"data":{"message_id":"bad"}}`,
  `invalid secret`, strings.Repeat("x", 4*1024*1024+1),
 } {
  t.Run("response", func(t *testing.T) {
   calls := 0
   srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; _, _ = w.Write([]byte(body)) }))
   defer srv.Close()
   c, _ := New(srv.URL, "secret")
   _, err := c.SendText(context.Background(), Target{"private", "123"}, "secret message")
   if err == nil || strings.Contains(err.Error(), "secret") || calls != 1 { t.Fatalf("err=%v calls=%d", err, calls) }
  })
 }
}

func TestRedirectNotFollowed(t *testing.T) {
 calls := 0
 destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
 defer destination.Close()
 source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, destination.URL, 307) }))
 defer source.Close()
 c, _ := New(source.URL, "secret")
 if _, err := c.Discover(context.Background()); err == nil || calls != 0 { t.Fatal("redirect followed", err) }
}

func TestHTTPFailure(t *testing.T) {
 for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
  srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); _, _ = w.Write([]byte("secret upstream error")) }))
  c, _ := New(srv.URL, "secret")
  _, err := c.Discover(context.Background())
  srv.Close()
  if err == nil || strings.Contains(err.Error(), "secret") { t.Fatal(err) }
 }
}

func TestCanceledContext(t *testing.T) {
 c, _ := New("http://127.0.0.1:1", "")
 ctx, cancel := context.WithCancel(context.Background()); cancel()
 if _, err := c.Discover(ctx); !errors.Is(err, context.Canceled) { t.Fatal(err) }
}
