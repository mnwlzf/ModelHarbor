package httpapi

import (
	"fmt"
	"strings"
	"time"
)

// operatorZone is the wall-clock zone every operator-facing time is written and
// read in. The gateway stores RFC3339 instants (they sort and compare), but a
// human types "2027-01-01 00:00:00" and means Shanghai time, so the conversion
// happens once, at this boundary.
var operatorZone = time.FixedZone("UTC+8", 8*60*60)

// operatorTimeLayouts are the forms an operator actually types. They carry no
// zone, so they are read as UTC+8; RFC3339 input is accepted too and only
// re-rendered in +08:00, which keeps the stored value canonical.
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
	if parsed, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return parsed.In(operatorZone).Format(time.RFC3339), nil
	}
	for _, layout := range operatorTimeLayouts {
		if parsed, err := time.ParseInLocation(layout, trimmed, operatorZone); err == nil {
			return parsed.Format(time.RFC3339), nil
		}
	}
	return "", fmt.Errorf("时间格式无效：请使用 2027-01-01 00:00:00（UTC+8）")
}
