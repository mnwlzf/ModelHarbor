package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func managementFixture(t *testing.T, mutate func(string, map[string]any)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer management-secret" {
			t.Error("management token missing")
		}
		var data any
		switch r.URL.Path {
		case "/api/v1/auth/me":
			data = map[string]any{"id": 1, "username": "owner", "status": "active", "balance": 12.5, "frozen_balance": 0, "concurrency": 5, "rpm_limit": 0, "allowed_groups": []int{2}, "password": "must-not-export"}
		case "/api/v1/groups/available":
			data = []any{map[string]any{"id": 2, "name": "group", "platform": "openai", "status": "active", "rate_multiplier": 1.2, "peak_rate_enabled": true, "peak_start": "18:00", "peak_end": "21:00", "peak_rate_multiplier": 1.5, "rpm_limit": 3}}
		case "/api/v1/groups/rates":
			data = map[string]float64{"2": 0.8}
		case "/api/v1/usage/dashboard/stats":
			if r.URL.Query().Get("timezone") != "Asia/Shanghai" {
				t.Error("missing requested timezone")
			}
			data = map[string]any{"today_actual_cost": 1.2, "total_actual_cost": 3.4, "today_cost": 2.4, "total_cost": 6.8, "today_requests": 1, "total_requests": 2, "today_tokens": 3, "total_tokens": 6}
		case "/api/v1/keys":
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			items := []any{}
			for i := (page-1)*2 + 1; i <= page*2 && i <= 3; i++ {
				items = append(items, map[string]any{"id": i, "user_id": 1, "name": fmt.Sprintf("key-%d", i), "key": fmt.Sprintf("sk-key-secret-%d", i), "status": "active", "group_id": 2, "quota": 0, "quota_used": 1, "expires_at": nil, "rate_limit_5h": 0, "rate_limit_1d": 0, "rate_limit_7d": 0})
			}
			data = map[string]any{"items": items, "total": 3, "page": page, "page_size": 2, "pages": 2}
		default:
			w.WriteHeader(404)
			return
		}
		envelope := map[string]any{"code": 0, "data": data}
		if mutate != nil {
			mutate(r.URL.Path, envelope)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(envelope)
	}))
}

func TestSyncSub2APICompleteWhitelistAndPagination(t *testing.T) {
	srv := managementFixture(t, nil)
	defer srv.Close()
	snapshot, err := SyncSub2API(context.Background(), srv.URL, "management-secret")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Source != "sub2api-management" || snapshot.SyncedAt == "" || snapshot.Profile.ID != 1 || len(snapshot.Groups) != 1 || len(snapshot.Keys) != 3 || snapshot.Keys[2].ID != 3 {
		t.Fatalf("bad snapshot: %+v", snapshot)
	}
	if *snapshot.Groups[0].UserRate != 0.8 || *snapshot.Groups[0].Rate != 1.2 || !snapshot.Groups[0].PeakEnabled || *snapshot.Usage.TodayActualCost != 1.2 || snapshot.Usage.Timezone != "upstream-server" {
		t.Fatalf("bad rates/usage %+v", snapshot)
	}
	if snapshot.Keys[0].Secret != "sk-key-secret-1" {
		t.Fatal("internal key not retained")
	}
	raw, _ := json.Marshal(snapshot)
	for _, secret := range []string{"management-secret", "sk-key-secret-1", "must-not-export", "password"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("credential leaked", secret)
		}
	}
}

func TestSyncSub2APIRejectsIncompleteOrUnstableSnapshots(t *testing.T) {
	cases := map[string]func(string, map[string]any){
		"nonzero code": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "rates") {
				e["code"] = 1
				e["message"] = "secret upstream"
			}
		},
		"missing code": func(path string, e map[string]any) { delete(e, "code") },
		"missing balance": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "me") {
				delete(e["data"].(map[string]any), "balance")
			}
		},
		"missing status": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "me") {
				delete(e["data"].(map[string]any), "status")
			}
		},
		"missing cost": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "stats") {
				delete(e["data"].(map[string]any), "today_actual_cost")
			}
		},
		"negative cost": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "stats") {
				e["data"].(map[string]any)["total_cost"] = -1
			}
		},
		"duplicate groups": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "available") {
				items := e["data"].([]any)
				e["data"] = append(items, items[0])
			}
		},
		"null groups": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "available") {
				e["data"] = nil
			}
		},
		"invalid override": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "rates") {
				e["data"] = map[string]float64{"oops": 1}
			}
		},
		"missing total": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "keys") {
				delete(e["data"].(map[string]any), "total")
			}
		},
		"changed total": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "keys") {
				p := e["data"].(map[string]any)
				if p["page"].(int) == 2 {
					p["total"] = 4
				}
			}
		},
		"short page": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "keys") {
				p := e["data"].(map[string]any)
				p["items"] = []any{}
			}
		},
		"wrong page": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "keys") {
				e["data"].(map[string]any)["page"] = 1
			}
		},
		"duplicate IDs": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "keys") {
				items := e["data"].(map[string]any)["items"].([]any)
				items[0].(map[string]any)["id"] = 1
			}
		},
		"masked key": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "keys") {
				e["data"].(map[string]any)["items"].([]any)[0].(map[string]any)["key"] = "sk-***masked"
			}
		},
		"wrong key owner": func(path string, e map[string]any) {
			if strings.HasSuffix(path, "keys") {
				e["data"].(map[string]any)["items"].([]any)[0].(map[string]any)["user_id"] = 9
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			srv := managementFixture(t, mutate)
			defer srv.Close()
			snap, err := SyncSub2API(context.Background(), srv.URL, "management-secret")
			if err == nil || snap.Source != "" {
				t.Fatalf("accepted partial snapshot: %+v %v", snap, err)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatal("upstream secret in error")
			}
		})
	}
}

func TestSyncSub2APINetworkBoundaries(t *testing.T) {
	calls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
	defer redirect.Close()
	if _, err := SyncSub2API(context.Background(), redirect.URL, "management-secret"); err == nil || calls != 0 {
		t.Fatal("redirect followed", err, calls)
	}
	for _, response := range []string{"not json", strings.Repeat("x", managementLimit+1), `{"code":0,"data":null}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, response) }))
		_, err := SyncSub2API(context.Background(), srv.URL, "management-secret")
		srv.Close()
		if err == nil {
			t.Fatal("accepted invalid body")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := SyncSub2API(ctx, target.URL, "management-secret"); err == nil {
		t.Fatal("canceled request accepted")
	}
	for _, input := range []struct{ base, token string }{{"http://a/?token=secret", "management-secret"}, {target.URL, ""}, {target.URL, "bad\ntoken"}} {
		if _, err := SyncSub2API(context.Background(), input.base, input.token); err == nil {
			t.Fatal("invalid input accepted")
		}
	}
}

func TestSyncSub2APIPaginatedGroups(t *testing.T) {
	srv := managementFixture(t, func(path string, e map[string]any) {
		if strings.HasSuffix(path, "available") {
			items := e["data"].([]any)
			e["data"] = map[string]any{"items": items, "total": 1, "page": 1, "page_size": 100, "pages": 1}
		}
	})
	defer srv.Close()
	snap, err := SyncSub2API(context.Background(), srv.URL, "management-secret")
	if err != nil || len(snap.Groups) != 1 {
		t.Fatal(snap, err)
	}
}

func TestSyncSub2APIEmptyCollections(t *testing.T) {
	srv := managementFixture(t, func(path string, e map[string]any) {
		switch path {
		case "/api/v1/groups/available":
			e["data"] = []any{}
		case "/api/v1/groups/rates":
			e["data"] = map[string]float64{}
		case "/api/v1/keys":
			e["data"] = map[string]any{"items": []any{}, "total": 0, "page": 1, "page_size": 100, "pages": 1}
		}
	})
	defer srv.Close()
	snap, err := SyncSub2API(context.Background(), srv.URL, "management-secret")
	if err != nil || snap.Keys == nil || snap.Groups == nil || len(snap.Keys) != 0 || len(snap.Groups) != 0 {
		t.Fatal(snap, err)
	}
}
