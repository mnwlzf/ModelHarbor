# 探测与准入：可观测性契约（v1）

> 面向：后端实现者、前端实现者（minmax-m4）
> 目标：让"一次请求为什么被选中/被拒/被降级"和"一次探针为什么触发/为什么被预算拦住"都能逐条复查。
> 本文是**契约**：字段名、枚举值、接口形状一经实现即冻结；扩字段向后兼容，不改语义。

---

## 0. 为什么要单独做观测

现在的探测与准入是"黑盒"：只知道最后 503，不知道为什么——是没证据？在冷却？预算用尽？还是上游真挂了？
没有观测，任何一次误判都无法复查，也无法验证重构是否生效。所以观测不是附属功能，**是本次重构的验收条件**。

## 1. 六个观测面

| # | 面 | 回答什么问题 | 粒度 |
|---|---|---|---|
| 1 | **决策链** | 这次请求有哪些候选？每个为什么被选中/排除？ | 每请求 × 每候选 |
| 2 | **探针流水** | 谁在什么时候探了谁？触发原因？结果？花了多少 token？ | 每次探针 |
| 3 | **渠道健康** | 这条渠道现在什么状态？什么时候、因为什么变的？ | 每渠道 × 每协议 |
| 4 | **预算** | 今天用了多少？谁被预算拦住？ | 每 Key × 每触发类别 |
| 5 | **降级与能力** | 哪个请求被降级了？去掉了什么参数？结果如何？ | 每请求 × 每能力 |
| 6 | **聚合指标** | 探测成功率、503 率、冷却渠道数、预算余量 | 窗口 1h/24h/7d |

## 2. 事件模型

所有观测走**一条统一事件流**：写入方只调用 `observability.Emit(ctx, Event)`，读侧按 `kind` 投影成不同视图。

### 2.1 Event 结构

```go
type Event struct {
    Kind       string         // 见 2.2
    At         time.Time
    TokenID    int64          // 0 表示与具体渠道无关
    Protocol   string         // chat / messages / responses / gemini
    Model      string         // 上游模型名
    RequestID  string         // 网关请求 ID（决策/降级类必填）
    Outcome    string         // 结果枚举，按 kind 定义
    Reason     string         // 原因码，按 kind 定义
    Trigger    string         // 触发来源，按 kind 定义
    HTTPStatus int
    DurationMs int64
    TokensIn   int64
    TokensOut  int64
    Fields     map[string]any // 扩展字段（候选列表、丢弃参数等）
}
```

写入必须**永不阻塞业务、永不 panic**：内部是带缓冲的队列，满了就丢弃并计数（丢弃数在 summary 里暴露）。

### 2.2 事件类型与枚举

| Kind | 何时写 | Outcome 取值 | Reason 取值 | Trigger 取值 |
|---|---|---|---|---|
| `probe.result` | 每次探针结束 | `healthy` / `degraded` / `failed` / `error` | 上游错误码（如 `upstream_auth_rejected`），成功为空 | `first_use` / `cold_warm` / `recovery` / `discovery` / `revalidation` / `manual` |
| `channel.state` | 渠道状态迁移 | 目标状态 `unknown` / `healthy` / `degraded` / `failed` | `probe_failed` / `auth_rejected` / `rate_limited` / `server_error` / `timeout` / `recovered_probe` / `recovered_traffic` / `manual` | — |
| `gate.decision` | 每次请求选定候选后 | `chosen` / `degraded_fallback` / `no_candidate` | 选中原因或空 | — |
| `degrade.retry` | 能力参数被剥离重试 | `success` / `failed` | 触发的上游错误码 | — |
| `capability.block` | 能力软熔断 | `blocked` | 触发错误码 | — |
| `budget.reject` | 预算拒绝一次探测 | `rejected` | `daily` / `hourly` / `per_minute` | 被拒的 trigger |
| `budget.pause` / `budget.resume` | 预算耗尽/恢复 | `paused` / `resumed` | `daily_exhausted` / `manual_reset` / `day_rollover` | — |

`gate.decision` 的 `Fields` 必须带候选快照：

```json
{
  "routeId": 3,
  "routeVersion": 512,
  "strategy": "balanced",
  "chosen": {"channelId": 16, "tokenId": 8},
  "candidates": [
    {"channelId": 16, "tokenId": 8, "eligible": true,  "reason": "unknown_allowed", "state": "unknown"},
    {"channelId": 17, "tokenId": 10, "eligible": false, "reason": "cooldown_active", "state": "failed", "cooldownUntil": "2026-12-07T11:40:00+08:00"}
  ]
}
```

`reason` 的稳定枚举（前端直接映射中文）：

| reason | 含义 |
|---|---|
| `eligible` | 正常可选 |
| `unknown_allowed` | 无证据但放行（新语义） |
| `degraded` | 可用但降权 |
| `cooldown_active` | 冷却中 |
| `evidence_failed` | 能力证据为失败且未过期 |
| `no_model` | 上游目录没有该模型 |
| `key_not_allowed` | 该 Key 无此模型权限 |
| `budget_paused` | 预算耗尽，探测暂停（不影响准入） |
| `route_disabled` | 路由/通道被停用 |
| `all_cooling_fallback` | 全挂兜底放行 |

## 3. 存储

单表，避免为每种事件建表：

```sql
CREATE TABLE IF NOT EXISTS observability_events(
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  at          INTEGER NOT NULL,
  kind        TEXT    NOT NULL,
  token_id    INTEGER NOT NULL DEFAULT 0,
  protocol    TEXT    NOT NULL DEFAULT '',
  model       TEXT    NOT NULL DEFAULT '',
  request_id  TEXT    NOT NULL DEFAULT '',
  outcome     TEXT    NOT NULL DEFAULT '',
  reason      TEXT    NOT NULL DEFAULT '',
  trigger     TEXT    NOT NULL DEFAULT '',
  http_status INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  tokens_in   INTEGER NOT NULL DEFAULT 0,
  tokens_out  INTEGER NOT NULL DEFAULT 0,
  fields      TEXT    NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_obs_kind_at  ON observability_events(kind, at);
CREATE INDEX IF NOT EXISTS idx_obs_token_at ON observability_events(token_id, at);
CREATE INDEX IF NOT EXISTS idx_obs_request  ON observability_events(request_id);
```

- **保留期**：默认 7 天（`OBSERVABILITY_RETENTION_HOURS`），每小时清理一次；行数上限 50 万，超出按 `at` 升序删。
- **写入**：批量（每 200ms 或 100 条 flush），单事务；失败只计数不重试。
- **既有表**（`probe_events`、`model_pool_probes`）**保留不动**，继续作为池内部状态；新表只做"跨模块的观察流"。

## 4. 读接口契约

统一前缀 `/api/v1/admin/observability`，Bearer 管理员令牌，全部只读。

### 4.1 聚合指标

`GET /summary?window=1h|24h|7d`

```json
{
  "window": "24h",
  "probes": {"total": 12, "healthy": 10, "failed": 2, "byTrigger": {"cold_warm": 3, "recovery": 9}, "tokens": 1240, "avgDurationMs": 830, "droppedEvents": 0},
  "gate": {"requests": 4210, "noCandidate": 0, "degradedFallback": 3, "rejectedReasons": {"cooldown_active": 12}},
  "channels": {"total": 6, "healthy": 5, "degraded": 0, "failed": 1, "unknown": 0},
  "budget": {"used": 12, "limit": 48, "rejected": 0, "paused": false},
  "degrade": {"retries": 7, "success": 6, "blockedCapabilities": 1}
}
```

### 4.2 事件流（分页）

`GET /events?kind=&tokenId=&requestId=&outcome=&from=&to=&cursor=&limit=100`

```json
{"items":[{"id":981,"at":"2026-12-07T11:12:03+08:00","kind":"probe.result","tokenId":8,"protocol":"chat","model":"deepseek-v4-pro","outcome":"healthy","trigger":"cold_warm","httpStatus":200,"durationMs":812,"tokensIn":72,"tokensOut":3,"fields":{}}],"nextCursor":"980"}
```

### 4.3 渠道健康

`GET /channels?window=24h`

```json
{"items":[{
  "tokenId":8,"tokenName":"服务器密钥","protocol":"chat","state":"healthy",
  "cooldownUntil":"","reason":"","lastProbeAt":"2026-12-07T11:12:03+08:00",
  "lastSuccessAt":"2026-12-07T11:20:41+08:00","lastFailureAt":"",
  "probes":{"total":3,"failed":0},"requests":{"total":210,"failed":4,"successRate":0.981},
  "budget":{"used":3,"limit":48}
}]}
```

### 4.4 单渠道时间线

`GET /channels/{tokenId}/{protocol}/timeline?hours=24`

```json
{"transitions":[{"at":"2026-12-07T10:55:00+08:00","from":"healthy","to":"failed","reason":"auth_rejected","cooldownUntil":"2026-12-07T11:10:00+08:00"},
                {"at":"2026-12-07T11:12:03+08:00","from":"failed","to":"healthy","reason":"recovered_probe"}],
 "probes":[...], "degradations":[...]}
```

### 4.5 预算

`GET /budget?day=today`

```json
{"day":"2026-12-07","items":[{"tokenId":8,"used":12,"limit":48,"byTrigger":{"cold_warm":2,"recovery":10},"tokens":1240,"rejected":0}],
 "paused":false,"pausedAt":"","resetAt":"2026-12-08T00:00:00Z"}
```

### 4.6 单请求决策链

`GET /requests/{requestId}/trace`

```json
{"requestId":"req_x","routeId":3,"model":"deepseek-v4-pro","protocol":"chat","outcome":"chosen",
 "candidates":[...同上...],
 "attempts":[{"sequence":1,"channelId":16,"tokenId":8,"status":"succeeded","httpStatus":200,"durationMs":900,"upstreamId":"..."}],
 "degradations":[{"attempt":1,"capability":"web_search","dropped":["web_search_options"],"outcome":"success"}]}
```

## 5. 前端页面：一条运行日志（2026-12-11 重构）

`/runtime`（探测与观测）只有一条按时间倒序的日志，没有页签与卡片墙：

| 区域 | 内容 | 用到的接口 |
|---|---|---|
| 左边 | Key 列表：需要处理的排最上面，每行一个状态点 + 一句话状态；顶部「全部 Key」看整体 | `/probe-flow/overview` |
| 右上 | 当前状态卡：什么情况、为什么、影响什么、要不要人管，外加额度与每条线路 | `/probe-flow/overview`、`/observability/channels`、`/observability/budget` |
| 下方 | 完整日志：检查结果、系统每一轮的调度决定、线路状态变化、请求选线路、换线路重试、额度拦截 | `/probe-flow/timeline`、`/observability/events` |
| 点开一行 | 检查的起止时间、HTTP、协议、状态变化与原始数据；请求类记录展示每条线路为什么被排除、实际尝试与换线路重试 | `/probe-flow/events/{id}`、`/observability/requests/{id}/trace` |

日志级别对应普通日志的 ERROR / WARN / INFO / DEBUG：

| 级别 | 含义 | 例子 |
|---|---|---|
| 问题 | 需要人看 | 检查失败、线路故障、请求没有可用线路 |
| 注意 | 有异常但系统会自己处理 | 暂时失败、线路有失败但还能用、换线路重试失败、额度用尽暂停 |
| 信息 | 正常结果 | 检查通过、线路恢复、重试成功 |
| 调试 | 系统内部步骤 | 每一轮调度决定、被额度拦下的检查、正常请求选了哪条线路 |

约定：

- 默认显示全部级别（调试行压暗），可切到「只看异常」「只看问题」；「异常集中在哪」按类别汇总问题与注意。
- 右上角「调试细节」开关（默认关，偏好记在 `localStorage` 的 `modelharbor.runtime.details`）打开后，每行多出 HTTP、耗时、token、档位、请求号。
- 一次探测在两处各留一条记录（`model_pool_probe_events` 与 `observability_events`）：以探测事件表为准，观测里的 `probe.result` 只在找不到对应探测事件时保留。匹配口径：同一把 Key、同一个模型、同样的 HTTP 状态与耗时，且「开始时间 + 耗时」与观测时间相差不超过 1.5 秒。
- 两个来源各自排序（时间线按时间、事件流按插入顺序），合并后在前端按时间重排。
- 时间线一次最多 1000 条且不能往回翻；事件流按游标往回翻。「加载更早的记录」两边一起加。
- 额度重置按 Key 生效：`POST /observability/budget/reset?tokenId=`。
- 所有枚举中文化放在 `web/src/probeFlowText.ts`（契约文案）与 `web/src/runtime-plain.ts`（通俗说法），未知码必须回落到中文兜底；日志模型在 `web/src/runtime-log.ts`，三者都是纯函数，测试见 `web/tests/`。
- 时间一律本地时区展示，接口返回 RFC3339。

### 5.1 深链接

| 参数 | 作用 |
|---|---|
| `tokenId` | 选中哪把 Key；不写就是全部 Key |
| `model` | 只看某个模型的记录（精确匹配） |
| `status` / `failureClass` | 只看探测事件里某种结果 / 某类失败 |
| `requestId`（旧链接的 `trace` 等同） | 只看这一次请求，并自动展开它的选路过程 |
| `range` | `1h` / `6h`（默认）/ `24h` / `7d` |
| `help=1` | 打开「怎么读这页」 |

旧链接里的 `tab`、`accountId`、`siteId`、`from`、`to`、`window`、`kind`、`outcome`、`hours`、`channelView` 仍然能打开页面，但不再使用。

已知缺口：

- `gate.decision` 记的是「被选中的那把 Key」，没有选中时 `tokenId=0`：单把 Key 的日志里看不到「别的请求为什么没选它」，只能在全部 Key 的日志或请求的选路过程里看到。
- 全局额度重置写的事件 `tokenId=0`，按 Key 筛选时看不到。

## 6. 兼容性

- 现有 `/probe-flow/*` 接口**保持不变**（矩阵、时间线、概览继续可用）。
- 新接口只增不改；字段只增不删。
- 事件表与 `probe_events` 互不影响；`probe_events` 仍是池内部审计，`observability_events` 是跨模块观察流。

## 7. 验收标准（观测部分）

1. 任取一条 503 请求，能在 `/requests/{id}/trace` 里看到每个候选被排除的具体原因（不是"没有候选"四个字）。
2. 任取一次探针，能在 `/events?kind=probe.result` 里看到触发原因、耗时、token。
3. 渠道从健康到故障再到恢复，能在 `/channels/{token}/{protocol}/timeline` 里看到完整的两次迁移记录。
4. 预算用尽时，`/budget` 显示 `paused: true`，且业务请求仍返回 200（可用 `/summary` 的 `gate.noCandidate` 为 0 佐证）。
5. 发生一次能力降级重试时，`/events?kind=degrade.retry` 能看到丢弃的参数名与最终结果。
