package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// 管理面闭环（M4 Wave C）的领域类型：需求见 MH-SPEC-02 §3.2–§3.5，计划见 docs/plan-m4.md。
//
// 约定：
//   - 上游返回值统一用指针 + omitempty 表达"未知 = nil"，绝不补 0（AGENTS.md §3 不变量 1）；
//   - 金额/倍率是上游口径（美元/倍率），与本地额度整数微单位互不换算（不变量 2）；
//   - 快照中的密钥 `Secret` 带 `json:"-"`，不落库、不进响应（不变量 10/11）。

const (
	// DefaultManagementIntervalMinutes 是账号管理同步的默认间隔（FR-UP-014）。
	DefaultManagementIntervalMinutes = 15
	// ManagementMinIntervalMinutes / ManagementMaxIntervalMinutes 是同步间隔的允许范围（FR-UP-014）。
	ManagementMinIntervalMinutes = 5
	ManagementMaxIntervalMinutes = 1440
	// ManagementMaxNotesBytes 是账号同步备注的长度上限（MH-SPEC-02 §3.3 / docs/10 §5）。
	ManagementMaxNotesBytes = 2000
)

const (
	// ManagementSnapshotMinTTL / ManagementSnapshotMaxTTL 是快照有效期的夹逼区间（FR-UP-016）。
	ManagementSnapshotMinTTL = 15 * time.Minute
	ManagementSnapshotMaxTTL = 24 * time.Hour
)

// 计费设置来源（TokenGatewaySettings.BillingSource）。
const (
	// BillingSourceManual 表示操作员人工配置；同步与核验都不得覆盖（FR-UP-017）。
	BillingSourceManual = "manual"
	// BillingSourceSnapshot 表示由管理快照重算（导入/同步维护）。
	BillingSourceSnapshot = "sub2api_snapshot"
	// BillingSourceInspection 表示由现场核验（inspect-billing）写入。
	BillingSourceInspection = "sub2api_key_group"
	// BillingSourceIdentityChanged 表示换绑后尚未重新核验的占位来源。
	BillingSourceIdentityChanged = "management_identity_changed"
)

// ManagementSettings 是账号的本地同步偏好（不是上游权限）。
type ManagementSettings struct {
	IntervalMinutes int    `json:"intervalMinutes"`
	Notes           string `json:"notes,omitempty"`
}

// DefaultManagementSettings 返回默认同步设置（15 分钟、无备注）。
func DefaultManagementSettings() ManagementSettings {
	return ManagementSettings{IntervalMinutes: DefaultManagementIntervalMinutes}
}

// Normalize 把零值/缺省间隔归一为默认值；不合法值留给 Validate。
func (s ManagementSettings) Normalize() ManagementSettings {
	if s.IntervalMinutes == 0 {
		s.IntervalMinutes = DefaultManagementIntervalMinutes
	}
	return s
}

// Validate 校验同步间隔与备注（FR-UP-014）。
func (s ManagementSettings) Validate() error {
	interval := s.IntervalMinutes
	if interval == 0 {
		interval = DefaultManagementIntervalMinutes
	}
	if interval < ManagementMinIntervalMinutes || interval > ManagementMaxIntervalMinutes {
		return fmt.Errorf("同步间隔应为 %d–%d 分钟", ManagementMinIntervalMinutes, ManagementMaxIntervalMinutes)
	}
	if len(s.Notes) > ManagementMaxNotesBytes {
		return fmt.Errorf("备注不能超过 %d 字节", ManagementMaxNotesBytes)
	}
	return nil
}

// SnapshotTTLForInterval 计算快照有效期（FR-UP-016）：同步周期的 2 倍，
// 并 clamp 到 [15 分钟, 24 小时]。intervalMinutes<=0 按默认 15 分钟。
func SnapshotTTLForInterval(intervalMinutes int) time.Duration {
	if intervalMinutes <= 0 {
		intervalMinutes = DefaultManagementIntervalMinutes
	}
	ttl := time.Duration(intervalMinutes) * 2 * time.Minute
	if ttl < ManagementSnapshotMinTTL {
		ttl = ManagementSnapshotMinTTL
	}
	if ttl > ManagementSnapshotMaxTTL {
		ttl = ManagementSnapshotMaxTTL
	}
	return ttl
}

// SyncJitter 返回某账号的确定性同步抖动（0–299 秒，FR-014）：
// 同站点多账号共用固定间隔会同时打上游，抖动把它们摊开又不拉长间隔。
// 算法与参考实现一致：accountID 经 64 位混合后对 300 秒取模。
func SyncJitter(accountID int64) time.Duration {
	if accountID <= 0 {
		return 0
	}
	seed := uint64(accountID) * 1099511628211
	seed ^= seed >> 33
	return time.Duration(seed%300) * time.Second
}

// ManagementProfile 是 `/api/v1/auth/me` 落库的行（FR-UP-013）。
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

// ManagementGroup 是 `/api/v1/groups/available` + `/groups/rates` 的合并行（FR-UP-013/018）。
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

// ManagementUsage 是 `/api/v1/usage/dashboard/stats` 的快照（上游服务器口径，不是本地日账）。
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

// ManagementKey 是 `/api/v1/keys` 的单个 Key（FR-UP-013）。
// Secret 只在导入匹配期间存在于内存；快照落库前必须清空。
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

// ManagementSnapshot 是一次成功同步的完整快照（原子提交，失败保留上次有效快照）。
type ManagementSnapshot struct {
	Profile  ManagementProfile `json:"profile"`
	Groups   []ManagementGroup `json:"groups"`
	Keys     []ManagementKey   `json:"keys"`
	Usage    ManagementUsage   `json:"usage"`
	SyncedAt string            `json:"syncedAt"`
	Source   string            `json:"source"`
}

// ManagementState 是 `/accounts/{id}/management` 的读取视图。
type ManagementState struct {
	Settings      ManagementSettings  `json:"settings"`
	Snapshot      *ManagementSnapshot `json:"snapshot"`
	LastAttemptAt string              `json:"lastAttemptAt"`
	LastError     string              `json:"lastError"`
}

// KeyByUpstreamID 按上游 Key ID 查快照项；不存在返回 nil。
func (s ManagementSnapshot) KeyByUpstreamID(id int64) *ManagementKey {
	for i := range s.Keys {
		if s.Keys[i].ID == id {
			return &s.Keys[i]
		}
	}
	return nil
}

// GroupByID 按分组 ID 查快照项；不存在返回 nil。
func (s ManagementSnapshot) GroupByID(id int64) *ManagementGroup {
	for i := range s.Groups {
		if s.Groups[i].ID == id {
			return &s.Groups[i]
		}
	}
	return nil
}

// SessionLifecycle 是会话续期的持久状态（JSON 存 account_sessions.metadata）。
type SessionLifecycle struct {
	RefreshRecoveryRequired bool   `json:"refreshRecoveryRequired"`
	LastRefreshAt           string `json:"lastRefreshAt,omitempty"`
	LastRefreshAttemptAt    string `json:"lastRefreshAttemptAt,omitempty"`
	LastRefreshError        string `json:"lastRefreshError,omitempty"`
	RefreshRetryAt          *int64 `json:"refreshRetryAt,omitempty"`
	RefreshFailCount        int    `json:"refreshFailCount"`
	AccessState             string `json:"accessState"`
}

// AccountSession 是 `GET /accounts/{id}/session` 的视图（不含 Refresh Token 明文）。
type AccountSession struct {
	HasRefreshToken bool   `json:"hasRefreshToken"`
	TokenExpiresAt  *int64 `json:"tokenExpiresAt,omitempty"`
	UpstreamUserID  *int64 `json:"upstreamUserId,omitempty"`
	ManagementEpoch int64  `json:"managementEpoch"`
	// RefreshToken 只在进程内传给 platform 续期；json:"-" 保证不进响应/日志。
	RefreshToken string `json:"-"`
	SessionLifecycle
	Status        string `json:"status"`
	StatusMessage string `json:"statusMessage"`
}

// Describe 根据当前状态与时点计算可读状态（FR-UP-023；与参考实现状态机一致）。
func (v *AccountSession) Describe(now time.Time) {
	if v.AccessState == "" {
		v.AccessState = "unknown"
	}
	switch {
	case v.RefreshRecoveryRequired:
		v.Status = "reauth_required"
		v.StatusMessage = "续期结果未能安全保存，请重新验证并补录会话；不会重复使用可能已轮换的 Refresh Token"
	case v.AccessState == "rejected":
		v.Status = "reauth_required"
		v.StatusMessage = "当前管理请求被拒绝，请检查会话或重新验证凭证"
	case !v.HasRefreshToken:
		v.Status = "unmanaged"
		v.StatusMessage = "未托管 Refresh Token；将继续尝试当前 Access Token，过期后需重新认证"
	case v.UpstreamUserID == nil:
		v.Status = "unbound"
		v.StatusMessage = "尚未验证上游用户身份，请先验证管理凭证"
	case v.RefreshRetryAt != nil && *v.RefreshRetryAt > now.UnixMilli():
		v.Status = "refresh_backoff"
		v.StatusMessage = "续期失败，正在退避；仍会尝试使用当前 Access Token"
	case v.TokenExpiresAt == nil || *v.TokenExpiresAt <= now.Add(120*time.Second).UnixMilli():
		v.Status = "refresh_due"
		v.StatusMessage = "会话已到续期窗口，后台将尝试续期"
	default:
		v.Status = "ready"
		v.StatusMessage = "会话托管已就绪"
	}
}

// snapshot 字段校验的公共小工具：只用于 platform/persistence 的字段合法性判断。
// 这些函数不做业务取舍，只回答"值是否可用"。

// ValidManagementRate 报告上游倍率是否可用于调度（有限、非负、不超过 100000）。
func ValidManagementRate(rate *float64) bool {
	if rate == nil {
		return false
	}
	v := *rate
	if v != v || v < 0 || v > 100000 { // NaN 自比较为 false
		return false
	}
	return v == v
}

// ManagementKeyStatusActive 是上游 Key/分组/账号的可用状态值。
const ManagementStatusActive = "active"

// ManagementSubscriptionStandard / Subscription 是分组订阅类型。
const (
	ManagementSubscriptionStandard     = "standard"
	ManagementSubscriptionSubscription = "subscription"
)

// ManagementSnapshotLocalTokenID 把快照 JSON 中的本地 Key 绑定写回；仅供持久层调用。
// 保留为小工具以避免在持久层重复遍历逻辑。
func (s *ManagementSnapshot) SetLocalTokenID(upstreamID, localTokenID int64) {
	for i := range s.Keys {
		if s.Keys[i].ID == upstreamID {
			s.Keys[i].LocalTokenID = localTokenID
			s.Keys[i].Secret = ""
			return
		}
	}
}

// MarshalSnapshotForStorage 序列化快照前强制清空全部密钥（不变量 10/11）。
func (s ManagementSnapshot) MarshalSnapshotForStorage() ([]byte, error) {
	for i := range s.Keys {
		s.Keys[i].Secret = ""
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("编码管理快照失败: %w", err)
	}
	// 兜底：任何字段都不应把密钥写成名为 secret 的 JSON 字段（值本身可以是任意文本）。
	if strings.Contains(string(raw), `"secret":`) {
		return nil, fmt.Errorf("管理快照包含禁止落库的密钥字段")
	}
	return raw, nil
}
