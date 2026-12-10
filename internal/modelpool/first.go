package modelpool

import (
	"context"
	"log/slog"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/persistence"
	"modelharbor/internal/scheduler"
)

// RunFirst owns a separate bounded first-discovery lane. It never sleeps on the
// regular maintenance timer; both lanes share the store's durable work leases.
// A single executor bounds memory and keeps first discovery from saturating an
// upstream. Per-origin reservation gates remain authoritative across restarts.
func (w *Worker) RunFirst(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		// 只做观测：Track 记录这一次 tick 的结果，执行顺序与错误处理保持原样。
		if err := scheduler.Track("pool.first", time.Second, func() error { return w.TickFirst(ctx, time.Now()) }); err != nil && ctx.Err() == nil {
			w.Logger.Warn("model_pool.first_tick_failed", "error_class", diagnostics.ErrorClass(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *Worker) TickFirst(ctx context.Context, now time.Time) error {
	tokens, err := w.Store.FirstPoolTokens(ctx, now)
	if err != nil {
		return err
	}
	for _, id := range tokens {
		if err = ctx.Err(); err != nil {
			return err
		}
		site, _, token, _, readErr := w.Store.TokenCredential(ctx, id)
		if readErr != nil {
			continue
		}
		if !token.HasKey || site.Platform != "sub2api" && site.Platform != "new-api" {
			continue
		}
		// One spelling of the origin for every gate reader and writer: a gate keyed
		// by a differently normalized URL is a gate nobody can find.
		origin := persistence.PoolOrigin(site.BaseURL)
		if origin == "" {
			continue
		}
		job, ok, reserveErr := w.Store.ReserveFirstPoolWork(ctx, id, origin, now)
		if reserveErr != nil {
			// One broken key must not abort the whole first-check lane.
			w.Logger.Warn("model_pool.first_reservation_failed", "token_id", id, "error_class", diagnostics.ErrorClass(reserveErr))
			continue
		}
		if !ok {
			continue
		}
		ctxJob := diagnostics.WithLogger(ctx, w.Logger, "lane", "first", "token_id", id, "visit_id", job.VisitID)
		diagnostics.Log(ctxJob, slog.LevelInfo, "model_pool.first_work_started", "model", job.Model, "protocol", job.Protocol)
		if err = w.execute(ctxJob, id, job, now); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			w.Logger.Warn("model_pool.first_work_failed", "token_id", id, "error_class", diagnostics.ErrorClass(err))
		}
		// Publish verified sources immediately, without waiting for normal Tick.
		if err = w.Store.ReconcileModelPools(ctx, time.Now()); err != nil {
			return err
		}
	}
	return nil
}
