package modelpool

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

func TestImportedKeyAutomaticallyDiscoversProbesAndBuildsRoute(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer invocation-secret" {
			t.Error("wrong invocation credential")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"imported-model"}]}`)
		case "/v1/chat/completions":
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		default:
			t.Error("unexpected path", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	vault, _ := secure.New(make([]byte, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "import.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	ctx := context.Background()
	now := time.Now()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	if err != nil {
		t.Fatal(err)
	}
	group := int64(10)
	snapshot := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 1, Status: "active"}, Groups: []domain.ManagementGroup{{ID: group, Status: "active", SubscriptionType: "standard"}}, Keys: []domain.ManagementKey{{ID: 2, Name: "imported", GroupID: &group, Status: "active", Secret: "invocation-secret"}}}
	if err = s.SaveManagementSnapshot(ctx, account, snapshot, "management-secret"); err != nil {
		t.Fatal(err)
	}
	tokens, err := s.AccountTokens(ctx, account)
	if err != nil || len(tokens) != 1 || !tokens[0].Enabled {
		t.Fatal(tokens, err)
	}
	worker := New(s)
	if err = worker.TickFirst(ctx, now); err != nil {
		t.Fatal(err)
	}
	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 0 {
		t.Fatal("catalog bypassed probe", routes, err)
	}
	if err = worker.TickFirst(ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	routes, err = s.Routes(ctx)
	if err != nil || len(routes) != 1 || !routes[0].Managed || routes[0].Name != "imported-model" || len(routes[0].Channels) != 1 || routes[0].Channels[0].TokenID != tokens[0].ID {
		t.Fatal("automatic route not built", routes, err)
	}
	if calls != 2 {
		t.Fatal("unexpected request count", calls)
	}
}
