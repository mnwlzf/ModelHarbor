package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// 「来源与协议详情」同时展示两件事：探针看到了什么（探测证据），真实请求看到了
// 什么（最近流量）。后者来自 proxy_attempts，必须按 (Key, 模型, 上游协议) 取最新
// 一条，而且不能覆盖探测字段。
func TestOverviewShowsLatestTrafficOutcome(t *testing.T) {
	s, site, account, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()

	_, err := s.RefreshTokenModels(ctx, token, []string{"shared"}, true)
	require.NoError(t, err)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"shared"}, now))
	poolPass(t, s, token, "shared", "chat", now)

	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "traffic", MaxRpm: 100, MaxInflight: 10})
	require.NoError(t, err)
	require.NoError(t, s.BeginProxyRequest(ctx, domain.ProxyRequest{ID: "req-traffic", KeyID: key.ID, RouteID: 1, Status: "running", StartedAt: now.Format(time.RFC3339Nano)}))
	require.NoError(t, s.SaveAttempt(ctx, domain.ProxyAttempt{
		RequestID: "req-traffic", Sequence: 1, SiteID: site, AccountID: account, TokenID: token,
		TokenName:     "key",
		UpstreamModel: "shared", Protocol: "chat", UpstreamProtocol: "chat",
		Status: "succeeded", HTTPStatus: 200, DurationMs: 1234,
		StartedAt: now.Add(-2 * time.Second).Format(time.RFC3339Nano), FinishedAt: now.Format(time.RFC3339Nano),
	}))

	page, err := s.ModelPoolOverview(ctx, 1, 20, "shared")
	require.NoError(t, err)
	require.NotEmpty(t, page.Models)
	var probe *domain.ModelPoolProbe
	for i := range page.Models {
		for j := range page.Models[i].Sources {
			source := page.Models[i].Sources[j]
			for k := range source.Protocols {
				if source.TokenID == token && source.Protocols[k].Protocol == "chat" {
					probe = &source.Protocols[k]
				}
			}
		}
	}
	require.NotNil(t, probe, "the chat protocol row is missing")

	require.EqualValues(t, 200, probe.TrafficHTTPStatus, "最近流量的 HTTP 状态码没有透出")
	require.Equal(t, "succeeded", probe.TrafficStatus)
	require.EqualValues(t, 1234, probe.TrafficDurationMs)
	require.NotEmpty(t, probe.TrafficAt)
	require.Equal(t, "passed", probe.Status, "流量字段不能覆盖探测证据")
}
