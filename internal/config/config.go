package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Address     string
	DataDir     string
	AdminToken  string
	NapCatURL   string
	NapCatToken string
	// DisableWorkers stops every background loop (credential refresh, pool
	// probing, management sync, billing reconciliation). An acceptance copy of
	// the live database must never run them: a second instance would rotate the
	// one-time refresh token the live instance still owns and would spend real
	// probe quota against the providers.
	DisableWorkers bool
	// Probe history retention (docs/probe-flow-contract.md §3.4).
	ProbeEventRetentionHours    int64
	ProbeDecisionRetentionHours int64
	ProbePruneIntervalMinutes   int64
	// BusinessZone is the one zone every operator-facing time is written,
	// rendered and bucketed in (docs/business-timezone.md). Instants stay UTC in
	// the store; only the day boundary and the rendering move.
	BusinessZone string
}

// DefaultBusinessZone mirrors bizclock.DefaultName. It is duplicated here so
// configuration validation does not need the process-wide clock package.
const DefaultBusinessZone = "Asia/Shanghai"

func Load() (Config, error) {
	c := Config{
		Address:     value("MODELHARBOR_ADDRESS", "127.0.0.1:18080"),
		DataDir:     value("MODELHARBOR_DATA_DIR", "./data"),
		AdminToken:  os.Getenv("MODELHARBOR_ADMIN_TOKEN"),
		NapCatURL:   os.Getenv("MODELHARBOR_NAPCAT_URL"),
		NapCatToken: os.Getenv("MODELHARBOR_NAPCAT_TOKEN"),
	}
	var err error
	if c.DisableWorkers, err = boolean("MODELHARBOR_DISABLE_WORKERS"); err != nil {
		return c, err
	}
	if _, _, err := net.SplitHostPort(c.Address); err != nil {
		return c, fmt.Errorf("MODELHARBOR_ADDRESS must be host:port: %w", err)
	}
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
	if c.BusinessZone, err = businessZone("MODELHARBOR_BUSINESS_ZONE"); err != nil {
		return c, err
	}
	return c, nil
}

// businessZone validates the configured IANA zone at startup. A typo must fail
// the boot: falling back to a default would silently move every day boundary by
// hours, and the bills would be filed under the wrong date.
func businessZone(key string) (string, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return DefaultBusinessZone, nil
	}
	if strings.EqualFold(raw, "Local") {
		return "", fmt.Errorf("%s must be an IANA zone name such as %s, not Local", key, DefaultBusinessZone)
	}
	if !strings.EqualFold(raw, "UTC") {
		if _, err := time.LoadLocation(raw); err != nil {
			return "", fmt.Errorf("%s must be an IANA zone name such as %s: %w", key, DefaultBusinessZone, err)
		}
	}
	return raw, nil
}

func value(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// boolean reads an opt-in switch. Only an explicit true turns it on, and an
// unrecognised value fails the start: a typo must not silently disable a safety
// switch the operator believes is set.
func boolean(key string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "", "0", "false", "no", "off":
		return false, nil
	case "1", "true", "yes", "on":
		return true, nil
	}
	return false, fmt.Errorf("%s must be a boolean (1/true/yes/on or 0/false/no/off)", key)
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
