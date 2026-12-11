// Package bizclock is the single business time zone of ModelHarbor.
//
// The store keeps every instant as a UTC RFC3339 value, because instants sort
// and compare without a zone. Everything an operator reads or writes — the
// timestamp on a request row, the day a bill belongs to, the midnight a probe
// budget rolls over at — happens in one configured business zone instead
// (MODELHARBOR_BUSINESS_ZONE, default Asia/Shanghai).
//
// Before this package existed the answer depended on where the code ran: the
// ledger cut days at UTC 00:00, the API rendered RFC3339 in the process zone
// (UTC inside the image, +08:00 on a developer laptop), and the console hard
// coded UTC+8 in JavaScript. Three zones, so "today" meant three things. Making
// the zone explicit and configurable is what removes that ambiguity.
package bizclock

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// DefaultName is the business zone used when the operator configures none.
// ModelHarbor's operators read deadlines and bills in Shanghai time, and
// Asia/Shanghai has no DST, so a missing tzdata database can fall back to a
// fixed +08:00 zone without changing any date arithmetic.
const DefaultName = "Asia/Shanghai"

const defaultOffset = 8 * 60 * 60

var (
	mu   sync.RWMutex
	loc  = time.FixedZone(DefaultName, defaultOffset)
	name = DefaultName
)

func init() {
	// Prefer the real IANA zone when the host (or the embedded tzdata) has it.
	// The fallback above is exact for Asia/Shanghai, so a failure here is not
	// fatal.
	if loaded, err := time.LoadLocation(DefaultName); err == nil {
		loc, name = loaded, DefaultName
	}
}

// Configure sets the process-wide business zone. It runs once at startup, from
// the validated MODELHARBOR_BUSINESS_ZONE value; tests call it to pin a zone.
// An unknown name is an error, not a silent fallback: a typo must not move the
// day boundary by hours without anyone noticing.
func Configure(zone string) error {
	zone = strings.TrimSpace(zone)
	if zone == "" {
		zone = DefaultName
	}
	// "Local" would rebuild the environment dependence this package exists to
	// remove, so it is rejected rather than resolved against TZ.
	if strings.EqualFold(zone, "Local") {
		return fmt.Errorf("business zone must be an IANA name such as %s, not Local", DefaultName)
	}
	if strings.EqualFold(zone, "UTC") {
		mu.Lock()
		loc, name = time.UTC, "UTC"
		mu.Unlock()
		return nil
	}
	loaded, err := time.LoadLocation(zone)
	if err != nil || loaded == nil {
		return fmt.Errorf("unknown business zone %q; use an IANA name such as %s", zone, DefaultName)
	}
	mu.Lock()
	loc, name = loaded, zone
	mu.Unlock()
	return nil
}

// Location is the configured zone. Callers must not mutate it.
func Location() *time.Location {
	mu.RLock()
	defer mu.RUnlock()
	return loc
}

// Name is the configured zone's IANA name ("Asia/Shanghai" by default).
func Name() string {
	mu.RLock()
	defer mu.RUnlock()
	return name
}

// OffsetMinutes is the zone's offset from UTC at instant t, in minutes east.
// The console uses it to render timestamps without depending on the browser's
// own zone.
func OffsetMinutes(t time.Time) int {
	_, offset := t.In(Location()).Zone()
	return offset / 60
}

// At returns t expressed in the business zone. It is a formatting helper, not a
// conversion: the instant does not change.
func At(t time.Time) time.Time { return t.In(Location()) }

// DayStart is the first instant of t's business day, i.e. the local midnight
// that the ledger, the budgets and the console all agree on.
func DayStart(t time.Time) time.Time {
	local := t.In(Location())
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, Location())
}

// NextDayStart is the midnight after t's business day. It uses AddDate rather
// than Add(24h) so a zone with a DST transition still resumes at its own
// midnight.
func NextDayStart(t time.Time) time.Time {
	local := DayStart(t).In(Location())
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, Location()).AddDate(0, 0, 1)
}

// DayKey formats t's business day as YYYY-MM-DD, the key every day-scoped
// ledger row and upstream query uses.
func DayKey(t time.Time) string {
	return DayStart(t).Format("2006-01-02")
}

// ParseDayKey reads a YYYY-MM-DD key as that day's business midnight. The
// second result distinguishes "not a day" from "the epoch".
func ParseDayKey(key string) (time.Time, error) {
	parsed, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(key), Location())
	if err != nil {
		return time.Time{}, err
	}
	return parsed, nil
}

// Stamp renders an instant as RFC3339 in the business zone, "" for the zero
// value. Every operator-facing timestamp in an API payload goes through here so
// a deployment in UTC and a laptop in Shanghai produce the same offset.
func Stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(Location()).Format(time.RFC3339)
}

// StampNano is Stamp with nanosecond precision, for stored request boundaries.
func StampNano(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(Location()).Format(time.RFC3339Nano)
}
