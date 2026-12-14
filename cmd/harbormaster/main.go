// Command harbormaster 是 ModelHarbor 的唯一可执行入口：加载配置、装配应用、
// 启动 HTTP 服务与后台探测循环、优雅退出。
//
// 需求编号：MH-SPEC-09 NFR-REL-007（优雅退出）、NFR-REL-008（启动校验）、
// NFR-SEC-001/003（主密钥与管理员令牌）、NFR-OPS-001/002（配置与构建运行）。
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"modelharbor/internal/app"
	"modelharbor/internal/config"
	"modelharbor/internal/observability"
)

// version 由构建脚本通过 -ldflags "-X main.version=..." 覆盖；默认值标记 M0 开发版。
var version = "0.1.0-m0"

const shutdownTimeout = 10 * time.Second

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "harbormaster: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	// NFR-REL-008：配置非法直接拒绝启动，不做静默回退。
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}
	application, err := app.Build(cfg, version, nil)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := application.Close(); closeErr != nil {
			application.Logger.Error("storage.close_failed", "error_class", observability.ErrorClass(closeErr))
		}
	}()

	// NFR-REL-007：SIGINT/SIGTERM 后停止接受新请求，10 秒内等在途请求结束。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 后台循环：目录/探测 worker。DISABLE_WORKERS 只关后台循环，不关请求路径。
	workerCtx, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	application.StartWorkers(workerCtx)

	srv := application.Server()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()

	application.Logger.Info("http.server_started",
		"address", cfg.Address,
		"dataDir", cfg.DataDir,
		"businessZone", cfg.BusinessZone,
		"workersEnabled", !cfg.DisableWorkers,
		// NFR-SEC-003：只记录令牌来源，绝不打印令牌原文。
		"adminTokenSource", adminTokenSource(cfg),
		"version", version,
	)

	select {
	case listenErr := <-errCh:
		if errors.Is(listenErr, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("HTTP 服务异常退出: %w", listenErr)
	case <-ctx.Done():
		application.Logger.Info("http.shutdown_started")
	}

	stopWorkers()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		application.Logger.Error("http.shutdown_failed", "error_class", observability.ErrorClass(err))
		return fmt.Errorf("优雅退出失败: %w", err)
	}
	application.Logger.Info("http.shutdown_finished")
	return nil
}

// adminTokenSource 只描述令牌从哪来（环境变量或 admin.token 文件），不包含令牌本身。
func adminTokenSource(cfg config.Config) string {
	if cfg.AdminToken != "" {
		return "env:MODELHARBOR_ADMIN_TOKEN"
	}
	return cfg.DataDir + string(os.PathSeparator) + "admin.token"
}
