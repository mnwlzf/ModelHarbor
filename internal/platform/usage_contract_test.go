package platform

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestUsageRequiresExplicitConsistentPagination(t *testing.T) {
	for _, tc := range []struct {
		data string
		ok   bool
	}{
		{`{"items":[],"page":1,"page_size":20}`, false},
		{`{"items":[],"total":null,"page":1,"page_size":20}`, false},
		{`{"items":[],"total":0,"page":null,"page_size":20}`, false},
		{`{"items":[],"total":0,"page":1,"page_size":null}`, false},
		{`{"items":[],"total":0,"page":1,"page_size":20,"pages":null}`, false},
		{`{"items":[],"total":0,"page":1,"page_size":20,"pages":12}`, false},
		{`{"items":[],"total":50,"TOTAL":0,"page":1,"page_size":20}`, false},
		{`{"items":[],"total":0,"page":1,"page_size":20}`, true},
		{`{"items":[],"total":0,"page":1,"page_size":20,"pages":1}`, true},
	} {
		t.Run(tc.data, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"code":0,"data":`+tc.data+`}`)
			}))
			defer srv.Close()
			_, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "fake", "m", "2026-12-03", 1, 20)
			if (err == nil) != tc.ok {
				t.Fatal(err)
			}
		})
	}
}
