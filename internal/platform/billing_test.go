package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 计费核验测试（docs/plan-m4.md §4，FR-031/032）。
// 复用 session_test.go 的请求记录服务器（newSessionTestServer）。

type billingTestDetail struct {
	ID      int64
	Key     string
	GroupID any
	Group   map[string]any
}

func (d billingTestDetail) mapValue() map[string]any {
	out := map[string]any{"id": d.ID, "key": d.Key}
	if d.GroupID != nil {
		out["group_id"] = d.GroupID
	}
	if d.Group != nil {
		out["group"] = d.Group
	}
	return out
}

func billingTestGroup(id int64, subscriptionType string, rate float64) map[string]any {
	return map[string]any{"id": id, "subscription_type": subscriptionType, "rate_multiplier": rate}
}

func TestInspectSub2APIBillingGroupAndEffectiveRate(t *testing.T) {
	validBilling := `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","group_rate_multiplier":2,"effective_rate_multiplier":1.5}`
	validDetail := billingTestDetail{ID: 5, Key: "private-key", GroupID: 7, Group: billingTestGroup(7, "standard", 2)}

	cases := []struct {
		name             string
		detail           billingTestDetail
		billingStatus    int
		billingBody      string
		wantMode         string
		wantGroupID      string
		wantGroupRate    *float64
		wantEffective    *float64
		wantBillingCalls int
	}{
		{
			name: "balance with effective rate", detail: validDetail,
			billingStatus: http.StatusOK, billingBody: validBilling,
			wantMode: domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantEffective: keyTestFloatPtr(1.5), wantBillingCalls: 1,
		},
		{
			name: "subscription mode", detail: billingTestDetail{ID: 5, Key: "private-key", GroupID: 7, Group: billingTestGroup(7, "subscription", 2)},
			billingStatus: http.StatusOK, billingBody: validBilling,
			wantMode: domain.BillingSubscription, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantEffective: keyTestFloatPtr(1.5), wantBillingCalls: 1,
		},
		{
			name: "unknown subscription type", detail: billingTestDetail{ID: 5, Key: "private-key", GroupID: 7, Group: billingTestGroup(7, "", 2)},
			billingStatus: http.StatusOK, billingBody: validBilling,
			wantMode: domain.BillingUnknown, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantEffective: keyTestFloatPtr(1.5), wantBillingCalls: 1,
		},
		{
			name: "billing endpoint missing keeps group evidence", detail: validDetail,
			billingStatus: http.StatusNotFound,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantEffective: nil, wantBillingCalls: 1,
		},
		{
			name: "billing group rate overrides detail", detail: validDetail,
			billingStatus: http.StatusOK,
			billingBody:   `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","group_rate_multiplier":1.8,"effective_rate_multiplier":1.5}`,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(1.8), wantEffective: keyTestFloatPtr(1.5), wantBillingCalls: 1,
		},
		{
			name: "billing without group rate keeps detail rate", detail: validDetail,
			billingStatus: http.StatusOK,
			billingBody:   `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","effective_rate_multiplier":1.5}`,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantEffective: keyTestFloatPtr(1.5), wantBillingCalls: 1,
		},
		{
			name: "billing wrong object", detail: validDetail,
			billingStatus: http.StatusOK,
			billingBody:   `{"object":"other.object","schema_version":1,"billing_scope":"token","effective_rate_multiplier":1.5}`,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantBillingCalls: 1,
		},
		{
			name: "billing wrong schema version", detail: validDetail,
			billingStatus: http.StatusOK,
			billingBody:   `{"object":"sub2api.key_billing","schema_version":2,"billing_scope":"token","effective_rate_multiplier":1.5}`,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantBillingCalls: 1,
		},
		{
			name: "billing wrong scope", detail: validDetail,
			billingStatus: http.StatusOK,
			billingBody:   `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"account","effective_rate_multiplier":1.5}`,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantBillingCalls: 1,
		},
		{
			name: "billing missing effective rate", detail: validDetail,
			billingStatus: http.StatusOK,
			billingBody:   `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token"}`,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantBillingCalls: 1,
		},
		{
			name: "billing null effective rate", detail: validDetail,
			billingStatus: http.StatusOK,
			billingBody:   `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","effective_rate_multiplier":null}`,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantBillingCalls: 1,
		},
		{
			name: "billing negative effective rate", detail: validDetail,
			billingStatus: http.StatusOK,
			billingBody:   `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","effective_rate_multiplier":-1}`,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantBillingCalls: 1,
		},
		{
			name: "billing oversized effective rate", detail: validDetail,
			billingStatus: http.StatusOK,
			billingBody:   `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","effective_rate_multiplier":100001}`,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantBillingCalls: 1,
		},
		{
			name: "billing negative group rate ignored", detail: validDetail,
			billingStatus: http.StatusOK,
			billingBody:   `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","group_rate_multiplier":-1,"effective_rate_multiplier":1.5}`,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantEffective: keyTestFloatPtr(1.5), wantBillingCalls: 1,
		},
		{
			name: "billing invalid json ignored", detail: validDetail,
			billingStatus: http.StatusOK, billingBody: "not json",
			wantMode: domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantBillingCalls: 1,
		},
		{
			name: "billing 500 ignored", detail: validDetail,
			billingStatus: http.StatusInternalServerError,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantBillingCalls: 1,
		},
		{
			name: "billing 401 ignored", detail: validDetail,
			billingStatus: http.StatusUnauthorized,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: keyTestFloatPtr(2), wantBillingCalls: 1,
		},
		{
			name: "detail negative group rate", detail: billingTestDetail{ID: 5, Key: "private-key", GroupID: 7, Group: billingTestGroup(7, "standard", -1)},
			billingStatus: http.StatusNotFound,
			wantMode:      domain.BillingBalance, wantGroupID: "7",
			wantGroupRate: nil, wantBillingCalls: 1,
		},
		{
			name: "detail missing group", detail: billingTestDetail{ID: 5, Key: "private-key", GroupID: 7},
			billingStatus: http.StatusOK, billingBody: validBilling,
			wantMode: domain.BillingUnknown, wantGroupID: "",
			wantGroupRate: nil, wantEffective: nil, wantBillingCalls: 0,
		},
		{
			name: "detail missing group_id", detail: billingTestDetail{ID: 5, Key: "private-key", Group: billingTestGroup(7, "standard", 2)},
			billingStatus: http.StatusOK, billingBody: validBilling,
			wantMode: domain.BillingUnknown, wantGroupID: "",
			wantGroupRate: nil, wantEffective: nil, wantBillingCalls: 0,
		},
		{
			name: "detail group_id mismatch", detail: billingTestDetail{ID: 5, Key: "private-key", GroupID: 7, Group: billingTestGroup(8, "standard", 2)},
			billingStatus: http.StatusOK, billingBody: validBilling,
			wantMode: domain.BillingUnknown, wantGroupID: "",
			wantGroupRate: nil, wantEffective: nil, wantBillingCalls: 0,
		},
		{
			name: "detail zero group_id", detail: billingTestDetail{ID: 5, Key: "private-key", GroupID: 0, Group: billingTestGroup(0, "standard", 2)},
			billingStatus: http.StatusOK, billingBody: validBilling,
			wantMode: domain.BillingUnknown, wantGroupID: "",
			wantGroupRate: nil, wantEffective: nil, wantBillingCalls: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var billingCalls atomic.Int32
			ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				switch r.URL.Path {
				case "/api/v1/keys/5":
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer management-token" {
						t.Errorf("detail request: %s auth=%q", r.Method, r.Header.Get("Authorization"))
					}
					if r.Header.Get("Accept") != "application/json" {
						t.Errorf("detail accept = %q", r.Header.Get("Accept"))
					}
					fmt.Fprintf(w, `{"code":0,"data":%s}`, mustJSON(t, tc.detail.mapValue()))
				case "/v1/sub2api/billing":
					billingCalls.Add(1)
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer private-key" {
						t.Errorf("billing request: %s auth=%q", r.Method, r.Header.Get("Authorization"))
					}
					if tc.billingStatus != 0 && tc.billingStatus != http.StatusOK {
						w.WriteHeader(tc.billingStatus)
						return
					}
					if tc.billingBody == "" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, _ = w.Write([]byte(tc.billingBody))
				default:
					t.Errorf("unexpected path %q", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			got, err := InspectSub2APIBilling(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-token", "private-key", 5)
			if err != nil {
				t.Fatalf("InspectSub2APIBilling: %v", err)
			}
			if got.BillingSource != domain.BillingSourceInspection {
				t.Fatalf("billingSource = %q", got.BillingSource)
			}
			if got.BillingMode != tc.wantMode {
				t.Fatalf("billingMode = %q, want %q", got.BillingMode, tc.wantMode)
			}
			if got.GroupID != tc.wantGroupID {
				t.Fatalf("groupId = %q, want %q", got.GroupID, tc.wantGroupID)
			}
			assertFloatPtr(t, "groupRate", got.GroupRate, tc.wantGroupRate)
			assertFloatPtr(t, "effectiveRate", got.EffectiveRate, tc.wantEffective)
			// 核验不设置窗口、并发、人工倍率、快照倍率（由调用方合并保留）。
			if got.BillingValidUntil != nil || got.Concurrency != 0 || got.RPMLimit != 0 ||
				got.ManualRate != nil || got.SnapshotRate != nil || got.MaxAccountInflight != 0 {
				t.Fatalf("inspection mutated unrelated settings: %+v", got)
			}
			if got := int(billingCalls.Load()); got != tc.wantBillingCalls {
				t.Fatalf("billing endpoint calls = %d, want %d", got, tc.wantBillingCalls)
			}
		})
	}
}

func assertFloatPtr(t *testing.T, name string, got, want *float64) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("%s = %v, want %v", name, ptrText(got), ptrText(want))
	}
	if got != nil && *got != *want {
		t.Fatalf("%s = %v, want %v", name, *got, *want)
	}
}

func ptrText(v *float64) string {
	if v == nil {
		return "nil"
	}
	return fmt.Sprintf("%g", *v)
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

func TestInspectSub2APIBillingRequiresExactIdentity(t *testing.T) {
	cases := []struct {
		name        string
		detailID    int64
		returnedKey string
		localKey    string
		wantErr     bool
		noUpstream  bool
	}{
		{name: "wrong returned key", detailID: 5, returnedKey: "different-key", localKey: "private-key", wantErr: true},
		{name: "wrong returned id", detailID: 6, returnedKey: "private-key", localKey: "private-key", wantErr: true},
		{name: "empty returned key", detailID: 5, returnedKey: "", localKey: "private-key", wantErr: true},
		{name: "empty local key", detailID: 5, returnedKey: "", localKey: "", wantErr: true, noUpstream: true},
		{name: "valid", detailID: 5, returnedKey: "private-key", localKey: "private-key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				switch r.URL.Path {
				case "/api/v1/keys/5":
					fmt.Fprintf(w, `{"code":0,"data":{"id":%d,"key":%q,"group_id":7,"group":{"id":7,"subscription_type":"standard","rate_multiplier":2}}}`,
						tc.detailID, tc.returnedKey)
				case "/v1/sub2api/billing":
					// 本测试只关心 Key 身份核验；可选倍率端点缺失不影响结果。
					w.WriteHeader(http.StatusNotFound)
				default:
					t.Errorf("unexpected path %q", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			got, err := InspectSub2APIBilling(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-token", tc.localKey, 5)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.noUpstream && len(ts.Requests()) != 0 {
				t.Fatalf("empty local key reached upstream: %+v", ts.Requests())
			}
			if err != nil {
				for _, leak := range []string{"private-key", "different-key", "management-token"} {
					if strings.Contains(err.Error(), leak) {
						t.Fatalf("error leaked %q: %v", leak, err)
					}
				}
				return
			}
			if got.BillingMode != domain.BillingBalance || got.GroupID != "7" {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestInspectSub2APIBillingManagementErrors(t *testing.T) {
	t.Run("401 unauthorized", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		got, err := InspectSub2APIBilling(context.Background(), domain.Site{BaseURL: srv.URL}, "management-token", "private-key", 5)
		if !errors.Is(err, ErrManagementUnauthorized) {
			t.Fatalf("err = %v, want ErrManagementUnauthorized", err)
		}
		if got.BillingMode != domain.BillingUnknown {
			t.Fatalf("mode = %q, want unknown", got.BillingMode)
		}
	})

	for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(fmt.Sprintf("HTTP %d rejected", status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			}))
			defer srv.Close()
			_, err := InspectSub2APIBilling(context.Background(), domain.Site{BaseURL: srv.URL}, "management-token", "private-key", 5)
			if err == nil || errors.Is(err, ErrManagementUnauthorized) {
				t.Fatalf("err = %v, want generic failure", err)
			}
			if strings.Contains(err.Error(), "private-key") || strings.Contains(err.Error(), "management-token") {
				t.Fatalf("error leaked credential: %v", err)
			}
		})
	}

	t.Run("malformed management detail", func(t *testing.T) {
		for _, body := range []string{
			`{"code":1,"data":{"id":5,"key":"private-key"}}`,
			`{"code":0,"data":null}`,
			`{"code":0}`,
			`not json`,
			`{"code":0,"data":[]}`,
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			err := func() error {
				defer srv.Close()
				_, err := InspectSub2APIBilling(context.Background(), domain.Site{BaseURL: srv.URL}, "management-token", "private-key", 5)
				return err
			}()
			if err == nil {
				t.Fatalf("accepted malformed detail: %s", body)
			}
		}
	})

	t.Run("invalid upstream id never reaches upstream", func(t *testing.T) {
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
			t.Error("upstream called for invalid id")
		})
		if _, err := InspectSub2APIBilling(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-token", "private-key", 0); err == nil {
			t.Fatal("accepted zero upstream id")
		}
		if len(ts.Requests()) != 0 {
			t.Fatalf("invalid id reached upstream: %+v", ts.Requests())
		}
	})

	t.Run("invalid site", func(t *testing.T) {
		if _, err := InspectSub2APIBilling(context.Background(), domain.Site{BaseURL: "ftp://example.com"}, "management-token", "private-key", 5); err == nil {
			t.Fatal("accepted invalid site URL")
		}
	})

	t.Run("timeout", func(t *testing.T) {
		blocked := newBlockingUpstream(t)
		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := InspectSub2APIBilling(ctx, domain.Site{BaseURL: blocked.URL}, "management-token", "private-key", 5)
		if err == nil {
			t.Fatal("timeout accepted")
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("timeout took too long: %v", time.Since(start))
		}
	})
}

func TestInspectSub2APIBillingNoRedirect(t *testing.T) {
	t.Run("management detail redirect is not followed", func(t *testing.T) {
		var targetCalls atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetCalls.Add(1)
		}))
		defer target.Close()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusFound)
		}))
		defer srv.Close()
		if _, err := InspectSub2APIBilling(context.Background(), domain.Site{BaseURL: srv.URL}, "management-token", "private-key", 5); err == nil {
			t.Fatal("redirect accepted")
		}
		if targetCalls.Load() != 0 {
			t.Fatalf("redirect followed: target calls = %d", targetCalls.Load())
		}
	})

	t.Run("billing endpoint redirect is ignored without leaking key", func(t *testing.T) {
		var targetCalls atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetCalls.Add(1)
		}))
		defer target.Close()
		ts := newSessionTestServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
			switch r.URL.Path {
			case "/api/v1/keys/5":
				fmt.Fprint(w, `{"code":0,"data":{"id":5,"key":"private-key","group_id":7,"group":{"id":7,"subscription_type":"standard","rate_multiplier":2}}}`)
			case "/v1/sub2api/billing":
				http.Redirect(w, r, target.URL, http.StatusFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})
		got, err := InspectSub2APIBilling(context.Background(), domain.Site{BaseURL: ts.srv.URL}, "management-token", "private-key", 5)
		if err != nil {
			t.Fatalf("InspectSub2APIBilling: %v", err)
		}
		if got.BillingMode != domain.BillingBalance || got.GroupID != "7" || got.GroupRate == nil || *got.GroupRate != 2 || got.EffectiveRate != nil {
			t.Fatalf("result = %+v", got)
		}
		if targetCalls.Load() != 0 {
			t.Fatalf("billing redirect followed: target calls = %d", targetCalls.Load())
		}
	})
}
