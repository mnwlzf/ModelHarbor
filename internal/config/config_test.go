// Package config 的单元测试：默认值与非法值拒绝（NFR-REL-008 / MH-SPEC-09 §5）。
package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

// configEnvNames 是 Load 读取的全部环境变量，测试前统一清空，避免受宿主环境影响。
var configEnvNames = []string{
	"MODELHARBOR_ADDRESS",
	"MODELHARBOR_DATA_DIR",
	"MODELHARBOR_ADMIN_TOKEN",
	"MODELHARBOR_BUSINESS_ZONE",
	"MODELHARBOR_LOG_LEVEL",
	"MODELHARBOR_DISABLE_WORKERS",
	"MODELHARBOR_ALLOW_PAID_SERVER_TOOLS",
	"MODELHARBOR_SSE_MAX_LINE_BYTES",
	"MODELHARBOR_SSE_EVENT_MAX_BYTES",
	"MODELHARBOR_SSE_EVENT_MAX_LINES",
	"MODELHARBOR_PROBE_EVENT_RETENTION_HOURS",
	"MODELHARBOR_PROBE_DECISION_RETENTION_HOURS",
	"MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES",
	"MODELHARBOR_BILLING_TICK_SECONDS",
	"MODELHARBOR_BILLING_FIRST_READ_DELAY_SECONDS",
	"MODELHARBOR_BILLING_PAGE_INTERVAL_SECONDS",
	"MODELHARBOR_BILLING_PAGE_JITTER_SECONDS",
	"MODELHARBOR_BILLING_ROUND_INTERVAL_SECONDS",
	"MODELHARBOR_BILLING_ACCOUNT_BUDGET_PER_HOUR",
	"MODELHARBOR_BILLING_ORIGIN_BUDGET_PER_HOUR",
}

func resetEnv(t *testing.T) {
	t.Helper()
	for _, name := range configEnvNames {
		t.Setenv(name, "")
	}
}

// TestLoadDefaults 覆盖 MH-SPEC-09 §5 配置表的默认值。
func TestLoadDefaults(t *testing.T) {
	resetEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("默认配置应合法，实际报错：%v", err)
	}
	if cfg.Address != "127.0.0.1:18080" {
		t.Errorf("Address = %q，期望 127.0.0.1:18080", cfg.Address)
	}
	if cfg.DataDir != "./data" {
		t.Errorf("DataDir = %q，期望 ./data", cfg.DataDir)
	}
	if cfg.AdminToken != "" {
		t.Errorf("AdminToken = %q，期望空（未显式设置）", cfg.AdminToken)
	}
	if cfg.BusinessZone != "Asia/Shanghai" {
		t.Errorf("BusinessZone = %q，期望 Asia/Shanghai", cfg.BusinessZone)
	}
	if cfg.Location == nil || cfg.Location.String() != "Asia/Shanghai" {
		t.Errorf("Location = %v，期望 Asia/Shanghai", cfg.Location)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v，期望 INFO", cfg.LogLevel)
	}
	if cfg.DisableWorkers {
		t.Error("DisableWorkers 默认应为 false")
	}
	if cfg.AllowPaidServerTools {
		t.Error("AllowPaidServerTools 默认应为 false")
	}
	if cfg.SSEMaxLineBytes != 256<<20 || cfg.SSEMaxEventBytes != 256<<20 {
		t.Errorf("SSE 单行/单事件上限 = %d/%d，期望 256 MiB", cfg.SSEMaxLineBytes, cfg.SSEMaxEventBytes)
	}
	if cfg.SSEMaxEventLines != 4096 {
		t.Errorf("SSEMaxEventLines = %d，期望 4096", cfg.SSEMaxEventLines)
	}
	if cfg.ProbeEventRetentionHours != 168 || cfg.ProbeDecisionRetentionHours != 168 {
		t.Errorf("探测保留期 = %d/%d，期望 168", cfg.ProbeEventRetentionHours, cfg.ProbeDecisionRetentionHours)
	}
	if cfg.ProbePruneIntervalMinutes != 60 {
		t.Errorf("ProbePruneIntervalMinutes = %d，期望 60", cfg.ProbePruneIntervalMinutes)
	}
}

// TestLoadOverrides 确认合法覆盖值被接受。
func TestLoadOverrides(t *testing.T) {
	resetEnv(t)
	t.Setenv("MODELHARBOR_ADDRESS", "0.0.0.0:19090")
	t.Setenv("MODELHARBOR_DATA_DIR", "D:/mh-data")
	t.Setenv("MODELHARBOR_ADMIN_TOKEN", "0123456789abcdef01234567")
	t.Setenv("MODELHARBOR_BUSINESS_ZONE", "UTC")
	t.Setenv("MODELHARBOR_LOG_LEVEL", "DEBUG")
	t.Setenv("MODELHARBOR_DISABLE_WORKERS", "yes")
	t.Setenv("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS", "1")
	t.Setenv("MODELHARBOR_SSE_MAX_LINE_BYTES", "1048576")
	t.Setenv("MODELHARBOR_SSE_EVENT_MAX_BYTES", "2097152")
	t.Setenv("MODELHARBOR_SSE_EVENT_MAX_LINES", "64")
	t.Setenv("MODELHARBOR_PROBE_EVENT_RETENTION_HOURS", "24")
	t.Setenv("MODELHARBOR_PROBE_DECISION_RETENTION_HOURS", "48")
	t.Setenv("MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES", "5")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("合法覆盖配置不应报错：%v", err)
	}
	if cfg.Address != "0.0.0.0:19090" || cfg.DataDir != "D:/mh-data" {
		t.Errorf("地址/数据目录覆盖失败：%q / %q", cfg.Address, cfg.DataDir)
	}
	if cfg.BusinessZone != "UTC" || cfg.Location.String() != "UTC" {
		t.Errorf("业务时区覆盖失败：%q / %v", cfg.BusinessZone, cfg.Location)
	}
	if cfg.LogLevel != slog.LevelDebug {
		t.Errorf("LogLevel = %v，期望 DEBUG", cfg.LogLevel)
	}
	if !cfg.DisableWorkers || !cfg.AllowPaidServerTools {
		t.Error("布尔覆盖失败")
	}
	if cfg.SSEMaxLineBytes != 1<<20 || cfg.SSEMaxEventBytes != 2<<20 || cfg.SSEMaxEventLines != 64 {
		t.Errorf("SSE 覆盖失败：%d/%d/%d", cfg.SSEMaxLineBytes, cfg.SSEMaxEventBytes, cfg.SSEMaxEventLines)
	}
	if cfg.ProbeEventRetentionHours != 24 || cfg.ProbeDecisionRetentionHours != 48 || cfg.ProbePruneIntervalMinutes != 5 {
		t.Error("探测保留/清理覆盖失败")
	}
}

// TestLoadRejectsInvalid 覆盖 NFR-REL-008：非法配置直接拒绝启动。
func TestLoadRejectsInvalid(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		wantSub string
	}{
		{"地址缺少端口", map[string]string{"MODELHARBOR_ADDRESS": "127.0.0.1"}, "MODELHARBOR_ADDRESS"},
		{"地址不是 host:port", map[string]string{"MODELHARBOR_ADDRESS": "not an address"}, "MODELHARBOR_ADDRESS"},
		{"时区 Local 拒绝", map[string]string{"MODELHARBOR_BUSINESS_ZONE": "Local"}, "Local"},
		{"时区不存在", map[string]string{"MODELHARBOR_BUSINESS_ZONE": "Mars/Olympus"}, "MODELHARBOR_BUSINESS_ZONE"},
		{"日志级别非法", map[string]string{"MODELHARBOR_LOG_LEVEL": "TRACE"}, "MODELHARBOR_LOG_LEVEL"},
		{"布尔值非法", map[string]string{"MODELHARBOR_DISABLE_WORKERS": "maybe"}, "MODELHARBOR_DISABLE_WORKERS"},
		{"付费工具布尔值非法", map[string]string{"MODELHARBOR_ALLOW_PAID_SERVER_TOOLS": "2"}, "MODELHARBOR_ALLOW_PAID_SERVER_TOOLS"},
		{"SSE 单行上限过小", map[string]string{"MODELHARBOR_SSE_MAX_LINE_BYTES": "1024"}, "MODELHARBOR_SSE_MAX_LINE_BYTES"},
		{"SSE 行数非正", map[string]string{"MODELHARBOR_SSE_EVENT_MAX_LINES": "0"}, "MODELHARBOR_SSE_EVENT_MAX_LINES"},
		{"探测保留期非正", map[string]string{"MODELHARBOR_PROBE_EVENT_RETENTION_HOURS": "-1"}, "MODELHARBOR_PROBE_EVENT_RETENTION_HOURS"},
		{"清理间隔非数字", map[string]string{"MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES": "often"}, "MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := Load()
			if err == nil {
				t.Fatalf("非法配置 %v 应被拒绝，实际通过", tc.env)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("错误信息 %q 未包含 %q", err.Error(), tc.wantSub)
			}
		})
	}
}

// TestBillingConfig 覆盖 M2 计费采集节拍/预算环境变量：默认值、0 延迟与非法值拒绝。
func TestBillingConfig(t *testing.T) {
	resetEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("默认配置应合法: %v", err)
	}
	if cfg.BillingTickInterval != 10*time.Second || cfg.BillingFirstReadDelay != 90*time.Second ||
		cfg.BillingPageInterval != 60*time.Second || cfg.BillingPageJitter != 20*time.Second ||
		cfg.BillingRoundInterval != 300*time.Second || cfg.BillingAccountBudgetPerHour != 12 ||
		cfg.BillingOriginBudgetPerHour != 30 {
		t.Fatalf("billing defaults = %+v", cfg)
	}
	resetEnv(t)
	for k, v := range map[string]string{
		"MODELHARBOR_BILLING_TICK_SECONDS":             "2",
		"MODELHARBOR_BILLING_FIRST_READ_DELAY_SECONDS": "0",
		"MODELHARBOR_BILLING_PAGE_INTERVAL_SECONDS":    "0",
		"MODELHARBOR_BILLING_PAGE_JITTER_SECONDS":      "0",
		"MODELHARBOR_BILLING_ROUND_INTERVAL_SECONDS":   "1",
		"MODELHARBOR_BILLING_ACCOUNT_BUDGET_PER_HOUR":  "5",
		"MODELHARBOR_BILLING_ORIGIN_BUDGET_PER_HOUR":   "9",
	} {
		t.Setenv(k, v)
	}
	cfg, err = Load()
	if err != nil {
		t.Fatalf("合法 billing 环境变量被拒绝: %v", err)
	}
	if cfg.BillingTickInterval != 2*time.Second || cfg.BillingFirstReadDelay != 0 ||
		cfg.BillingPageInterval != 0 || cfg.BillingPageJitter != 0 || cfg.BillingRoundInterval != time.Second ||
		cfg.BillingAccountBudgetPerHour != 5 || cfg.BillingOriginBudgetPerHour != 9 {
		t.Fatalf("billing overrides = %+v", cfg)
	}
	// 非法值必须拒绝启动（NFR-REL-008）。
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"tick 为 0", map[string]string{"MODELHARBOR_BILLING_TICK_SECONDS": "0"}},
		{"tick 非数字", map[string]string{"MODELHARBOR_BILLING_TICK_SECONDS": "soon"}},
		{"首读延迟为负", map[string]string{"MODELHARBOR_BILLING_FIRST_READ_DELAY_SECONDS": "-1"}},
		{"页间隔为负", map[string]string{"MODELHARBOR_BILLING_PAGE_INTERVAL_SECONDS": "-1"}},
		{"轮间隔为 0", map[string]string{"MODELHARBOR_BILLING_ROUND_INTERVAL_SECONDS": "0"}},
		{"账号预算为 0", map[string]string{"MODELHARBOR_BILLING_ACCOUNT_BUDGET_PER_HOUR": "0"}},
		{"同源预算非法", map[string]string{"MODELHARBOR_BILLING_ORIGIN_BUDGET_PER_HOUR": "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if _, err := Load(); err == nil {
				t.Fatalf("非法 billing 配置 %v 应被拒绝", tc.env)
			}
		})
	}
}

func TestParseBool(t *testing.T) {
	truthy := []string{"1", "true", "TRUE", "yes", "on", " On "}
	for _, raw := range truthy {
		if v, err := parseBool(raw); err != nil || !v {
			t.Errorf("parseBool(%q) = %v, %v；期望 true", raw, v, err)
		}
	}
	falsy := []string{"0", "false", "no", "off"}
	for _, raw := range falsy {
		if v, err := parseBool(raw); err != nil || v {
			t.Errorf("parseBool(%q) = %v, %v；期望 false", raw, v, err)
		}
	}
	if _, err := parseBool("maybe"); err == nil {
		t.Error("parseBool(maybe) 应报错")
	}
}

func TestEnvOrTrimsAndFallsBack(t *testing.T) {
	t.Setenv("MODELHARBOR_TEST_ENV_OR", "  value  ")
	if got := envOr("MODELHARBOR_TEST_ENV_OR", "fallback"); got != "value" {
		t.Errorf("envOr = %q，期望 value（去空白）", got)
	}
	t.Setenv("MODELHARBOR_TEST_ENV_OR", "   ")
	if got := envOr("MODELHARBOR_TEST_ENV_OR", "fallback"); got != "fallback" {
		t.Errorf("envOr = %q，期望 fallback（空值回退）", got)
	}
}
