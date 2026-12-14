// Package bizclock 统一业务时区口径（NFR-COMPAT-001）：
// 切日、预算重置、页面渲染都按配置时区；存储仍是 UTC。
package bizclock

import "time"

type Clock struct {
	Location *time.Location
}

func New(loc *time.Location) *Clock {
	if loc == nil {
		loc = time.UTC
	}
	return &Clock{Location: loc}
}

func (c *Clock) Now() time.Time { return time.Now().UTC() }

func (c *Clock) InBusiness(t time.Time) time.Time { return t.In(c.Location) }

// Day 返回业务时区自然日，格式 YYYY-MM-DD。
func (c *Clock) Day(t time.Time) string { return t.In(c.Location).Format("2006-01-02") }

func (c *Clock) Today() string { return c.Day(c.Now()) }

// StartOfDay 返回业务日 00:00 对应的 UTC 时刻。
func (c *Clock) StartOfDay(t time.Time) time.Time {
	local := t.In(c.Location)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, c.Location).UTC()
}

func (c *Clock) StartOfToday() time.Time { return c.StartOfDay(c.Now()) }

// ParseDate 解析业务时区的 YYYY-MM-DD；失败返回零值。
func (c *Clock) ParseDate(raw string) (time.Time, error) {
	t, err := time.ParseInLocation("2006-01-02", raw, c.Location)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

// Format 输出带业务时区偏移的 RFC3339（API 展示口径）。
func (c *Clock) Format(t time.Time) string { return t.In(c.Location).Format(time.RFC3339) }
