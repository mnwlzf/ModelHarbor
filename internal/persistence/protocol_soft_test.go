package persistence

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// softCapabilityStore prepares one Key+model whose basic protocol path passed,
// which is the minimum every business observation requires.
func softCapabilityStore(t *testing.T) (*Store, int64, ProtocolSnapshot) {
	t.Helper()
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, token, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	poolPass(t, s, token, "m", "chat", now)
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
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
			err := s.SaveBusinessObservation(ctx, first, now)
			require.NoError(t, err)
			second := first
			second.Results, second.Calls, second.Features, second.Reasoning = []string{"call-1"}, tt.calls, tt.features, false
			err = s.SaveBusinessObservation(ctx, second, now.Add(time.Second))
			require.NoError(t, err)
			for feature, want := range map[string]string{"tool_roundtrip": tt.wantRoundtrip, "reasoning_tools": tt.wantReasoning} {
				v, err := s.ProtocolEvidence(ctx, token, "m", "chat", "chat", feature)
				if err != nil || v.Status != want {
					t.Fatalf("%s = %q, want %q (%v)", feature, v.Status, want, err)
				}
				var observation string
				err = s.DB.QueryRow(`SELECT observation FROM protocol_evidence WHERE token_id=? AND model='m' AND client_protocol='chat' AND upstream_protocol='chat' AND feature=?`, token, feature).Scan(&observation)
				if want != "passed" {
					require.True(t, errors.Is(err, sql.ErrNoRows), "%s stored evidence without proof (%v)", feature, err)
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
	applied, err := s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "passed", "", false, now)
	require.NoError(t, err)
	require.EqualValues(t, []string{"multimodal"}, applied)
	e := check("multimodal", "passed", "")
	if e.Source != "business_request" || e.DurationMs != 12 || e.Usage.Input == nil || *e.Usage.Input != 7 {
		t.Fatal("soft capability lost its usage observation", e)
	}
	check("web_search", "unverified", "") // only the requested dimension was observed
	// An unrelated 400 must not erase a live pass: the verdict is read inside the
	// write transaction, so a rejection that saw "unverified" before a concurrent
	// success committed can no longer overwrite the fresh pass.
	applied, err = s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "failed", "upstream_request_rejected", false, now.Add(2*time.Second))
	require.NoError(t, err)
	require.Empty(t, applied, "unrelated 400 erased a live pass")
	check("multimodal", "passed", "")
	// A 415 names the requested representation itself, so it still refutes.
	applied, err = s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "failed", "upstream_http_error", true, now.Add(3*time.Second))
	require.NoError(t, err)
	require.EqualValues(t, []string{"multimodal"}, applied)
	check("multimodal", "failed", "upstream_http_error")
	_, err = s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "passed", "", false, now.Add(4*time.Second))
	require.NoError(t, err)
	check("multimodal", "passed", "") // later traffic clears the failure
	_, err = s.SaveRequestCapabilityObservation(ctx, v, nil, "passed", "", false, now.Add(5*time.Second))
	require.NoError(t, err)
	_, err = s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "retry", "", false, now)
	require.True(t, errors.Is(err, ErrInvalidModels), "undecided soft status accepted", err)
}

// A chain without a live pass keeps recording the failure, so a genuine
// capability rejection still blocks; only a proven chain suppresses the verdict.
func TestBodyRejectionRecordsFailureWithoutLivePass(t *testing.T) {
	s, token, snapshot := softCapabilityStore(t)
	ctx := context.Background()
	now := time.Now()
	v := BusinessObservation{TokenID: token, KeyID: 91, Model: "m", Client: "chat", Upstream: "chat", Snapshot: snapshot, Requested: []string{"basic", "multimodal"}}
	applied, err := s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "failed", "upstream_request_rejected", false, now)
	require.NoError(t, err)
	require.EqualValues(t, []string{"multimodal"}, applied, "cold chain suppressed the first verdict")
	ev, err := s.ProtocolEvidence(ctx, token, "m", "chat", "chat", "multimodal")
	require.NoError(t, err)
	require.EqualValues(t, "failed", ev.Status)
	// An expired pass is not a live pass either: the chain must be able to learn
	// that the capability is broken again.
	_, err = s.DB.ExecContext(ctx, `UPDATE protocol_evidence SET status='passed',valid_until=? WHERE token_id=? AND model=? AND feature='multimodal'`, now.Add(-time.Hour).Unix(), token, "m")
	require.NoError(t, err)
	applied, err = s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "failed", "upstream_request_rejected", false, now.Add(2*time.Second))
	require.NoError(t, err)
	require.EqualValues(t, []string{"multimodal"}, applied, "expired pass suppressed a new verdict")
}

// Two requests that arrive together, one succeeding and one rejected with 400,
// must not leave the chain failed. Reading the pass and writing the verdict in
// one transaction makes both interleavings end at "passed".
func TestConcurrentSuccessAndBodyRejectionKeepPassed(t *testing.T) {
	s, token, snapshot := softCapabilityStore(t)
	ctx := context.Background()
	v := BusinessObservation{TokenID: token, KeyID: 91, Model: "m", Client: "chat", Upstream: "chat", Snapshot: snapshot, Requested: []string{"basic", "multimodal"}}
	now := time.Now()
	for i := 0; i < 20; i++ {
		// Start from the cold state the review described: no live pass yet, so the
		// 400 is the request that could write failed.
		_, err := s.DB.ExecContext(ctx, `DELETE FROM protocol_evidence WHERE token_id=? AND model=? AND feature='multimodal'`, token, "m")
		require.NoError(t, err)
		at := now.Add(time.Duration(i) * time.Second)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _ = s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "failed", "upstream_request_rejected", false, at)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = s.SaveRequestCapabilityObservation(ctx, v, []string{"multimodal"}, "passed", "", false, at)
		}()
		close(start)
		wg.Wait()
		ev, err := s.ProtocolEvidence(ctx, token, "m", "chat", "chat", "multimodal")
		require.NoError(t, err)
		require.EqualValues(t, "passed", ev.Status, "round %d: a 400 overwrote a concurrent pass", i)
	}
}
