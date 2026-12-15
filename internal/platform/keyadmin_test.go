package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 上游 Key 写回测试（docs/plan-m4.md §4，FR-UP-026/027/033）。
// 复用 session_test.go 的请求记录服务器（newSessionTestServer）。

func keyTestStringPtr(v string) *string  { return &v }
func keyTestFloatPtr(v float64) *float64 { return &v }
func keyTestMap(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("invalid request body %q: %v", body, err)
	}
	return m
}

// validate 必须规范化接收者本身：去掉首尾空白后的名称要进入 payload()。
func TestKeyPatchValidateTrimsNameForPayload(t *testing.T) {
	name := "  renamed key  "
	patch := KeyPatch{Name: &name}
	if err := patch.validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if got := patch.payload()["name"]; got != "renamed key" {
		t.Fatalf("payload name = %v", got)
	}
	if patch.Name == nil || *patch.Name != "renamed key" {
		t.Fatalf("validated patch name = %v", patch.Name)
	}

	valid := []KeyPatch{
		{Status: keyTestStringPtr("active")},
		{Status: keyTestStringPtr("inactive")},
		{Quota: keyTestFloatPtr(0)},
		{Quota: keyTestFloatPtr(1e9)},
		{ExpiresAt: keyTestStringPtr("")},
		{ExpiresAt: keyTestStringPtr("2027-01-02T03:04:05Z")},
		{Name: keyTestStringPtr("x"), Status: keyTestStringPtr("inactive"), Quota: keyTestFloatPtr(5), ExpiresAt: keyTestStringPtr("2027-01-02T03:04:05+08:00")},
	}
	for i, p := range valid {
		if err := p.validate(); err != nil {
			t.Fatalf("valid patch[%d] rejected: %v", i, err)
		}
	}

	longName := strings.Repeat("n", managementMaxKeyNameBytes+1)
	invalid := []struct {
		name  string
		patch KeyPatch
	}{
		{name: "no fields", patch: KeyPatch{}},
		{name: "empty name", patch: KeyPatch{Name: keyTestStringPtr("")}},
		{name: "blank name", patch: KeyPatch{Name: keyTestStringPtr("   ")}},
		{name: "long name", patch: KeyPatch{Name: &longName}},
		{name: "newline name", patch: KeyPatch{Name: keyTestStringPtr("bad\nname")}},
		{name: "control name", patch: KeyPatch{Name: keyTestStringPtr("bad\x00name")}},
		{name: "unknown status", patch: KeyPatch{Status: keyTestStringPtr("paused")}},
		{name: "empty status", patch: KeyPatch{Status: keyTestStringPtr("")}},
		{name: "uppercase status", patch: KeyPatch{Status: keyTestStringPtr("ACTIVE")}},
		{name: "negative quota", patch: KeyPatch{Quota: keyTestFloatPtr(-0.01)}},
		{name: "quota over limit", patch: KeyPatch{Quota: keyTestFloatPtr(1e9 + 1)}},
		{name: "NaN quota", patch: KeyPatch{Quota: keyTestFloatPtr(math.NaN())}},
		{name: "infinite quota", patch: KeyPatch{Quota: keyTestFloatPtr(math.Inf(1))}},
		{name: "bad expiry", patch: KeyPatch{ExpiresAt: keyTestStringPtr("tomorrow")}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.patch
			if err := p.validate(); err == nil {
				t.Fatalf("accepted invalid patch: %+v", tc.patch)
			}
		})
	}

	// 只发送显式字段；ExpiresAt 空串必须原样下发（清除到期时间）。
	partial := KeyPatch{ExpiresAt: keyTestStringPtr("")}
	body := partial.payload()
	if len(body) != 1 || body["expires_at"] != "" {
		t.Fatalf("partial payload = %#v", body)
	}
	full := KeyPatch{
		Name: keyTestStringPtr("n"), Status: keyTestStringPtr("active"),
		Quota: keyTestFloatPtr(1.5), ExpiresAt: keyTestStringPtr("2027-01-02T03:04:05Z"),
	}
	body = full.payload()
	if len(body) != 4 || body["name"] != "n" || body["status"] != "active" || body["quota"] != 1.5 ||
		body["expires_at"] != "2027-01-02T03:04:05Z" {
		t.Fatalf("full payload = %#v", body)
	}
}

func TestVerifySub2APIKeyIdentity(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		data     string
		localID  int64
		localKey string
		wantErr  bool
		wantGone bool
	}{
		{name: "valid", status: http.StatusOK, data: `{"id":17,"key":"actual-secret"}`, localID: 17, localKey: "actual-secret"},
		{name: "wrong id", status: http.StatusOK, data: `{"id":18,"key":"actual-secret"}`, localID: 17, localKey: "actual-secret", wantErr: true},
		{name: "wrong key", status: http.StatusOK, data: `{"id":17,"key":"another-secret"}`, localID: 17, localKey: "actual-secret", wantErr: true},
		{name: "masked remote key", status: http.StatusOK, data: `{"id":17,"key":"actual-***"}`, localID: 17, localKey: "actual-secret", wantErr: true},
		{name: "missing remote key", status: http.StatusOK, data: `{"id":17}`, localID: 17, localKey: "actual-secret", wantErr: true},
		{name: "empty local key", status: http.StatusOK, data: `{"id":17,"key":"actual-secret"}`, localID: 17, localKey: "", wantErr: true},
		{name: "empty remote key", status: http.StatusOK, data: `{"id":17,"key":""}`, localID: 17, localKey: "", wantErr: true},
		{name: "null data", status: http.StatusOK, data: `null`, localID: 17, localKey: "actual-secret", wantErr: true},
		{name: "404 key gone", status: http.StatusNotFound, localID: 17, localKey: "actual-secret", wantErr: true, wantGone: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				if r.Method != http.MethodGet {
					t.Errorf("method = %s, want GET", r.Method)
				}
				if tc.status != http.StatusOK {
					w.WriteHeader(tc.status)
					return
				}
				if tc.data == "null" {
					fmt.Fprint(w, `{"code":0,"data":null}`)
					return
				}
				fmt.Fprintf(w, `{"code":0,"data":%s}`, tc.data)
			})
			err := VerifySub2APIKeyIdentity(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-secret", tc.localID, tc.localKey)
			if tc.wantGone {
				if !errors.Is(err, ErrKeyGone) {
					t.Fatalf("err = %v, want ErrKeyGone", err)
				}
				return
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if err != nil {
				for _, leak := range []string{"actual-secret", "another-secret", "management-secret", "actual-***"} {
					if strings.Contains(err.Error(), leak) {
						t.Fatalf("error leaked %q: %v", leak, err)
					}
				}
				return
			}
			reqs := ts.Requests()
			if len(reqs) != 1 || reqs[0].Path != "/api/v1/keys/17" || reqs[0].Authorization != "Bearer management-secret" ||
				reqs[0].Accept != "application/json" {
				t.Fatalf("verify request = %+v", reqs)
			}
		})
	}

	t.Run("invalid upstream id never reaches upstream", func(t *testing.T) {
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
			t.Error("upstream called for invalid id")
		})
		if err := VerifySub2APIKeyIdentity(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-secret", 0, "actual-secret"); err == nil {
			t.Fatal("accepted zero upstream id")
		}
		if len(ts.Requests()) != 0 {
			t.Fatalf("invalid id reached upstream: %+v", ts.Requests())
		}
	})
}

func TestKeyAdminStatusMappingForAllOperations(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(ctx context.Context, site domain.Site, access string) error
	}{
		{name: "create", call: func(ctx context.Context, site domain.Site, access string) error {
			_, err := CreateSub2APIKey(ctx, site, access, "new-key", 4)
			return err
		}},
		{name: "update", call: func(ctx context.Context, site domain.Site, access string) error {
			return UpdateSub2APIKey(ctx, site, access, 17, KeyPatch{Name: keyTestStringPtr("renamed")})
		}},
		{name: "delete", call: func(ctx context.Context, site domain.Site, access string) error {
			return DeleteSub2APIKey(ctx, site, access, 17)
		}},
		{name: "verify identity", call: func(ctx context.Context, site domain.Site, access string) error {
			return VerifySub2APIKeyIdentity(ctx, site, access, 17, "actual-secret")
		}},
	} {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			t.Run(fmt.Sprintf("%s/HTTP %d", tc.name, status), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(status)
				}))
				defer srv.Close()
				err := tc.call(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret")
				if status == http.StatusUnauthorized {
					if !errors.Is(err, ErrManagementUnauthorized) {
						t.Fatalf("err = %v, want ErrManagementUnauthorized", err)
					}
					return
				}
				if !errors.Is(err, ErrManagementForbidden) {
					t.Fatalf("err = %v, want ErrManagementForbidden", err)
				}
				// 403 是权限问题，不得报告为凭证失效（避免无谓重新认证）。
				if errors.Is(err, ErrManagementUnauthorized) {
					t.Fatalf("403 reported as unauthorized: %v", err)
				}
			})
		}
	}
}

// 404/409 的语义：单 Key 路径 404/删除 409 = Key 已不存在；集合路径 404 = 接口不存在；其它 409 = 冲突。
func TestKeyAdminGoneSemantics(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		run      func(ctx context.Context, site domain.Site) error
		wantGone bool
	}{
		{name: "create collection 404", status: http.StatusNotFound, run: func(ctx context.Context, site domain.Site) error {
			_, err := CreateSub2APIKey(ctx, site, "management-secret", "new-key", 4)
			return err
		}},
		{name: "create collection 409", status: http.StatusConflict, run: func(ctx context.Context, site domain.Site) error {
			_, err := CreateSub2APIKey(ctx, site, "management-secret", "new-key", 4)
			return err
		}},
		{name: "update 404", status: http.StatusNotFound, wantGone: true, run: func(ctx context.Context, site domain.Site) error {
			return UpdateSub2APIKey(ctx, site, "management-secret", 17, KeyPatch{Status: keyTestStringPtr("inactive")})
		}},
		{name: "update 409", status: http.StatusConflict, run: func(ctx context.Context, site domain.Site) error {
			return UpdateSub2APIKey(ctx, site, "management-secret", 17, KeyPatch{Status: keyTestStringPtr("inactive")})
		}},
		{name: "delete 404", status: http.StatusNotFound, wantGone: true, run: func(ctx context.Context, site domain.Site) error {
			return DeleteSub2APIKey(ctx, site, "management-secret", 17)
		}},
		{name: "delete 409", status: http.StatusConflict, wantGone: true, run: func(ctx context.Context, site domain.Site) error {
			return DeleteSub2APIKey(ctx, site, "management-secret", 17)
		}},
		{name: "verify 404", status: http.StatusNotFound, wantGone: true, run: func(ctx context.Context, site domain.Site) error {
			return VerifySub2APIKeyIdentity(ctx, site, "management-secret", 17, "actual-secret")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			err := tc.run(context.Background(), domain.Site{BaseURL: srv.URL})
			if err == nil {
				t.Fatal("want error")
			}
			if got := errors.Is(err, ErrKeyGone); got != tc.wantGone {
				t.Fatalf("ErrKeyGone = %v, want %v (err = %v)", got, tc.wantGone, err)
			}
		})
	}
}

func TestCreateSub2APIKey(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, body string) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v1/keys" {
				t.Errorf("request = %s %s", r.Method, r.URL.Path)
			}
			if r.Header.Get("Authorization") != "Bearer management-secret" || r.Header.Get("Accept") != "application/json" ||
				r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("headers = auth %q accept %q content-type %q", r.Header.Get("Authorization"), r.Header.Get("Accept"), r.Header.Get("Content-Type"))
			}
			got := keyTestMap(t, body)
			if len(got) != 2 || got["name"] != "new-key" || got["group_id"] != float64(7) {
				t.Errorf("body = %#v", got)
			}
			fmt.Fprint(w, `{"code":0,"data":{"id":1001,"key":"sk-created-key-1","name":"new-key","status":"active","group_id":7}}`)
		})
		created, err := CreateSub2APIKey(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-secret", "  new-key  ", 7)
		if err != nil {
			t.Fatalf("CreateSub2APIKey: %v", err)
		}
		if created.ID != 1001 || created.Secret != "sk-created-key-1" {
			t.Fatalf("created = %+v", created)
		}
	})

	t.Run("HTTP 201 accepted", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"code":0,"data":{"id":5,"key":"sk-created-key-5"}}`)
		}))
		defer srv.Close()
		created, err := CreateSub2APIKey(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret", "k", 1)
		if err != nil || created.ID != 5 || created.Secret != "sk-created-key-5" {
			t.Fatalf("created = %+v, err = %v", created, err)
		}
	})

	invalidBodies := []struct {
		name string
		body string
	}{
		{name: "zero id", body: `{"code":0,"data":{"id":0,"key":"sk-created-key-1"}}`},
		{name: "missing id", body: `{"code":0,"data":{"key":"sk-created-key-1"}}`},
		{name: "missing key", body: `{"code":0,"data":{"id":1001}}`},
		{name: "empty key", body: `{"code":0,"data":{"id":1001,"key":""}}`},
		{name: "masked key", body: `{"code":0,"data":{"id":1001,"key":"sk-***masked"}}`},
		{name: "whitespace key", body: `{"code":0,"data":{"id":1001,"key":"sk created key"}}`},
		{name: "null data", body: `{"code":0,"data":null}`},
		{name: "nonzero code", body: `{"code":1,"data":{"id":1001,"key":"sk-created-key-1"}}`},
		{name: "missing code", body: `{"data":{"id":1001,"key":"sk-created-key-1"}}`},
		{name: "not json", body: `not json`},
		{name: "empty body", body: ``},
	}
	for _, tc := range invalidBodies {
		t.Run("invalid response/"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			created, err := CreateSub2APIKey(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret", "new-key", 4)
			if err == nil {
				t.Fatalf("accepted invalid response: %+v", created)
			}
			if created.ID != 0 || created.Secret != "" {
				t.Fatalf("returned partial key on error: %+v", created)
			}
			for _, leak := range []string{"sk-created-key-1", "sk-***masked"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error leaked %q: %v", leak, err)
				}
			}
		})
	}

	longName := strings.Repeat("n", managementMaxKeyNameBytes+1)
	invalidInputs := []struct {
		name    string
		access  string
		keyName string
		groupID int64
	}{
		{name: "empty name", access: "management-secret", keyName: "", groupID: 4},
		{name: "blank name", access: "management-secret", keyName: "   ", groupID: 4},
		{name: "long name", access: "management-secret", keyName: longName, groupID: 4},
		{name: "newline name", access: "management-secret", keyName: "bad\nname", groupID: 4},
		{name: "zero group", access: "management-secret", keyName: "new-key", groupID: 0},
		{name: "negative group", access: "management-secret", keyName: "new-key", groupID: -1},
		{name: "empty access", access: "", keyName: "new-key", groupID: 4},
		{name: "whitespace access", access: " management-secret ", keyName: "new-key", groupID: 4},
	}
	for _, tc := range invalidInputs {
		t.Run("invalid input/"+tc.name, func(t *testing.T) {
			ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				t.Error("upstream called for invalid input")
			})
			if _, err := CreateSub2APIKey(context.Background(), domain.Site{BaseURL: ts.srv.URL}, tc.access, tc.keyName, tc.groupID); err == nil {
				t.Fatal("accepted invalid input")
			}
			if len(ts.Requests()) != 0 {
				t.Fatalf("invalid input reached upstream: %+v", ts.Requests())
			}
		})
	}

	t.Run("timeout", func(t *testing.T) {
		blocked := newBlockingUpstream(t)
		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		start := time.Now()
		created, err := CreateSub2APIKey(ctx, domain.Site{BaseURL: blocked.URL}, "management-secret", "new-key", 4)
		if err == nil || created.ID != 0 {
			t.Fatalf("timeout accepted: %+v %v", created, err)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("timeout took too long: %v", time.Since(start))
		}
	})

	t.Run("redirect not followed", func(t *testing.T) {
		var targetCalls atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetCalls.Add(1) }))
		defer target.Close()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		}))
		defer srv.Close()
		if _, err := CreateSub2APIKey(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret", "new-key", 4); err == nil {
			t.Fatal("redirect accepted")
		}
		if targetCalls.Load() != 0 {
			t.Fatalf("redirect followed: target calls = %d", targetCalls.Load())
		}
	})
}

func TestUpdateSub2APIKey(t *testing.T) {
	t.Run("sends only requested fields", func(t *testing.T) {
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, body string) {
			if r.Method != http.MethodPut || r.URL.Path != "/api/v1/keys/17" {
				t.Errorf("request = %s %s", r.Method, r.URL.Path)
			}
			if r.Header.Get("Authorization") != "Bearer management-secret" || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("headers = %+v", r.Header)
			}
			got := keyTestMap(t, body)
			want := map[string]any{"name": "renamed", "status": "inactive", "quota": 5.0, "expires_at": "2027-01-02T03:04:05Z"}
			if len(got) != len(want) {
				t.Errorf("body = %#v", got)
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("body[%q] = %#v, want %#v", k, got[k], v)
				}
			}
			fmt.Fprint(w, `{"code":0,"data":{"id":17}}`)
		})
		patch := KeyPatch{
			Name:      keyTestStringPtr("  renamed  "),
			Status:    keyTestStringPtr("inactive"),
			Quota:     keyTestFloatPtr(5),
			ExpiresAt: keyTestStringPtr("2027-01-02T03:04:05Z"),
		}
		if err := UpdateSub2APIKey(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-secret", 17, patch); err != nil {
			t.Fatalf("UpdateSub2APIKey: %v", err)
		}
	})

	t.Run("partial update omits other fields", func(t *testing.T) {
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, body string) {
			got := keyTestMap(t, body)
			if len(got) != 1 || got["expires_at"] != "" {
				t.Errorf("body = %#v, want only expires_at cleared", got)
			}
			fmt.Fprint(w, `{"code":0,"data":{"id":17}}`)
		})
		if err := UpdateSub2APIKey(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-secret", 17, KeyPatch{ExpiresAt: keyTestStringPtr("")}); err != nil {
			t.Fatalf("UpdateSub2APIKey: %v", err)
		}
	})

	t.Run("200 with null data is still confirmed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"code":0,"data":null}`)
		}))
		defer srv.Close()
		if err := UpdateSub2APIKey(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret", 17, KeyPatch{Name: keyTestStringPtr("n")}); err != nil {
			t.Fatalf("UpdateSub2APIKey: %v", err)
		}
	})

	t.Run("invalid patches never reach upstream", func(t *testing.T) {
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
			t.Error("upstream called for invalid patch")
		})
		for i, patch := range []KeyPatch{
			{},
			{Name: keyTestStringPtr("")},
			{Status: keyTestStringPtr("paused")},
			{Quota: keyTestFloatPtr(-1)},
			{ExpiresAt: keyTestStringPtr("not-a-time")},
		} {
			if err := UpdateSub2APIKey(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-secret", 17, patch); err == nil {
				t.Fatalf("accepted invalid patch[%d]: %+v", i, patch)
			}
		}
		if err := UpdateSub2APIKey(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-secret", 0, KeyPatch{Name: keyTestStringPtr("n")}); err == nil {
			t.Fatal("accepted zero upstream id")
		}
		if len(ts.Requests()) != 0 {
			t.Fatalf("invalid patch reached upstream: %+v", ts.Requests())
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "nonzero code", body: `{"code":1,"data":{}}`},
		{name: "missing code", body: `{"data":{}}`},
		{name: "not json", body: `nope`},
		{name: "empty body", body: ``},
	} {
		t.Run("unconfirmed/"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			if err := UpdateSub2APIKey(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret", 17, KeyPatch{Name: keyTestStringPtr("n")}); err == nil {
				t.Fatal("accepted unconfirmed write")
			}
		})
	}

	t.Run("500 rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
		defer srv.Close()
		err := UpdateSub2APIKey(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret", 17, KeyPatch{Name: keyTestStringPtr("n")})
		if err == nil || errors.Is(err, ErrKeyGone) || errors.Is(err, ErrManagementUnauthorized) || errors.Is(err, ErrManagementForbidden) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("redirect not followed", func(t *testing.T) {
		var targetCalls atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetCalls.Add(1) }))
		defer target.Close()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		}))
		defer srv.Close()
		if err := UpdateSub2APIKey(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret", 17, KeyPatch{Name: keyTestStringPtr("n")}); err == nil {
			t.Fatal("redirect accepted")
		}
		if targetCalls.Load() != 0 {
			t.Fatalf("redirect followed: target calls = %d", targetCalls.Load())
		}
	})
}

func TestDeleteSub2APIKey(t *testing.T) {
	t.Run("204 success", func(t *testing.T) {
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, body string) {
			if r.Method != http.MethodDelete || r.URL.Path != "/api/v1/keys/17" {
				t.Errorf("request = %s %s", r.Method, r.URL.Path)
			}
			if r.Header.Get("Authorization") != "Bearer management-secret" {
				t.Errorf("authorization = %q", r.Header.Get("Authorization"))
			}
			if body != "" {
				t.Errorf("delete body = %q, want empty", body)
			}
			w.WriteHeader(http.StatusNoContent)
		})
		if err := DeleteSub2APIKey(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-secret", 17); err != nil {
			t.Fatalf("DeleteSub2APIKey: %v", err)
		}
	})

	t.Run("200 envelope success", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"code":0,"data":null}`)
		}))
		defer srv.Close()
		if err := DeleteSub2APIKey(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret", 17); err != nil {
			t.Fatalf("DeleteSub2APIKey: %v", err)
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "nonzero code", body: `{"code":1,"data":null}`},
		{name: "missing code", body: `{"data":null}`},
		{name: "not json", body: `nope`},
	} {
		t.Run("unconfirmed/"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			if err := DeleteSub2APIKey(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret", 17); err == nil {
				t.Fatal("accepted unconfirmed delete")
			}
		})
	}

	t.Run("invalid inputs never reach upstream", func(t *testing.T) {
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
			t.Error("upstream called for invalid input")
		})
		if err := DeleteSub2APIKey(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-secret", 0); err == nil {
			t.Fatal("accepted zero upstream id")
		}
		if err := DeleteSub2APIKey(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "", 17); err == nil {
			t.Fatal("accepted empty access")
		}
		if len(ts.Requests()) != 0 {
			t.Fatalf("invalid input reached upstream: %+v", ts.Requests())
		}
	})

	t.Run("500 rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
		defer srv.Close()
		err := DeleteSub2APIKey(context.Background(), domain.Site{BaseURL: srv.URL}, "management-secret", 17)
		if err == nil || errors.Is(err, ErrKeyGone) {
			t.Fatalf("err = %v", err)
		}
	})
}
