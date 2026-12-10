package domain

// DefaultManagementIntervalMinutes 是账号管理同步的默认间隔。
//
// 自动同步不再是一个开关：没有上游快照就取不到余额、Key 状态与分组倍率，
// 网关也就无法判断一把 Key 能不能参与选路。所以「同步」是接入的一部分，
// 操作员能调的只有间隔。
const DefaultManagementIntervalMinutes = 15

// ManagementSettings are local collection preferences, never upstream user permissions.
//
// AutoSync 已移除：历史数据里残留的 autoSync 字段会被 JSON 解码忽略，
// 调度与计费都不再读取它（见 docs/management-sync.md）。
type ManagementSettings struct {
	IntervalMinutes int    `json:"intervalMinutes"`
	Notes           string `json:"notes"`
}

type ManagementProfile struct {
	ID            int64    `json:"id"`
	Username      string   `json:"username"`
	Balance       *float64 `json:"balance"`
	FrozenBalance *float64 `json:"frozenBalance"`
	Concurrency   *int     `json:"concurrency"`
	RPMLimit      *int     `json:"rpmLimit"`
	Status        string   `json:"status"`
	AllowedGroups []int64  `json:"allowedGroups"`
}

type ManagementGroup struct {
	ID               int64    `json:"id"`
	Name             string   `json:"name"`
	Platform         string   `json:"platform"`
	Status           string   `json:"status"`
	SubscriptionType string   `json:"subscriptionType"`
	Rate             *float64 `json:"rate"`
	UserRate         *float64 `json:"userRate"`
	PeakEnabled      bool     `json:"peakEnabled"`
	PeakStart        string   `json:"peakStart"`
	PeakEnd          string   `json:"peakEnd"`
	PeakRate         *float64 `json:"peakRate"`
	RPMLimit         *int     `json:"rpmLimit"`
}

type ManagementUsage struct {
	Timezone          string   `json:"timezone"`
	TodayActualCost   *float64 `json:"todayActualCost"`
	TotalActualCost   *float64 `json:"totalActualCost"`
	TodayOriginalCost *float64 `json:"todayOriginalCost"`
	TotalOriginalCost *float64 `json:"totalOriginalCost"`
	TodayRequests     *int64   `json:"todayRequests"`
	TotalRequests     *int64   `json:"totalRequests"`
	TodayTokens       *int64   `json:"todayTokens"`
	TotalTokens       *int64   `json:"totalTokens"`
}

type ManagementKey struct {
	ID           int64    `json:"id"`
	Name         string   `json:"name"`
	GroupID      *int64   `json:"groupId"`
	Status       string   `json:"status"`
	Quota        *float64 `json:"quota"`
	QuotaUsed    *float64 `json:"quotaUsed"`
	ExpiresAt    string   `json:"expiresAt"`
	IPWhitelist  []string `json:"ipWhitelist"`
	IPBlacklist  []string `json:"ipBlacklist"`
	RateLimit5h  *float64 `json:"rateLimit5h"`
	RateLimit1d  *float64 `json:"rateLimit1d"`
	RateLimit7d  *float64 `json:"rateLimit7d"`
	Secret       string   `json:"-"`
	LocalTokenID int64    `json:"localTokenId"`
}

type ManagementSnapshot struct {
	Profile  ManagementProfile `json:"profile"`
	Groups   []ManagementGroup `json:"groups"`
	Keys     []ManagementKey   `json:"keys"`
	Usage    ManagementUsage   `json:"usage"`
	SyncedAt string            `json:"syncedAt"`
	Source   string            `json:"source"`
}

type ManagementState struct {
	Settings      ManagementSettings  `json:"settings"`
	Snapshot      *ManagementSnapshot `json:"snapshot"`
	LastAttemptAt string              `json:"lastAttemptAt"`
	LastError     string              `json:"lastError"`
}
