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
	"strings"
	"syscall"
	"time"

	"modelharbor/internal/billing"
	"modelharbor/internal/config"
	"modelharbor/internal/httpapi"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/modelpool"
	"modelharbor/internal/persistence"
	"modelharbor/internal/qqbot"
	"modelharbor/internal/secure"
)

func main() {
	var level slog.Level
	if raw := os.Getenv("MODELHARBOR_LOG_LEVEL"); raw != "" {
		if err := level.UnmarshalText([]byte(strings.TrimSpace(raw))); err != nil {
			slog.New(slog.NewJSONHandler(os.Stdout, nil)).Error("invalid MODELHARBOR_LOG_LEVEL; expected DEBUG, INFO, WARN or ERROR")
			os.Exit(1)
		}
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	logger.Info("diagnostics.configured", "log_level", level.String(), "format", "json", "body_logging", false, "credential_logging", false)
	if err := run(logger); err != nil {
		logger.Error("startup failed", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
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
	store, err := persistence.Open(dbPath, vault)
	if err != nil {
		return err
	}
	defer store.DB.Close()
	if err = store.RecoverProxyRequests(context.Background()); err != nil {
		return err
	}
	// Validate both account management credentials and per-account keys at startup.
	if err = store.ValidateCredentials(context.Background()); err != nil {
		return err
	}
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
	api := &httpapi.Server{Store: store, TokenHash: secure.Hash(token), Logger: logger, QQBot: bot, Auth: auth}
	server := &http.Server{Addr: cfg.Address, Handler: api.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
	listener, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return err
	}
	logger.Info("ModelHarbor listening", "address", listener.Addr().String(), "dataDir", cfg.DataDir)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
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
	poolDone := make(chan struct{})
	go func() { defer close(poolDone); worker := modelpool.New(store); worker.Logger = logger; worker.Run(ctx) }()
	defer func() { stop(); <-poolDone; <-syncDone; <-billingDone; <-refreshDone }()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			logger.Error("graceful shutdown failed", "error", err)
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
