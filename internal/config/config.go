// Package config 读取并校验环境变量；非法配置直接拒绝启动（NFR-REL-008）。
package config

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	_ "time/tzdata" // 保证最小镜像也能解析 IANA 时区
)

type Config struct {
	Address        string
	DataDir        string
	AdminToken     string
	BusinessZone   string
	Location       *time.Location
	LogLevel       slog.Level
	DisableWorkers bool

	SSEMaxLineBytes      int64
	SSEMaxEventBytes     int64
	SSEMaxEventLines     int
	AllowPaidServerTools bool

	ProbeEventRetentionHours    int
	ProbeDecisionRetentionHours int
	ProbePruneIntervalMinutes   int
}

const (
	MaxRequestBodyBytes = 32 << 20  // 32 MiB（FR-PROTO-005 / FR-RT-029）
	MaxResponseBytes    = 64 << 20  // 64 MiB
	MaxSSEBytes         = 512 << 20 // 512 MiB
)

func Load() (Config, error) {
	cfg := Config{
		Address:                     envOr("MODELHARBOR_ADDRESS", "127.0.0.1:18080"),
		DataDir:                     envOr("MODELHARBOR_DATA_DIR", "./data"),
		AdminToken:                  os.Getenv("MODELHARBOR_ADMIN_TOKEN"),
		BusinessZone:                envOr("MODELHARBOR_BUSINESS_ZONE", "Asia/Shanghai"),
		LogLevel:                    slog.LevelInfo,
		SSEMaxLineBytes:             256 << 20,
		SSEMaxEventBytes:            256 << 20,
		SSEMaxEventLines:            4096,
		ProbeEventRetentionHours:    168,
		ProbeDecisionRetentionHours: 168,
		ProbePruneIntervalMinutes:   60,
	}
	if _, _, err := net.SplitHostPort(cfg.Address); err != nil {
		return cfg, fmt.Errorf("MODELHARBOR_ADDRESS must be host:port: %w", err)
	}
	if cfg.BusinessZone == "Local" {
		return cfg, fmt.Errorf("MODELHARBOR_BUSINESS_ZONE must be an IANA zone, not Local")
	}
	loc, err := time.LoadLocation(cfg.BusinessZone)
	if err != nil {
		return cfg, fmt.Errorf("invalid MODELHARBOR_BUSINESS_ZONE %q: %w", cfg.BusinessZone, err)
	}
	cfg.Location = loc

	if raw := os.Getenv("MODELHARBOR_LOG_LEVEL"); raw != "" {
		var level slog.Level
		if err := level.UnmarshalText([]byte(strings.TrimSpace(raw))); err != nil {
			return cfg, fmt.Errorf("invalid MODELHARBOR_LOG_LEVEL %q (DEBUG/INFO/WARN/ERROR)", raw)
		}
		cfg.LogLevel = level
	}
	if raw := os.Getenv("MODELHARBOR_DISABLE_WORKERS"); raw != "" {
		v, err := parseBool(raw)
		if err != nil {
			return cfg, fmt.Errorf("MODELHARBOR_DISABLE_WORKERS: %w", err)
		}
		cfg.DisableWorkers = v
	}
	if raw := os.Getenv("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS"); raw != "" {
		v, err := parseBool(raw)
		if err != nil {
			return cfg, fmt.Errorf("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS: %w", err)
		}
		cfg.AllowPaidServerTools = v
	}
	if raw := os.Getenv("MODELHARBOR_SSE_MAX_LINE_BYTES"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 1<<20 {
			return cfg, fmt.Errorf("MODELHARBOR_SSE_MAX_LINE_BYTES must be an integer >= 1 MiB")
		}
		cfg.SSEMaxLineBytes = v
		cfg.SSEMaxEventBytes = v
	}
	if raw := os.Getenv("MODELHARBOR_SSE_EVENT_MAX_BYTES"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 1<<20 {
			return cfg, fmt.Errorf("MODELHARBOR_SSE_EVENT_MAX_BYTES must be an integer >= 1 MiB")
		}
		cfg.SSEMaxEventBytes = v
	}
	if raw := os.Getenv("MODELHARBOR_SSE_EVENT_MAX_LINES"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return cfg, fmt.Errorf("MODELHARBOR_SSE_EVENT_MAX_LINES must be a positive integer")
		}
		cfg.SSEMaxEventLines = v
	}
	if raw := os.Getenv("MODELHARBOR_PROBE_EVENT_RETENTION_HOURS"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return cfg, fmt.Errorf("MODELHARBOR_PROBE_EVENT_RETENTION_HOURS must be a positive integer")
		}
		cfg.ProbeEventRetentionHours = v
	}
	if raw := os.Getenv("MODELHARBOR_PROBE_DECISION_RETENTION_HOURS"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return cfg, fmt.Errorf("MODELHARBOR_PROBE_DECISION_RETENTION_HOURS must be a positive integer")
		}
		cfg.ProbeDecisionRetentionHours = v
	}
	if raw := os.Getenv("MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return cfg, fmt.Errorf("MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES must be a positive integer")
		}
		cfg.ProbePruneIntervalMinutes = v
	}
	return cfg, nil
}

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

func parseBool(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean %q", raw)
	}
}
