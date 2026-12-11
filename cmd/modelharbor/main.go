package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	// Embed the IANA database so MODELHARBOR_BUSINESS_ZONE resolves on a minimal
	// image too (alpine ships tzdata, a scratch/distroless build does not).
	_ "time/tzdata"

	"modelharbor/internal/billing"
	"modelharbor/internal/bizclock"
	"modelharbor/internal/config"
	"modelharbor/internal/diagnostics"
	"modelharbor/internal/httpapi"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/modelpool"
	"modelharbor/internal/persistence"
	"modelharbor/internal/qqbot"
	"modelharbor/internal/secure"
)

func main() {
	// -snapshot copies a live database for the acceptance harness without
	// starting a second instance. It must run before any logging or service
	// setup, and it never touches the network.
	if len(os.Args) > 1 && os.Args[1] == "-snapshot" {
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "usage: modelharbor -snapshot <source.db> <destination.db>")
			os.Exit(2)
		}
		if err := persistence.SnapshotDatabase(context.Background(), os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, "snapshot failed:", err)
			os.Exit(1)
		}
		return
	}
	var level slog.Level
	if raw := os.Getenv("MODELHARBOR_LOG_LEVEL"); raw != "" {
		if err := level.UnmarshalText([]byte(strings.TrimSpace(raw))); err != nil {
			slog.New(slog.NewJSONHandler(os.Stdout, nil)).Error("invalid MODELHARBOR_LOG_LEVEL; expected DEBUG, INFO, WARN or ERROR")
			os.Exit(1)
		}
	}
	logger := slog.New(diagnostics.NewDedupeHandler(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})))
	runID, err := secure.Token("run_")
	if err != nil {
		logger.Error("process.startup_failed", "stage", "run_id", "error_class", diagnostics.ErrorClass(err))
		os.Exit(1)
	}
	logger = logger.With("run_id", runID)
	if info, ok := debug.ReadBuildInfo(); ok {
		revision, modified := "unknown", false
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				revision = setting.Value
			}
			if setting.Key == "vcs.modified" {
				modified = setting.Value == "true"
			}
		}
		logger.Info("process.started", "go_version", info.GoVersion, "revision", revision, "modified", modified)
	}
	logger.Info("diagnostics.configured", "log_level", level.String(), "format", "json", "body_logging", false, "credential_logging", false)
	if err := run(logger); err != nil {
		logger.Error("process.failed", "error_class", diagnostics.ErrorClass(err))
		os.Exit(1)
	}
}

func run(logger *slog.Logger) (runErr error) {
	stage := "load_configuration"
	defer func() {
		if runErr != nil {
			logger.Error("process.stage_failed", "stage", stage, "error_class", diagnostics.ErrorClass(runErr))
		}
	}()
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// One business zone for the whole process: day boundaries, API timestamps
	// and the console all read it, so "today" cannot mean three things.
	if err = bizclock.Configure(cfg.BusinessZone); err != nil {
		return err
	}
	logger.Info("timezone.configured", "business_zone", bizclock.Name(), "offset_minutes", bizclock.OffsetMinutes(time.Now()))
	stage = "initialize_services"
	bot, err := qqbot.New(cfg.NapCatURL, cfg.NapCatToken)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return err
	}
	dbPath := filepath.Join(cfg.DataDir, "modelharbor.db")
	_, statErr := os.Stat(dbPath)
	if statErr != nil && !os.IsNotExist(statErr) {
		return statErr
	}
	key, err := secure.LoadOrCreate(filepath.Join(cfg.DataDir, "master.key"), os.IsNotExist(statErr))
	if err != nil {
		return err
	}
	vault, err := secure.New(key)
	if err != nil {
		return err
	}
	stage = "open_storage"
	store, err := persistence.Open(dbPath, vault)
	if err != nil {
		return err
	}
	defer store.DB.Close()
	// Probe history retention is configuration, not code: the maintenance loop
	// reads it from the store on every throttled prune pass.
	store.SetProbeRetention(persistence.ProbeRetention{
		EventHours:    cfg.ProbeEventRetentionHours,
		DecisionHours: cfg.ProbeDecisionRetentionHours,
		PruneInterval: time.Duration(cfg.ProbePruneIntervalMinutes) * time.Minute,
	})
	stage = "recover_requests"
	if err = store.RecoverProxyRequests(context.Background()); err != nil {
		return err
	}
	// Validate both account management credentials and per-account keys at startup.
	stage = "validate_credentials"
	if err = store.ValidateCredentials(context.Background()); err != nil {
		return err
	}
	logger.Info("process.storage_ready", "recovery_completed", true, "credentials_validated", true)
	stage = "load_administrator"
	token := cfg.AdminToken
	if token == "" {
		tokenPath := filepath.Join(cfg.DataDir, "admin.token")
		data, e := os.ReadFile(tokenPath)
		if os.IsNotExist(e) {
			token, e = secure.Token("mh_admin_")
			if e != nil {
				return e
			}
			e = os.WriteFile(tokenPath, []byte(token+"\n"), 0600)
		} else {
			token = strings.TrimSpace(string(data))
		}
		if e != nil {
			return e
		}
		if len(token) < 24 {
			return fmt.Errorf("invalid admin.token file")
		}
		logger.Info("administrator token stored locally", "path", tokenPath)
	}
	auth := managementauth.New(store)
	auth.Logger = logger
	api := &httpapi.Server{Store: store, TokenHash: secure.Hash(token), Logger: logger, QQBot: bot, Auth: auth}
	server := &http.Server{Addr: cfg.Address, Handler: api.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
	stage = "listen"
	listener, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return err
	}
	logger.Info("ModelHarbor listening", "address", listener.Addr().String(), "dataDir", cfg.DataDir)
	stage = "serve"
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Background loops are gated: an acceptance instance runs on a copy of the
	// live database, and a second credential-refresh loop would rotate the
	// one-time refresh token the live instance still owns (breaking it into
	// reauth_required) while the pool worker spent real provider quota.
	var waits []func()
	if cfg.DisableWorkers {
		logger.Warn("process.workers_disabled", "switch", "MODELHARBOR_DISABLE_WORKERS", "skipped", "credential_refresh,management_sync,pool_probe,pool_first,billing")
	} else {
		billingDone := make(chan struct{})
		go func() {
			defer close(billingDone)
			worker := billing.New(store)
			worker.Auth = auth
			worker.Logger = logger
			worker.Run(ctx)
		}()
		refreshDone := make(chan struct{})
		go func() { defer close(refreshDone); auth.Run(ctx) }()
		syncDone := make(chan struct{})
		go func() { defer close(syncDone); api.RunManagementSync(ctx) }()
		poolWorker := modelpool.New(store)
		poolWorker.Logger = logger
		poolDone := make(chan struct{})
		go func() { defer close(poolDone); poolWorker.Run(ctx) }()
		firstPoolDone := make(chan struct{})
		go func() { defer close(firstPoolDone); poolWorker.RunFirst(ctx) }()
		waits = append(waits,
			func() { <-firstPoolDone },
			func() { <-poolDone },
			func() { <-syncDone },
			func() { <-billingDone },
			func() { <-refreshDone },
		)
	}
	defer func() {
		stop()
		for _, wait := range waits {
			wait()
		}
	}()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		logger.Info("process.shutdown_started")
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			logger.Error("process.shutdown_failed", "error_class", diagnostics.ErrorClass(err))
		} else {
			logger.Info("process.shutdown_completed")
		}
	}()
	err = server.Serve(listener)
	stop()
	<-shutdownDone
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
