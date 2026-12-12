package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// TestPreviewDownstreamKeyReportsVisibleAndHiddenReasons pins the draft preview:
// the visible list is the server's own answer, and every model that is out of
// reach carries the code that explains why. The zero-match pattern is reported as
// a warning instead of an error, so a scope can be prepared before discovery.
func TestPreviewDownstreamKeyReportsVisibleAndHiddenReasons(t *testing.T) {
	s, store := catalogServer(t)
	ctx := context.Background()
	siteID := seedSite(t, store, "自己")
	accountID := seedAccount(t, store, siteID, "zf")
	tokenA := seedToken(t, store, accountID, "ds", "sk-ds")
	tokenB := seedToken(t, store, accountID, "spare", "sk-spare")
	seedModelSetting(t, store, tokenA, "actual", true, true)
	seedModelSetting(t, store, tokenA, "blocked", true, true)
	seedModelSetting(t, store, tokenB, "qwen-up", true, true)
	seedBilling(t, store, tokenA, "balance", time.Now().Add(time.Hour), 1)
	seedBilling(t, store, tokenB, "balance", time.Now().Add(time.Hour), 1)
	visibleRoute := seedRoute(t, store, "deepseek-chat", true, domain.Channel{TokenID: tokenA, UpstreamModel: "actual"})
	staleRoute := seedRoute(t, store, "deepseek-stale", false, domain.Channel{TokenID: tokenA, UpstreamModel: "actual"})
	blockedRoute := seedRoute(t, store, "deepseek-blocked", true, domain.Channel{TokenID: tokenA, UpstreamModel: "blocked"})
	qwenRoute := seedRoute(t, store, "qwen-max", true, domain.Channel{TokenID: tokenB, UpstreamModel: "qwen-up"})
	otherRoute := seedRoute(t, store, "other-model", true, domain.Channel{TokenID: tokenA, UpstreamModel: "actual"})
	// The deny list is applied after the route exists: a new candidate for a denied
	// model is refused at write time, which is a different rule than this test.
	seedModelSetting(t, store, tokenA, "blocked", false, true)
	require.NoError(t, store.ToggleAccountToken(ctx, tokenB, false))
	s.bumpCatalog()

	h := s.Handler()
	w := post(h, "/api/v1/admin/downstream-keys/preview", `{"name":"草稿","scope":{"mode":"allow","allow":["deepseek-*","qwen-*","gemini-*"]}}`)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	var body previewResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	require.NotZero(t, body.Version, "the preview must name the catalog snapshot it used")
	require.Len(t, body.Visible, 1)
	require.Equal(t, "deepseek-chat", body.Visible[0].Name)
	require.Equal(t, visibleRoute, body.Visible[0].RouteID)
	require.Equal(t, []int64{tokenA}, body.Visible[0].Tokens)
	require.False(t, body.Visible[0].Streaming, "no streaming evidence was recorded")
	hidden := map[int64]string{}
	for _, item := range body.Hidden {
		hidden[item.RouteID] = item.Reason
	}
	require.Equal(t, "route_disabled", hidden[staleRoute])
	require.Equal(t, "model_disabled", hidden[blockedRoute], "a manually denied model is not reachable")
	require.Equal(t, "no_enabled_source", hidden[qwenRoute], "a disabled upstream key is not a source")
	require.Equal(t, "model_disallowed", hidden[otherRoute], "the pattern does not cover this model")
	require.Equal(t, []string{"规则「gemini-*」当前没有命中任何模型"}, body.Warnings)

	// Narrowing the dialects to one the channel cannot speak must move the model
	// from visible to hidden with the protocol reason, not silently drop it.
	w = post(h, "/api/v1/admin/downstream-keys/preview", `{"name":"草稿","scope":{"mode":"allow","allow":["deepseek-*"]},"clients":["gemini"]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	body = previewResponse{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	require.Empty(t, body.Visible)
	hidden = map[int64]string{}
	for _, item := range body.Hidden {
		hidden[item.RouteID] = item.Reason
	}
	require.Equal(t, "protocol_unsupported", hidden[visibleRoute], "a chat-only channel cannot serve a Gemini client")
	require.Equal(t, "model_disallowed", hidden[otherRoute])

	// A draft that only carries the legacy exact-name list is read as an allow list
	// of those names, which is what the stored policy will be.
	w = post(h, "/api/v1/admin/downstream-keys/preview", `{"name":"旧","models":["deepseek-chat"]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	body = previewResponse{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	require.Len(t, body.Visible, 1)
	require.Equal(t, "deepseek-chat", body.Visible[0].Name)
	hidden = map[int64]string{}
	for _, item := range body.Hidden {
		hidden[item.RouteID] = item.Reason
	}
	require.Equal(t, "model_disallowed", hidden[qwenRoute])

	// Malformed drafts are refused with one code, whatever made them invalid.
	for _, draft := range []string{
		`{"name":"坏","scope":{"mode":"maybe"}}`,
		`{"name":"坏","scope":{"mode":"allow","allow":["re:("]}}`,
		`{"name":"坏","scope":{"mode":"allow","allow":["  "]}}`,
		`{"name":"坏","clients":["chat","chat"]}`,
		`{"name":"坏","clients":["grpc"]}`,
	} {
		w = post(h, "/api/v1/admin/downstream-keys/preview", draft)
		require.EqualValues(t, http.StatusBadRequest, w.Code, "%s -> %v %v", draft, w.Code, w.Body.String())
	}
	require.Equal(t, "invalid_clients", problemCode(t, post(h, "/api/v1/admin/downstream-keys/preview", `{"name":"坏","clients":["grpc"]}`)))
	require.Equal(t, "invalid_scope_models", problemCode(t, post(h, "/api/v1/admin/downstream-keys/preview", `{"name":"坏","scope":{"mode":"allow","allow":["re:("]}}`)))

	// A rule copied from JavaScript is accepted as a literal; what it cannot keep
	// is a construct RE2 does not have (the lookahead), and the refusal must name
	// it instead of only quoting the parser.
	w = post(h, "/api/v1/admin/downstream-keys/preview", `{"name":"坏","scope":{"mode":"allow","allow":["re:/^gpt-(?!.*image)/i"]}}`)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "%v %v", w.Code, w.Body.String())
	require.Equal(t, "invalid_scope_models", problemCode(t, w))
	for _, want := range []string{"无法编译", "RE2 正则不支持", "排除规则"} {
		require.Contains(t, w.Body.String(), want)
	}
	require.NotContains(t, w.Body.String(), "JS 字面量", "the `/…/i` wrapper is supported now")
}

// TestPreviewDownstreamKeyExplainsRateAndBilling pins the two reasons that depend
// on per-key settings rather than on the catalog: an unconfirmed rate window and a
// lapsed billing confirmation both hide every source.
func TestPreviewDownstreamKeyExplainsRateAndBilling(t *testing.T) {
	s, store := catalogServer(t)
	siteID := seedSite(t, store, "自己")
	accountID := seedAccount(t, store, siteID, "zf")
	tokenA := seedToken(t, store, accountID, "ds", "sk-ds")
	tokenB := seedToken(t, store, accountID, "cheap", "sk-cheap")
	seedModelSetting(t, store, tokenA, "actual", true, true)
	seedModelSetting(t, store, tokenB, "actual", true, true)
	seedBilling(t, store, tokenA, "balance", time.Now().Add(time.Hour), 3)
	seedBilling(t, store, tokenB, "balance", time.Now().Add(-time.Hour), 1)
	expensive := seedRoute(t, store, "expensive-model", true, domain.Channel{TokenID: tokenA, UpstreamModel: "actual"})
	lapsed := seedRoute(t, store, "lapsed-model", true, domain.Channel{TokenID: tokenB, UpstreamModel: "actual"})
	s.bumpCatalog()

	w := post(s.Handler(), "/api/v1/admin/downstream-keys/preview", `{"name":"价","maxRate":2}`)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	var body previewResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	require.Empty(t, body.Visible, "no source fits the ceiling")
	hidden := map[int64]string{}
	for _, item := range body.Hidden {
		hidden[item.RouteID] = item.Reason
	}
	require.Equal(t, "rate_out_of_range", hidden[expensive])
	require.Equal(t, "billing_invalid", hidden[lapsed], "billing is checked before the rate window")
}
