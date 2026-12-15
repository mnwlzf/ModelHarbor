# 计费对账与报表实施计划（M2 Wave A）

| 项 | 内容 |
|---|---|
| 目标 | 把 `billing_pending` 对账链路与金额/价格/缓存三类报表打通：上游 usage 采集 → 精确 ID 对账 → 本地只读报表 → 管理台 `/cost`、`/pricing`、`/cache` 三页（移除 M1 占位页） |
| 上位文档 | [docs/README.md](README.md)、MH-SPEC-07、MH-SPEC-08、MH-SPEC-10、MH-SPEC-11、MH-SPEC-13/14/15 |
| 决策记录 | [DEC-004](decisions/DEC-004-技术栈与部署形态.md)、[DEC-005](decisions/DEC-005-M0主链路范围.md)、[DEC-007](decisions/DEC-007-M2账单对账与报表基线范围.md)；本计划新增差异见 §8 |
| 状态 | 进行中（M2 Wave A） |
| 不属于本波 | 跨协议转换（GAP-23，Wave B）、管理快照/会话/写回（GAP-22）、ent 迁移（GAP-28）、调度策略补齐（GAP-21） |

> 本文是**实施计划与进度**，不是需求。需求以 `docs/07`、`docs/08`、`docs/10`、`docs/13~15` 为准；
> 两者冲突时以分册为准，并按 `AGENTS.md` §9 登记差异。本波只读参考实现，不修改 `E:\zf\ModelHarbor`。

---

## 1. 范围

### 1.1 交付内容

1. **采集关联**：转发尝试记录上游 `X-Client-Request-ID` / `X-Request-ID` 与起止时间，并标记是否真正发往上游；探测事件记录账号、外部关联 ID、用量与模型。
2. **对账采集**（FR-BILL-001~012）：新增 `billing_*` 表与 worker；每轮播种（≤500）、按 `(账号, 模型, 业务日)` 分页扫描 Sub2API `GET /api/v1/usage`；精确 ID 匹配；检查点、预算、退避、暂停/恢复、页大小；探测费用写回。
3. **三类报表接口**（FR-BILL-013~034）：`/consumption`、`/consumption/records`、`/pricing`、`/pricing/records`、`/pricing/series`、`/cache`、`/cache/trend`、`/billing-sync`、`/accounts/{id}/billing-scopes`、`/accounts/{id}/billing-resume`、`/accounts/{id}/billing-options`。全部只读本地库，**不增加 `billing_reads`**，**不触发上游调用**。
4. **管理台三页**：`/cost`、`/pricing`、`/cache` 由占位页替换为真实页面（M2 前端基线，细则 §5）。
5. **并行收口**：探测决策读取接口（GAP-26 → `model_pool_probe_decisions` 进入 timeline）；mock 上游支持 usage 端点与 `X-Client-Request-ID`，供测试/e2e 使用。

### 1.2 明确不做（登记为差距，见 §8）

| 项 | 原因 |
|---|---|
| 跨协议转换、能力矩阵扩展 | Wave B；当前仍返回 `protocol_conversion_unsupported` |
| 管理快照/会话续期/上游 Key 写回 | 独立域（GAP-22），不与计费并行 |
| 账号管理代次/换绑隔离（`management_identity_changed`、`detached` 的代次部分） | 依赖 GAP-22 的管理身份字段；本波只做账号已删 → `detached` |
| New API 账单采集 | 规格本就未适配 |
| 缓存写入 TTL 档位（5m/30m/1h/12h） | 规格明确不做（FR-BILL-033） |
| 探测事件的「首读 +90s」对真实上游的完整节流验收 | 仅本地 mock 验证；真实上游验收属人工项 |
| `/scheduler` 运行时指标 | 仍为静态清单；采集状态看 `/billing-sync` |
| 价格页「本地配置价」完整对比 | 能取到路由渠道价时实现；冲突/过期/缺倍率的边界见 §4.3，做不到的标 `null` 并在 GAP 说明 |

---

## 2. 数据模型（Lead 在 T0 落定，见 `internal/persistence/schema.go`）

新增表（全部 `CREATE TABLE IF NOT EXISTS`，随 `Open` 幂等执行）：

| 表 | 主键/唯一 | 关键列 |
|---|---|---|
| `billing_pending` | `(request_id, sequence)` | `account_id, site_id, token_id, origin, upstream_id, model, day, queued_at, started_at, status, billing, matched_at` |
| `billing_ledger` | `(account_id, external_id)` | `request_id, model, record, expires_at, conflicted` |
| `billing_matches` | `(request_id, sequence)` | `account_id, external_id, matched_at` |
| `billing_tasks` | `(account_id, model, day)` | `page, page_size, total, head_time, head_id, scan_count, next_at, last_at, last_error, checkpoint_time, checkpoint_id, checkpoint_hit, approximate, cursor_version, active_until` |
| `billing_gates` | `scope` | `next_at, cooldown, paused, last_error, failures` |
| `billing_reads` | `id` | `origin, account_id, at`（保留 48h） |
| `billing_options` | `account_id` | `page_size`（20/50/100，默认 20） |
| `token_log_rates` | `id` | `token_id, rate, occurred_at, matched_at, request_id`（匹配成功时写入实测倍率；漂移门不在本波） |

`model_pool_probe_events` 增列（新库直接建列；旧库由 `ensureColumns` 幂等 ALTER）：
`account_id INTEGER NOT NULL DEFAULT 0`、`external_id TEXT NOT NULL DEFAULT ''`、`cost_usd TEXT`、`rate_multiplier TEXT`、`cost_source TEXT NOT NULL DEFAULT ''`、`input_tokens INTEGER`、`output_tokens INTEGER`、`cache_read_tokens INTEGER`、`cache_write_tokens INTEGER`；索引 `(account_id, external_id)`。

**模型名统一小写**：对账/任务/账本/维度拆分中的 `model` 一律 `strings.ToLower(strings.TrimSpace(...))`；上报展示也使用小写归并后的模型名（与 MH-SPEC-07 参考口径一致）。

`proxy_attempts.data` / `AttemptData` 新增字段（JSON，无需改列）：
`startedAt`、`finishedAt`（RFC3339）、`upstreamSent`（bool，真正发往上游后为 true）、`upstreamRequestId`、`upstreamClientRequestId`。

**播种范围**：`upstreamSent=true` 的尝试（未发往上游的本地失败不入账单队）。上游明确拒绝的 4xx（400/401/402/403/404/405/422/429）不产生用量 → `not_applicable`，金额 `"0"`，不进覆盖度分母。

---

## 3. 采集与对账契约（`internal/billing` + `internal/persistence/billing_*.go`）

### 3.1 平台适配（`internal/platform/usage.go`）

```go
type Sub2APIUsagePage struct {
    Records []domain.Sub2APIUsageRecord
    Total, Page, PageSize int
}

// 失败分类：Code 为稳定错误码；Retry 为建议退避；Pause 表示鉴权/响应非法类需暂停账号 scope。
type UsageFetchError struct{ Code string; Retry time.Duration; Pause bool }

func FetchSub2APIUsage(ctx context.Context, client *http.Client,
    baseURL, managementCredential, model, day string, page, pageSize int) (Sub2APIUsagePage, error)
```

- 路径 `{base}/api/v1/usage?page&page_size&sort_by=created_at&sort_order=desc&model&start_date&end_date&timezone=<业务时区>`；`Authorization: Bearer <account.credential>`；`Accept: application/json`；HTTP 超时 20s、不跟随重定向；响应上限 8 MiB。
- 严格校验（FR-BILL-004）：`page≥1`、`1≤page_size≤100`、`total≥0`、`len(items)≤page_size`、`len(items)==min(page_size, max(0,total-(page-1)*page_size))`；`id>0`、`created_at` 可解析且年份 2000–2200、`model` 与请求一致（大小写不敏感）、业务日 == `day`、页内 ID 不重复、严格 `(created_at,id)` 倒序；否则返回带 `Pause` 的分类错误。金额/倍率按十进制字符串解析（`domain.ParseDecimal`），不经过 float；`null`/缺失保持 `nil`。
- 401 → `upstream_unauthorized`（Pause、15m）；403 → `upstream_forbidden`（Pause、1h）；429 → `upstream_rate_limited`（15m，尊重 `Retry-After` 上限 24h）；其它非 200/网络 → `upstream_unavailable`（5m）；忽略日期过滤 → `upstream_ignored_date_filter`（Pause）；非法分页/报文 → `upstream_invalid_pagination` / `upstream_invalid_usage_payload`（Pause 或 15m）。

### 3.2 Worker 入口（Lead 在 `internal/app` 装配）

```go
// internal/billing
type WorkerOptions struct {
    Interval         time.Duration // tick 间隔，默认 10s
    FirstReadDelay   time.Duration // 播种后首读延迟，默认 90s
    PageInterval     time.Duration // 相邻两次上游分页读的最小间隔，默认 60s
    PageJitter       time.Duration // 0–20s 抖动，默认 20s
    RoundInterval    time.Duration // 一轮扫完到下一轮，默认 5min
    RoundGap         time.Duration // 检查点缺失重扫，默认 30min
    AccountBudget    int           // 每账号每小时读预算，默认 12
    OriginBudget     int           // 每同源每小时读预算，默认 30
    HTTPTimeout      time.Duration // 默认 20s
    MaxTasksPerTick  int           // 默认 30
    MaxSeedPerRound  int           // 默认 500
}
func NewWorker(store *persistence.Store, vault *secure.Vault, clock *bizclock.Clock,
    logger *slog.Logger, opts WorkerOptions) *Worker
func (w *Worker) Start(ctx context.Context)      // 非阻塞，内部 goroutine + ticker
func (w *Worker) RunOnce(ctx context.Context) error // 可测试单轮入口
```

- 每次 `RunOnce`：`SeedBillingPending` → 到期任务 ≤30 个 → 逐任务（全局同一时刻只允许 1 个分页读）→ 清理过期 ledger / 48h 前 `billing_reads`。
- 预算先扣（写 `billing_reads`）再联网；不足时任务 `next_at` 推到「本小时首读 + 3600s」，记 `billing.page_waiting`（非错误）。
- 轮询/退避/暂停语义按 MH-SPEC-07 FR-BILL-003/005/007/008。失败状态用 `context.WithoutCancel` 落库。
- worker 故障不影响转发与报表接口；worker 未启用时（`MODELHARBOR_DISABLE_WORKERS=1`）报表仍可读已落库数据，`/billing-sync.enabled=false`。

### 3.3 持久层写方法（billing-collect 提供，billing-reports 调用）

```go
// internal/persistence（billing-collect 实现；签名冻结）
func (s *Store) SeedBillingPending(ctx context.Context, now time.Time) error
func (s *Store) ResumeAccountBilling(ctx context.Context, accountID int64) error // 只清 paused
func (s *Store) GetBillingOptions(ctx context.Context, accountID int64) (int, error) // 默认 20
func (s *Store) SetBillingOptions(ctx context.Context, accountID int64, pageSize int) error // 仅变化时重置任务
```

`BillingScope` 与 `ConsumptionFreshness` 结构由 `internal/domain` 定义（`domain/billing.go` 已落定）。
作用域列表、新鲜度、`/billing-sync` 的读取查询由 billing-reports 在自己的 `internal/persistence/report_*.go`
里直接查表实现（只读），不依赖采集侧方法。

### 3.4 探测费用

- 探测响应拿到 `X-Client-Request-ID` 后，事件写入 `external_id`（原始值，不带 `client:` 前缀）、`account_id`、模型（原样）、业务日（`at` 的业务日）、五段 token 与已解析用量；同时为该 `(account_id, lower(model), day)` 建/续 `billing_tasks`（`active_until=+24h`，`next_at=+90s` 可配）。
- 账本缓存后按 `(account_id, request_id='client:'||external_id)` 匹配探测事件，写回 `cost_usd`、`rate_multiplier`、`cost_source='actual'`；账本没有该行时保持 `cost_source=''`（未计价，计 token 不计金额），**不写 0**。
- 探测事件匹配**不**产生 `billing_pending`/`billing_matches` 行。

---

## 4. 报表口径与接口契约

### 4.1 通用筛选与窗口

所有报表接口共用：`start`、`end`（`YYYY-MM-DD`，业务时区；默认今日；`start≤end`、`end≤今日`、跨度 ≤31 天且 `start≥今日-30天`）、`siteId`、`accountId`、`tokenId`、`keyId`、`model`。
- 日期非法/越界 → 400 `invalid_range`；ID 非正整数 → 400 `invalid_filter`；分页非法 → 400 `invalid_pagination`。
- 窗口按业务时区自然日划分，存储 UTC。`end ≤ today` 按 `bizclock` 的业务日。
- 金额一律十进制字符串（`"0.0002663968"`）或 `null`；求和用 `math/big.Rat`，输出 `FloatString(18)` 去尾零；未知不补 0；真实 0 才写 `"0"`。
- 只读本地库：任何报表/明细/趋势/状态读取不得增加 `billing_reads`，不得调用上游。

### 4.2 金额与消费（`/consumption`、`/consumption/records`）

`GET /api/v1/admin/consumption` → `ConsumptionReport`：

```json
{
  "window": {"start":"2026-12-09","end":"2026-12-15","days":7,"timeZone":"Asia/Shanghai"},
  "totals": ConsumptionTotals,
  "freshness": ConsumptionFreshness,
  "days": [{"day":"2026-12-09","state":"settled|partial|empty|today", ...ConsumptionTotals}],
  "models": [ConsumptionGroup], "sites": [...], "accounts": [...], "tokens": [...], "keys": [...],
  "generatedAt": "2026-12-15T09:00:00+08:00"
}
```

`ConsumptionTotals` 字段（`days[]` 与 `groups[]` 同构）：
`actualUsd, listedUsd, combinedActualUsd, combinedListedUsd, inputCostUsd, outputCostUsd, cacheReadCostUsd, cacheCreationCostUsd`（`string|null`）、`quotaUnits`（`int64|null`）、`requests, matched, quotaDerived, pending, unknown, notApplicable`（int）、`input, output, cacheRead, cacheCreation`（int64）、`probe: {actualUsd, listedUsd: string|null, calls, unpriced, input, output, cacheRead, cacheCreation: int64}`。
`ConsumptionGroup` 额外带 `kind: "model"|"site"|"account"|"token"|"key"`、`name`、`detail`、`id`、`siteId`、`accountId`、`tokenId`、`keyId`（无层级时 0）。

口径：
- 业务金额只来自 `billing_pending`：`actualUsd` = 已 matched 且 `actual_cost` 非空行的和（`null` 若没有任何已取到金额的行）；`listedUsd` 同理取 `total_cost`。四段费用任一行缺该段 → 该段合计为 `null`，**不补 0**。
- `matched` = 拿到金额的业务行数（一次上游尝试一行）；`requests` = 这些行去重后的下游请求数；`pending` = 本地有请求、上游未入账；`unknown` = `expired`/`unmatchable`/`detached` + 已 matched 但缺金额的行；`notApplicable` 不进金额与覆盖度分母；`quotaDerived` = `cost_source=quota_derived` 的行数。
- 覆盖度 = `matched ÷ (matched + pending + unknown)`，`unpriced` 计为未覆盖；前端计算，后端不返回百分比。
- 探测并入：`combinedActualUsd = actualUsd + probe.actualUsd`（任一未知时：若两边都无已知金额则 `null`，否则按已知值相加并仅含已知侧；实现按「未知侧不参与合计」并在 `probe.unpriced>0` 时由页面提示，不把未知探测金额当 0 展示）；四段费用只含业务侧。`keyId` 过滤时探测整段不参与（`probe` 全 0，`combined == actual`）；`model` 过滤时探测按同模型（小写）参与；探测按 `siteId/accountId/tokenId` 归属并分别进入对应维度，`keys` 维度探测恒为 0。
- 每日 `state`：`today`（= 业务今日）；否则有 `pending` 或 `unknown` → `partial`；否则既无业务行也无探测调用 → `empty`；否则 `settled`。
- 只有探测花费的一天不算 `empty`。

`GET /consumption/records?start&end&...&page&pageSize` → `{items, total, page, pageSize}`（`page` 默认 1，`pageSize` 默认 20 ≤100）。排序：`day DESC, matched_at DESC, queued_at DESC, request_id DESC, sequence DESC`。每项：

```json
{"requestId":12,"sequence":1,"day":"2026-12-15","model":"deepseek-v4-pro",
 "siteId":1,"siteName":"Demo Site","accountId":1,"accountName":"Main Account",
 "tokenId":1,"tokenName":"Primary Key","keyId":1,"keyName":"demo-key",
 "status":"matched","queuedAt":"...","matchedAt":"...",
 "actualCostUsd":"0.0002","listedCostUsd":"0.0002","inputCostUsd":"...","outputCostUsd":"...",
 "cacheReadCostUsd":null,"cacheCreationCostUsd":null,"rateMultiplier":"1",
 "inputTokens":3,"outputTokens":5,"cacheReadTokens":0,"cacheCreationTokens":0,
 "imageInputTokens":null,"imageOutputTokens":null,
 "costSource":"actual","costCheck":"ok","reconcileError":""}
```

### 4.3 价格核查（`/pricing`、`/pricing/records`、`/pricing/series`）

只统计已 matched 行；探测不在本页。单价 = `该类费用 ÷ 该类 token × 1,000,000`（输入/输出先扣除图片 token），倍率前；`实付单价 = 单价 × 倍率`。算不出单价（费用或 token 缺失/为 0）→ `null`，计入 `unpriced`，不参与价格聚合。

- 聚类档位：同一 `(model, 上游=site+account+token, 类别)` 下按单行单价聚类；相邻两档差距 > `max(0.1%, $0.0001/百万 token)` 才算不同档。`baseline` = 时间最早 5 行中占多数的档（平票取更早出现）；`current` = 最新 5 行中占多数的档（平票取更晚出现）。
- 方向：`current` 与 `baseline` 同档 → `flat`；不同时，若旧档在新档首次出现之后的行数 ≤ 旧档总行数 5% 且旧档总行数>0 → `up`/`down`（新档被上游标记长上下文计费且旧档没有 → `tiered`）；否则新档与旧档 token 区间不重叠 → `tiered`，重叠 → `mixed`。只有 `up` 计入 `raises`，`down` 计入 `lowers`，`tiered`/`mixed` 计入 `multiLevel`。
- 同模型最低价：`peerInput`/`peerOutput` = 同模型下所有上游 `current` 中的最低值，只有 ≥2 个上游有 `current` 时非空；当前价高于最低值 → `above_peers` 标记。
- 本地配置价：从路由渠道设置取 `(tokenId, upstreamModel)` 的 `inputPriceMicro/outputPriceMicro`（最终价，微单位/百万 token，除以 1e6 得美元）；多个渠道给同一对填了不同价格 → `status:"conflict"` 且不给数值；`priceValidUntil` 过期 → `status:"expired"`；无价格 → `configured:null`；当前档倍率缺失或为 0 → 不给 `inputBeforeRate/outputBeforeRate/ratio`；否则 `beforeRate = 最终价 ÷ 倍率`，`ratio = 上游倍率前现价 ÷ beforeRate`，`ratio > 1` → `above_configured`。
- 本地配置价缺倍率/冲突/过期时不给结论；页面明确标注。

`GET /pricing` → `PricingReport`：

```json
{
  "window": {...},
  "totals": {"rows":0,"matched":0,"priced":0,"unpriced":0,"pending":0,"unknown":0,"notApplicable":0,
             "models":0,"upstreams":0,"raises":0,"lowers":0,"multiLevel":0,"abovePeers":0,"aboveConfigured":0,"rateChanges":0},
  "changes": [{"model":"...","siteId":1,"siteName":"...","accountId":1,"accountName":"...","tokenId":1,"tokenName":"...",
               "class":"input|output|cacheRead|cacheCreation","direction":"up|down",
               "from":"0.15","to":"0.30","ratio":"2","oldLastAt":"...","newFirstAt":"...",
               "oldRows":3,"newRows":4,"newTokens":8000,"longContextRows":0}],
  "upstreams": [PricingUpstream],
  "models": [{"model":"...","upstreams":2,"rows":10,"inputMin":"...","inputMax":"...","outputMin":"...","outputMax":"...","raises":1}],
  "generatedAt": "..."
}
```

`PricingUpstream`：
`model, siteId, siteName, accountId, accountName, tokenId, tokenName, rows, priced, unpriced`；
`rate: {min, max, current, changed}`；
`input, output, cacheRead, cacheCreation` 各为 `PricingClass`：
`{rows, tokens, costUsd, weighted, min, max, baseline, baselineAt, current, currentAt, currentEffective, levels, direction, change}`（金额与单价为 decimal string 或 null）；
`peerInput, peerOutput`（string|null）；`configured`（`null` 或 `{input, output, inputBeforeRate, outputBeforeRate, inputRatio, outputRatio, status}`，其中 `input/output` 为最终价，`status: "ok"|"conflict"|"expired"`）；
`flags: ["raised","lowered","tiered","mixed","above_peers","above_configured","rate_changed"]`（按适用取子集）。
`changes` 按 `direction=up` 优先、`ratio` 降序（up 按幅度降序，down 在后）。

`GET /pricing/records?start&end&...&page&pageSize` → `{items, total, page, pageSize}`，排序 `started_at DESC, request_id DESC, sequence DESC`。每项：

```json
{"requestId":12,"sequence":1,"day":"2026-12-15","startedAt":"...","model":"deepseek-v4-pro",
 "siteId":1,"siteName":"...","accountId":1,"accountName":"...","tokenId":1,"tokenName":"...","keyId":1,
 "inputTokens":3,"outputTokens":5,"cacheReadTokens":0,"cacheCreationTokens":0,"imageInputTokens":null,"imageOutputTokens":null,
 "inputCostUsd":"...","outputCostUsd":"...","cacheReadCostUsd":null,"cacheCreationCostUsd":null,
 "inputPrice":"...","outputPrice":"...","cacheReadPrice":null,"cacheCreationPrice":null,
 "effectiveInputPrice":"...","effectiveOutputPrice":"...","rateMultiplier":"1",
 "actualCostUsd":"...","listedCostUsd":"...","costCheck":"ok","costSource":"actual",
 "longContext":false,"serviceTier":"","billingMode":""}
```

`GET /pricing/series?model=<必填>&start&end&...` → `{model, window, days:[...], levels:[...], generatedAt}`；缺 `model` → 400 `invalid_filter`。
- `days[]`: `{day, rows, input:{tokens,costUsd,weighted,min,max}, output:{...}, cacheRead:{...}, cacheCreation:{...}, rateMin, rateMax, longContextRows}`（无已对账行时 `tokens=0`、金额/单价为 null，不伪造 0 单价）。
- `levels[]`: `[{class, price, effective, min, max, rows, tokens, firstAt, lastAt, minTokens, maxTokens, longContextRows}]`。

### 4.4 缓存与复用（`/cache`、`/cache/trend`）与采集状态

`GET /cache` → `CacheReport`：`{window, totals: CacheStats, freshness, days:[{day, state, ...CacheStats}], models, sites, accounts, tokens, keys, generatedAt}`；`CacheStats` 与 `CacheGroup`（+`kind,name,detail,id,siteId,accountId,tokenId,keyId`）：

```json
{"matched":0,"unpriced":0,"pending":0,"unknown":0,"notApplicable":0,"unreported":0,
 "input":0,"cacheRead":0,"cacheCreation":0,"output":0,"prompt":0,
 "inputCostUsd":null,"outputCostUsd":null,"cacheReadCostUsd":null,"cacheCreationCostUsd":null,
 "cacheCostUsd":null,"listedCostUsd":null,
 "grossSavedUsd":null,"writePremiumUsd":null,"netSavedUsd":null,"savingsRows":0}
```

- 只含业务 matched 行；探测不参与。`prompt = input + cacheRead + cacheCreation`；命中率由前端用整数比向下截断求值，后端不返回百分比；分母为 0 是未知不是 0%。
- `unreported`：已 matched 但提示侧三段 token（input/cacheRead/cacheCreation）任一缺失的行；已知 token 仍计入。
- 净收益逐行计算：`输入单价 = input_cost/input_tokens`；`命中省下 = cacheRead × 输入单价 − cache_read_cost`；`写入溢价 = cache_creation_cost − cacheCreation × 输入单价`；`净收益 = 命中省下 − 写入溢价`。参与条件：`input_tokens>0` 且五项（input_cost、cache_read_cost、cache_creation_cost、cache_read_tokens、cache_creation_tokens）均非空；否则该行不计入，`savingsRows` 只统计参与行；负值保留负号。
- `cacheCostUsd` = 已有缓存段费用之和（两段都缺 → null）。

`GET /cache/trend?start&end&...&limit`：`limit` 1–100（默认 31），非法 → 400 `invalid_limit`；返回 `{window, days: [CacheDay]（窗口内最近 limit 天，按日期升序）, generatedAt}`。

`GET /billing-sync` → `{enabled, freshness, scopes: [BillingScope], generatedAt}`；`GET /accounts/{id}/billing-scopes` → `{accountId, accountName, options:{pageSize}, paused, pausedReason, cooldownUntil, scopes:[BillingScope]}`；账号不存在 → 404 `account_not_found`。

`BillingScope`：`{accountId, accountName, siteId, siteName, model, day, page, pageSize, total, scanCount, nextAt, lastAt, lastError, approximate, paused, pausedReason, cooldownUntil}`。
`ConsumptionFreshness`：`{lastMatchedAt, lastHeartbeatAt, oldestPendingMinutes, nextQueryAt, targetDelaySeconds, pendingRows, paused, pauseReasons}`（时间 RFC3339 或 null；`targetDelaySeconds=300`）。

`POST /accounts/{id}/billing-resume`：只清 `account:<id>` 的 `paused`，保留 `cooldown` 与小时预算；返回 `{accountId, resumed:true, paused:false}`；账号不存在 → 404 `account_not_found`。
`PUT /accounts/{id}/billing-options`：严格 JSON `{pageSize}`，值 ∈ {20,50,100} 否则 400 `invalid_page_size`；仅当值变化时重置该账号任务（`page=1,total=-1,head_time='',head_id=0,checkpoint_*=0,cursor_version+1`）；返回 `{accountId, pageSize}`。

### 4.5 错误码

复用 MH-SPEC-10 §5.1 已有：`invalid_range`、`invalid_filter`、`invalid_pagination`、`invalid_limit`、`invalid_page_size`、`account_not_found`、`invalid_json`、`storage_error`。
Lead 在 `internal/domain` 补 `CodeInvalidRange`/`CodeInvalidLimit`/`CodeInvalidPageSize` 常量（字符串即上表）。

---

## 5. 管理台（M2 前端基线）

三页都使用 antd（`app/ui-kit.ts` 登记 `antd`），所有文案进 `locales/<lang>/{cost,pricing,cache}.json`（`zh-CN` 源、`en-US` 完整、`pseudo` 自动生成），不得在 TS/TSX 写 CJK、内联 style、颜色字面量、Tailwind 任意值类。

- **`/cost`（金额与消费）**：默认近 7 天（业务时区），预设今日/昨日/近 7 天/近 30 天/自定义 + 站点/账号/上游 Key/分发 Key/模型筛选，全部写 URL `cost*`；五张结论卡（实际消费=combined、其中探测消耗、标准费用、下游请求、数据覆盖），未知显示 `—`；页签：每日趋势、费用构成、补账与采集、维度拆分、账单明细（`costTab`）；补账状态标签；口径抽屉/说明；明细分页且请求 ID 深链 `/requests?q=<id>`；超 31 天/未知不伪造 0。**必做**：结论卡、筛选与 URL、补账状态与暂停原因、明细表、每日与维度表；**可简化**：上一周期增减、柱状图细节、Top5。
- **`/pricing`（价格核查）**：近 7 天默认 + 站点/账号/上游 Key/模型筛选（`price*`）；统计卡（已对账/可算单价/算不出/待补账/无法对账/涨价/降价/多档/高于同模型最低价/高于本地配置价，可点筛选）；价格变动列表；上游单价表（四类现价/基线、倍率、实付输入单价、同模型最低价、本地配置价、行数、标记）；日志明细（分页、可深链请求）；趋势抽屉（必须带 `model`）；**不自动刷新**；不显示 `NaN`/0 代替未知。
- **`/cache`（缓存与复用）**：近 7 天默认 + 同套筛选（`cache*`）；五张卡（命中率、提示侧 token、净收益、缓存花费、数据覆盖，分子/分母写明）；方向构成（命中/写入/未命中比例条 + 四方向明细）；每日趋势；维度拆分；页头「对照金额」带同窗口到 `/cost?costStart=…&costEnd=…`；命中率整数比向下截断；负收益保留负号。
- 移除 `features/unavailable/*` 与 `unavailable` 命名空间（不再被引用），更新 `ui-kit.ts`、`App.tsx`、概览页中"计费不可用"的过期提示（不再声称 M2 未提供；可展示今日 combined 金额，未知显示 `—`）。
- `web/tests/` 增加金额/命中率/筛选/URL 解析等纯函数测试；`scripts/browser-smoke.mjs` 走查三页（zh+en、暗色可选），截图保存 `.tmp/web-smoke`。
- 构建与检查：`cd web && npm run check`、`npm run build` 全绿；`ui:check`、`i18n:check`、`web-check` 不添加白名单/豁免。

---

## 6. 任务拆分、所有权与验收

| 任务 | 负责人 | 写入范围（互不重叠） | 验收 |
|---|---|---|---|
| T0 契约/域/表/迁移/配置 | Lead | `docs/plan-m2.md`、`internal/domain/billing.go`、`internal/domain/types.go`、`internal/persistence/schema.go`、`internal/persistence/store.go`、`internal/config/config.go` | `go build ./internal/domain ./internal/persistence ./internal/config` |
| T1 采集与对账 | billing-collect | `internal/platform/usage.go`(+test)、`internal/gateway/relay.go`(+测试可加新文件)、`internal/modelpool/probe.go`、`internal/persistence/billing_*.go`、`internal/persistence/probe_billing.go`、`internal/billing/worker*.go`(+test) | `go test ./internal/platform ./internal/billing ./internal/modelpool ./internal/gateway`；worker 单测覆盖播种/校验/匹配/检查点/退避/预算/探测写回 |
| T2 报表与接口 | billing-reports | `internal/domain/report.go`、`internal/persistence/report_*.go`(+test)、`internal/httpapi/billingapi/*`(+test) | `go test ./internal/persistence ./internal/httpapi/billingapi`；金额精确求和、未知不补 0、只读不增 `billing_reads`、11 个端点形状与 400 码 |
| T3 管理台三页 | frontend | `web/src/features/{cost,pricing,cache}/**`、`web/src/api/{endpoints,types}.ts`、`web/src/app/{App,ui-kit}.tsx?`、`web/src/locales/**`、`web/src/lib/format.ts`、`web/src/features/overview/OverviewPage.tsx`、`web/tests/**`、`scripts/{browser-smoke.mjs,web-smoke.ps1}`、删除 `features/unavailable/**` 与 `locales/*/unavailable.json` | `cd web && npm run check`、`npm run build`；`node ../../scripts/check-spec.mjs --code web/src`（在 web 目录执行时路径按实际） |
| T4 探测决策读取 + mock 上游 | support | `internal/domain/probe_decisions.go`、`internal/persistence/probe_decisions.go`(+test)、`internal/httpapi/routeapi/{api,probeflow}.go`(+test)、`internal/mockupstream/mockupstream.go`(+test) | `go test ./internal/persistence ./internal/httpapi/routeapi ./internal/mockupstream`；timeline 含决策；mock `/api/v1/usage` 与 `X-Client-Request-ID` 契约 |
| T5 集成/e2e/文档/提交 | Lead | `internal/app/app.go`、`internal/e2e/**`、`scripts/*`、`docs/**`、`README.md` | `.\scripts\verify.ps1`、`.\scripts\e2e.ps1`、`.\scripts\web-smoke.ps1`、`node scripts/check-spec.mjs --strict`；中文 Conventional Commit |

**约束**：子智能体不改 `internal/app/app.go`、`internal/domain/billing.go`、`internal/persistence/schema.go`、`internal/persistence/store.go`、`internal/config/config.go` 与 `docs/**`（由 Lead 集成）；不改 `E:\zf\ModelHarbor`。跨文件需要改动时在交付说明里列出，由 Lead 合入。

---

## 7. 验收命令

```powershell
.\scripts\go.ps1 test ./... -count=1
.\scripts\go.ps1 vet ./...
node scripts/check-spec.mjs --code internal
node scripts/check-spec.mjs --code web/src
cd web; npm run check; npm run build
.\scripts\e2e.ps1            # 含 billing 对账 e2e（mock 上游 usage）
.\scripts\web-smoke.ps1      # 三页真实浏览器走查
```

---

## 8. M2 计划内差异登记（汇总到 docs/11 §4）

| 编号 | 差异 | 处置 |
|---|---|---|
| GAP-M2-01 | 管理代次/换绑隔离（FR-BILL-009）未实现；只做账号已删 → `detached` | 依赖 GAP-22；在 07/11 标注部分实现 |
| GAP-M2-02 | 探测真实账单自动补账仅覆盖本地 mock 与单页扫描；固定客户端/真实上游未验收 | 人工验收项；标注 |
| GAP-M2-03 | 缓存 TTL 档位、New API、历史全量归档按规格不实现 | 沿用 07 §9 |
| GAP-M2-04 | 探测事件 `token_log_rates` 漂移门未实现；匹配时写实测倍率 | 部分实现；drift gate 留 M3 |
| GAP-M2-05 | `/scheduler` 仍为静态；采集状态由 `/billing-sync` 提供 | 页面/文档注明 |
| GAP-M2-06 | 三页的上一周期增减、Top5、柱状图细节、价格趋势抽屉等按 §5「可简化」项可延后 | 页面不得伪造数据；未做项在 11 登记 |
| GAP-M2-07 | 价格页「本地配置价」在缺倍率/冲突/过期时不输出结论 | 明确标注而非猜测 |

---

## 9. 进度看板

| 任务 | 状态 | 证据 |
|---|---|---|
| T0 契约/域/表/迁移/配置 | ✅ 完成 | 本文件、`internal/domain/billing.go` + `billing_test.go`、`internal/persistence/schema.go`/`store.go` + `schema_m2_test.go`、`internal/config/config.go`（`MODELHARBOR_BILLING_*`，已登记 09）、`domain/types.go` |
| T1 采集与对账 | ✅ 完成 | `internal/platform/usage.go`、`internal/billing/worker.go`、`internal/persistence/{billing_collect,probe_billing}.go`、`internal/gateway/relay.go`、`internal/modelpool/probe.go` 及各自测试；`go test` 全绿 |
| T2 报表与接口 | ✅ 完成 | `internal/domain/report.go`、`internal/persistence/report_*.go`、`internal/httpapi/billingapi`、测试；11 端点全实现，只读断言通过 |
| T3 管理台三页 | ✅ 完成（基线） | `web/src/features/{cost,pricing,cache}/**`、`web/src/api/*`、`locales/*`、`web/tests/{report,pages}.test.ts`；`npm run check`（35 测试）、`npm run build`、`web-smoke` 通过（26 张截图） |
| T4 探测决策读取 + mock 上游 | ✅ 完成 | `internal/domain/probe_decisions.go`、`internal/persistence/probe_decisions.go`、`routeapi` timeline 合并、`internal/mockupstream` usage/`X-Client-Request-ID` 及测试；GAP-26 关闭 |
| T5 集成/e2e/文档 | ✅ 完成 | `internal/app/app.go`（Billing worker + billingapi + Decisions）、`internal/e2e/billing_test.go`、`scripts/web-smoke.ps1`/`browser-smoke.mjs`、`docs/{07,08,10,11,README,plan-mainline,plan-m2}` |

---

## 10. 交付口径细化与偏差（实施后回填）

以下细化不改变需求编号，已在代码/测试中固化；与 §4 文字有出入处以本节为准，并同步到 docs/10 §5.5。

1. **时间格式**：`billing_*`、`billing_matches`、`token_log_rates` 的时间列写固定 9 位小数 UTC RFC3339（字符串序=时间序）；探测事件 `at` 沿用既有变长 `RFC3339Nano`。API 输出统一转业务时区 RFC3339。
2. **records token 字段**：`/consumption/records`、`/pricing/records` 的四个常规 token 为整数（缺失按 0），图片 token 可空；聚合层以 `unreported` 披露提示侧 token 不完整（不把聚合金额写成 0）。
3. **`probe.listedUsd`**：探测事件没有倍率前金额来源，恒为 `null`；`combinedListedUsd` 等于业务 `listedUsd`（未知侧不参与合计）。
4. **`paused` 门**：除 `account:<id>` 外，`origin:<scheme://host>` 同源门也会暂停该源下全部账号；`pausedReason` 优先账号门 `last_error`，其次同源门，缺失兜底 `billing_paused`。
5. **长上下文 tiered 判定**：新档 ≥80% 行带长上下文标记且旧档 <80% 时判 `tiered`（常规全量标记场景与 §4.3 等价）。
6. **本地配置价**：多点冲突 → `status:"conflict"` 且数值全 `null`；过期 → `status:"expired"` 保留最终价、倍率前/比率为 `null`；缺倍率/倍率 0 → `status:"ok"` 但倍率前/比率为 `null`（不猜测）。
7. **只读端点鉴权**：`billingapi` 自身不做鉴权，由 `app.go` 的 `httpapi.AdminAuth` 统一包裹；e2e 断言无令牌 401。
8. **对账原因码**：`upstream_*`、`reconciliation_window_expired`、`account_deleted`、`no_matching_pending`、`multiple_pending`、`ledger_conflict`、`management_identity_changed`（预留）、`billing_paused` 等登记在 docs/10 §5.5，并在 `web/src/locales/<lang>/errors.json` 本地化。
9. **请求 ID 深链**：金额/价格明细使用 `/requests?q=<id>`；`RequestsPage` 同时兼容 `?request=<id>`（M1 旧入口），两参数均可用。
10. **4xx 判定**：已发往上游的 4xx 尝试按明确拒绝 → `not_applicable`（金额 `"0"`，`costSource=explicit_rejection`）；无响应的传输失败 → `unmatchable/upstream_response_missing`。
11. **`/cache` 数据覆盖**：按 `matched ÷ (matched + unpriced + pending + unknown)` 计算（落实 FR-BILL-015 的 unpriced 计为未覆盖）；`/cost` 用 `matched ÷ (matched + pending + unknown)`（`unknown` 已含 matched 缺金额行）。命中率均由前端整数比向下截断，后端不返回百分比。
12. **`/pricing` 的「只看」筛选**：接口无 flag 参数，由前端对 `upstreams`/`changes` 展示过滤（页面写明）；`records` 仍按窗口/归属/模型筛选。
13. **`/cache/trend`**：返回窗口内最近 `limit` 天（默认 31，1–100）；`/cache` 的 `days` 覆盖整个窗口。
14. **价格趋势**：前端以表格型“图”呈现每日加权/最低~最高与档位表（未做折线图），见 GAP-37。
15. **测试无 race**：`go test -race` 仍不可用（无 cgo，GAP-17）；并发由 worker 互斥与单连接 SQLite 保证。
