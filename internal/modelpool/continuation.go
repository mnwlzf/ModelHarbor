package modelpool

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// Two visits verify real server-side context. The follow-up omits the random
// marker; an upstream that ignores previous_response_id cannot pass by echoing.
func (w *Worker) continuationProbe(ctx context.Context, job persistence.PoolWork, base, key string, client *http.Client, now time.Time) error {
	state := persistence.ProbeResponseState{}
	var err error
	if job.Feature == "continuation_start" {
		state.Marker, err = secure.Token("probe_")
	} else {
		state, err = w.Store.ProbeResponseState(ctx, job, now)
	}
	if err != nil {
		job.Feature = "continuation"
		return w.Store.CommitCodingProbe(ctx, job, "retry", "probe_response_context_expired", nil, now)
	}
	input := "Remember this exact code: " + state.Marker + ". Reply OK."
	if job.Feature == "continuation" {
		input = "What exact code did I ask you to remember? Reply only that code."
	}
	o := map[string]any{"model": job.Model, "input": input, "store": true, "max_output_tokens": 256, "stream": false}
	if state.ID != "" {
		o["previous_response_id"] = state.ID
	}
	raw, _ := json.Marshal(o)
	var payload map[string]json.RawMessage
	json.Unmarshal(raw, &payload)
	capture := &probeResponse{header: make(http.Header)}
	start := time.Now()
	result := gateway.Relay(ctx, client, capture, base, key, "responses", job.Model, payload, false)
	observation := domain.ProtocolProbeObservation{PoolObservation: domain.PoolObservation{HTTPStatus: result.HTTPStatus, DurationMs: time.Since(start).Milliseconds(), UpstreamRequestID: result.UpstreamID, UpstreamClientRequestID: result.UpstreamClientID}, Usage: result.Usage}
	status, code := "retry", result.Code
	// Explicit rejections are terminal for this capability: record `failed` so the
	// previous `passed` evidence cannot survive the validity CAS.
	if result.HTTPStatus == 400 || result.HTTPStatus == 401 || result.HTTPStatus == 403 || result.HTTPStatus == 404 || result.HTTPStatus == 422 || capture.overflow {
		status = "failed"
	}
	if result.Status == "succeeded" && !capture.overflow {
		reply, decodeErr := parseProbeReply(capture.body.Bytes(), "responses", false)
		status, code = "failed", "probe_feature_not_observed"
		if decodeErr == nil && reply.Finish == "stop" {
			if job.Feature == "continuation_start" && domain.ValidCorrelationID(reply.ID) && reply.ID != "converted" && reply.Text != "" {
				state.ID = reply.ID
				err := w.Store.CommitResponseProbeStart(ctx, job, state, now)
				if err == persistence.ErrRouteConflict || err == persistence.ErrModelDisabled {
					return nil
				}
				diagnostics.Log(ctx, slog.LevelInfo, "model_pool.continuation_probe_started", "http_status", result.HTTPStatus, "duration_ms", observation.DurationMs, "persisted", err == nil)
				return err
			}
			if job.Feature == "continuation" && strings.TrimSpace(reply.Text) == state.Marker {
				status, code = "passed", ""
			}
		}
	}
	if job.Feature == "continuation_start" {
		job.Feature = "continuation"
	}
	err = w.Store.CommitCodingProbe(ctx, job, status, code, nil, now, observation)
	if err == persistence.ErrRouteConflict || err == persistence.ErrModelDisabled {
		return nil
	}
	diagnostics.Log(ctx, slog.LevelInfo, "model_pool.continuation_probe_completed", "status", status, "error_code", code, "persisted", err == nil, "http_status", result.HTTPStatus, "duration_ms", observation.DurationMs)
	if err == nil && status != "passed" {
		return w.Store.PoolWorkFailed(ctx, job, code, now, result.RetryAfter)
	}
	return err
}
