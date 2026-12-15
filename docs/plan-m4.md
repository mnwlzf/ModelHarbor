# 管理面闭环实施计划（M4 · Wave C）

| 项 | 内容 |
|---|---|
| 目标 | 把"上游管理快照同步 / 会话凭证托管与续期 / 上游 Key 有限写回 / 管理代次隔离 / 快照驱动的计费·倍率·上游状态准入"闭环（GAP-22、GAP-32、GAP-M0-12、GAP-M0-13 大部分） |
| 上位文档 | [docs/README.md](README.md)、MH-SPEC-02 §3.2–§3.5、MH-SPEC-03 §4.3、MH-SPEC-05 §4.3、MH-SPEC-09、MH-SPEC-10 §2/§3.2/§5、MH-SPEC-11 |
| 决策记录 | [DEC-009](decisions/DEC-009-M4管理面闭环范围与字段对齐.md)；沿用 DEC-005/006/008 |
| 状态 | 已完成（M4 Wave C · 2026-12-15） |
| 不属于本波 | 管理台视觉回归（GAP-29）、首探独立队列表（GAP-27）、ent 迁移（GAP-28）、倍率漂移门（GAP-35）、人工释放预留（GAP-13）、续接（FR-RT-041~046）、New API 管理同步（FR-UP-036）、真实上游/SDK 真机验收（GAP-18/45） |

> 本文是**实施计划与进度**，不是需求。需求以 `docs/02`、`docs/03`、`docs/05`、`docs/10`、`docs/11` 为准；
> 两者冲突时以分册为准，并按 `AGENTS.md` §9 登记差异。本波只读参考实现 `E:\zf\ModelHarbor`，不修改它。

---

## 1. 范围

### 1.1 交付内容

1. **管理快照同步（FR-UP-013~020）**：Sub2API 5 类 GET + 分页（`/auth/me`、`/groups/available`、
   `/groups/rates`、`/usage/dashboard/stats`、`/keys`）；完整成功才事务提交、失败保留旧快照；超时/上限/不跟随重定向；
   同步间隔 5–1440 分钟（默认 15）与 0–299 秒确定性抖动；每 60 秒扫描到期账号；同账号串行互斥；
   快照有效期 = 2×间隔 clamp [15m,24h] 且受 Key 到期封顶；过期/不可用/余额不足/Key 失效等按
   `upstream_status_*` 原因码退出选路。
2. **Key 导入与设置重算（FR-UP-017/018/019）**：按**完整密钥**匹配本地 Key；新 Key 加密导入、默认启用、
   不设默认标记；人工配置（`billingSource=manual`）不被覆盖；导入/换绑 Key 的计费窗口续期、并发/RPM/人工倍率保留；
   快照倍率 `snapshotRate` 写入；新导入 Key 自动刷新目录并入探（用现有 `DiscoverToken`）。
3. **会话托管与续期（FR-UP-009/021~025）**：`verify`/`connect`/`session`/`session/refresh`/`credential` 端点；
   Refresh Token 加密托管；60 秒 tick、到期前 120 秒续期；轮换 CAS、身份校验、`refresh_recovery_required`
   持久意图、失败阶梯退避（5 分钟起、上限 6 小时）；续期不改变身份归属；同站点同一上游用户唯一绑定。
4. **上游 Key 有限写回（FR-UP-026/027/033/042）**：`key-groups`、按分组批量创建、单 Key 改名/配额/到期/启停/删除
   （写前校验完整调用密钥身份）；改分组/IP/滚动窗口仍不实现（FR-UP-033 保持 ◐）。
5. **计费核验（FR-UP-031/032）**：`POST /tokens/{id}/inspect-billing`；`GET /api/v1/keys/{id}` 校验密钥身份后
   读取分组与倍率，可选 `/v1/sub2api/billing` 取实际有效倍率；同步后对缺证据/过期的非人工 Key 自动核验
   （失败不阻断同步，计数 `billingConfirmed`/`billingFailed`）。
6. **管理代次（FR-UP-012 / GAP-32）**：`accounts.management_epoch`；每次**手工换绑/无法验证的凭证替换**递增；
   `attempt.data.managementEpoch`；`billing_pending/billing_matches/billing_tasks` 携带 `account_epoch`；
   旧代次迟到数据不得写入新代次账目；换绑时清除快照/上游 Key 编号/Refresh Token/计费确认并隔离未完成补账，
   已匹配费用与历史请求保留。
7. **快照驱动的准入（FR-DK-023、FR-UP-031/038/039）**：倍率窗口取值顺序
   `24h 内日志倍率 → 人工锁定 → 快照倍率 → 实际有效倍率`；上游状态原因码进入规划器；`billingMode` 由快照重算
   （`standard`→`balance`、`subscription`→`subscription`、未知→`unknown`）。
8. **管理台**：账号"同步与设置"（会话接入/凭证整套更新/同步间隔与备注/快照摘要/会话状态与续期）、
   Key 计费抽屉（上游状态/配额/快照倍率/实际倍率/现场核验）、按分组创建、同步任务展示。

### 1.2 明确不做（登记差距，见 §10）

| 项 | 原因 |
|---|---|
| 账号级并发/RPM（快照 `concurrency`/`rpmLimit`）进入网关限流 | 需跨 Token 计数与规划器输入改造；本波只展示快照值（GAP-M4-03） |
| 上游 Key 改分组 / 改 IP 黑白名单 / 改 5h/1d/7d 窗口 | 延续 FR-UP-033 未实现边界 |
| New API 管理同步 | 延续 FR-UP-036 |
| 首探独立队列表 / 24h 过期 / 每对一次 | 延续 GAP-27；导入 Key 仅自动刷新目录并入现有探测队列 |
| 快照倍率漂移告警门 | GAP-35 独立波次 |
| 真实 Sub2API / SDK 真机验收 | 人工项（GAP-18/45）；本波 mock 层验证 |
| `token_log_rates` 历史回溯/趋势 | 仅取最近一条作 24h 窗口证据 |

---

## 2. 数据模型（Lead T0 在 `internal/persistence/schema.go` 落定）

新增/修改（全部幂等，旧库由 `ensureColumns` 补列；旧行保留）：

| 对象 | 变更 |
|---|---|
| `accounts` | 增列 `management_epoch INTEGER NOT NULL DEFAULT 0` |
| `account_tokens` | 增列 `upstream_id INTEGER NOT NULL DEFAULT 0`；索引 `idx_account_tokens_upstream(account_id, upstream_id)` |
| `account_sessions` | **新表**：`account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE, site_id INTEGER NOT NULL DEFAULT 0, refresh TEXT NOT NULL DEFAULT '', expires_at INTEGER, upstream_user_id INTEGER, metadata TEXT NOT NULL DEFAULT '{}'` |
| `account_sessions` 索引 | `CREATE UNIQUE INDEX IF NOT EXISTS account_sessions_site_user_idx ON account_sessions(site_id, upstream_user_id) WHERE upstream_user_id IS NOT NULL` |
| `billing_pending` | 增列 `account_epoch INTEGER NOT NULL DEFAULT 0` |
| `billing_matches` | 增列 `account_epoch INTEGER NOT NULL DEFAULT 0` |
| `billing_tasks` | 增列 `account_epoch INTEGER NOT NULL DEFAULT 0` |
| `account_management` | 结构不变（`settings` JSON、`snapshot` JSON、`last_attempt_at`、`last_error`）；`snapshot` 含 `profile/groups/usage/keys/syncedAt/source`，密钥**不落快照** |

迁移测试 `internal/persistence/schema_m4_test.go`（Lead）：旧库（M3 schema）打开后补列/建表/建索引、旧行保留、
二次 `Open` 幂等；`account_sessions` 唯一索引拒绝同站点重复上游用户。

---

## 3. 领域契约（Lead T0：`internal/domain/management.go`、`internal/domain/ratewindow.go`、`types.go`）

```go
// internal/domain/management.go —— 类型与 JSON 字段与参考实现一致（见 E:\zf\ModelHarbor\internal\domain\management.go）
const (
    DefaultManagementIntervalMinutes = 15
    ManagementMinIntervalMinutes     = 5
    ManagementMaxIntervalMinutes     = 1440
    ManagementMaxNotesBytes          = 2000
)
const (
    ManagementSnapshotMinTTL = 15 * time.Minute
    ManagementSnapshotMaxTTL = 24 * time.Hour
)
const (
    BillingSourceManual          = "manual"
    BillingSourceSnapshot        = "sub2api_snapshot"
    BillingSourceInspection      = "sub2api_key_group"
    BillingSourceIdentityChanged = "management_identity_changed"
)
type ManagementSettings struct {
    IntervalMinutes int    `json:"intervalMinutes"`
    Notes           string `json:"notes,omitempty"`
}
type ManagementProfile struct { /* id, username, balance, frozenBalance, concurrency, rpmLimit, status, allowedGroups */ }
type ManagementGroup struct { /* id, name, platform, status, subscriptionType, rate, userRate, peakEnabled, peakStart, peakEnd, peakRate, rpmLimit */ }
type ManagementUsage struct { /* timezone, todayActualCost, totalActualCost, todayOriginalCost, totalOriginalCost, todayRequests, totalRequests, todayTokens, totalTokens */ }
type ManagementKey struct {
    ID int64; Name string; GroupID *int64; Status string; Quota, QuotaUsed *float64; ExpiresAt string
    IPWhitelist, IPBlacklist []string; RateLimit5h, RateLimit1d, RateLimit7d *float64
    Secret string `json:"-"`; LocalTokenID int64 `json:"localTokenId"`
}
type ManagementSnapshot struct { Profile ManagementProfile; Groups []ManagementGroup; Keys []ManagementKey; Usage ManagementUsage; SyncedAt, Source string }
type ManagementState struct { Settings ManagementSettings; Snapshot *ManagementSnapshot; LastAttemptAt, LastError string }

func DefaultManagementSettings() ManagementSettings
func (s ManagementSettings) Normalize() ManagementSettings        // IntervalMinutes 0 -> 15
func (s ManagementSettings) Validate() error                       // 5–1440、notes ≤2000 字节
func SnapshotTTLForInterval(minutes int) time.Duration             // 2×interval，clamp [15m,24h]
func SyncJitter(accountID int64) time.Duration                     // 0–299s，确定性（参考实现算法）
func (s ManagementSnapshot) KeyByUpstreamID(id int64) *ManagementKey
func (s ManagementSnapshot) GroupByID(id int64) *ManagementGroup
func SnapshotWindowRate(group ManagementGroup) *float64            // userRate > rate，高峰开启时取更大峰倍率；不可用 nil

// 会话（持久层返回/API 输出共用）
type SessionLifecycle struct {
    RefreshRecoveryRequired bool   `json:"refreshRecoveryRequired"`
    LastRefreshAt           string `json:"lastRefreshAt,omitempty"`
    LastRefreshAttemptAt    string `json:"lastRefreshAttemptAt,omitempty"`
    LastRefreshError        string `json:"lastRefreshError,omitempty"`
    RefreshRetryAt          *int64 `json:"refreshRetryAt,omitempty"`
    RefreshFailCount        int    `json:"refreshFailCount"`
    AccessState             string `json:"accessState"`
}
type AccountSession struct {
    HasRefreshToken bool   `json:"hasRefreshToken"`
    TokenExpiresAt  *int64 `json:"tokenExpiresAt,omitempty"`
    UpstreamUserID  *int64 `json:"upstreamUserId,omitempty"`
    ManagementEpoch int64  `json:"managementEpoch"`
    RefreshToken    string `json:"-"`
    SessionLifecycle
    Status        string `json:"status"`
    StatusMessage string `json:"statusMessage"`
}
func (v *AccountSession) Describe(now time.Time) // 状态机同参考实现 persistence/sessions.go:36-63
```

`internal/domain/ratewindow.go`：

```go
const (
    LogRateFreshWindow  = 24 * time.Hour
    RateSourceLog       = "log"
    RateSourceManual    = "manual"
    RateSourceSnapshot  = "snapshot"
    RateSourceEffective = "effective"
)
func SameRate(a, b float64) bool
func LogRateFresh(logRateAt string, now time.Time) bool
func (s TokenGatewaySettings) WindowRate(now time.Time) (*float64, string)
// 顺序：24h 内 LogRate → BillingSource==manual 且 ManualRate/EffectiveRate → SnapshotRate → EffectiveRate；
// 全无证据 → (nil, "")。实际采用：log → 人工锁定(ManualRate) → snapshot → effective。
func BillingConfirmed(settings TokenGatewaySettings, now time.Time) bool
// 人工来源恒 true；balance 需 EffectiveRate；subscription 无需单价；BillingValidUntil 必须未过期。
```

`TokenGatewaySettings` 扩展字段（**保留**既有 `billingMode/billingValidUntil/concurrency/rpmLimit/manualRate` JSON 名，不破坏 M0–M3）：

| 字段 | JSON | 说明 |
|---|---|---|
| `BillingSource` | `billingSource,omitempty` | `manual`/`sub2api_snapshot`/`sub2api_key_group`/`management_identity_changed` |
| `GroupID` | `groupId,omitempty` | 上游分组 ID（字符串） |
| `GroupRate` | `groupRate,omitempty` | 分组基础倍率 |
| `EffectiveRate` | `effectiveRate,omitempty` | 现场核验的实际倍率 |
| `SnapshotRate` | `snapshotRate,omitempty` | 快照倍率（窗口兜底） |
| `LogRate` / `LogRateAt` / `LogRateMatchedAt` | `logRate/logRateAt/logRateMatchedAt,omitempty` | **瞬时字段**：`GetTokenSettings` 从 `token_log_rates` 最近一条填充；不落库 |
| `MaxAccountInflight` | `maxAccountInflight,omitempty` | 预留（本波不接入限流，GAP-M4-03） |

`UpstreamToken` 增 `UpstreamID int64 json:"upstreamId,omitempty"` 与列表富化只读字段（仅 API 层填充）：
`upstreamStatus, upstreamExpiresAt, quota, quotaUsed, groupId, groupName, groupRate, upstreamSyncedAt`。
`Account` 增 `ManagementEpoch int64 json:"managementEpoch,omitempty"`、`HasManagementCredential bool json:"hasManagementCredential,omitempty"`。
`AttemptData` 增 `ManagementEpoch int64 json:"managementEpoch,omitempty"`；`Candidate` 增 `ManagementEpoch int64 json:"managementEpoch,omitempty"`。

新增候选原因（`internal/domain/types.go`）：`upstream_status_expired`、`upstream_status_unverified`、
`upstream_account_unavailable`、`upstream_balance_exhausted`、`upstream_key_identity_unverified`、
`upstream_key_unavailable`、`upstream_key_expired`、`upstream_quota_exhausted`、`upstream_group_unavailable`、
`upstream_key_missing`（后 5 个映射 `upstream_*` 原因码见参考 `persistence/upstream_status.go`）。

新增管理面错误码常量（`domain/types.go`，与 `docs/10 §5.1` 对齐）：
`session_verification_failed`、`invalid_session_account`、`session_account_disabled`、`duplicate_session_account`、
`invalid_session_settings`、`session_update_failed`、`reauth_required`、`refresh_backoff`、
`invalid_sync_settings`、`sync_busy`、`sync_disabled`、`sync_unsupported`、`sync_identity_changed`、
`management_sync_failed`、`management_identity_mismatch`、`account_has_keys`、`credential_set_unverified`、
`invalid_token_edit`、`invalid_token_name`、`upstream_write_failed`、`upstream_key_gone`、`upstream_forbidden`、
`upstream_sync_required`、`management_session_required`、`management_backoff`、
`billing_manual_locked`、`billing_inspection_stale`、`billing_inspection_failed`、`invalid_prefix`、
`invalid_selection`、`invalid_billing`、`invalid_account_management`。

---

## 4. 平台适配契约（T1：`internal/platform`）

新文件：`management.go`（快照 + 共用管理 HTTP 客户端）、`session.go`、`keyadmin.go`、`billing.go` + 对应 `_test.go`。
**不改** `platform.go`（Adapter 冻结）、`sub2api.go` 的调用面行为；可复用 `transport()` / `ApplyCustomHeaders` / `ValidateSiteURL`。

```go
var (
    ErrManagementUnauthorized = errors.New("management session unauthorized")
    ErrManagementForbidden    = errors.New("upstream management permission denied")
    ErrKeyGone                = errors.New("upstream key no longer exists")
    ErrSessionOutcomeUnknown  = errors.New("session request outcome unknown")
)

type SessionProfile struct {
    ID       int64    `json:"id"`
    Username string   `json:"username"`
    Balance  *float64 `json:"balance"`
    Status   string   `json:"status"`
}
type RefreshedSession struct {
    AccessToken  string `json:"accessToken"`
    RefreshToken string `json:"refreshToken"`
    ExpiresIn    int64  `json:"expiresIn"`
    TokenType    string `json:"tokenType"`
}
type CreatedKey struct { ID int64; Secret string }
type KeyPatch struct { Name *string; Status *string; Quota *float64; ExpiresAt *string }

func ValidSessionSecret(s string) bool
func SyncSub2APIForSite(ctx context.Context, site domain.Site, management string) (domain.ManagementSnapshot, error)
func VerifySub2APISession(ctx context.Context, site domain.Site, access string) (SessionProfile, error)
func RefreshSub2APISession(ctx context.Context, site domain.Site, refresh string) (RefreshedSession, error)
func VerifySub2APIKeyIdentity(ctx context.Context, site domain.Site, access string, upstreamID int64, secret string) error
func CreateSub2APIKey(ctx context.Context, site domain.Site, access, name string, groupID int64) (CreatedKey, error)
func UpdateSub2APIKey(ctx context.Context, site domain.Site, access string, upstreamID int64, patch KeyPatch) error
func DeleteSub2APIKey(ctx context.Context, site domain.Site, access string, upstreamID int64) error
func InspectSub2APIBilling(ctx context.Context, site domain.Site, management, key string, upstreamID int64) (domain.TokenGatewaySettings, error)
```

规则（详见 MH-SPEC-02 §3.3–§3.5；参考 `E:\zf\ModelHarbor\internal\platform\{management,session,keyadmin,billing}.go`，**不要照搬其私有依赖**）：

- 管理请求：`Authorization: Bearer <management>`；`Accept: application/json`；不跟随重定向；单请求 15s、
  同步整体 60s；单响应 ≤ 4 MiB；响应信封必须 `code==0` 且 `data` 非空；错误不携带上游正文/URL/凭证。
- 分页列表（`/keys`，`/groups/available` 允许首页直接数组）：`page/page_size=100/sort_by=id/sort_order=asc`；
  校验 `items/total/page/page_size`；`total ≤ 10000`、`pages ≤ 100`；页间 `total/page_size` 必须一致；
  空页/重复/缺项/总数不符 → 整体失败。
- 字段校验：profile `id>0`、`status ∈ {active,disabled}`、`balance` 非空有限、可选值非负；group 必填字段完整且非负；
  usage 8 个数值均非空非负；key `id>0` 唯一、`user_id == profile.id`、`name/status/secret` 合法、`quota/quota_used`
  非空非负、`group_id` 缺省或 >0、`expires_at` 缺省或 RFC3339、密钥不可重复/不可为掩码（含 `*…`/空白/控制字符）。
- `VerifySub2APISession`：`GET /api/v1/auth/me` 校验 profile；`session_verification_failed` 语义由调用方映射。
- `RefreshSub2APISession`：`POST /api/v1/auth/refresh` `{"refresh_token": ...}`（不带 Authorization）；
  校验新 access/refresh 非空、`expires_in ∈ [1, 365d]`、`token_type` 等于 `Bearer`；网络/5xx/非法响应 →
  `ErrSessionOutcomeUnknown`（调用方按"结果未知"处理，不得复用旧 Refresh Token）；401 → `ErrManagementUnauthorized`。
- `InspectSub2APIBilling`：`GET /api/v1/keys/{upstreamID}` 校验 `id` 且 `key` 常量时间等于本地调用密钥；
  group 存在则 `billingMode=balance|subscription|unknown`、`groupId/groupRate`；
  再尝试 `GET /v1/sub2api/billing`（Bearer 调用密钥）：`object=sub2api.key_billing`、`schema_version=1`、
  `billing_scope=token`、有效 `effective_rate_multiplier` → `effectiveRate`；返回
  `BillingSource=domain.BillingSourceInspection`；`BillingValidUntil` 由调用方设置。
- `CreateSub2APIKey`：`POST /api/v1/keys` `{name, group_id}`；校验返回 `id>0` 与合法密钥；401/403/404/409/5xx 分类。
- `UpdateSub2APIKey`：`PUT /api/v1/keys/{id}`，只发送非 nil 字段（Name/Status/Quota/ExpiresAt），保留其它上游设置；
  `Status` 只允许 `active`/`inactive`；`ExpiresAt` 为空串表示清除。
- `DeleteSub2APIKey`：`DELETE /api/v1/keys/{id}`；404 或 409 → `ErrKeyGone`（本地可继续删除）。
- `VerifySub2APIKeyIdentity`：写前 `GET /api/v1/keys/{id}` 比对 `id` + `key` 常量时间。

验收：`go test ./internal/platform`；覆盖 5 类 GET/分页/畸形响应/超时/401/403/404/409、refresh 轮换/未知结果、
Key 创建/更新/删除/身份校验、账单核验（含 `/v1/sub2api/billing` 缺省）。

---

## 5. 持久层契约（T2：`internal/persistence`）

新增 `SetVault(v *secure.Vault)`（`Store` 持有加解密能力；`app.Build` 与测试助手必须调用）。旧库迁移见 §2。
新增哨兵错误：`ErrManagementChanged`、`ErrManagementIdentity`、`ErrSessionAccountDuplicate`、`ErrAccountHasKeys`、
`ErrCredentialSetUnverified`、`ErrTokenRouted`、`ErrBillingManual`、`ErrBillingInspectionStale`、`ErrBillingTokenGone`。

### 5.1 管理快照（`management.go`）

```go
type SnapshotSaveResult struct {
    ImportedTokenIDs []int64 // 本次新建的本地 Key
    BoundTokenIDs    []int64 // 本次绑定/续期的本地 Key（含新建）
}
func (s *Store) ManagementState(ctx context.Context, accountID int64) (domain.ManagementState, error)
func (s *Store) SetManagementSettings(ctx context.Context, accountID int64, settings domain.ManagementSettings, now time.Time) error
func (s *Store) RecordManagementFailure(ctx context.Context, accountID int64, code string, now time.Time) error
func (s *Store) AccountConnection(ctx context.Context, accountID int64) (domain.Site, domain.Account, string, error)
func (s *Store) ManagementDue(ctx context.Context, now time.Time) ([]int64, error)
func (s *Store) SaveManagementSnapshot(ctx context.Context, accountID int64, snapshot domain.ManagementSnapshot, management string, now time.Time) (SnapshotSaveResult, error)
```

`SaveManagementSnapshot`（单事务）：
1. 解密 `accounts.credential` 与 `management` 常量时间比较，不匹配 → `ErrManagementChanged`；`profile.id<=0` →
   `ErrManagementIdentity`；旧快照 `profile.id` 非零且不同 → `ErrManagementIdentity`。
2. 身份绑定：`account_sessions.upstream_user_id` 为空则绑定 `profile.id`（旧值不同 → `ErrManagementIdentity`）；
   同站点另一账号已绑定同一上游用户（会话或快照）→ `ErrSessionAccountDuplicate`。
3. Key 导入：解密本账号全部 `account_tokens.credential`，按**完整密钥**常量时间匹配快照 Key；匹配到则
   `LocalTokenID` 指向本地 ID 并更新 `upstream_id`；未匹配则新建（加密密钥、`enabled=1`、`is_default=0`、
   `upstream_id`、名称冲突时 `"<name> (同步 N)"`、名字为空/超长则 `同步 Key <id>`；默认 `model_pool_config` 行
   `INSERT OR IGNORE`），`LocalTokenID` 写回快照；快照 Key 的 `Secret` 清空后落库。
4. 设置重算（仅对 `LocalTokenID>0` 且 `BillingSource != manual` 的 Key）：
   `BillingMode`（group `standard`→`balance`、`subscription`→`subscription`、缺组/未知→`unknown`）、
   `BillingSource=sub2api_snapshot`、`BillingValidUntil = min(now + SnapshotTTLForInterval(intervalMinutes), key.ExpiresAt)`、
   `GroupID`、`GroupRate`、`SnapshotRate=domain.SnapshotWindowRate(group)`；保留 `Concurrency`、`RPMLimit`、`ManualRate`；
   若原 `BillingSource==sub2api_key_group` 且仍为同一分组、仍 `balance`、分组基础倍率未变，则保留原
   `BillingSource/EffectiveRate/GroupRate/GroupID`；其余清 `EffectiveRate`。
5. 写 `account_management`：`snapshot`（`syncedAt=now`、`source=sub2api-management`、每 Key `localTokenId`、无密钥）、
   `last_attempt_at=now`、`last_error=''`；成功提交后 `BumpCatalog`（或返回后由调用方 bump）。

`ManagementDue`：站点 `sub2api` 且启用、账号启用且 `credential<>''`；`last_attempt_at` 为空或
`now >= last_attempt_at + interval + domain.SyncJitter(accountID)`。

`ManagementState`：读 `account_management`；行不存在时给默认 settings（15 分钟）/空 snapshot/空字段；
`RecordManagementFailure` 只落固定码集合（非法码归一为 `sync_failed`），保留旧 snapshot。

### 5.2 会话（`sessions.go`）

```go
func (s *Store) AccountSession(ctx context.Context, accountID int64) (domain.AccountSession, error)
func (s *Store) CreateSessionAccount(ctx context.Context, siteID int64, name, access, refresh string, expiresAt *int64, userID *int64, now time.Time) (int64, error)
func (s *Store) PatchSession(ctx context.Context, accountID int64, oldAccess, oldRefresh string, refresh *string, expiresAt *int64, clearRefresh bool, userID int64, now time.Time) error
func (s *Store) SaveSessionLifecycle(ctx context.Context, accountID int64, oldAccess, oldRefresh string, lifecycle domain.SessionLifecycle) error
func (s *Store) RefreshSessionCAS(ctx context.Context, accountID int64, oldAccess, oldRefresh, newAccess, newRefresh string, expiresAtMs int64, userID int64, now time.Time) error
func (s *Store) BindSessionIdentity(ctx context.Context, accountID, userID int64) error
func (s *Store) IdentityBoundElsewhere(ctx context.Context, siteID, userID, accountID int64) (bool, error)
```
- `CreateSessionAccount`：单事务建 `accounts`（加密 access）+ `account_sessions`（加密 refresh、过期毫秒、上游用户）；
  同站点同上游用户重复 → `ErrSessionAccountDuplicate`；名称重复 → `ErrDuplicate`；`profile.id<=0` → `ErrManagementIdentity`。
- `AccountSession`：无会话行返回零值（`HasRefreshToken=false`、`Status` 由 `Describe` 得出）；`Account` 不存在 → `ErrNotFound`。
- `PatchSession`/`RefreshSessionCAS`/`SaveSessionLifecycle`：先解密比对旧 access（及旧 refresh，若提供）→
  `ErrManagementChanged`；`RefreshSessionCAS` 要求 `upstream_user_id==userID>0`；`PatchSession` 仅在 `userID>0`
  且与已绑定身份一致时允许写 Refresh Token；`RefreshSessionCAS` 写新 access/refresh/expiry 并清空 recovery、
  重置失败计数、写 `lastRefreshAt`、`AccessState=usable`；`SaveSessionLifecycle` 只写 `metadata`（`SessionLifecycle` JSON）。
- `IdentityBoundElsewhere`：检查同站点其他账号的 `account_sessions.upstream_user_id` 或快照 `profile.id`。

### 5.3 凭证轮换（`management.go` 或 `credential.go`）

```go
type CredentialRotation struct {
    Name      string
    Access    string  // 新 Access Token（明文）；空=不变
    Refresh   string  // 新 Refresh Token（明文）；空=清除
    ExpiresAt *int64
    UserID    int64   // >0：已校验为当前绑定上游用户；0：无法校验
    OldAccess string  // CAS：当前 Access Token 明文
}
type CredentialOutcome struct {
    RefreshToken string // stored | cleared | unchanged
    Epoch        int64
    HasKeys      bool
}
func (s *Store) RotateAccountCredential(ctx context.Context, accountID int64, rot CredentialRotation, now time.Time) (CredentialOutcome, error)
func (s *Store) UpdateAccountDetails(ctx context.Context, accountID int64, name string) error
```
- 解密当前 access 与 `OldAccess` 常量时间比较 → `ErrManagementChanged`。
- `UserID > 0`：旧绑定身份（会话/快照）非零且不同 → `ErrManagementIdentity`；同站点他账号已绑定 → `ErrSessionAccountDuplicate`；
  **同用户续期**：更新名称/凭据（`Access` 非空才换；换 Access 且 `Refresh` 空时清除旧 Refresh）、到期、会话身份；
  **不**清快照/Key 编号/计费/代次。`RefreshToken` 结果：`Refresh != ""`→`stored`；换 Access 且 `Refresh==""`→`cleared`；
  `Access==""` 且未改 Refresh→`unchanged`。
- `UserID == 0`（无法校验）：账号已有 Key → `ErrAccountHasKeys`；`Refresh != ""` → `ErrCredentialSetUnverified`；
  否则：`management_epoch+1`；清空快照与 `last_error`、清 Refresh 与会话身份、`account_tokens.upstream_id=0`、
  非 manual 的计费设置重置为 `{billingMode:unknown, billingSource:management_identity_changed}`（保留
  concurrency/rpmLimit/manualRate，清 validUntil/group/effective/snapshot）；调账隔离（见 §5.5）；更新 access/name；
  返回 `refreshToken=cleared`。已匹配费用与历史请求不动。
- 轮换全程不写明文到日志/响应。

### 5.4 上游状态与 Key 管理（`upstream_status.go`、`upstream_keys.go`）

```go
func (s *Store) UpstreamStatusReason(ctx context.Context, tokenID int64, now time.Time) (string, error)
func (s *Store) TokenUpstreamID(ctx context.Context, tokenID int64) (int64, error)
func (s *Store) TokenOwner(ctx context.Context, tokenID int64) (domain.Site, domain.Account, error)
func (s *Store) TokenSecret(ctx context.Context, tokenID int64) (string, error)
func (s *Store) UpdateTokenName(ctx context.Context, tokenID int64, name string) error
func (s *Store) EnableTokensByUpstream(ctx context.Context, accountID int64, upstreamIDs []int64) (int, error)
func (s *Store) TokenRouted(ctx context.Context, tokenID int64) (bool, error)
func (s *Store) ApplyBillingInspection(ctx context.Context, tokenID int64, next domain.TokenGatewaySettings, expectedEpoch int64) (domain.TokenGatewaySettings, error)
```
- `UpstreamStatusReason` 语义同参考 `E:\zf\ModelHarbor\internal\persistence\upstream_status.go`：
  非 sub2api → `""`；无快照且 `upstream_id>0` → `upstream_status_unverified`；快照过期 →
  `upstream_status_expired`；账号非 active → `upstream_account_unavailable`；余额 ≤0 → `upstream_balance_exhausted`；
  找不到本地 Key 对应快照项且 `upstream_id>0` → `upstream_key_missing`；`upstream_id<=0` 或与快照 ID 不符 →
  `upstream_key_identity_unverified`；Key 非 active → `upstream_key_unavailable`；到期 → `upstream_key_expired`；
  配额用尽 → `upstream_quota_exhausted`；分组缺失/非 active → `upstream_group_unavailable`；分组
  `subscription` → `subscription_not_supported`；非 `standard` → `billing_mode_unverified`；否则 `""`。
  本地录入未绑定（`upstream_id<=0` 且无快照 Key 项）→ `""`（沿用独立计费证据）。
- `ApplyBillingInspection`：事务内校验账号 `management_epoch == expectedEpoch`（否则 `ErrBillingInspectionStale`）、
  Key 存在（否则 `ErrBillingTokenGone`）、当前 `BillingSource != manual`（否则 `ErrBillingManual`）；保留
  `Concurrency/RPMLimit/ManualRate/SnapshotRate/MaxAccountInflight`；写回并返回合并后设置。
- `TokenSecret` 解密；`TokenRouted` 走 `CountChannelsForToken`；`EnableTokensByUpstream` 仅启用匹配 `upstream_id` 的本地 Key。
- `GetAccount`/`ListAccounts`：返回 `management_epoch` 与 `hasManagementCredential`；`UpstreamToken` 读写 `upstream_id`；
  `GetTokenSettings` 填 `LogRate/LogRateAt/LogRateMatchedAt`（取 `token_log_rates` 最近一条 `occurred_at DESC`），
  `PutTokenSettings` 落库前清空这三个瞬时字段。

### 5.5 计费代次隔离（`billing_epoch.go` + `billing_collect.go`）

- `BillingTask` 增 `AccountEpoch int64`；`billing_tasks.account_epoch` 在 `ensureBillingTaskTx` 写入当前账号代次，
  `scanBillingTask` 读出；`ReserveBillingRead` / `ApplyBillingPage` / `BillingReadFailed` 事务内校验
  `accounts.management_epoch == task.AccountEpoch`，不符 → `ErrManagementChanged`。
- `billing_pending.account_epoch`：播种时写入账号当前代次，且只播种 `json_extract(attempt.data,'$.managementEpoch')`
  等于当前账号代次的尝试（缺省 0）；匹配要求 `billing_pending.account_epoch == 当前账号代次`。
- `billing_matches.account_epoch`：插入时写当前代次；账本缓存/匹配的 `NOT EXISTS` 与查询按 `(account_id, external_id, account_epoch)` 判断。
- `DetachAccountBilling(ctx, accountID, reason)`：`billing_pending` 的 `pending/paused` 行 → `detached` 且
  `billing.status=detached`、`billing.reconcileError=reason`；删除该账号 `billing_ledger`、`billing_tasks`、`billing_gates(account:N)`；
  由 `RotateAccountCredential` 在事务内调用。
- 历史 `billing_matches`/已匹配 `billing_pending` 保留。

验收：`go test ./internal/persistence -count=1`；覆盖 §5.1–§5.5、旧库迁移、代次隔离、导入/重算/保人工、身份重复。

---

## 6. 服务层契约（T3：`internal/managementauth` + `internal/upstreamsync`）

### 6.1 `internal/managementauth`（新包）

```go
var (
    ErrDisabled         = errors.New("management account disabled or missing credentials")
    ErrUnsupported      = errors.New("management platform unsupported")
    ErrReauthRequired   = errors.New("management reauthentication required")
    ErrRefreshBackoff   = errors.New("management refresh is in backoff")
)
const RefreshLead = 120 * time.Second

type Manager struct { Store *persistence.Store; Clock *bizclock.Clock; Logger *slog.Logger }
func New(store *persistence.Store, clock *bizclock.Clock, logger *slog.Logger) *Manager
func (m *Manager) Do(ctx context.Context, accountID int64, fn func(site domain.Site, access string) error) error
func (m *Manager) Refresh(ctx context.Context, accountID int64) error
func (m *Manager) PatchSession(ctx context.Context, accountID int64, refresh *string, expiresAt *int64, clear bool) error
func (m *Manager) RefreshDue(ctx context.Context)
func (m *Manager) Run(ctx context.Context) // 启动先跑一次，之后每 60 秒
```
- 每账号进程内互斥（单进程约定 NFR-REL-005），`Do` 与 `Refresh` 串行。
- `Do`：加载 `AccountConnection`；平台非 sub2api → `ErrUnsupported`；站点/账号停用或无凭证 → `ErrDisabled`；
  会话临期（`TokenExpiresAt` 为空或 `<= now+RefreshLead`）且可续期（有 Refresh、已绑定、非 recovery、非退避）→ 先续期，
  成功用新 access，失败若非身份/变更则继续用旧 access；调 `fn`；若返回 `platform.ErrManagementUnauthorized`：
  未尝试且可续期 → 续期后重试一次；仍 401 → 标记 `AccessState=rejected` 并返回 `ErrReauthRequired`；
  无 Refresh → `ErrReauthRequired`。成功时 `AccessState=usable`（`SaveSessionLifecycle`）。
- 续期：置 `RefreshRecoveryRequired=true` + `LastRefreshAttemptAt` 持久化（CAS）→ `platform.RefreshSub2APISession` →
  `VerifySub2APISession` 校验 `profile.ID == 绑定 ID` → `RefreshSessionCAS`；`ErrSessionOutcomeUnknown` 保留
  recovery 并返回 `ErrReauthRequired`；其它失败清 recovery、`RefreshFailCount++`、
  `RefreshRetryAt=now+min(5m×2^(n-1), 6h)`、`LastRefreshError=refresh_failed`、返回错误；
  退避期内直接 `ErrRefreshBackoff`。
- `PatchSession`：先 `VerifySub2APISession` 校验当前 access（401 → 标记 rejected + `ErrReauthRequired`），
  再 `Store.PatchSession`；`Refresh` 忽略"未到期"直接执行（仍受 recovery/退避约束）。
- 日志事件：`management.refresh_started/finished`、`management.reauth_required`；不含凭证/URL/正文。

### 6.2 `internal/upstreamsync` 管理同步（`management.go` 新文件，复用现有 `Service.DiscoverToken`）

```go
var ErrSyncBusy, ErrSyncDisabled, ErrSyncUnsupported
type SyncResult struct {
    AccountID        int64  `json:"accountId"`
    Name             string `json:"name"`
    OK               bool   `json:"ok"`
    Error            string `json:"error,omitempty"`
    BillingConfirmed int    `json:"billingConfirmed"`
    BillingFailed    int    `json:"billingFailed"`
    ImportedTokens   int    `json:"importedTokens"`
    SnapshotSyncedAt string `json:"snapshotSyncedAt,omitempty"`
}
type ManagementService struct {
    Store *persistence.Store
    Clock *bizclock.Clock
    Auth  *managementauth.Manager
    Logger *slog.Logger
    // OnSnapshot 在快照提交后回调（Bump 目录 + 唤醒探测）。
    OnSnapshot func(accountID int64)
    // Discover 用于新导入 Key 的目录刷新（默认复用 Service.DiscoverToken）。
    Discover func(ctx context.Context, tokenID int64) ([]domain.TokenModel, error)
}
func NewManagementService(store *persistence.Store, clock *bizclock.Clock, auth *managementauth.Manager, logger *slog.Logger, onSnapshot func(int64), discover func(context.Context, int64) ([]domain.TokenModel, error)) *ManagementService
func (m *ManagementService) SyncAccount(ctx context.Context, accountID int64, confirmBilling bool) (SyncResult, error)
func (m *ManagementService) SyncAccounts(ctx context.Context, accountIDs []int64, confirmBilling bool) []SyncResult
func (m *ManagementService) SyncSite(ctx context.Context, siteID int64, confirmBilling bool) ([]SyncResult, error)
func (m *ManagementService) SyncAll(ctx context.Context, confirmBilling bool) ([]SyncResult, error)
func (m *ManagementService) SyncDue(ctx context.Context, now time.Time) error
func (m *ManagementService) Run(ctx context.Context) // 每 60 秒 SyncDue(now)
```
- `SyncAccount`：单飞互斥（已在本账号同步 → `ErrSyncBusy`）；加载账号；平台/启停/凭证前置校验；
  90s 超时；`Auth.Do` 内 `platform.SyncSub2APIForSite` → `Store.SaveManagementSnapshot`；失败按
  `management_unauthorized`/`management_invalid_response`/`management_changed`/`management_identity`/`sync_timeout`/
  `sync_failed` 写 `RecordManagementFailure`（禁用/不支持不写）；成功后 `OnSnapshot`；对新导入 Key 逐个
  `Discover`（失败只记日志，不影响同步）；`confirmBilling` 时逐个 Key 核验（§6.3）。
- `SyncDue(now)`：`Store.ManagementDue(ctx, now)` 逐个 `SyncAccount(true)`；单账号失败不影响其他。
- `Run`：每 60 秒 tick；不做隐藏 goroutine（由 `app.StartWorkers` 启动）。
- `SyncSite`/`SyncAll`：跳过非 sub2api 与停用站点/账号（不产生 `last_error`）。

### 6.3 计费核验

- 手动单 Key 核验与同步后自动核验共享同一流程（可在 T4 或 T3 实现为一个函数）：
  1. 条件：Key 启用、`BillingSource != manual`；`EffectiveRate != nil` 且 `BillingMode==balance` 且窗口未过期 → 已确认，跳过上游调用；
  2. `account.management_epoch` 取基线；`Auth.Do` 内 `platform.InspectSub2APIBilling`；
  3. 合并：保留并发/RPM/人工倍率/快照倍率；`BillingValidUntil = min(now+SnapshotTTLForInterval(interval), key expiry)`；
     `Store.ApplyBillingInspection(tokenID, merged, epoch)`；`ErrBillingManual` → 跳过；`ErrBillingInspectionStale` → 计失败；
  4. 核验成功且 `BillingMode==balance && EffectiveRate!=nil` → confirmed++；否则 failed++；失败不阻断同步。
- 自动核验只统计"已检查"的 Key；统计字段恒输出（0 也输出），见 `docs/02 FR-UP-032`。

验收：`go test ./internal/managementauth ./internal/upstreamsync -count=1`；覆盖 `Do` 401 重试/续期/退避/未知结果/
身份变化、同步成功/失败保留旧快照/分页/导入/设置重算/单飞/抖动到期、自动核验计数。

---

## 7. 管理 API 契约（T4：`internal/httpapi/upstreamapi`）

全部沿用管理员鉴权与 `no-store`；严格 JSON 解码；错误信封 `{error:{code,message}}`；响应不含凭证/上游原文。

| 方法 | 路径 | 请求 | 成功响应 | 主要错误 |
|---|---|---|---|---|
| POST | `/sites/{id}/accounts/verify` | `{accessToken}` | 200 `{id,username,balance,status}` | 400 `session_verification_failed`、`sync_unsupported`；404 |
| POST | `/sites/{id}/accounts/connect` | `{name?,accessToken,refreshToken?,tokenExpiresAt?,skipModelFetch?}` | 201 `{id,initialized,sessionStatus,sessionMessage,message,modelInitialization,warning?}` | 400 `invalid_session_account`/`session_verification_failed`/`session_account_disabled`；409 `duplicate_session_account`/`duplicate_record`；404 |
| GET | `/accounts/{id}/session` | — | 200 `AccountSession` | 404 |
| PUT | `/accounts/{id}/session` | `{refreshToken?,tokenExpiresAt?,clearRefreshToken?}` | 200 `AccountSession` | 400 `invalid_session_settings`；409 `reauth_required`/`refresh_backoff`；502 `session_update_failed`；404 |
| POST | `/accounts/{id}/session/refresh` | — | 200 `AccountSession` | 同上 |
| GET | `/accounts/{id}/management` | — | 200 `ManagementState` + `snapshotExpiresAt`/`nextAttemptAt`（可计算时） | 404 |
| PUT | `/accounts/{id}/management` | `{intervalMinutes,notes}` | 200 同上 | 400 `invalid_sync_settings`；404 |
| PUT | `/accounts/{id}/credential` | `{accessToken,refreshToken?,tokenExpiresAt?,name?}` | 200 `{ok:true,refreshToken:"stored|cleared|unchanged"}` | 400；409 `management_identity_mismatch`/`duplicate_session_account`/`account_has_keys`/`credential_set_unverified`；404 |
| GET | `/accounts/{id}/key-groups` | — | 200 `{groups:[{groupId,name,platform,status,rate,subscriptionType,keyCount}],requiresSync,syncedAt}` | 409 `unsupported_platform`；404 |
| POST | `/accounts/{id}/keys/bulk` | `{groupIds?:[],createMissing?:bool,namePrefix?}` | 200 `{created:[{groupId,groupName,upstreamId}],failed:[{groupName,reason}],skipped:[groupName],enabledLocal,syncWarning?}` | 400 `invalid_prefix`/`invalid_selection`；409 `management_session_required`/`sync_required`/`unsupported_platform`；404 |
| POST | `/tokens/{id}/inspect-billing` | `{upstreamId}` | 200 `TokenGatewaySettings` | 400 `unsupported_billing_inspection`/`invalid_billing`；409 `billing_manual_locked`/`billing_inspection_stale`/`management_session_required`；502 `billing_inspection_failed`；404 |

修改既有端点：
- `POST /sites/{id}/accounts/connect` 内：验证 → 建号（加密）→ 初始快照同步（失败给 `warning`，仍 201）→ 可选目录刷新。
- `POST /accounts/{id}/tokens`：保持本地贴密钥创建；`credential` 为空时 400（上游创建走 `/keys/bulk`）。
- `PUT /tokens/{id}` / `PATCH /tokens/{id}`：支持 `quota`、`expiresAt`、`enabled` 写回：
  - 已绑定（`upstreamId>0` 且站点 sub2api 且有管理凭证）：写前 `VerifySub2APIKeyIdentity`；
    先写上游（改名/配额/到期/状态），成功后更新本地并尽力刷新快照；失败：
    `ErrKeyGone`→404 `upstream_key_gone`，`ErrManagementForbidden`→409 `upstream_forbidden`，
    会话不可用→409 `management_session_required`/`management_backoff`，其它→502 `upstream_write_failed`；
  - 未绑定：配额/到期 → 409 `upstream_sync_required`；改名/启停仅本地；已绑定 Key 改 `credential` → 400 `invalid_token_edit`；
  - 仅改名且上游不可用（禁用/会话不可用）时允许本地生效并返回 `upstreamSynced:false`。
  - 响应保留 `{"token": ...}` 并增 `upstreamSynced`（以及 `message` 可省略）。
- `DELETE /tokens/{id}`：先 `TokenRouted` → 409 `token_in_use`；已绑定：先写上游删除（`ErrKeyGone` 视为已删），
  失败不删本地；成功后删本地并 bump。
- `GET /accounts/{id}/tokens`：从快照富化 `upstreamId/upstreamStatus/upstreamExpiresAt/quota/quotaUsed/groupId/groupName/groupRate/upstreamSyncedAt`
  （只读本地，不联网）；`GET /tokens/{id}/gateway` 返回 `LogRate*`（瞬时）与计算字段 `windowRate/windowRateSource`（可加只读字段）。
- `PUT /tokens/{id}/gateway`：保留既有字段校验；**强制 `billingSource=manual`**，保留快照字段
  （`snapshotRate/groupId/groupRate/effectiveRate`）不被手工表单清空（以当前设置为基础覆盖手工字段）；
  `concurrency/rpmLimit/manualRate` 非负；`billingMode` 枚举不变。
- `POST /accounts/{id}/sync`、`POST /sites/{id}/sync`、`POST /sync`：
  - 对 sub2api 且有管理凭证的启用账号：先管理快照同步（可 `?billing=false` 跳过核验），随后对账号下 Key 做目录刷新
    （保持既有逐 Key `results/total/failed` 结构，新增 `accounts/synced/failed/management` 字段；`total ≥ 1` 兼容旧测试）；
  - 无管理凭证/New API/停用：仅做既有目录刷新（保持 `TestSyncEndpoints` 兼容）；
  - 错误码：`sync_busy`(409)、`sync_disabled`(409)、`sync_unsupported`(400)、`sync_identity_changed`(409)、
    `management_sync_failed`(502)；批处理单账号失败不中断（`results[].error` 用稳定码）。
- `GET /sync-jobs`：保留 `jobs/total`，新增 `management:[{accountId,name,lastAttemptAt,nextAttemptAt,expiresAt,lastError,intervalMinutes,syncedAt}]`、`managementTotal`。
- `PUT /accounts/{id}`：`credential` 或 `accessToken` 提供时走身份校验+轮换路径（`RefreshToken` 结果放响应 `refreshToken`）；
  仅改名走 `UpdateAccountDetails`；账号已有 Key 且凭证无法验证 → 409 `account_has_keys`；
  验证为不同上游用户 → 409 `management_identity_mismatch`；重复绑定 → 409 `duplicate_session_account`。
- `POST /sites/{id}/accounts` 保持本地建档（兼容旧测试/手工）；`GET /accounts/{id}` 新增（plan-frontend 记录的缺口）返回账号 + 可选 `managementEpoch/hasManagementCredential`。

验收：`go test ./internal/httpapi/upstreamapi -count=1`；覆盖所有新端点/错误码/不泄漏凭证/写回与核验/
会话状态机/同步响应兼容。更新 `upstreamapi_test.go` 的 `newAPIEnv`：`Store.SetVault(env.vault)`；替换
`TestVerifyAccountNotImplemented` 为新行为测试。

---

## 8. 准入、倍率与代次（T5：`internal/routing`、`internal/catalog`、`internal/gateway`、`internal/billing`）

1. **上游状态原因码**（FR-UP-016/038）：规划器 `factsLoader` 增 `upstreamStatus`（`Store.UpstreamStatusReason`）；
   在三级启停/模型禁用/来源之后、订阅与 `BillingReady` 之前：`status != ""` → 该渠道只产出一条被排除候选，`Reason=status`。
   本地录入未绑定 Key（无快照/`upstream_id=0`）不受影响。
2. **倍率窗口**（FR-DK-023）：规划器与 `catalog` 可见性由 `RateWithin(settings.ManualRate)` 改为
   `rate, _ := settings.WindowRate(now); RateWithin(rate)`；`GetTokenSettings` 已填 `LogRate*`。
   预演/请求详情展示 `windowRate/windowRateSource`（`TokenFacts` 可加只读字段；API 输出到 gateway 设置与 key-sources）。
3. **配额与状态展示**：`key-sources`/`model-catalog` 不因上游状态改变可见性（不变量 8：可见性不含健康）；
   只影响规划候选。
4. **代次**：规划器把 `facts.account.ManagementEpoch` 写入每个 `Candidate.ManagementEpoch`；
   网关 `recordAttempt` 写 `AttemptData.ManagementEpoch`（候选值，缺省 0）。
5. **计费**：`internal/billing` worker 对 `ErrManagementChanged` 的处理：停止本轮该账号任务并记录可读原因，
   不视为内部错误、不清空旧账；其余口径不变（M2 全部测试不回归）。
6. **策略/统计**：`balanced` 负载项仍用 `Concurrency`（不改）；`cost_first`/`stable_first` 不变。

验收：`go test ./internal/routing ./internal/catalog ./internal/gateway ./internal/billing -count=1`；
新增测试：上游状态原因码（过期/余额/Key 失效/未绑定不受影响）、倍率窗口四来源顺序（log>manual>snapshot>effective）、
候选/尝试携带代次、计费代次隔离（旧任务 `ErrManagementChanged`）、可见性不含上游状态。

---

## 9. 管理台（T6：`web/src/**`、`web/tests/**`、`web/src/locales/**`，必要时 `scripts/browser-smoke.mjs`）

按 `docs/13`/`14`/`15` 红线（禁 TS/TSX 写 CJK、禁内联 style/颜色字面量/Tailwind 任意值；文案进 locales；
`zh-CN` 源、`en-US` 完整、`pseudo` 自动；`i18n:check`/`ui:check`/`theme:check`/`lint:web` 通过）。

1. **账号"同步与设置"**（`features/upstream/AccountsTab.tsx` + 新/改弹窗）：
   - 会话接入：账号弹窗支持 Access Token + 可选 Refresh Token/到期；"验证"按钮调 `/accounts/verify` 显示上游用户；
     新建可走 `/connect`；手工本地建档保留为次要入口（或仅 API）。
   - 同步与设置：`GET/PUT /accounts/{id}/management`（间隔 5–1440、备注）；显示最近同步/下次/错误/快照有效期；
     会话状态（`GET /accounts/{id}/session`）+"续期"（`POST .../session/refresh`）+整套凭证更新（`PUT .../credential`，
     展示 `refreshToken` 三态）；快照摘要：上游用户、状态、余额/冻结、并发/RPM、分组数、Key 数、同步时间/到期时间；
     快照过期给出明确提示（"重新同步"）。
   - 同步按钮沿用 `POST /accounts/{id}/sync`，展示 `synced/failed`、`billingConfirmed/billingFailed`、warning。
2. **同步页**（`SyncTab.tsx`）：展示 `sync-jobs.management` 的最近/下次/错误/有效期；无快照时提示先同步。
3. **Key 计费抽屉**（`TokenBillingDrawer.tsx`）：上游状态、配额/已用、到期、上游同步时间、分组与分组倍率、快照倍率、
   实测倍率、`windowRate/windowRateSource`；人工设置（现有字段）保存时说明"人工配置优先"；
   "现场核验"按钮（`POST /tokens/{id}/inspect-billing`）展示结果/错误（`billing_manual_locked` 等本地化）。
4. **Key 列表/弹窗**（`TokensDrawer.tsx`、`TokenFormModal.tsx`）：列显示上游 ID/状态/配额/到期/分组；编辑配额/到期
   （走 `PUT /tokens/{id}` 写回；未绑定给出只读说明）；"按分组创建"（`/key-groups` + `/keys/bulk`）并展示
   created/failed/skipped/enabledLocal/syncWarning。
5. **请求详情**：`managementEpoch` 非零时在尝试行展示（可选，标签本地化）。
6. 新增/更新 `web/tests/` 纯函数测试（会话状态/计费口径/分组选择/labels）、locales；更新 `errors.json` 新管理错误码。

验收：`cd web; npm run check; npm run build`；`node scripts/check-spec.mjs --code web/src`；必要时更新并运行
`.\scripts\web-smoke.ps1`（T6 先跑 `npm run check/build`，浏览器走查由 Lead 在集成后跑）。

---

## 10. 任务拆分、写入范围与验收

| 任务 | 负责人 | 写入范围（互不重叠） | 验收 |
|---|---|---|---|
| T0 契约/域/表/迁移/mock/计划 | Lead | `docs/plan-m4.md`、`docs/decisions/DEC-009-*.md`、`internal/domain/**`、`internal/persistence/schema.go`、`internal/persistence/schema_m4_test.go`、`internal/mockupstream/**`、`internal/app/app.go` | `go test ./internal/domain ./internal/persistence ./internal/mockupstream`；旧库迁移测试 |
| T1 平台管理面 | platform | `internal/platform/{management,session,keyadmin,billing}.go` + `*_test.go`（**不改** `platform.go`/`sub2api.go` 调用面） | `go test ./internal/platform -count=1` |
| T2 持久层 | persistence | `internal/persistence/{management,sessions,upstream_status,upstream_keys,billing_epoch}.go`、`site.go`、`billing_collect.go` + 对应 `_test.go`（**不改** `schema.go`） | `go test ./internal/persistence -count=1` |
| T3 会话/同步服务 | mgmt | `internal/managementauth/**`、`internal/upstreamsync/**` | `go test ./internal/managementauth ./internal/upstreamsync -count=1` |
| T4 管理 API | api | `internal/httpapi/upstreamapi/**` | `go test ./internal/httpapi/upstreamapi -count=1` |
| T5 准入/倍率/代次 | core | `internal/routing/**`、`internal/catalog/**`、`internal/gateway/**`、`internal/billing/**` | `go test ./internal/routing ./internal/catalog ./internal/gateway ./internal/billing -count=1` |
| T6 管理台 | frontend | `web/src/**`、`web/tests/**`、`web/scripts/**`（仅必要）、`scripts/browser-smoke.mjs`（仅必要） | `cd web; npm run check; npm run build`；`node scripts/check-spec.mjs --code web/src` |
| T7 集成/e2e/文档 | Lead | `internal/e2e/**`、`internal/app/**`、`docs/**`、`README.md`、`scripts/**` | `.\scripts\verify.ps1`、`.\scripts\e2e.ps1`、`.\scripts\smoke.ps1`、`.\scripts\web-smoke.ps1`、`node scripts/check-spec.mjs --strict` |

**约束**：子智能体不改 `internal/domain/**`、`internal/persistence/schema.go`、`docs/**`、`internal/app/**`、
`internal/e2e/**`、`E:\zf\ModelHarbor`；跨范围需要改动时在交付说明里列出，由 Lead 合入。
包内新建文件用独立文件名前缀避免冲突；依赖同波其他任务的签名时以本文 §3–§8 为准，先按契约实现，
若发现契约缺口立即报告 Lead，不自行改动他人范围。工作区并发开发时其它包可能短暂编译不通过：
只构建/测试自己的包，不修改别人的文件。

**顺序建议**：T0 → T1/T2/T6 并行 → T3/T4/T5 并行（T3 依赖 T1/T2，T4 依赖 T3，T5 依赖 T2）→ Lead 集成/e2e/文档。
T2 的 `SetVault` 与 `AccountSession` 等签名以 §5 为准；T1/T3/T5 可按 §4/§6/§8 先写测试断言，待依赖落地后编译。

---

## 11. 验收命令

```powershell
.\scripts\go.ps1 test ./internal/platform ./internal/persistence ./internal/managementauth ./internal/upstreamsync ./internal/httpapi/upstreamapi ./internal/routing ./internal/catalog ./internal/gateway ./internal/billing ./internal/e2e -count=1
.\scripts\go.ps1 vet ./...
node scripts/check-spec.mjs --code internal
node scripts/check-spec.mjs --code web/src
cd web; npm run check; npm run build
.\scripts\e2e.ps1
.\scripts\smoke.ps1
.\scripts\web-smoke.ps1
.\scripts\verify.ps1
```

e2e（Lead，`internal/e2e/management_test.go` 的 `TestManagementPlane`）已断言：
- mock 上游含管理端点：`verify`/`connect` 建号 → 初始快照同步导入 Key（`localTokenId` 绑定、快照无密钥）→
  自动计费核验写入 `billingMode=balance`、`snapshotRate`、`effectiveRate` → 目录刷新/探测/路由 → 转发成功；
- 上游 Key 停用 / 余额耗尽 → `/v1/chat/completions` 失败，`gateway-preview` 原因码为
  `upstream_key_unavailable` / `upstream_balance_exhausted`；恢复同步后可用；
  （快照过期 → `upstream_status_expired` 由 `internal/routing/planner_m4_test.go` 与
  `internal/persistence/upstream_status_test.go` 的矩阵覆盖；失败请求不落库，故 e2e 用预演断言原因码。）
- 刷新令牌：Access 被 401 拒绝 → 自动续期一次并重试成功；Refresh 返回 5xx（未知结果）→ 409 `reauth_required`、
  `refreshRecoveryRequired=true`，整套凭证更新后恢复；
- 凭证换绑：不同上游用户 → 409 `management_identity_mismatch`；无法验证且账号有 Key → 409 `account_has_keys`；
  无法验证且账号无 Key → 允许替换、清空快照/Refresh、代次 +1；
  （旧代次未匹配账单 `detached`、旧任务 `ErrManagementChanged`、已匹配保留由
  `internal/persistence/billing_epoch_test.go` 与 `internal/billing/worker_epoch_test.go` 覆盖。）
- 写回：改名/配额/到期/启停/删除经 mock 上游生效；回显 PUT 在注入上游 500 时仍 200（不触发上游写）；
  未绑定 Key 改配额 → 409 `upstream_sync_required`；绑定 Key 改密钥 → 400 `invalid_token_edit`；
  `inspect-billing` 成功；`billingSource=manual` 后 → 409 `billing_manual_locked`；
- `/accounts/{id}/management`、`/session`、`/sync-jobs`、`/key-groups`、`/keys/bulk` 响应形状与无凭证泄漏。

单测覆盖：§4–§8 各条验收项。

---

## 12. 计划内差异登记（汇总到 docs/11 §4）

| 编号 | 差异 | 处置 |
|---|---|---|
| GAP-M4-01 | 配置字段名沿用重写既有：`billingValidUntil`/`concurrency`/`rpmLimit`/`manualRate`（文档 02 FR-UP-031 的 `validUntil`/`maxKeyInflight` 等沿用参考实现命名）；快照同步新增 `billingSource/groupId/groupRate/effectiveRate/snapshotRate` | 更新 docs/02 FR-UP-031 字段表与 DEC-009；不破坏 M0–M3 API/前端 |
| GAP-M4-02 | 无法验证的新管理凭证：账号已有 Key 时拒绝（`account_has_keys`）；无 Key 时允许并清空归属（代次 +1） | 安全边界；docs/02 FR-UP-011/012 与 DEC-009 说明 |
| GAP-M4-03 | 账号级并发/RPM（快照 `concurrency`/`rpmLimit`）仅在快照/页面展示，不进入网关限流；`maxAccountInflight` 仅预留 | FR-UP-039 保持 ◐；docs/11 登记 |
| GAP-M4-04 | 首探独立队列（GAP-27）不做；导入 Key 自动刷新目录并进入现有探测队列（每 60s/预算约束） | FR-UP-019 部分；docs/11 登记 |
| GAP-M4-05 | `billingConfirmed` 口径：仅 `balance` 且 `EffectiveRate!=nil` 且窗口有效计确认；`subscription`/未知/无 `effectiveRate`/无上游 ID 计失败 | 与参考实现一致；docs/02 FR-032 注明 |
| GAP-M4-06 | 快照同步的导入设置重算为简化版：保留人工 `manual`、并发/RPM/人工倍率；核验过的 `effectiveRate` 仅在分组/基础倍率未变时保留；不做逐字段漂移判定 | DEC-009；docs/11 登记 |
| GAP-M4-07 | 同步后自动核验对缺 `effectiveRate` 的非人工 Key 每次同步各发起 1–2 次 GET；上游不支持 billing 端点时每次仍尝试 | 可用 `?billing=false` / 人工设置跳过；成本见 DEC-009 |
| GAP-M4-08 | `PUT /tokens/{id}` 写回后快照刷新为尽力同步（失败不回滚上游已生效的写入，返回 `upstreamSynced` 与实际状态） | 与参考实现异步刷新一致；测试以随后的 `GET /management` 为准 |
| GAP-M4-09 | 管理快照的 `usage` 仅落快照展示，不并入本地日账（两套账不冲抵） | 不变量 2；docs/02/07 说明 |
| GAP-M4-10 | 真实 Sub2API 字段/权限/限流差异与固定客户端验收未做 | 人工项 GAP-18/45 |
| GAP-M4-11 | M4 新增管理台面板未纳入 `scripts/browser-smoke.mjs` 浏览器逐项走查（仅纯函数/字典/红线测试 + 构建 + API e2e；`web-smoke` 仍走查既有 10 页/26 张截图） | 建议后续补真实浏览器走查；docs/11 GAP-56 |

---

## 13. 进度看板

| 任务 | 状态 | 证据 |
|---|---|---|
| T0 契约/域/表/迁移/mock/计划 | ✅ 完成 | 本文件、DEC-009、`internal/domain/{management,ratewindow,types}.go`、`internal/persistence/{schema,store}.go`、`schema_m4_test.go`、`internal/mockupstream/management*.go`；`go test ./internal/domain ./internal/persistence ./internal/mockupstream` 通过 |
| T1 平台管理面 | ✅ 完成 | `internal/platform/{management,session,keyadmin,billing}.go` + 4 个测试文件；`go test ./internal/platform -count=1` 通过（31 顶层测试） |
| T2 持久层 | ✅ 完成 | `internal/persistence/{management,sessions,upstream_status,upstream_keys,billing_epoch}.go` + 7 个测试文件；`site.go`/`billing_collect.go`；`go test ./internal/persistence -count=1` 通过 |
| T3 会话/同步服务 | ✅ 完成 | `internal/managementauth/manager.go`(+test)、`internal/upstreamsync/management.go`(+test)；`go test ./internal/managementauth ./internal/upstreamsync -count=1` 通过 |
| T4 管理 API | ✅ 完成 | `internal/httpapi/upstreamapi/{sessions,management,keywrite,errors,sync,sites,tokens}.go` + `management_api_test.go`/`keywrite_api_test.go`；28 个测试通过 |
| T5 准入/倍率/代次 | ✅ 完成 | `internal/routing/planner.go`(+`planner_m4_test.go`)、`internal/catalog/{catalog,visibility}.go`(+`catalog_m4_test.go`)、`internal/gateway/relay.go`(+`relay_m4_test.go`)、`internal/billing/worker.go`(+`worker_epoch_test.go`)；四包测试通过 |
| T6 管理台 | ✅ 完成 | `web/src/features/upstream/**`、`web/src/api/{types,endpoints}.ts`、`web/tests/management.test.ts`；`npm run check` 69 测试、`npm run build` 通过 |
| T7 集成/e2e/文档 | ✅ 完成 | `internal/app/app.go` 接线（共享 `Auth`/`Management`）、`internal/e2e/management_test.go`（`TestManagementPlane`）、`docs/{01,02,03,05,07,10,11,README}`、`README.md`、`DEC-009`；`verify.ps1`/`e2e.ps1`/`smoke.ps1`/`web-smoke.ps1`/`check-spec --strict` 全部通过 |

## 14. 交付回填（实施后填写）

- **实施口径偏差**：
  - T1 平台层 3xx 会话响应归 `ErrSessionOutcomeUnknown`（更保守，避免复用可能已轮换的 Refresh）。
  - T1 未导出 invalid-response 哨兵；`upstreamsync` 按稳定错误文案归类 `management_invalid_response`，未命中回落 `sync_failed`。
  - T2：`UpstreamStatusReason` 按参考语义：`groupID==nil → billing_mode_unverified`；分组缺失/非 active → `upstream_group_unavailable`。
  - T2：`PatchSession`/`BindSessionIdentity` 额外校验最近快照 `profile.id`；`RotateAccountCredential` 无法验证换绑时清 `last_attempt_at` 以便立即重新同步；`SetManagementSettings` 不即时重算存量 Key 的 `BillingValidUntil`（下次同步/核验生效）。
  - T3：`ManagementService.Run` 只做 60 秒 tick（启动不立即同步）；`Manager.Run` 启动先扫一次；`InspectTokenBilling` 为 T4 复用的额外导出。
  - T4：同步响应保留旧字段（`results/total/failed` 为目录刷新口径）并新增 `accounts/synced/management[]/billingConfirmed/billingFailed/importedTokens`；`GET/PUT /tokens/{id}/gateway` 增只读 `windowRate/windowRateSource`；新增 `GET /tokens/{id}`、`GET /accounts/{id}`（`{account}` 包装）。`skipModelFetch` 只影响返回的 `modelInitialization` 文案（导入后的 Discover 仍执行，GAP-M4-04）；删除 Key 后不额外刷新快照（`key-groups`/`createMissing` 在下一次同步前仍按旧快照）；非 sub2api 凭证更新走"无法验证"路径（无 Key 允许替换并代次 +1，有 Key 拒绝）。
  - T5：`factsLoader` 把 `UpstreamStatusReason` 错误按存储错误上抛；新增日志 `billing.account_skipped`/`billing.task_skipped`；候选代次仅从加载 account 事实后开始携带。无 eligible 候选的请求按既有行为不落库（网关直接 503），原因码通过 `gateway-preview` 验证。
  - T6：`syncAccountStats` 从 `management[]` 派生账号失败（顶层 `failed` 保持目录口径）。
- **验收证据**：见 `docs/11` §3.17 与最终交付说明（`verify.ps1`/`e2e.ps1`/`smoke.ps1`/`web-smoke.ps1` 输出）。
- **已知未做**：GAP-M4-01~10（见 §12 / docs/11 GAP-46~55）。
