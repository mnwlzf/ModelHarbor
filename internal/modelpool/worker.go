package modelpool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
)

type Worker struct {
	Store  *persistence.Store
	Logger *slog.Logger
}

func New(s *persistence.Store) *Worker {
	return &Worker{Store: s, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}
func (w *Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		if err := w.Tick(ctx, time.Now()); err != nil && ctx.Err() == nil {
			w.Logger.Warn("model_pool.tick_failed", "error_class", "storage_error")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (w *Worker) Tick(ctx context.Context, now time.Time) error {
	if err := w.Store.ReconcileModelPools(ctx, now); err != nil {
		return err
	}
	tokens, err := w.Store.PoolTokens(ctx)
	if err != nil {
		return err
	}
	for _, id := range tokens {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = w.work(ctx, id, now); err != nil {
			return err
		}
	}
	return nil
}
func (w *Worker) work(ctx context.Context, id int64, now time.Time) error {
	site, _, token, key, err := w.Store.TokenCredential(ctx, id)
	if err != nil {
		return err
	}
	if !token.HasKey || site.Platform != "sub2api" && site.Platform != "new-api" {
		return nil
	}
	// Gate by configured site origin, shared by all its accounts and keys.
	// Alternate inference endpoints still share this conservative gate.
	u, err := url.Parse(site.BaseURL)
	if err != nil {
		return err
	}
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	job, ok, err := w.Store.ReservePoolWork(ctx, id, origin, now)
	if err != nil || !ok {
		return err
	}
	key, err = w.Store.Vault.Open(job.SealedKey, fmt.Sprintf("token:%d", id))
	if err != nil {
		return err
	}
	// Re-read the source after reserving a visit. A concurrent endpoint change
	// must not let an old URL generate evidence for a new endpoint snapshot.
	site, _, token, _, err = w.Store.TokenCredential(ctx, id)
	if err != nil {
		return err
	}
	snapshot, err := w.Store.ProtocolSnapshot(ctx, id)
	if err != nil {
		return err
	}
	if snapshot != job.ProtocolSnapshot || !site.Enabled || !token.Enabled {
		return nil
	}
	timeout, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if job.Model == "" {
		names, e := platform.ModelsForSite(timeout, site, key)
		if e != nil {
			w.Logger.Warn("model_pool.catalog_failed", "token_id", id, "visit_id", job.VisitID, "error_class", "catalog_unavailable")
			return w.Store.PoolWorkFailed(ctx, job, "catalog_unavailable", now)
		}
		e = w.Store.CommitPoolCatalog(ctx, job, names, now)
		if e == persistence.ErrRouteConflict {
			return nil
		}
		if e == persistence.ErrInvalidModels {
			return w.Store.PoolWorkFailed(ctx, job, "catalog_invalid", now)
		}
		if e == nil {
			w.Logger.Info("model_pool.catalog_completed", "token_id", id, "visit_id", job.VisitID, "model_count", len(names))
		}
		return e
	}
	base, err := platform.InferenceBase(site)
	if err != nil {
		return w.Store.PoolWorkFailed(ctx, job, "endpoint_unavailable", now)
	}
	payload := probePayload(job.Model, job.Protocol)
	client := platform.SiteClient(site, gateway.NewHTTPClient())
	defer client.CloseIdleConnections()
	if job.Feature == "continuation" || job.Feature == "continuation_start" {
		return w.continuationProbe(timeout, job, base, key, client, now)
	}
	if job.Feature != "" {
		return w.codingProbe(timeout, job, base, key, client, now)
	}
	started := time.Now()
	capture := &probeResponse{header: make(http.Header)}
	result := gateway.Relay(timeout, client, capture, base, key, job.Protocol, job.Model, payload, false)
	status, code := "retry", result.Code
	if result.Status == "succeeded" {
		if !capture.overflow && basicReplyUsable(capture.body.Bytes(), job.Protocol) {
			status, code = "passed", ""
		} else {
			status, code = "failed", "probe_feature_not_observed"
		}
	} else if result.HTTPStatus == 401 || result.HTTPStatus == 403 || result.HTTPStatus == 400 || result.HTTPStatus == 404 || result.HTTPStatus == 422 {
		status = "failed"
	}
	observation := domain.PoolObservation{HTTPStatus: result.HTTPStatus, DurationMs: time.Since(started).Milliseconds(), UpstreamRequestID: result.UpstreamID, UpstreamClientRequestID: result.UpstreamClientID}
	err = w.Store.CommitPoolProbe(ctx, job, status, code, result.Usage, now, observation)
	if err == persistence.ErrRouteConflict || err == persistence.ErrModelDisabled {
		return nil
	}
	w.Logger.Info("model_pool.probe_completed", "token_id", id, "visit_id", job.VisitID, "protocol", job.Protocol, "status", status, "http_status", result.HTTPStatus, "duration_ms", observation.DurationMs, "error_class", code)
	if err == nil && status != "passed" {
		return w.Store.PoolWorkFailed(ctx, job, code, now, result.RetryAfter)
	}
	return err
}

// Fixed minimal text input; no tools, user content or multimodal capabilities.
func probePayload(model, protocol string) map[string]json.RawMessage {
	v := map[string]any{"model": model, "stream": false}
	switch protocol {
	case "chat":
		v["messages"] = []any{map[string]any{"role": "user", "content": "Reply OK."}}
		v["max_tokens"] = 32
		if strings.HasPrefix(model, "o1") || strings.HasPrefix(model, "o3") || strings.HasPrefix(model, "o4") || strings.HasPrefix(model, "gpt-5") {
			delete(v, "max_tokens")
			v["max_completion_tokens"] = 32
		}
	case "messages":
		v["messages"] = []any{map[string]any{"role": "user", "content": "Reply OK."}}
		v["max_tokens"] = 32
	case "responses":
		v["input"] = "Reply OK."
		v["max_output_tokens"] = 32
		v["store"] = false
	case "gemini":
		v["contents"] = []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Reply OK."}}}}
		v["generationConfig"] = map[string]any{"maxOutputTokens": 32}
	}
	out := map[string]json.RawMessage{}
	for k, v := range v {
		out[k], _ = json.Marshal(v)
	}
	return out
}
