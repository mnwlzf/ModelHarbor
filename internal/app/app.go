// Package app 负责把配置、存储、主密钥、上游适配、目录快照、规划器、探测 worker、
// 网关与管理 API 组装成一个可运行的应用。cmd 与端到端测试共用这一条装配路径，
// 避免"测试通过但真实进程少挂一个路由"的漂移。
//
// 需求编号：MH-SPEC-01 §3.3（主链路时序）、MH-SPEC-09 NFR-OPS-001。
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"modelharbor/internal/billing"
	"modelharbor/internal/bizclock"
	"modelharbor/internal/catalog"
	"modelharbor/internal/config"
	"modelharbor/internal/gateway"
	"modelharbor/internal/httpapi"
	"modelharbor/internal/httpapi/billingapi"
	"modelharbor/internal/httpapi/keyapi"
	"modelharbor/internal/httpapi/requestapi"
	"modelharbor/internal/httpapi/routeapi"
	"modelharbor/internal/httpapi/upstreamapi"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/modelpool"
	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/routing"
	"modelharbor/internal/secure"
	"modelharbor/internal/upstreamsync"
)

// App 是装配完成的进程内应用。Close 关闭存储；worker 由调用方用 ctx 控制生命周期。
type App struct {
	Config     config.Config
	Version    string
	Vault      *secure.Vault
	Store      *persistence.Store
	Clock      *bizclock.Clock
	Logger     *slog.Logger
	AdminToken string

	Catalog *catalog.Catalog
	Worker  *modelpool.Worker
	// First 是独立首探队列（FR-POOL-038 / DEC-014），与主动探测 worker 互不共享调度资源。
	First   *modelpool.FirstWorker
	Billing *billing.Worker
	Sync    *upstreamsync.Service
	// M4：管理会话托管与管理快照同步服务（FR-UP-009/013~025）。
	Auth       *managementauth.Manager
	Management *upstreamsync.ManagementService
	Gateway    *gateway.Gateway
	Handler    http.Handler
}

// Build 打开主密钥/存储并装配所有依赖。logger 为空时使用配置的 JSON 日志。
func Build(cfg config.Config, version string, logger *slog.Logger) (*App, error) {
	if logger == nil {
		logger = observability.NewLogger(cfg)
	}
	// NFR-SEC-001：主密钥与数据库分离；密钥错误必须拒绝启动。
	vault, err := secure.Open(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("打开主密钥失败: %w", err)
	}
	// NFR-SEC-003：显式令牌至少 24 字符，否则读取/生成 data/admin.token。
	adminToken, err := secure.LoadOrCreateAdminToken(cfg.DataDir, cfg.AdminToken)
	if err != nil {
		return nil, fmt.Errorf("管理员令牌无效: %w", err)
	}
	store, err := persistence.Open(filepath.Join(cfg.DataDir, "modelharbor.db"))
	if err != nil {
		return nil, fmt.Errorf("打开存储失败: %w", err)
	}
	// M4：会话 Refresh Token 托管、快照导入与凭证轮换需要在持久层内加解密（FR-UP-021）。
	store.SetVault(vault)
	clock := bizclock.New(cfg.Location)
	core := httpapi.NewCore(cfg, store, vault, clock, logger, adminToken, version)

	adapter := platform.New()
	cat := catalog.New(store, clock)
	worker := modelpool.New(store, vault, clock, adapter, logger, modelpool.Options{})
	firstWorker := modelpool.NewFirst(store, vault, clock, adapter, logger)
	planner := routing.New(store, clock, logger, routing.NewRoundRobin())
	syncService := &upstreamsync.Service{
		Store: store, Vault: vault, Clock: clock, Adapter: adapter, Logger: logger,
		// 目录刷新成功后立即唤醒探测并让目录快照失效（FR-UP-030 / NFR-PERF-003）。
		OnDiscovered: func(int64) {
			cat.Bump()
			worker.Trigger()
			firstWorker.Trigger()
		},
	}
	gw := gateway.New(gateway.Deps{
		Store: store, Vault: vault, Clock: clock, Config: cfg, Logger: logger,
		Adapter: adapter, Planner: planner, Catalog: cat,
	})
	// M2 Wave A：上游账单对账采集 worker（MH-SPEC-07 FR-BILL-001~012）。
	billingWorker := billing.NewWorker(store, vault, clock, logger, billing.OptionsFromConfig(cfg))
	// M4 Wave C：管理会话托管（续期/401 重试）与管理快照同步（FR-UP-009/013~025）。
	// 两者共享同一个 Manager 实例，保证每账号互斥同时覆盖会话续期与快照同步。
	authManager := managementauth.New(store, clock, logger)
	managementService := upstreamsync.NewManagementService(store, clock, authManager, logger,
		func(int64) {
			cat.Bump()
			worker.Trigger()
			firstWorker.Trigger()
		},
		syncService.DiscoverToken,
	)

	root, adminMux := buildRootMux(core, adminToken, gw)
	upstreamapi.Mount(adminMux, upstreamapi.Deps{
		Store: store, Vault: vault, Clock: clock, Adapter: adapter, Sync: syncService, Logger: logger,
		Auth: authManager, Management: managementService,
	})
	keyapi.Mount(adminMux, keyapi.Deps{
		Store: store, Vault: vault, Clock: clock, Catalog: cat, Logger: logger,
	})
	routeapi.Mount(adminMux, routeapi.Deps{
		Store: store, Clock: clock, Planner: planner, Worker: worker, Logger: logger,
		First: firstWorker,
		// GAP-26：*persistence.Store 满足 DecisionReader，决策进入 timeline。
		Decisions: store,
	})
	requestapi.Mount(adminMux, requestapi.Deps{Store: store, Clock: clock, Logger: logger})
	// 金额/价格/缓存三类报表及账单采集管理端点。
	billingSchedule := cfg.BillingSchedule()
	billingapi.Mount(adminMux, billingapi.Deps{
		Store: store, Clock: clock, Logger: logger,
		WorkersEnabled:   !cfg.DisableWorkers,
		ScheduleFallback: &billingSchedule,
	})

	return &App{
		Config: cfg, Version: version, Vault: vault, Store: store, Clock: clock,
		Logger: logger, AdminToken: adminToken, Catalog: cat, Worker: worker, First: firstWorker,
		Billing: billingWorker, Sync: syncService, Auth: authManager, Management: managementService,
		Gateway: gw, Handler: httpapi.WithMiddleware(root, logger),
	}, nil
}

// StartWorkers 启动后台循环；调用方负责在退出时取消 ctx。
func (a *App) StartWorkers(ctx context.Context) {
	if a.Config.DisableWorkers {
		return
	}
	a.Worker.Start(ctx)
	a.First.Start(ctx)
	if a.Billing != nil {
		a.Billing.Start(ctx)
	}
	// M4：会话续期扫描（启动先扫一次，之后每 60 秒）与管理快照同步（每 60 秒）。
	if a.Auth != nil {
		go a.Auth.Run(ctx)
	}
	if a.Management != nil {
		go a.Management.Run(ctx)
	}
}

// Close 释放存储。
func (a *App) Close() error { return a.Store.Close() }

// Server 构造 HTTP 服务（超时口径与生产一致）。
func (a *App) Server() *http.Server {
	return &http.Server{
		Addr:              a.Config.Address,
		Handler:           a.Handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// 不设 WriteTimeout：SSE 中继是长连接，超时由每次请求的 deadline 控制。
	}
}

func buildRootMux(core *httpapi.Core, adminToken string, gw *gateway.Gateway) (*http.ServeMux, *http.ServeMux) {
	root := http.NewServeMux()
	// 健康检查：无鉴权（MH-SPEC-10 §1.1）。
	root.HandleFunc("/healthz", core.HealthHandler())
	// 管理面：整个子 mux 由 AdminAuth 包裹，失败 401 且 no-store（NFR-SEC-005）。
	adminMux := http.NewServeMux()
	core.Mount(adminMux)
	root.Handle("/api/v1/admin/", httpapi.AdminAuth(adminToken, adminMux))
	// 调用面：四协议入口与模型列表（MH-SPEC-06 §2）。
	gw.Mount(root)
	// 根路径与未注册路径兜底（MH-SPEC-10 §1.1）。
	root.HandleFunc("/", core.IndexHandler())
	return root, adminMux
}
