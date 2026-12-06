package modelpool

import (
	"context"
	"encoding/json"
	"errors"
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

var errPinnedEndpointUnavailable = errors.New("pinned continuation endpoint unavailable")

// continuationProbeBase returns the endpoint a continuation follow-up must use.
//
// A site may configure several apiEndpoints and platform.InferenceBase rotates
// between them on every call, but an upstream response id only exists on the
// host that produced it: sending the follow-up to a sibling endpoint turns every
// stateful probe into "response not found". The base URL recorded by the first
// turn therefore wins over rotation. An empty pin is a state row written before
// pinning existed; rotation is the only option there and must not fail it. A pin
// that is no longer one of the site's enabled endpoints ends the visit with
// endpoint_unavailable rather than silently changing hosts.
func continuationProbeBase(site domain.Site, pinned, fallback string) (string, error) {
	if pinned == "" {
		return fallback, nil
	}
	if len(site.APIEndpoints) == 0 {
		if pinned != site.BaseURL {
			return "", errPinnedEndpointUnavailable
		}
		return pinned, nil
	}
	for _, endpoint := range site.APIEndpoints {
		if endpoint.Enabled && endpoint.URL == pinned {
			return pinned, nil
		}
	}
	return "", errPinnedEndpointUnavailable
}

// Two visits verify real server-side context. The follow-up omits the random
// marker; an upstream that ignores previous_response_id cannot pass by echoing.
func (w *Worker) continuationProbe(ctx context.Context, site domain.Site, job persistence.PoolWork, base, key string, client *http.Client, now time.Time) error {
	state := persistence.ProbeResponseState{}
	var err error
	if job.Feature == "continuation_start" {
		state.Marker, err = secure.Token("probe_")
		// Only the first turn may pick a host, and it records the base URL that
		// will hold the upstream response id for the follow-up turn.
		state.BaseURL = base
	} else {
		state, err = w.Store.ProbeResponseState(ctx, job, now)
	}
	if err != nil {
		job.Feature = "continuation"
		return w.Store.CommitCodingProbe(ctx, job, "retry", "probe_response_context_expired", nil, now)
	}
	if job.Feature == "continuation" {
		pinned, pinErr := continuationProbeBase(site, state.BaseURL, base)
		if pinErr != nil {
			diagnostics.Log(ctx, slog.LevelWarn, "model_pool.continuation_probe_unavailable", "reason", "pinned_endpoint_unavailable")
			// The recorded host is gone or was disabled, so this visit cannot
			// continue the chain. Record a retry, never a failure: the capability
			// itself was not disproved. CommitCodingProbe drops the unusable
			// first-turn context, so the next visit re-establishes a fresh chain
			// on a live endpoint instead of pinning to a dead host.
			if err = w.Store.CommitCodingProbe(ctx, job, "retry", "endpoint_unavailable", nil, now); err != nil {
				if err == persistence.ErrRouteConflict || err == persistence.ErrModelDisabled {
					return nil
				}
				return err
			}
			return w.Store.PoolWorkFailed(ctx, job, "endpoint_unavailable", now)
		}
		base = pinned
	}
	input := "Remember this exact code: " + state.Marker + ". Reply OK."
	if job.Feature == "continuation" {
		input = "What exact code did I ask you to remember? Reply only that code."
	}
	// The pinned follow-up may use a different base than the rotating one chosen
	// above; evidence must name the host that actually answered.
	snapshot, snapErr := w.Store.ProtocolSnapshotForBase(ctx, job.TokenID, base)
	if snapErr != nil {
		return snapErr
	}
	job.ProtocolSnapshot = snapshot
	o := map[string]any{"model": job.Model, "input": input, "store": true, "max_output_tokens": 1024, "stream": false}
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
	// previous `passed` evidence cannot survive the validity CAS. A `failed` that
	// lands on evidence which is still valid is downgraded to `retry` by
	// CommitCodingProbe, which keeps the capability usable until it expires.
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
		return w.Store.PoolWorkFailedStatus(ctx, job, code, result.HTTPStatus, now, result.RetryAfter)
	}
	return err
}
