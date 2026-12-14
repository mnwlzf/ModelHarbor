package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// 冷却作用域前缀（MH-SPEC-05 FR-RT-023 / MH-SPEC-10 §2 gateway_cooldowns）。
const (
	ScopeTokenPrefix   = "token:"
	ScopeAccountPrefix = "account:"
	ScopeChannelPrefix = "channel:"
)

// 冷却时长（FR-RT-023）：
//   - 上游 401/403 → 上游 Key 60 秒；
//   - 上游 429 → 整个账号，遵守 Retry-After，上限 1 小时，默认 60 秒；
//   - 5xx / 网络异常 / 无效响应 → 通道 15 秒。
const (
	DefaultTokenCooldown   = 60 * time.Second
	DefaultAccountCooldown = 60 * time.Second
	MaxAccountCooldown     = time.Hour
	ChannelCooldown        = 15 * time.Second
)

// 冷却原因码（落 gateway_cooldowns.reason，供页面与请求详情解释）。
const (
	CooldownReasonAuth         = "upstream_unauthorized"
	CooldownReasonRateLimit    = "upstream_rate_limited"
	CooldownReasonUnavailable  = "upstream_temporary_failure"
	CooldownReasonInvalidReply = "upstream_invalid_response"
)

// CooldownScopes 是一次尝试涉及的三个冷却作用域（0 表示该层不可用）。
type CooldownScopes struct {
	TokenID   int64
	AccountID int64
	ChannelID int64
}

// ScopesFor 组装冷却作用域。
func ScopesFor(tokenID, accountID, channelID int64) CooldownScopes {
	return CooldownScopes{TokenID: tokenID, AccountID: accountID, ChannelID: channelID}
}

// Token 返回 token 作用域键（不存在时返回空串）。
func (s CooldownScopes) Token() string { return scopeKey(ScopeTokenPrefix, s.TokenID) }

// Account 返回 account 作用域键。
func (s CooldownScopes) Account() string { return scopeKey(ScopeAccountPrefix, s.AccountID) }

// Channel 返回 channel 作用域键。
func (s CooldownScopes) Channel() string { return scopeKey(ScopeChannelPrefix, s.ChannelID) }

func scopeKey(prefix string, id int64) string {
	if id <= 0 {
		return ""
	}
	return prefix + strconv.FormatInt(id, 10)
}

// Cooldowns 负责读写 gateway_cooldowns（FR-RT-023）。
//
// 冷却只影响"此刻能否被选中"，不影响 /v1/models 可见性（FR-RT-024）；
// 读取方是规划器，写入方是本包的尝试循环。
type Cooldowns struct {
	store  *persistence.Store
	clock  *bizclock.Clock
	logger *slog.Logger
}

// NewCooldowns 构造冷却管理器。
func NewCooldowns(store *persistence.Store, clock *bizclock.Clock, logger *slog.Logger) *Cooldowns {
	if logger == nil {
		logger = slog.Default()
	}
	if clock == nil {
		clock = bizclock.New(time.UTC)
	}
	return &Cooldowns{store: store, clock: clock, logger: logger}
}

// CooldownFor 按上游响应状态计算应当写入的冷却；ok=false 表示不冷却。
//
// 严格区分（FR-RT-021/FR-RT-023/FR-PROTO-037/R8）：
//   - 401/403：只冷上游 Key，绝不动账号；
//   - 429：冷整个账号，Retry-After 优先，上限 1 小时；
//   - 5xx：冷通道 15 秒（本次请求不重放）；
//   - 404/405、400/422：不冷却。
func CooldownFor(status int, retryAfter string, scopes CooldownScopes, now time.Time) (domain.Cooldown, bool) {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		if scope := scopes.Token(); scope != "" {
			return domain.Cooldown{Scope: scope, UntilAt: now.Add(DefaultTokenCooldown), Reason: CooldownReasonAuth}, true
		}
		return domain.Cooldown{}, false
	case status == http.StatusTooManyRequests:
		if scope := scopes.Account(); scope != "" {
			return domain.Cooldown{
				Scope:   scope,
				UntilAt: now.Add(retryAfterDuration(retryAfter)),
				Reason:  CooldownReasonRateLimit,
			}, true
		}
		return domain.Cooldown{}, false
	case status >= 500 && status <= 599:
		if scope := scopes.Channel(); scope != "" {
			return domain.Cooldown{Scope: scope, UntilAt: now.Add(ChannelCooldown), Reason: CooldownReasonUnavailable}, true
		}
		return domain.Cooldown{}, false
	default:
		// 404/405 表示"该协议不存在"，只记证据、不冷却（FR-RT-026 / FR-PROTO-037）；
		// 400/422 是上游明确拒绝，不判死整条协议（FR-PROTO-037）。
		return domain.Cooldown{}, false
	}
}

// NetworkCooldown 是网络错误/超时/无效响应的通道冷却（15 秒，FR-RT-023）。
func NetworkCooldown(scopes CooldownScopes, now time.Time, reason string) (domain.Cooldown, bool) {
	scope := scopes.Channel()
	if scope == "" {
		return domain.Cooldown{}, false
	}
	if reason == "" {
		reason = CooldownReasonUnavailable
	}
	return domain.Cooldown{Scope: scope, UntilAt: now.Add(ChannelCooldown), Reason: reason}, true
}

// retryAfterDuration 解析 Retry-After（秒数），上限 1 小时；缺失/非法用默认 60 秒。
// 只接受秒数：HTTP-date 形式无法可靠映射到本地时钟，按默认值处理。
func retryAfterDuration(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultAccountCooldown
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds <= 0 {
		return DefaultAccountCooldown
	}
	d := time.Duration(seconds) * time.Second
	if d > MaxAccountCooldown {
		return MaxAccountCooldown
	}
	return d
}

// Apply 写入一条冷却；scope 为空时忽略。
func (c *Cooldowns) Apply(ctx context.Context, cooldown domain.Cooldown) error {
	if cooldown.Scope == "" {
		return nil
	}
	if err := c.store.SetCooldown(ctx, cooldown.Scope, cooldown.UntilAt, cooldown.Reason); err != nil {
		// 冷却写失败不阻断请求（它是优化而非正确性前提），但要留痕。
		c.logger.Warn("gateway.cooldown_write_failed", "scope", cooldown.Scope, "reason", cooldown.Reason, "error", err)
		return err
	}
	c.logger.Info("gateway.cooldown_set",
		"scope", cooldown.Scope, "until", c.clock.Format(cooldown.UntilAt), "reason", cooldown.Reason)
	return nil
}

// ApplyResponse 按上游响应状态写冷却，返回写入的冷却与是否写入（FR-RT-023）。
func (c *Cooldowns) ApplyResponse(ctx context.Context, status int, retryAfter string, scopes CooldownScopes) (domain.Cooldown, bool) {
	cooldown, ok := CooldownFor(status, retryAfter, scopes, c.clock.Now())
	if !ok {
		return domain.Cooldown{}, false
	}
	_ = c.Apply(ctx, cooldown)
	return cooldown, true
}

// ApplyNetwork 写网络错误/超时的通道冷却（FR-RT-023）。
func (c *Cooldowns) ApplyNetwork(ctx context.Context, scopes CooldownScopes, reason string) (domain.Cooldown, bool) {
	cooldown, ok := NetworkCooldown(scopes, c.clock.Now(), reason)
	if !ok {
		return domain.Cooldown{}, false
	}
	_ = c.Apply(ctx, cooldown)
	return cooldown, true
}

// Active 读取当前活动冷却（键为 scope），供规划器/诊断使用（FR-RT-024 不含可见性）。
func (c *Cooldowns) Active(ctx context.Context) (map[string]domain.Cooldown, error) {
	list, err := c.store.ListActiveCooldowns(ctx, c.clock.Now())
	if err != nil {
		return nil, err
	}
	out := make(map[string]domain.Cooldown, len(list))
	for _, item := range list {
		out[item.Scope] = item
	}
	return out, nil
}
