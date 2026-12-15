package gateway

import (
	"context"
	"testing"

	"modelharbor/internal/domain"
	"modelharbor/internal/protocol"
)

// M4 管理代次（FR-UP-012 / docs/plan-m4.md §8）：recordAttempt 把候选携带的
// 准入时代次写入 AttemptData.ManagementEpoch；显式非零代次保留，缺省 0 不伪造。
func TestRecordAttemptCarriesManagementEpoch(t *testing.T) {
	env := newEnv(t, "http://127.0.0.1:1", testGoodUpstreamKey)
	ctx := context.Background()
	cases := []struct {
		name      string
		candEpoch int64
		dataEpoch int64
		want      int64
	}{
		{name: "candidate epoch is copied into attempt", candEpoch: 2, dataEpoch: 0, want: 2},
		{name: "explicit attempt epoch is preserved", candEpoch: 2, dataEpoch: 7, want: 7},
		{name: "zero candidate epoch stays zero", candEpoch: 0, dataEpoch: 0, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reqID, err := env.store.CreateRequest(ctx, domain.RequestRecord{
				Status: domain.RequestSucceeded, StartedAt: env.clock.Now(), Data: domain.RequestData{},
			})
			if err != nil {
				t.Fatalf("create request: %v", err)
			}
			cand := domain.Candidate{
				RouteID:          env.routeID,
				ChannelID:        env.tokens[0].ChannelID,
				TokenID:          env.tokens[0].ID,
				SiteID:           env.siteID,
				AccountID:        env.accountID,
				PublicModel:      testPublicModel,
				UpstreamModel:    testUpstreamModel,
				ClientProtocol:   domain.ProtocolChat,
				UpstreamProtocol: domain.ProtocolChat,
				Reason:           domain.ReasonEligible,
				ManagementEpoch:  tc.candEpoch,
			}
			env.gw.recordAttempt(ctx, reqID, 1,
				requestMeta{kind: protocol.KindChat, model: testUpstreamModel},
				cand, false, attemptSucceeded,
				domain.AttemptData{ManagementEpoch: tc.dataEpoch})

			attempts := env.attempts(t, reqID)
			if len(attempts) != 1 {
				t.Fatalf("attempts = %d, want 1", len(attempts))
			}
			if got := attempts[0].Data.ManagementEpoch; got != tc.want {
				t.Fatalf("attempt.data.managementEpoch = %d, want %d", got, tc.want)
			}
		})
	}
}

// 候选快照（请求详情里的 decision.candidates）同样保留管理代次：网关把规划器产出的
// 候选原样写入 RequestData.Decision，不复制/重算代次。
func TestRequestCandidateSnapshotKeepsManagementEpoch(t *testing.T) {
	env := newEnv(t, "http://127.0.0.1:1", testGoodUpstreamKey)
	ctx := context.Background()
	candidates := []domain.Candidate{{
		RouteID: env.routeID, ChannelID: env.tokens[0].ChannelID, TokenID: env.tokens[0].ID,
		SiteID: env.siteID, AccountID: env.accountID, PublicModel: testPublicModel,
		UpstreamModel: testUpstreamModel, ClientProtocol: domain.ProtocolChat,
		UpstreamProtocol: domain.ProtocolChat, Reason: domain.ReasonEligible, ManagementEpoch: 3,
	}}
	reqID, err := env.store.CreateRequest(ctx, domain.RequestRecord{
		Status: domain.RequestSucceeded, StartedAt: env.clock.Now(), Data: domain.RequestData{
			Decision: domain.Decision{RouteID: env.routeID, Candidates: candidates},
		},
	})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	// 通过 store 重新读出，确认决策快照的 JSON 往返仍携带 managementEpoch（omitempty 不丢非零值）。
	record, err := env.store.GetRequest(ctx, reqID)
	if err != nil {
		t.Fatalf("get request: %v", err)
	}
	if len(record.Data.Decision.Candidates) != 1 {
		t.Fatalf("decision candidates = %d, want 1", len(record.Data.Decision.Candidates))
	}
	if got := record.Data.Decision.Candidates[0].ManagementEpoch; got != 3 {
		t.Fatalf("decision candidate managementEpoch = %d, want 3", got)
	}
}
