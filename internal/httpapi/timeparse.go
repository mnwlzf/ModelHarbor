package httpapi

import (
	"fmt"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
)

// operatorTimeLayouts are the forms an operator actually types. They carry no
// zone, so they are read in the configured business zone; RFC3339 input is
// accepted too and only re-rendered in that zone, which keeps the stored value
// canonical.
//
// The zone is not hard coded any more (it used to be a fixed UTC+8): the whole
// product reads one configured zone, so a deployment that sets
// MODELHARBOR_BUSINESS_ZONE=UTC also types deadlines in UTC.
var operatorTimeLayouts = []string{
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
}

// NormalizeOperatorTime turns what an operator (or a script) wrote into the
// canonical RFC3339 form the store and the scheduler parse. An empty value stays
// empty: "no deadline" is a valid policy, not a malformed one.
func NormalizeOperatorTime(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	zone := bizclock.Location()
	if parsed, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return parsed.In(zone).Format(time.RFC3339), nil
	}
	for _, layout := range operatorTimeLayouts {
		if parsed, err := time.ParseInLocation(layout, trimmed, zone); err == nil {
			return parsed.Format(time.RFC3339), nil
		}
	}
	example := "2027-01-01 00:00:00"
	if suffix := operatorZoneSuffix(); suffix != "" {
		example += "（" + suffix + "）"
	}
	return "", fmt.Errorf("时间格式无效：请使用 %s", example)
}

// operatorZoneSuffix names the configured zone the way the input hint should:
// "UTC+8" reads better than an IANA name for a wall-clock form, while a zero
// offset is spelled UTC+0.
func operatorZoneSuffix() string {
	offset := bizclock.OffsetMinutes(time.Now())
	if offset == 0 {
		return "UTC+0"
	}
	sign := "+"
	if offset < 0 {
		sign, offset = "-", -offset
	}
	hours, minutes := offset/60, offset%60
	if minutes == 0 {
		return fmt.Sprintf("UTC%s%d", sign, hours)
	}
	return fmt.Sprintf("UTC%s%d:%02d", sign, hours, minutes)
}
