package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func TestProxyLogsPaginationBeyondTenPagesAndPermissions(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	p, secret, err := store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "分页项目", MaxRpm: 1000, MaxInflight: 10})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-time.Hour)
	for i := 0; i < 123; i++ {
		v := domain.ProxyRequest{ID: fmt.Sprintf("page-%03d", i), KeyID: p.ID, RouteID: 1, StartedAt: start.Add(time.Duration(i) * time.Millisecond).UTC().Format(time.RFC3339Nano), Status: "running"}
		if i%2 == 0 {
			v.Model = "public"
		} else {
			v.Model = "other"
		}
		if i%3 == 0 {
			v.AttemptCount = 2
		}
		if err = store.BeginProxyRequest(ctx, v); err != nil {
			t.Fatal(err)
		}
		v.Status = "succeeded"
		if err = store.FinishProxyRequest(ctx, v, 0, int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for page := 1; page <= 13; page++ {
		w := call(h, "GET", fmt.Sprintf("/api/v1/admin/requests?page=%d&pageSize=10", page), "", "test-admin-token")
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var result domain.RequestPage
		if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Total != 123 {
			t.Fatal(result)
		}
		for _, item := range result.Items {
			if seen[item.ID] {
				t.Fatal("duplicate across pages")
			}
			seen[item.ID] = true
		}
	}
	if len(seen) != 123 {
		t.Fatal("missing records", len(seen))
	}
	filtered := call(h, "GET", "/api/v1/admin/requests?model=public&switched=true&pageSize=100", "", "test-admin-token")
	var subset domain.RequestPage
	if err = json.Unmarshal(filtered.Body.Bytes(), &subset); err != nil || filtered.Code != 200 || subset.Total != 21 || len(subset.Items) != 21 {
		t.Fatal(filtered.Code, filtered.Body.String(), err)
	}
	if w := call(h, "GET", "/api/v1/admin/requests?from=invalid", "", "test-admin-token"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := call(h, "GET", "/api/v1/admin/requests?page=0", "", "test-admin-token"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := call(h, "GET", "/api/v1/admin/requests?pageSize=101", "", "test-admin-token"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := call(h, "GET", "/api/v1/admin/requests", "", ""+secret); w.Code != 401 {
		t.Fatal("proxy key used as administrator")
	}
	if w := call(h, "GET", "/api/v1/admin/requests/page-122", "", "test-admin-token"); w.Code != 200 {
		t.Fatal(w.Code)
	}
}
func TestDownstreamKeyAPIAllowsUnboundAndUnlimited(t *testing.T) {
	h := testHandler(t)
	for _, limits := range []string{`"maxRpm":60,"maxInflight":2`, `"maxRpm":0,"maxInflight":0`} {
		w := post(h, "/api/v1/admin/downstream-keys", `{"name":"动态模型","routeIds":[],`+limits+`}`)
		if w.Code != http.StatusCreated {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	for _, limits := range []string{`"maxRpm":-1,"maxInflight":0`, `"maxRpm":0,"maxInflight":-1`} {
		if w := post(h, "/api/v1/admin/downstream-keys", `{"name":"无效",`+limits+`}`); w.Code != http.StatusBadRequest {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
