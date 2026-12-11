package config

import "testing"

func TestNapCatEnvironment(t *testing.T) {
	t.Setenv("MODELHARBOR_ADDRESS", "127.0.0.1:18080")
	t.Setenv("MODELHARBOR_DATA_DIR", t.TempDir())
	t.Setenv("MODELHARBOR_ADMIN_TOKEN", "")
	t.Setenv("MODELHARBOR_NAPCAT_URL", "http://127.0.0.1:3000")
	t.Setenv("MODELHARBOR_NAPCAT_TOKEN", "napcat-secret")
	c, err := Load()
	if err != nil || c.NapCatURL != "http://127.0.0.1:3000" || c.NapCatToken != "napcat-secret" {
		t.Fatal("NapCat environment not loaded", err)
	}
	t.Setenv("MODELHARBOR_NAPCAT_URL", "")
	t.Setenv("MODELHARBOR_NAPCAT_TOKEN", "")
	c, err = Load()
	if err != nil || c.NapCatURL != "" || c.NapCatToken != "" {
		t.Fatal("NapCat must default to disabled", err)
	}
}

// Probe history retention defaults to one week and one cleanup per hour, and a
// configured value replaces the default (contract §3.4).
func TestProbeRetentionEnvironment(t *testing.T) {
	t.Setenv("MODELHARBOR_ADDRESS", "127.0.0.1:18080")
	t.Setenv("MODELHARBOR_DATA_DIR", t.TempDir())
	t.Setenv("MODELHARBOR_PROBE_EVENT_RETENTION_HOURS", "")
	t.Setenv("MODELHARBOR_PROBE_DECISION_RETENTION_HOURS", "")
	t.Setenv("MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ProbeEventRetentionHours != 168 || c.ProbeDecisionRetentionHours != 168 || c.ProbePruneIntervalMinutes != 60 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	t.Setenv("MODELHARBOR_PROBE_EVENT_RETENTION_HOURS", "24")
	t.Setenv("MODELHARBOR_PROBE_DECISION_RETENTION_HOURS", "48")
	t.Setenv("MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES", "15")
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ProbeEventRetentionHours != 24 || c.ProbeDecisionRetentionHours != 48 || c.ProbePruneIntervalMinutes != 15 {
		t.Fatalf("configured retention not loaded: %+v", c)
	}
}

// A mistyped retention must fail the start instead of silently keeping a week
// of history that the operator believes is disabled.
func TestProbeRetentionRejectsInvalidValues(t *testing.T) {
	t.Setenv("MODELHARBOR_ADDRESS", "127.0.0.1:18080")
	t.Setenv("MODELHARBOR_DATA_DIR", t.TempDir())
	for _, key := range []string{"MODELHARBOR_PROBE_EVENT_RETENTION_HOURS", "MODELHARBOR_PROBE_DECISION_RETENTION_HOURS", "MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("MODELHARBOR_PROBE_EVENT_RETENTION_HOURS", "")
			t.Setenv("MODELHARBOR_PROBE_DECISION_RETENTION_HOURS", "")
			t.Setenv("MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES", "")
			for _, bad := range []string{"0", "-3", "abc", "1.5"} {
				t.Setenv(key, bad)
				if _, err := Load(); err == nil {
					t.Fatalf("%s=%s must be rejected", key, bad)
				}
			}
		})
	}
}

// The business zone decides every operator-facing day, so a typo must fail the
// start instead of silently keeping the default. "Local" is rejected too: it
// would make the same database mean different days on different hosts.
func TestBusinessZoneEnvironment(t *testing.T) {
	t.Setenv("MODELHARBOR_ADDRESS", "127.0.0.1:18080")
	t.Setenv("MODELHARBOR_DATA_DIR", t.TempDir())
	t.Setenv("MODELHARBOR_BUSINESS_ZONE", "")
	c, err := Load()
	if err != nil || c.BusinessZone != DefaultBusinessZone {
		t.Fatalf("default business zone not applied: %+v %v", c.BusinessZone, err)
	}
	for _, zone := range []string{"UTC", "America/New_York"} {
		t.Setenv("MODELHARBOR_BUSINESS_ZONE", zone)
		c, err = Load()
		if err != nil || c.BusinessZone != zone {
			t.Fatalf("%s not loaded: %+v %v", zone, c.BusinessZone, err)
		}
	}
	for _, bad := range []string{"Local", "Asia/Shanghia", "+08:00", "UTC+8"} {
		t.Setenv("MODELHARBOR_BUSINESS_ZONE", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("MODELHARBOR_BUSINESS_ZONE=%s must be rejected", bad)
		}
	}
}
