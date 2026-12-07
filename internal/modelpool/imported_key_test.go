package modelpool

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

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
			raw, _ := io.ReadAll(r.Body)
			if answer, challenge := challengeExpectedAnswer(raw); challenge {
				writeChallengeStream(w, "chat", answer)
				return
			}
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		default:
			t.Error("unexpected path", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	vault, _ := secure.New(make([]byte, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "import.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx := context.Background()
	now := time.Now()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	require.NoError(t, err)
	group := int64(10)
	snapshot := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 1, Status: "active"}, Groups: []domain.ManagementGroup{{ID: group, Status: "active", SubscriptionType: "standard"}}, Keys: []domain.ManagementKey{{ID: 2, Name: "imported", GroupID: &group, Status: "active", Secret: "invocation-secret"}}}
	err = s.SaveManagementSnapshot(ctx, account, snapshot, "management-secret")
	require.NoError(t, err)
	tokens, err := s.AccountTokens(ctx, account)
	require.NoError(t, err, "%v %v", tokens, err)
	require.EqualValues(t, 1, len(tokens), "%v %v", tokens, err)
	require.True(t, tokens[0].Enabled, "%v %v", tokens, err)
	worker := New(s)
	err = worker.TickFirst(ctx, now)
	require.NoError(t, err)
	routes, err := s.Routes(ctx)
	require.NoError(t, err, "catalog bypassed probe %v %v", routes, err)
	require.EqualValues(t, 0, len(routes), "catalog bypassed probe %v %v", routes, err)
	err = worker.TickFirst(ctx, now.Add(2*time.Minute))
	require.NoError(t, err)
	routes, err = s.Routes(ctx)
	require.NoError(t, err, "automatic route not built %v %v", routes, err)
	require.EqualValues(t, 1, len(routes), "automatic route not built %v %v", routes, err)
	require.True(t, routes[0].Managed, "automatic route not built %v %v", routes, err)
	require.EqualValues(t, "imported-model", routes[0].Name, "automatic route not built %v %v", routes, err)
	require.EqualValues(t, 1, len(routes[0].Channels), "automatic route not built %v %v", routes, err)
	require.EqualValues(t, tokens[0].ID, routes[0].Channels[0].TokenID, "automatic route not built %v %v", routes, err)
	require.EqualValues(t, 2, calls, "unexpected request count %v", calls)
}
