package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 会话校验/续期测试（docs/plan-m4.md §4，FR-UP-009/021~025）。
// 上游由 httptest 自建；wire 字段使用 Sub2API 的 snake_case（与 mockupstream 一致）。

type sessionRequestRecord struct {
	Method        string
	Path          string
	Authorization string
	ContentType   string
	Accept        string
	UserAgent     string
	Body          string
}

type sessionTestServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []sessionRequestRecord
}

func (s *sessionTestServer) Requests() []sessionRequestRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sessionRequestRecord(nil), s.requests...)
}

func newSessionTestServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, body string)) *sessionTestServer {
	t.Helper()
	ts := &sessionTestServer{}
	ts.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		ts.mu.Lock()
		ts.requests = append(ts.requests, sessionRequestRecord{
			Method:        r.Method,
			Path:          r.URL.Path,
			Authorization: r.Header.Get("Authorization"),
			ContentType:   r.Header.Get("Content-Type"),
			Accept:        r.Header.Get("Accept"),
			UserAgent:     r.Header.Get("User-Agent"),
			Body:          string(raw),
		})
		ts.mu.Unlock()
		handler(w, r, string(raw))
	}))
	t.Cleanup(ts.srv.Close)
	return ts
}

// newBlockingUpstream 返回一个永远不响应的上游；测试结束时通过 release 让 handler 退出，
// 避免 httptest.Server.Close 等待被挂起的连接（POST 请求带 body 时尤其需要）。
func newBlockingUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.Body.Close()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	return srv
}

func TestValidSessionSecret(t *testing.T) {
	valid := []string{
		"access-token",
		"abc def",
		"sk-abc_123",
		strings.Repeat("a", managementMaxSecretLen),
	}
	for _, s := range valid {
		if !ValidSessionSecret(s) {
			t.Fatalf("ValidSessionSecret(%q) = false, want true", s)
		}
	}
	invalid := []string{
		"",
		"   ",
		" leading",
		"trailing ",
		"bad\ntoken",
		"bad\rtoken",
		"bad\x00token",
		strings.Repeat("a", managementMaxSecretLen+1),
	}
	for _, s := range invalid {
		if ValidSessionSecret(s) {
			t.Fatalf("ValidSessionSecret(%q) = true, want false", s)
		}
	}
}

func TestVerifyAndRefreshSub2APISession(t *testing.T) {
	ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, body string) {
		switch r.URL.Path {
		case "/api/v1/auth/me":
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer access-token" {
				t.Errorf("unexpected verify request: %s auth=%q", r.Method, r.Header.Get("Authorization"))
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"code":0,"data":{"id":42,"username":"","balance":1.5,"status":"active"}}`)
		case "/api/v1/auth/refresh":
			if r.Method != http.MethodPost {
				t.Errorf("refresh method = %s", r.Method)
			}
			// /auth/refresh 不带 Authorization（FR-UP-025）。
			if r.Header.Get("Authorization") != "" {
				t.Errorf("refresh carried authorization %q", r.Header.Get("Authorization"))
			}
			fmt.Fprint(w, `{"code":0,"data":{"access_token":"next-access","refresh_token":"next-refresh","expires_in":3600,"token_type":"Bearer"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	site := domain.Site{BaseURL: ts.srv.URL}

	profile, err := VerifySub2APISession(context.Background(), site, "access-token")
	if err != nil {
		t.Fatalf("VerifySub2APISession: %v", err)
	}
	if profile.ID != 42 || profile.Username != "" || profile.Balance == nil || *profile.Balance != 1.5 || profile.Status != "active" {
		t.Fatalf("profile = %+v", profile)
	}

	next, err := RefreshSub2APISession(context.Background(), site, "refresh-token")
	if err != nil {
		t.Fatalf("RefreshSub2APISession: %v", err)
	}
	if next.AccessToken != "next-access" || next.RefreshToken != "next-refresh" || next.ExpiresIn != 3600 || next.TokenType != "Bearer" {
		t.Fatalf("refreshed = %+v", next)
	}

	reqs := ts.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %+v", reqs)
	}
	verifyReq, refreshReq := reqs[0], reqs[1]
	if verifyReq.Path != "/api/v1/auth/me" || verifyReq.Authorization != "Bearer access-token" ||
		verifyReq.Accept != "application/json" || verifyReq.UserAgent != "modelharbor" {
		t.Fatalf("verify request = %+v", verifyReq)
	}
	if refreshReq.Path != "/api/v1/auth/refresh" || refreshReq.ContentType != "application/json" ||
		refreshReq.Accept != "application/json" {
		t.Fatalf("refresh request = %+v", refreshReq)
	}
	var payload struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal([]byte(refreshReq.Body), &payload); err != nil || payload.RefreshToken != "refresh-token" {
		t.Fatalf("refresh body = %q, err = %v", refreshReq.Body, err)
	}
}

func TestVerifySub2APISessionAcceptsValidProfiles(t *testing.T) {
	cases := []struct {
		name string
		data string
	}{
		{name: "active with zero balance", data: `{"id":1,"balance":0,"status":"active"}`},
		{name: "disabled account reported to caller", data: `{"id":2,"username":"u","balance":-1.5,"status":"disabled"}`},
		{name: "max username length", data: fmt.Sprintf(`{"id":3,"username":%q,"balance":1,"status":"active"}`, strings.Repeat("u", 200))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				fmt.Fprintf(w, `{"code":0,"data":%s}`, tc.data)
			})
			profile, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "access-token")
			if err != nil {
				t.Fatalf("VerifySub2APISession: %v", err)
			}
			if profile.ID <= 0 || profile.Balance == nil || profile.Status == "" {
				t.Fatalf("profile = %+v", profile)
			}
		})
	}
}

func TestVerifyRejectsInvalidSessionIdentity(t *testing.T) {
	bodies := []string{
		`{"id":0,"username":"u","balance":1,"status":"active"}`,
		`{"id":-1,"username":"u","balance":1,"status":"active"}`,
		`{"id":1,"username":"u","status":"active"}`,
		`{"id":1,"username":"u","balance":null,"status":"active"}`,
		`{"id":1,"username":"u","balance":"1","status":"active"}`,
		`{"id":1,"username":"u","balance":1}`,
		`{"id":1,"username":"u","balance":1,"status":"suspended"}`,
		`{"id":1,"username":"u","balance":1,"status":""}`,
		// 用户名超过 200 字节。
		fmt.Sprintf(`{"id":1,"username":%q,"balance":1,"status":"active"}`, strings.Repeat("u", 201)),
	}
	for i, body := range bodies {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				fmt.Fprintf(w, `{"code":0,"data":%s}`, body)
			})
			profile, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "access-token")
			if err == nil {
				t.Fatalf("accepted invalid identity: %+v", profile)
			}
			if profile.ID != 0 || profile.Balance != nil || profile.Status != "" {
				t.Fatalf("returned partial profile on error: %+v", profile)
			}
			if strings.Contains(err.Error(), "access-token") {
				t.Fatalf("error leaked credential: %v", err)
			}
		})
	}
}

func TestVerifySub2APISessionStatusMapping(t *testing.T) {
	t.Run("401 unauthorized", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		_, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: srv.URL}, "access-token")
		if !errors.Is(err, ErrManagementUnauthorized) {
			t.Fatalf("err = %v, want ErrManagementUnauthorized", err)
		}
	})

	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway} {
		t.Run(fmt.Sprintf("HTTP %d is outcome unknown", status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"code":1,"message":"upstream secret body"}`))
			}))
			defer srv.Close()
			_, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: srv.URL}, "access-token")
			if !errors.Is(err, ErrSessionOutcomeUnknown) {
				t.Fatalf("err = %v, want ErrSessionOutcomeUnknown", err)
			}
			if strings.Contains(err.Error(), "upstream secret body") {
				t.Fatalf("error leaked upstream body: %v", err)
			}
		})
	}

	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests} {
		t.Run(fmt.Sprintf("HTTP %d is rejected", status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			}))
			defer srv.Close()
			_, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: srv.URL}, "access-token")
			if err == nil || errors.Is(err, ErrManagementUnauthorized) || errors.Is(err, ErrSessionOutcomeUnknown) {
				t.Fatalf("err = %v, want explicit rejection", err)
			}
		})
	}

	t.Run("redirect not followed", func(t *testing.T) {
		var targetCalls atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetCalls.Add(1)
		}))
		defer target.Close()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusFound)
		}))
		defer srv.Close()
		_, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: srv.URL}, "access-token")
		if !errors.Is(err, ErrSessionOutcomeUnknown) {
			t.Fatalf("err = %v, want ErrSessionOutcomeUnknown", err)
		}
		if targetCalls.Load() != 0 {
			t.Fatalf("redirect followed: target calls = %d", targetCalls.Load())
		}
	})

	malformed := []struct {
		name string
		body string
	}{
		{name: "not json", body: "not json"},
		{name: "empty body", body: ""},
		{name: "missing code", body: `{"data":{"id":1,"balance":1,"status":"active"}}`},
		{name: "nonzero code", body: `{"code":1,"data":{"id":1,"balance":1,"status":"active"}}`},
		{name: "null data", body: `{"code":0,"data":null}`},
		{name: "array data", body: `{"code":0,"data":[]}`},
		{name: "oversized body", body: strings.Repeat("x", managementResponseLimit+1)},
	}
	for _, tc := range malformed {
		t.Run("malformed/"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			_, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: srv.URL}, "access-token")
			if !errors.Is(err, ErrSessionOutcomeUnknown) {
				t.Fatalf("err = %v, want ErrSessionOutcomeUnknown", err)
			}
		})
	}

	t.Run("invalid access inputs never reach upstream", func(t *testing.T) {
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
			t.Error("upstream called for invalid input")
		})
		for _, access := range []string{"", " ", " leading", "trailing ", "bad\ntoken", strings.Repeat("a", managementMaxSecretLen+1)} {
			if _, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: ts.srv.URL}, access); err == nil {
				t.Fatalf("accepted invalid access %q", access)
			}
		}
		if len(ts.Requests()) != 0 {
			t.Fatalf("invalid input reached upstream: %+v", ts.Requests())
		}
	})

	t.Run("invalid site and network failure", func(t *testing.T) {
		if _, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: "ftp://example.com"}, "access-token"); err == nil {
			t.Fatal("accepted invalid site URL")
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := srv.URL
		srv.Close()
		if _, err := VerifySub2APISession(context.Background(), domain.Site{BaseURL: url}, "access-token"); !errors.Is(err, ErrSessionOutcomeUnknown) {
			t.Fatalf("err = %v, want ErrSessionOutcomeUnknown", err)
		}
	})
}

func TestRefreshSub2APISessionValidBoundaries(t *testing.T) {
	cases := []struct {
		name   string
		data   string
		expire int64
	}{
		{name: "minimum expiry", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":1,"token_type":"Bearer"}`, expire: 1},
		{name: "maximum expiry", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":31536000,"token_type":"Bearer"}`, expire: 31536000},
		{name: "lowercase bearer accepted", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":3600,"token_type":"bearer"}`, expire: 3600},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				fmt.Fprintf(w, `{"code":0,"data":%s}`, tc.data)
			})
			next, err := RefreshSub2APISession(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "refresh-token")
			if err != nil {
				t.Fatalf("RefreshSub2APISession: %v", err)
			}
			if next.AccessToken != "next-access" || next.RefreshToken != "next-refresh" || next.ExpiresIn != tc.expire {
				t.Fatalf("refreshed = %+v", next)
			}
		})
	}
}

// 200 但新凭据不完整/不合规：可能已轮换，必须按"结果未知"处理（FR-UP-025）。
func TestRefreshSub2APISessionRejectsInvalidTokenPayloads(t *testing.T) {
	bodies := []struct {
		name string
		data string
	}{
		{name: "empty object", data: `{}`},
		{name: "empty access token", data: `{"access_token":"","refresh_token":"next-refresh","expires_in":3600,"token_type":"Bearer"}`},
		{name: "empty refresh token", data: `{"access_token":"next-access","refresh_token":"","expires_in":3600,"token_type":"Bearer"}`},
		{name: "whitespace access token", data: `{"access_token":" next-access","refresh_token":"next-refresh","expires_in":3600,"token_type":"Bearer"}`},
		{name: "whitespace refresh token", data: `{"access_token":"next-access","refresh_token":"next-refresh ","expires_in":3600,"token_type":"Bearer"}`},
		{name: "expires_in zero", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":0,"token_type":"Bearer"}`},
		{name: "expires_in negative", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":-1,"token_type":"Bearer"}`},
		{name: "expires_in over 365d", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":31536001,"token_type":"Bearer"}`},
		{name: "expires_in missing", data: `{"access_token":"next-access","refresh_token":"next-refresh","token_type":"Bearer"}`},
		{name: "expires_in string", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":"3600","token_type":"Bearer"}`},
		{name: "expires_in fractional", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":3600.5,"token_type":"Bearer"}`},
		{name: "token_type MAC", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":3600,"token_type":"MAC"}`},
		{name: "token_type missing", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":3600}`},
		{name: "token_type empty", data: `{"access_token":"next-access","refresh_token":"next-refresh","expires_in":3600,"token_type":""}`},
	}
	for _, tc := range bodies {
		t.Run(tc.name, func(t *testing.T) {
			ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				fmt.Fprintf(w, `{"code":0,"data":%s}`, tc.data)
			})
			next, err := RefreshSub2APISession(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "refresh-token")
			if !errors.Is(err, ErrSessionOutcomeUnknown) {
				t.Fatalf("err = %v, want ErrSessionOutcomeUnknown", err)
			}
			if next.AccessToken != "" || next.RefreshToken != "" || next.ExpiresIn != 0 || next.TokenType != "" {
				t.Fatalf("returned partial session on unknown outcome: %+v", next)
			}
			for _, leak := range []string{"next-access", "next-refresh", "refresh-token"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error leaked %q: %v", leak, err)
				}
			}
		})
	}
}

func TestRefreshSub2APISessionStatusMapping(t *testing.T) {
	run := func(t *testing.T, handler http.HandlerFunc) (RefreshedSession, error) {
		t.Helper()
		srv := httptest.NewServer(handler)
		defer srv.Close()
		return RefreshSub2APISession(context.Background(), domain.Site{BaseURL: srv.URL}, "refresh-token")
	}

	t.Run("401 unauthorized", func(t *testing.T) {
		_, err := run(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
		if !errors.Is(err, ErrManagementUnauthorized) {
			t.Fatalf("err = %v, want ErrManagementUnauthorized", err)
		}
	})
	t.Run("5xx outcome unknown", func(t *testing.T) {
		_, err := run(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
		if !errors.Is(err, ErrSessionOutcomeUnknown) {
			t.Fatalf("err = %v, want ErrSessionOutcomeUnknown", err)
		}
	})
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(fmt.Sprintf("HTTP %d rejected", status), func(t *testing.T) {
			_, err := run(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
			if err == nil || errors.Is(err, ErrManagementUnauthorized) || errors.Is(err, ErrSessionOutcomeUnknown) {
				t.Fatalf("err = %v, want explicit rejection", err)
			}
		})
	}
	t.Run("redirect outcome unknown without following", func(t *testing.T) {
		var targetCalls atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetCalls.Add(1)
		}))
		defer target.Close()
		_, err := run(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		})
		if !errors.Is(err, ErrSessionOutcomeUnknown) {
			t.Fatalf("err = %v, want ErrSessionOutcomeUnknown", err)
		}
		if targetCalls.Load() != 0 {
			t.Fatalf("redirect followed: target calls = %d", targetCalls.Load())
		}
	})
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "not json", body: "not json"},
		{name: "missing code", body: `{"data":{"access_token":"a","refresh_token":"b","expires_in":3600,"token_type":"Bearer"}}`},
		{name: "nonzero code", body: `{"code":1,"data":{"access_token":"a","refresh_token":"b","expires_in":3600,"token_type":"Bearer"}}`},
		{name: "null data", body: `{"code":0,"data":null}`},
		{name: "oversized body", body: strings.Repeat("x", managementResponseLimit+1)},
	} {
		t.Run("malformed/"+tc.name, func(t *testing.T) {
			_, err := run(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			})
			if !errors.Is(err, ErrSessionOutcomeUnknown) {
				t.Fatalf("err = %v, want ErrSessionOutcomeUnknown", err)
			}
		})
	}
	t.Run("timeout is outcome unknown", func(t *testing.T) {
		blocked := newBlockingUpstream(t)
		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := RefreshSub2APISession(ctx, domain.Site{BaseURL: blocked.URL}, "refresh-token")
		if !errors.Is(err, ErrSessionOutcomeUnknown) {
			t.Fatalf("err = %v, want ErrSessionOutcomeUnknown", err)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("timeout took too long: %v", time.Since(start))
		}
	})
	t.Run("invalid refresh inputs never reach upstream", func(t *testing.T) {
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
			t.Error("upstream called for invalid input")
		})
		for _, refresh := range []string{"", " ", " leading", "trailing ", "bad\ntoken", strings.Repeat("a", managementMaxSecretLen+1)} {
			if _, err := RefreshSub2APISession(context.Background(), domain.Site{BaseURL: ts.srv.URL}, refresh); err == nil {
				t.Fatalf("accepted invalid refresh %q", refresh)
			}
		}
		if len(ts.Requests()) != 0 {
			t.Fatalf("invalid input reached upstream: %+v", ts.Requests())
		}
	})
}

// 类型 JSON 字段以 plan-m4 §4 为准：RefreshedSession 输出 camelCase，上游 wire 为 snake_case。
func TestSessionTypesJSONShape(t *testing.T) {
	raw, err := json.Marshal(RefreshedSession{AccessToken: "a", RefreshToken: "r", ExpiresIn: 10, TokenType: "Bearer"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, key := range []string{`"accessToken"`, `"refreshToken"`, `"expiresIn"`, `"tokenType"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("RefreshedSession JSON missing %s: %s", key, raw)
		}
	}
	if strings.Contains(string(raw), "access_token") || strings.Contains(string(raw), "refresh_token") {
		t.Fatalf("RefreshedSession JSON used snake_case: %s", raw)
	}

	raw, err = json.Marshal(SessionProfile{ID: 7, Username: "u", Balance: nil, Status: "active"})
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	for _, key := range []string{`"id":7`, `"username":"u"`, `"balance":null`, `"status":"active"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("SessionProfile JSON missing %s: %s", key, raw)
		}
	}
}
