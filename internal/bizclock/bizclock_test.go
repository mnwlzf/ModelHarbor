package bizclock

import (
	"testing"
	"time"
)

func withZone(t *testing.T, zone string) {
	t.Helper()
	if err := Configure(zone); err != nil {
		t.Fatalf("configure %s: %v", zone, err)
	}
	t.Cleanup(func() { _ = Configure(DefaultName) })
}

func TestDefaultZoneIsShanghai(t *testing.T) {
	withZone(t, DefaultName)
	now := time.Date(2026, 12, 10, 18, 30, 0, 0, time.UTC)
	if got := DayKey(now); got != "2026-12-11" {
		t.Fatalf("day key = %q, want 2026-12-11 (UTC+8 has already rolled over)", got)
	}
	if _, offset := now.In(Location()).Zone(); offset != 8*3600 {
		t.Fatalf("offset = %d, want 8h", offset)
	}
	if got := Stamp(now); got != "2026-12-11T02:30:00+08:00" {
		t.Fatalf("stamp = %q", got)
	}
	if got := OffsetMinutes(now); got != 480 {
		t.Fatalf("offset minutes = %d", got)
	}
}

func TestConfigureUTCKeepsDaysAtUTC(t *testing.T) {
	withZone(t, "UTC")
	now := time.Date(2026, 12, 10, 18, 30, 0, 0, time.UTC)
	if got := DayKey(now); got != "2026-12-10" {
		t.Fatalf("day key = %q, want 2026-12-10", got)
	}
	if got := Stamp(now); got != "2026-12-10T18:30:00Z" {
		t.Fatalf("stamp = %q", got)
	}
	if got := OffsetMinutes(now); got != 0 {
		t.Fatalf("offset minutes = %d", got)
	}
}

func TestDayStartAndNextDayStart(t *testing.T) {
	withZone(t, DefaultName)
	now := time.Date(2026, 12, 10, 18, 30, 0, 0, time.UTC) // 02:30 on the 11th
	start := DayStart(now)
	if got := start.Format(time.RFC3339); got != "2026-12-11T00:00:00+08:00" {
		t.Fatalf("day start = %q", got)
	}
	if !start.Before(now) {
		t.Fatal("day start must precede the instant")
	}
	next := NextDayStart(now)
	if got := next.Format(time.RFC3339); got != "2026-12-12T00:00:00+08:00" {
		t.Fatalf("next day start = %q", got)
	}
	if got := next.Sub(start); got != 24*time.Hour {
		t.Fatalf("day length = %s, want 24h in a zone without DST", got)
	}
}

func TestParseDayKey(t *testing.T) {
	withZone(t, DefaultName)
	day, err := ParseDayKey("2026-12-11")
	if err != nil {
		t.Fatal(err)
	}
	if got := day.Format(time.RFC3339); got != "2026-12-11T00:00:00+08:00" {
		t.Fatalf("parsed day = %q", got)
	}
	if _, err = ParseDayKey("2026-13-01"); err == nil {
		t.Fatal("invalid day key must fail")
	}
}

func TestConfigureRejectsUnknownAndLocal(t *testing.T) {
	defer func() { _ = Configure(DefaultName) }()
	if err := Configure("Mars/Olympus"); err == nil {
		t.Fatal("unknown zone must be rejected")
	}
	if err := Configure("Local"); err == nil {
		t.Fatal("Local must be rejected: it reintroduces TZ dependence")
	}
	if Name() != DefaultName {
		t.Fatalf("failed Configure must not change the zone, got %q", Name())
	}
}

func TestStampZeroIsEmpty(t *testing.T) {
	if got := Stamp(time.Time{}); got != "" {
		t.Fatalf("zero stamp = %q, want empty", got)
	}
}
