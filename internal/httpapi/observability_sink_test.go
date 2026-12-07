package httpapi

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// Emit → 队列 → Sink.WriteBatch → observability_events。这条链是"没有观测就无法
// 验收"的唯一出口，所以必须有一个真实的端到端测试。
func TestObservabilitySinkPersistsEmittedEvents(t *testing.T) {
	vault, err := secure.New(make([]byte, 32))
	require.NoError(t, err)
	store, err := persistence.Open(filepath.Join(t.TempDir(), "obs-sink.db"), vault)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })

	require.NotNil(t, registerObservabilitySink(store))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	at := time.Date(2026, 12, 7, 11, 12, 3, 0, time.Local)
	observability.Emit(ctx, observability.Event{
		Kind: observability.KindProbeResult, At: at, TokenID: 8, Protocol: "chat",
		Model: "deepseek-v4-pro", Outcome: "healthy", Trigger: "cold_warm",
		HTTPStatus: 200, DurationMs: 812, TokensIn: 72, TokensOut: 3,
	})
	observability.Emit(ctx, observability.Event{
		Kind: observability.KindGateDecision, At: at, TokenID: 8, RequestID: "req_1",
		Protocol: "chat", Outcome: "chosen",
		Fields: map[string]any{"routeId": 3, "candidates": []any{}},
	})
	require.NoError(t, observability.Flush(ctx), "flush must hand every queued event to the sink")

	items, _, err := store.ObservabilityEventPage(ctx, persistence.ObservabilityEventFilter{Limit: 10})
	require.NoError(t, err)
	require.EqualValues(t, 2, len(items), "both events must be on disk")

	probes, _, err := store.ObservabilityEventPage(ctx, persistence.ObservabilityEventFilter{Kind: observability.KindProbeResult, Limit: 10})
	require.NoError(t, err)
	require.EqualValues(t, 1, len(probes))
	require.EqualValues(t, 8, probes[0].TokenID)
	require.Equal(t, "cold_warm", probes[0].Trigger)

	decisions, _, err := store.ObservabilityEventPage(ctx, persistence.ObservabilityEventFilter{Kind: observability.KindGateDecision, Limit: 10})
	require.NoError(t, err)
	require.EqualValues(t, 1, len(decisions))
	require.EqualValues(t, float64(3), decisions[0].Fields["routeId"])
}

// 没有绑定存储时 Sink 必须安静地什么都不做（测试与工具链会走到这条路）。
func TestObservabilitySinkWithoutStoreIsANoOp(t *testing.T) {
	sink := &observabilitySink{}
	require.NoError(t, sink.WriteBatch(context.Background(), []observability.Event{{Kind: observability.KindProbeResult}}))
	count, err := sink.Prune(context.Background(), time.Now())
	require.NoError(t, err)
	require.EqualValues(t, 0, count)
}
