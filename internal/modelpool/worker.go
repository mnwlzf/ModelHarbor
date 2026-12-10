package modelpool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/gateway"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/scheduler"
)

// maxConcurrentProbes bounds how many channel challenges one worker runs at the
// same time. A probe is a 45-second network visit; running them strictly one at
// a time let a single slow channel delay every other key's recovery, while
// unbounded concurrency would turn a site-wide outage into a burst the upstream
// (and the per-origin gate) cannot absorb. Three in flight is the documented
// default.
const maxConcurrentProbes = 3

// probeSlots is a counting semaphore over probe executions.
type probeSlots struct{ ch chan struct{} }

func newProbeSlots(n int) *probeSlots {
	if n < 1 {
		n = 1
	}
	return &probeSlots{ch: make(chan struct{}, n)}
}

// acquire waits for a free slot, or gives up when the context ends.
func (p *probeSlots) acquire(ctx context.Context) error {
	select {
	case p.ch <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// release frees a slot.
func (p *probeSlots) release() {
	select {
	case <-p.ch:
	default:
	}
}

// inFlight reports how many slots are currently taken; tests and logs use it.
func (p *probeSlots) inFlight() int { return len(p.ch) }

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
		// 只做观测：Track 记录这一次 tick 的结果，先跑后睡的顺序不变。
		if err := scheduler.Track("pool.maintain", 15*time.Second, func() error { return w.Tick(ctx, time.Now()) }); err != nil && ctx.Err() == nil {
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
	if err := w.Store.PruneProtocolContexts(ctx, now); err != nil {
		return err
	}
	w.pruneProbeHistory(ctx, now)
	if err := w.Store.ReconcileModelPools(ctx, now); err != nil {
		return err
	}
	tokens, err := w.Store.PoolTokens(ctx)
	if err != nil {
		return err
	}
	slots := newProbeSlots(maxConcurrentProbes)
	var wg sync.WaitGroup
	for _, id := range tokens {
		if ctx.Err() != nil {
			break
		}
		if err = slots.acquire(ctx); err != nil {
			break
		}
		wg.Add(1)
		go func(token int64) {
			defer wg.Done()
			defer slots.release()
			if e := w.work(ctx, token, now); e != nil {
				// One broken key must not abort maintenance for every other key.
				w.Logger.Warn("model_pool.work_failed", "token_id", token, "error_class", diagnostics.ErrorClass(e))
			}
		}(id)
	}
	wg.Wait()
	return nil
}

// pruneProbeHistory trims the probe trail on its own cadence. The store owns the
// throttle (MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES), because this tick runs
// every 15 seconds and deleting history on every pass would waste the database
// budget that the actual probes need. A prune failure is reported but never
// stops scheduling: history is an observability feature, not a precondition.
func (w *Worker) pruneProbeHistory(ctx context.Context, now time.Time) {
	events, decisions, pruned, err := w.Store.MaybePruneProbeHistory(ctx, now)
	if err != nil {
		w.Logger.Warn("model_pool.probe_prune_failed", "error_class", diagnostics.ErrorClass(err))
		return
	}
	if pruned {
		w.Logger.Debug("model_pool.probe_pruned", "events", events, "decisions", decisions)
	}
}

func (w *Worker) work(ctx context.Context, id int64, now time.Time) (workErr error) {
	site, account, token, _, err := w.Store.TokenCredential(ctx, id)
	if err != nil {
		return err
	}
	if !site.Enabled || !account.Enabled || !token.Enabled || !token.HasKey || site.Platform != "sub2api" && site.Platform != "new-api" {
		return nil
	}
	// Gate by configured site origin, shared by all its accounts and keys.
	// Alternate inference endpoints still share this conservative gate.
	origin := persistence.PoolOrigin(site.BaseURL)
	if origin == "" {
		return errors.New("invalid site url")
	}
	job, ok, err := w.Store.ReservePoolWork(ctx, id, origin, now)
	if err != nil || !ok {
		if err != nil {
			w.Logger.Warn("model_pool.reservation_failed", "token_id", id, "error_class", diagnostics.ErrorClass(err))
		} else {
			w.Logger.Debug("model_pool.work_waiting", "token_id", id, "reason", "not_due_or_budget_gate")
		}
		return err
	}
	return w.execute(ctx, id, job, now)
}

// execute is shared by regular maintenance and the first-discovery queue. Both
// lanes must reserve through the store before reaching network I/O.
func (w *Worker) execute(ctx context.Context, id int64, job persistence.PoolWork, now time.Time) (workErr error) {
	site, account, token, _, err := w.Store.TokenCredential(ctx, id)
	if err != nil {
		if job.First {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = w.Store.SkipFirstPoolWork(cleanup, job, time.Now())
		}
		return err
	}
	ctx = diagnostics.WithLogger(ctx, w.Logger, "token_id", id, "visit_id", job.VisitID, "site_id", site.ID, "model", job.Model, "upstream_protocol", job.Protocol, "client_protocol", job.ClientProtocol, "feature", job.Feature)
	start := time.Now()
	diagnostics.Log(ctx, slog.LevelInfo, "model_pool.work_started", "config_version", job.Version, "catalog_version", job.CatalogVersion, "daily_probe_limit", job.Config.ProbeDailyLimit, "probe_profile", job.Config.ProbeProfile, "recovery", len(job.Recovery) > 0, "recovery_scope_count", len(job.Recovery))
	defer func() {
		level := slog.LevelDebug
		if workErr != nil {
			level = slog.LevelWarn
		}
		diagnostics.Log(ctx, level, "model_pool.work_finished", "error_class", diagnostics.ErrorClass(workErr), "duration_ms", time.Since(start).Milliseconds())
	}()
	key, err := w.Store.Vault.Open(job.SealedKey, fmt.Sprintf("token:%d", id))
	if err != nil {
		if job.First {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = w.Store.SkipFirstPoolWork(cleanup, job, time.Now())
		}
		return err
	}
	// Re-read the source after reserving a visit. A concurrent endpoint change
	// must not let an old URL generate evidence for a new endpoint snapshot.
	site, account, token, _, err = w.Store.TokenCredential(ctx, id)
	if err != nil {
		return err
	}
	snapshot, err := w.Store.ProtocolSnapshot(ctx, id)
	if err != nil {
		return err
	}
	if snapshot != job.ProtocolSnapshot || !site.Enabled || !account.Enabled || !token.Enabled {
		diagnostics.Log(ctx, slog.LevelWarn, "model_pool.work_discarded", "reason", "source_changed_or_disabled")
		if job.First {
			return w.Store.SkipFirstPoolWork(ctx, job, now)
		}
		return nil
	}
	timeout, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if job.Model == "" {
		names, e := platform.ModelsForSite(timeout, site, key)
		if e != nil {
			diagnostics.Log(ctx, slog.LevelWarn, "model_pool.catalog_failed", "error_class", diagnostics.ErrorClass(e), "duration_ms", time.Since(start).Milliseconds())
			return w.Store.PoolWorkFailed(ctx, job, "catalog_unavailable", now)
		}
		e = w.Store.CommitPoolCatalog(ctx, job, names, now)
		if e == persistence.ErrRouteConflict {
			diagnostics.Log(ctx, slog.LevelWarn, "model_pool.work_discarded", "reason", "catalog_version_changed")
			return nil
		}
		if e == persistence.ErrInvalidModels {
			return w.Store.PoolWorkFailed(ctx, job, "catalog_invalid", now)
		}
		if e == nil {
			diagnostics.Log(ctx, slog.LevelInfo, "model_pool.catalog_completed", "model_count", len(names), "duration_ms", time.Since(start).Milliseconds())
		}
		return e
	}
	base, err := platform.InferenceBase(site)
	if err != nil {
		return w.Store.PoolWorkFailed(ctx, job, "endpoint_unavailable", now)
	}
	// Evidence must be bound to the base this visit really uses. A site with
	// several apiEndpoints rotates them, so the configuration-level hash alone
	// would let a probe on endpoint A admit endpoint B.
	endpointSnapshot, err := w.Store.ProtocolSnapshotForBase(ctx, id, base)
	if err != nil {
		return err
	}
	job.ProtocolSnapshot = endpointSnapshot
	client := platform.SiteClient(site, gateway.NewHTTPClient())
	defer client.CloseIdleConnections()
	if job.Feature == "continuation" || job.Feature == "continuation_start" {
		return w.continuationProbe(timeout, site, job, base, key, client, now)
	}
	if job.Feature != "" {
		// Per-feature capability probes remain for the explicit `coding` profile.
		// The default path never writes capability evidence other than the
		// basic/streaming proof the channel challenge carries.
		job.Challenge = false
		return w.codingProbe(timeout, job, base, key, client, now)
	}
	// The default path: one random arithmetic challenge per channel visit. It
	// replaces the old "one payload per model per feature" matrix and proves both
	// a conversation and a stream in a single paid request.
	job.Challenge = true
	return w.challengeProbe(ctx, job, base, key, client, now)
}

// Basic probes must leave room for hidden reasoning tokens: a 32-token budget
// made reasoning models return finish_reason=length and look unusable.
const (
	basicProbeOutputTokens     = 1024
	reasoningProbeOutputTokens = 2048
)

// needsMaxCompletionTokens reports chat models that reject max_tokens.
func needsMaxCompletionTokens(model string) bool {
	for _, prefix := range []string{"o1", "o3", "o4", "gpt-5"} {
		if strings.HasPrefix(model, prefix) {
			return true
		}
	}
	return false
}

func probeOutputTokens(model string) int {
	if needsMaxCompletionTokens(model) {
		return reasoningProbeOutputTokens
	}
	return basicProbeOutputTokens
}

// Fixed minimal text input; no tools, user content or multimodal capabilities.
//
// It is no longer on the default path: the scheduled probe is the channel
// challenge (see challenge.go), which asks a random arithmetic question so an
// upstream cannot answer from a cache. The per-feature payload is kept, and
// still used by the opt-in `coding` capability probes through codingPayload,
// because a rollback must not lose the ability to ask for a tool round-trip.
func probePayload(model, protocol string) map[string]json.RawMessage {
	v := map[string]any{"model": model, "stream": false}
	limit := probeOutputTokens(model)
	switch protocol {
	case "chat":
		v["messages"] = []any{map[string]any{"role": "user", "content": "Reply OK."}}
		if needsMaxCompletionTokens(model) {
			v["max_completion_tokens"] = limit
		} else {
			v["max_tokens"] = limit
		}
	case "messages":
		v["messages"] = []any{map[string]any{"role": "user", "content": "Reply OK."}}
		v["max_tokens"] = limit
	case "responses":
		v["input"] = "Reply OK."
		v["max_output_tokens"] = limit
		v["store"] = false
	case "gemini":
		v["contents"] = []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Reply OK."}}}}
		v["generationConfig"] = map[string]any{"maxOutputTokens": limit}
	}
	out := map[string]json.RawMessage{}
	for k, v := range v {
		out[k], _ = json.Marshal(v)
	}
	return out
}
