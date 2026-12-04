// Package billing reconciles provider usage independently of generation traffic.
package billing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"math/big"
	"modelharbor/internal/domain"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"net/http"
	"sync"
	"time"
)

type Worker struct {
	Auth   *managementauth.Manager
	Logger *slog.Logger
	Jitter func() time.Duration
	Store  *persistence.Store
	Client *http.Client
	mu     sync.Mutex
}

func New(s *persistence.Store) *Worker {
	return &Worker{Store: s, Auth: managementauth.New(s), Client: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func (w *Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := w.Tick(ctx, now); err != nil && ctx.Err() == nil && w.Logger != nil {
				w.Logger.Error("billing.tick_failed", "error", err.Error())
			}
		}
	}
}
func (w *Worker) Tick(ctx context.Context, now time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.Store.SeedBillingPending(ctx, now); err != nil {
		if w.Logger != nil {
			w.Logger.Error("billing.seed_failed", "error", err.Error())
		}
		return err
	}
	if err := w.Store.MatchCachedBilling(ctx, now); err != nil {
		if w.Logger != nil {
			w.Logger.Error("billing.local_match_failed", "error", err.Error())
		}
		return err
	}
	tasks, err := w.Store.DueBillingTasks(ctx, now)
	if err != nil {
		if w.Logger != nil {
			w.Logger.Error("billing.task_load_failed", "error", err.Error())
		}
		return err
	}
	for _, t := range tasks {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		credential, err := w.Store.AccountManagementCredential(ctx, t.AccountID)
		if err != nil {
			if w.Logger != nil {
				w.Logger.Warn("billing.page_blocked", "account_id", t.AccountID, "model", t.Model, "day", t.Day, "page", t.Page, "reason", "management_credential_required")
			}
			if err = w.Store.BillingReadFailed(ctx, t, now, "management_credential_required", 15*time.Minute, true); err != nil {
				return err
			}
			continue
		}
		// At most one read at a time across all origins. Persisted gates add spacing.
		jitter := time.Duration(0)
		if w.Jitter != nil {
			jitter = w.Jitter()
		} else if n, e := rand.Int(rand.Reader, big.NewInt(21)); e == nil {
			jitter = time.Duration(n.Int64()) * time.Second
		}
		accepted, err := w.Store.ReserveBillingRead(ctx, t, now, jitter)
		if err != nil {
			if w.Logger != nil {
				w.Logger.Error("billing.read_budget_check_failed", "account_id", t.AccountID, "model", t.Model, "day", t.Day, "page", t.Page, "error", err.Error())
			}
			return err
		}
		if !accepted {
			if w.Logger != nil {
				w.Logger.Debug("billing.page_waiting", "account_id", t.AccountID, "model", t.Model, "day", t.Day, "page", t.Page, "reason", "account_or_origin_gate")
			}
			continue
		}
		started := time.Now()
		if w.Logger != nil {
			digest := sha256.Sum256([]byte(t.Origin))
			w.Logger.Info("billing.page_started", "account_id", t.AccountID, "site_id", t.SiteID, "origin_id", hex.EncodeToString(digest[:8]), "model", t.Model, "day", t.Day, "page", t.Page, "page_size", t.PageSize, "total_before", t.Total, "checkpoint_time", t.CheckpointTime, "checkpoint_id", t.CheckpointID, "head_id", t.HeadID)
		}
		_ = credential // Manager reloads it under the shared account lock after reservation.
		if w.Auth == nil {
			w.Auth = managementauth.New(w.Store)
		}
		var page platform.Sub2APIUsagePage
		err = w.Auth.DoOnce(ctx, t.AccountID, func(site domain.Site, access string) error {
			client := platform.SiteClient(site, w.Client)
			defer client.CloseIdleConnections()
			var fetchErr error
			page, fetchErr = platform.FetchSub2APIUsage(ctx, client, site.BaseURL, access, t.Model, t.Day, t.Page, t.PageSize, "time_desc")
			var usageErr *platform.UsageFetchError
			if errors.As(fetchErr, &usageErr) && usageErr.Code == "upstream_unauthorized" {
				return platform.ErrManagementUnauthorized
			}
			return fetchErr
		})
		if err != nil {
			failure := &platform.UsageFetchError{Code: "upstream_unavailable", Retry: 5 * time.Minute}
			_ = errors.As(err, &failure)
			if errors.Is(err, managementauth.ErrRefreshedDeferred) {
				failure = &platform.UsageFetchError{Code: "management_refreshed_deferred", Retry: time.Minute}
			}
			if errors.Is(err, platform.ErrManagementUnauthorized) || errors.Is(err, managementauth.ErrReauthRequired) {
				failure = &platform.UsageFetchError{Code: "upstream_unauthorized", Retry: 15 * time.Minute, Pause: true}
			}
			if err = w.Store.BillingReadFailed(context.WithoutCancel(ctx), t, now, failure.Code, failure.Retry, failure.Pause); err != nil {
				if w.Logger != nil {
					w.Logger.Error("billing.failure_state_persist_failed", "account_id", t.AccountID, "model", t.Model, "day", t.Day, "page", t.Page, "error", err.Error())
				}
				return err
			}
			if w.Logger != nil {
				w.Logger.Warn("billing.page_failed", "account_id", t.AccountID, "model", t.Model, "day", t.Day, "page", t.Page, "error_code", failure.Code, "retry_after_seconds", int64(failure.Retry.Seconds()), "paused", failure.Pause, "elapsed_ms", time.Since(started).Milliseconds())
			}
			continue
		}
		if err = w.Store.ApplyBillingPage(ctx, t, page.Records, page.Total, now); err != nil {
			if w.Logger != nil {
				w.Logger.Error("billing.page_commit_failed", "account_id", t.AccountID, "model", t.Model, "day", t.Day, "page", t.Page, "records", len(page.Records), "total", page.Total, "error", err.Error())
			}
			return err
		}
		if w.Logger == nil {
			continue
		}
		progress, progressErr := w.Store.BillingTaskProgress(ctx, t.AccountID, t.Model, t.Day)
		if progressErr != nil {
			if w.Logger != nil {
				w.Logger.Error("billing.progress_read_failed", "account_id", t.AccountID, "model", t.Model, "day", t.Day, "error", progressErr.Error())
			}
		} else if w.Logger != nil {
			w.Logger.Info("billing.page_committed", "account_id", t.AccountID, "model", t.Model, "day", t.Day, "requested_page", t.Page, "records", len(page.Records), "total", page.Total, "next_page", progress.Page, "completed_rounds", progress.CompletedRounds, "checkpoint_id", progress.CheckpointID, "checkpoint_time", progress.CheckpointTime, "head_id", progress.HeadID, "head_time", progress.HeadTime, "tail_id", progress.TailID, "tail_time", progress.TailTime, "pending_count", progress.PendingCount, "matched_count", progress.MatchedCount, "status", progress.Status, "error_code", progress.LastError, "next_at", progress.NextAt, "elapsed_ms", time.Since(started).Milliseconds())
		}
	}
	return nil
}
