package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// poolRow 读一条池行的关键列。
type poolRow struct {
	status     string
	tested     int64
	validUntil int64
	dueAt      int64
	nextAt     int64
	failCount  int
}

func readPoolRow(t *testing.T, s *Store, token int64, model, protocol string) poolRow {
	t.Helper()
	var v poolRow
	require.NoError(t, s.DB.QueryRow(`SELECT status,tested_at,valid_until,due_at,next_at,fail_count FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=?`, token, model, protocol).Scan(&v.status, &v.tested, &v.validUntil, &v.dueAt, &v.nextAt, &v.failCount))
	return v
}

// 转换链路（messages→chat）的真实成功同样证明 chat 这条上游链路可用：池行必须被续成
// passed，否则一个整天在跑转换流量的通道仍然会被冷启动档当成"没人用"去重探。
func TestBusinessTrafficRenewsPoolRowAcrossProtocolConversion(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))

	before := readPoolRow(t, s, token, "m", "chat")
	require.Equal(t, "pending", before.status)

	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	at := now.Add(time.Minute)
	require.NoError(t, s.SaveBusinessObservation(ctx, BusinessObservation{
		TokenID: token, KeyID: 1, Model: "m", Client: "messages", Upstream: "chat",
		Snapshot: snapshot, Features: []string{"basic"},
	}, at))

	got := readPoolRow(t, s, token, "m", "chat")
	require.Equal(t, "passed", got.status, "转换链路的真实成功没有把池行续成通过")
	require.EqualValues(t, at.Unix(), got.tested)
	require.EqualValues(t, at.Add(24*time.Hour).Unix(), got.validUntil)
	require.EqualValues(t, at.Add(16*time.Hour).Unix(), got.dueAt)
	require.EqualValues(t, at.Add(16*time.Hour).Unix(), got.nextAt)

	// 流式回答（streaming）同样是硬证据，且同样不要求协议一致。
	later := at.Add(2 * time.Minute)
	require.NoError(t, s.SaveBusinessObservation(ctx, BusinessObservation{
		TokenID: token, KeyID: 1, Model: "m", Client: "responses", Upstream: "chat",
		Snapshot: snapshot, Features: []string{"streaming"},
	}, later))
	got = readPoolRow(t, s, token, "m", "chat")
	require.EqualValues(t, later.Unix(), got.tested, "流式流量没有续期")
	require.EqualValues(t, later.Add(24*time.Hour).Unix(), got.validUntil)
}

// 探针通过给出的有效是永久（domain.SupportPermanentUntil）。一次真实流量续期只允许
// 把它往前推，绝不允许缩回 now+24h——缩回等于让忙碌通道更快被重探。
func TestBusinessTrafficNeverShortensPermanentEvidence(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)

	passed := readPoolRow(t, s, token, "m", "chat")
	require.EqualValues(t, domain.SupportPermanentUntil, passed.validUntil)

	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	at := now.Add(time.Minute)
	require.NoError(t, s.SaveBusinessObservation(ctx, BusinessObservation{
		TokenID: token, KeyID: 1, Model: "m", Client: "chat", Upstream: "chat",
		Snapshot: snapshot, Features: []string{"basic"},
	}, at))

	got := readPoolRow(t, s, token, "m", "chat")
	require.EqualValues(t, domain.SupportPermanentUntil, got.validUntil, "流量续期把永久证据缩短了")
	require.EqualValues(t, domain.SupportPermanentUntil, got.nextAt, "流量续期把下一次计划时间拉近了")
	require.EqualValues(t, domain.SupportPermanentUntil, got.dueAt)
	require.EqualValues(t, at.Unix(), got.tested, "流量没有刷新见到证据的时间")
}

// 只有工具调用、没有正文也没有流的回答不证明"能对话"：不许拿它假装通过 basic。
func TestToolsOnlyTrafficDoesNotForgeBasicProof(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))

	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	require.NoError(t, s.SaveBusinessObservation(ctx, BusinessObservation{
		TokenID: token, KeyID: 1, Model: "m", Client: "chat", Upstream: "chat",
		Snapshot: snapshot, Features: []string{"tools"}, Calls: []string{"call-1"},
	}, now.Add(time.Minute)))

	got := readPoolRow(t, s, token, "m", "chat")
	require.Equal(t, "pending", got.status, "只有工具调用的流量把池行判成了通过")
	require.Zero(t, got.tested, "只有工具调用的流量续期了池行")
}

// 忙碌通道不能因为"没探测过"被摘出路由：一次真实的转换链路请求把池行写成 passed
// 之后，reconcile 必须为它发布路由候选——这正是"只跳过探测、不续期证据"会造成的
// 故障（省了一次探测，摘掉一条正在服务的通道）。全程没有任何探测。
func TestBusinessTrafficPublishesRoutingCandidateWithoutProbe(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"busy"}, now))

	routes, err := s.Routes(ctx)
	require.NoError(t, err)
	require.Empty(t, routes, "未探测的目录发布了路由")

	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	require.NoError(t, s.SaveBusinessObservation(ctx, BusinessObservation{
		TokenID: token, KeyID: 1, Model: "busy", Client: "messages", Upstream: "chat",
		Snapshot: snapshot, Features: []string{"basic"},
	}, now.Add(time.Minute)))

	require.NoError(t, s.ReconcileModelPools(ctx, now.Add(2*time.Minute)))
	routes, err = s.Routes(ctx)
	require.NoError(t, err)
	require.Len(t, routes, 1, "真实流量已经证明的通道没有被发布成路由候选")
	require.Equal(t, "busy", routes[0].Name)
	require.Len(t, routes[0].Channels, 1)
	require.Equal(t, token, routes[0].Channels[0].TokenID)
}
