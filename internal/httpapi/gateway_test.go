package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

func TestProxyLogsPaginationBeyondTenPagesAndPermissions(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	p, secret, err := store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "分页项目", MaxRpm: 1000, MaxInflight: 10})
	require.NoError(t, err)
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
		err = store.BeginProxyRequest(ctx, v)
		require.NoError(t, err)
		v.Status = "succeeded"
		err = store.FinishProxyRequest(ctx, v, 0, int64(i))
		require.NoError(t, err)
	}
	seen := map[string]bool{}
	for page := 1; page <= 13; page++ {
		w := call(h, "GET", fmt.Sprintf("/api/v1/admin/requests?page=%d&pageSize=10", page), "", "test-admin-token")
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
		var result domain.RequestPage
		err = json.Unmarshal(w.Body.Bytes(), &result)
		require.NoError(t, err)
		require.EqualValues(t, 123, result.Total, result)
		for _, item := range result.Items {
			require.False(t, seen[item.ID], "duplicate across pages")
			seen[item.ID] = true
		}
	}
	require.EqualValues(t, 123, len(seen), "missing records %v", len(seen))
	filtered := call(h, "GET", "/api/v1/admin/requests?model=public&switched=true&pageSize=100", "", "test-admin-token")
	var subset domain.RequestPage
	err = json.Unmarshal(filtered.Body.Bytes(), &subset)
	require.NoError(t, err, "%v %v %v", filtered.Code, filtered.Body.String(), err)
	require.EqualValues(t, 200, filtered.Code, "%v %v %v", filtered.Code, filtered.Body.String(), err)
	require.EqualValues(t, 21, subset.Total, "%v %v %v", filtered.Code, filtered.Body.String(), err)
	require.EqualValues(t, 21, len(subset.Items), "%v %v %v", filtered.Code, filtered.Body.String(), err)
	if w := call(h, "GET", "/api/v1/admin/requests?from=invalid", "", "test-admin-token"); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, w.Code)
	}
	if w := call(h, "GET", "/api/v1/admin/requests?page=0", "", "test-admin-token"); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, w.Code)
	}
	if w := call(h, "GET", "/api/v1/admin/requests?pageSize=101", "", "test-admin-token"); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, w.Code)
	}
	if w := call(h, "GET", "/api/v1/admin/requests", "", ""+secret); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, "proxy key used as administrator")
	}
	if w := call(h, "GET", "/api/v1/admin/requests/page-122", "", "test-admin-token"); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, w.Code)
	}
}
func TestDownstreamKeyAPIAllowsUnboundAndUnlimited(t *testing.T) {
	h := testHandler(t)
	for _, limits := range []string{`"maxRpm":60,"maxInflight":2`, `"maxRpm":0,"maxInflight":0`} {
		w := post(h, "/api/v1/admin/downstream-keys", `{"name":"动态模型","routeIds":[],`+limits+`}`)
		require.EqualValues(t, http.StatusCreated, w.Code, "%v %v", w.Code, w.Body.String())
	}
	for _, limits := range []string{`"maxRpm":-1,"maxInflight":0`, `"maxRpm":0,"maxInflight":-1`} {
		if w := post(h, "/api/v1/admin/downstream-keys", `{"name":"无效",`+limits+`}`); w.Code != http.StatusBadRequest {
			require.EqualValues(t, http.StatusBadRequest, w.Code, "%v %v", w.Code, w.Body.String())
		}
	}
}
