package platform

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInspectSub2APIBillingRequiresExactKeyGroupEvidence(t *testing.T) {
	for _, test := range []struct {
		name, mode, returnedKey string
		effective               bool
		want                    string
		fails                   bool
	}{
		{"balance", "standard", "private-key", true, "balance", false},
		{"subscription", "subscription", "private-key", true, "subscription", false},
		{"no subscription field", "", "private-key", true, "unknown", false},
		{"wrong identity", "standard", "different-key", true, "", true},
		{"group only", "standard", "private-key", false, "balance", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/keys/5":
					if r.Header.Get("Authorization") != "Bearer management-token" {
						t.Error("wrong management credential")
					}
					fmt.Fprintf(w, `{"code":0,"data":{"id":5,"key":%q,"group_id":7,"group":{"id":7,"subscription_type":%q,"rate_multiplier":2}}}`, test.returnedKey, test.mode)
				case "/v1/sub2api/billing":
					if r.Header.Get("Authorization") != "Bearer private-key" {
						t.Error("wrong key credential")
					}
					if !test.effective {
						w.WriteHeader(404)
						return
					}
					_, _ = w.Write([]byte(`{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","group_rate_multiplier":2,"effective_rate_multiplier":1.5}`))
				default:
					t.Error(r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			v, err := InspectSub2APIBilling(context.Background(), srv.URL, "management-token", "private-key", 5)
			if test.fails {
				if err == nil || strings.Contains(err.Error(), "private-key") || strings.Contains(err.Error(), "different-key") {
					t.Fatal("identity or secret handling", err)
				}
				return
			}
			if err != nil || v.BillingMode != test.want {
				t.Fatalf("%+v %v", v, err)
			}
			if test.effective && (v.EffectiveRate == nil || *v.EffectiveRate != 1.5) {
				t.Fatal(v)
			}
			if !test.effective && v.EffectiveRate != nil {
				t.Fatal("inferred effective rate")
			}
		})
	}
}
func TestBillingInspectionDisallowsCredentialRedirect(t *testing.T) {
	var leaked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked = true }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 302) }))
	defer srv.Close()
	_, err := InspectSub2APIBilling(context.Background(), srv.URL, "management", "key", 1)
	if err == nil || leaked {
		t.Fatal("redirect followed", err, leaked)
	}
}
