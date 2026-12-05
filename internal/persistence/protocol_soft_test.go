package persistence

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// softCapabilityStore prepares one Key+model whose basic protocol path passed,
// which is the minimum every business observation requires.
func softCapabilityStore(t *testing.T) (*Store, int64, ProtocolSnapshot) {
	t.Helper()
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, token, "chat")
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, token, "m", "chat", now)
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	return s, token, snapshot
}

func TestBusinessToolRoundtripRequiresSecondTurnReply(t *testing.T) {
	for _, tt := range []struct {
		name           string
		firstReasoning bool
		features       []string
		calls          []string
		wantRoundtrip  string
		wantReasoning  string
	}{
		{"second turn only calls another tool", true, []string{"tools"}, []string{"call-2"}, "unverified", "unverified"},
		{"second turn replies without thinking", true, []string{"basic"}, nil, "passed", "unverified"},
		{"second turn replies and thinks", true, []string{"basic", "reasoning"}, nil, "passed", "passed"},
		{"first turn had no thought", false, []string{"basic", "reasoning"}, nil, "passed", "unverified"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, token, snapshot := softCapabilityStore(t)
			ctx := context.Background()
			now := time.Now()
			first := BusinessObservation{TokenID: token, KeyID: 91, Model: "m", Client: "chat", Upstream: "chat", Snapshot: snapshot, Features: []string{"tools"}, Calls: []string{"call-1"}, Reasoning: tt.firstReasoning}
			if err := s.SaveBusinessObservation(ctx, first, now); err != nil {
				t.Fatal(err)
			}
			second := first
			second.Results, second.Calls, second.Features, second.Reasoning = []string{"call-1"}, tt.calls, tt.features, false
			if err := s.SaveBusinessObservation(ctx, second, now.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			for feature, want := range map[string]string{"tool_roundtrip": tt.wantRoundtrip, "reasoning_tools": tt.wantReasoning} {
				v, err := s.ProtocolEvidence(ctx, token, "m", "chat", "chat", feature)
				if err != nil || v.Status != want {
					t.Fatalf("%s = %q, want %q (%v)", feature, v.Status, want, err)
				}
				var observation string
				err = s.DB.QueryRow(`SELECT observation FROM protocol_evidence WHERE token_id=? AND model='m' AND client_protocol='chat' AND upstream_protocol='chat' AND feature=?`, token, feature).Scan(&observation)
				if want != "passed" {
					if !errors.Is(err, sql.ErrNoRows) {
						t.Fatalf("%s stored evidence without proof (%v)", feature, err)
					}
					continue
				}
				if err != nil || observation == "" {
					t.Fatalf("%s lost its usage observation: %q (%v)", feature, observation, err)
				}
			}
		})
	}
}

func TestRequestCapabilityObservationRecordsSoftTraffic(t *testing.T) {
	s, token, snapshot := softCapabilityStore(t)
	ctx := context.Background()
	now := time.Now()
	input, output := int64(7), int64(2)
	v := BusinessObservation{
		TokenID: token, KeyID: 91, Model: "m", Client: "chat", Upstream: "chat", Snapshot: snapshot,
		Requested:   []string{"basic", "multimodal", "web_search"},
		Observation: domain.ProtocolProbeObservation{PoolObservation: domain.PoolObservation{HTTPStatus: 200, DurationMs: 12}, Usage: domain.Usage{Input: &input, Output: &output, Source: "upstream"}},
	}
	check := func(feature, status, code string) domain.ProtocolEvidence {
		t.Helper()
		e, err := s.ProtocolEvidence(ctx, token, "m", "chat", "chat", feature)
		if err != nil || e.Status != status || e.ErrorCode != code {
			t.Fatalf("%s = %q/%q, want %q/%q (%v)", feature, e.Status, e.ErrorCode, status, code, err)
		}
		return e
	}
	if err := s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "passed", "", now); err != nil {
		t.Fatal(err)
	}
	e := check("multimodal", "passed", "")
	if e.Source != "business_request" || e.DurationMs != 12 || e.Usage.Input == nil || *e.Usage.Input != 7 {
		t.Fatal("soft capability lost its usage observation", e)
	}
	check("web_search", "unverified", "") // only the requested dimension was observed
	if err := s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "failed", "upstream_request_rejected", now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	check("multimodal", "failed", "upstream_request_rejected")
	if err := s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "passed", "", now.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	check("multimodal", "passed", "") // later traffic clears the failure
	if err := s.SaveRequestCapabilityObservation(ctx, v, nil, "passed", "", now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "retry", "", now); !errors.Is(err, ErrInvalidModels) {
		t.Fatal("undecided soft status accepted", err)
	}
}
