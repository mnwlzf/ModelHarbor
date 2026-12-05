package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Config struct {
	Address     string
	DataDir     string
	AdminToken  string
	NapCatURL   string
	NapCatToken string
	// Probe history retention (docs/probe-flow-contract.md §3.4).
	ProbeEventRetentionHours    int64
	ProbeDecisionRetentionHours int64
	ProbePruneIntervalMinutes   int64
}

func Load() (Config, error) {
	c := Config{
		Address:     value("MODELHARBOR_ADDRESS", "127.0.0.1:18080"),
		DataDir:     value("MODELHARBOR_DATA_DIR", "./data"),
		AdminToken:  os.Getenv("MODELHARBOR_ADMIN_TOKEN"),
		NapCatURL:   os.Getenv("MODELHARBOR_NAPCAT_URL"),
		NapCatToken: os.Getenv("MODELHARBOR_NAPCAT_TOKEN"),
	}
	if _, _, err := net.SplitHostPort(c.Address); err != nil {
		return c, fmt.Errorf("MODELHARBOR_ADDRESS must be host:port: %w", err)
	}
	var err error
	c.DataDir, err = filepath.Abs(c.DataDir)
	if err != nil {
		return c, err
	}
	if strings.TrimSpace(c.AdminToken) != "" && len(c.AdminToken) < 24 {
		return c, fmt.Errorf("MODELHARBOR_ADMIN_TOKEN must contain at least 24 characters")
	}
	// Probe history costs disk only, so a bad value must fail the start instead
	// of silently keeping the default: an operator who sets 0 would otherwise
	// believe history is disabled while it keeps growing.
	if c.ProbeEventRetentionHours, err = count("MODELHARBOR_PROBE_EVENT_RETENTION_HOURS", 168); err != nil {
		return c, err
	}
	if c.ProbeDecisionRetentionHours, err = count("MODELHARBOR_PROBE_DECISION_RETENTION_HOURS", 168); err != nil {
		return c, err
	}
	if c.ProbePruneIntervalMinutes, err = count("MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES", 60); err != nil {
		return c, err
	}
	return c, nil
}

func value(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// count reads a positive integer setting and rejects anything else, so a typo
// in an environment variable is reported at startup rather than ignored.
func count(key string, fallback int64) (int64, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return n, nil
}
