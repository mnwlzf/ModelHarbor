# 探测流程可视化与可追溯 —— 接口契约（各组唯一依据）

本文件是并行开发契约。**A/B/C/D 四组都以本文件为准**，任何字段、枚举、路径的调整必须先改本文件。

---

## 1. 背景与目标

自动探测（`model_pool`）当前只能从 stdout 日志观察，无法回答「为什么这个模型没被验证 / 为什么显示不可用」。本次目标：

1. 修复调度：四档调度 + 失败三分类 + 账号隔离 + 到期必复审（不受发现配额限制）
2. 记录：把「执行了什么」和「为什么没执行」都落库
3. 展示：新增「探测流程」页面（总览 / 模型×账号矩阵 / 时间线），并列一级菜单 `/probe-flow`

---

## 2. 枚举契约（必须逐字一致）

### 2.1 tier（探测档位）

| 值 | 含义 |
|---|---|
| `bootstrap` | 首屏预热：新建站点/账号/Key，模型数从 0 跃升 |
| `revalidation` | 稳态复审：已有证据临近有效期 2/3 |
| `discovery` | 新模型发现：上游目录出现本地未验证的模型 |
| `recovery` | 冷却到期复测 |
| `manual` | 人工触发（重新探测 / 同步后立即探测） |

### 2.2 status（单次探测结果）

`passed` | `failed` | `retry` | `aborted`

### 2.3 failure_class（失败归属，决定影响范围）

| 值 | 触发条件 | 影响范围 |
|---|---|---|
| `account` | 401 / 402 余额 / 403 权限 / 429 限流 | **只影响该账号**：该账号退避；不写站点 gate；不占其他账号额度 |
| `model` | 404 模型不存在 / 400 模型不支持 / catalog 无此模型 | 按 (token, model) 退避，其他账号仍各自验证一次 |
| `transport` | 超时 / 连接重置 / DNS | 站点级短退避（指数），不影响其他站点 |
| `none` | 成功 | — |

### 2.4 decision / reason（调度决策）

`decision`：`reserved_catalog` | `reserved_probe` | `reserved_recovery` | `skipped`

`reason`（仅 `skipped` 时有意义，中文对照见 §6）：

| reason | 含义 |
|---|---|
| `not_due` | 未到复审时间 |
| `queue_empty` | 无待办 |
| `budget_discovery` | 新模型发现额度用尽 |
| `budget_rate` | 同站点速率上限（排队，不丢弃） |
| `gate_cooldown` | 站点冷却中 |
| `backoff` | 该账号/Key 退避中 |
| `first_pending` | 首检队列有未完成项（**只挡 discovery/bootstrap**） |
| `upstream_status` | 上游状态快照过期，需同步 |
| `billing` | 计费证据缺失或过期 |
| `account_unavailable` | 账号额度不足/限流（**只影响该账号**） |
| `disabled` | 站点/账号/Key 已停用或自动维护关闭 |

---

## 3. 表结构（B 组实现，A 组按此写入）

### 3.1 `model_pool_probe_events`

```sql
CREATE TABLE IF NOT EXISTS model_pool_probe_events(
  id INTEGER PRIMARY KEY,
  site_id INTEGER NOT NULL DEFAULT 0,
  account_id INTEGER NOT NULL DEFAULT 0,
  token_id INTEGER NOT NULL,
  model TEXT NOT NULL DEFAULT '',
  upstream_protocol TEXT NOT NULL DEFAULT '',
  client_protocol TEXT NOT NULL DEFAULT '',
  feature TEXT NOT NULL DEFAULT '',
  tier TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL DEFAULT 0,
  finished_at INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT '',
  http_status INTEGER NOT NULL DEFAULT 0,
  error_code TEXT NOT NULL DEFAULT '',
  failure_class TEXT NOT NULL DEFAULT '',
  duration_ms INTEGER NOT NULL DEFAULT 0,
  request_bytes INTEGER NOT NULL DEFAULT 0,
  response_bytes INTEGER NOT NULL DEFAULT 0,
  state_before TEXT NOT NULL DEFAULT '',
  state_after TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  visit_id INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_mppe_token_at ON model_pool_probe_events(token_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_mppe_model_at ON model_pool_probe_events(model, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_mppe_site_at ON model_pool_probe_events(site_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_mppe_class_at ON model_pool_probe_events(failure_class, started_at DESC);
```

`detail` 为 JSON（≤ 4KB）：请求摘要（`stream`/`tools`/`reasoning`/`max_tokens`）、响应摘要（token 用量）、上游报错原文前 512 字节。

### 3.2 `model_pool_probe_decisions`

```sql
CREATE TABLE IF NOT EXISTS model_pool_probe_decisions(
  id INTEGER PRIMARY KEY,
  site_id INTEGER NOT NULL DEFAULT 0,
  account_id INTEGER NOT NULL DEFAULT 0,
  token_id INTEGER NOT NULL,
  at INTEGER NOT NULL DEFAULT 0,
  decision TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  tier TEXT NOT NULL DEFAULT '',
  queue_len INTEGER NOT NULL DEFAULT 0,
  discovery_used INTEGER NOT NULL DEFAULT 0,
  revalidation_used INTEGER NOT NULL DEFAULT 0,
  next_action_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_mppd_token_at ON model_pool_probe_decisions(token_id, at DESC);
CREATE INDEX IF NOT EXISTS idx_mppd_at ON model_pool_probe_decisions(at DESC);
```

**写入去重**：同一 `token_id` 若上一条记录的 `decision+reason+tier` 与新记录完全相同，则只更新其 `at`/`queue_len`/`next_action_at`（不新增行）；不同则新增。每 Key 每 tick 最多 1 条。

### 3.3 `model_pool_probes` 扩展

```sql
ALTER TABLE model_pool_probes ADD COLUMN due_at INTEGER NOT NULL DEFAULT 0;    -- 计划复审时刻
ALTER TABLE model_pool_probes ADD COLUMN last_event_id INTEGER NOT NULL DEFAULT 0;
```

用 `requireColumns` 迁移，不用裸 ALTER。

### 3.4 保留策略（可配置 + 定时清理）

配置项（`internal/config`，环境变量）：

| 变量 | 默认 | 含义 |
|---|---|---|
| `MODELHARBOR_PROBE_EVENT_RETENTION_HOURS` | `168`（7 天） | `probe_events` 保留小时数 |
| `MODELHARBOR_PROBE_DECISION_RETENTION_HOURS` | `168`（7 天） | `probe_decisions` 保留小时数 |
| `MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES` | `60` | 清理任务间隔 |

清理入口：`Store.PruneProbeHistory(ctx, now, eventRetention, decisionRetention) (int64, int64, error)`，在 `Worker.Tick` 里按 `PruneInterval` 节流调用（不要每 tick 都删）。

---

## 4. A 组：调度核心（persistence/modelpool.go, recovery.go）

### 4.1 四档选择顺序（改写 `ReservePoolWork`）

```
P0 manual      manual_until > now
P1 recovery    冷却到期复测
P2 revalidation 到期/逾期复审（不受发现配额限制）
P3 discovery   未验证模型（受发现配额）
P4 bootstrap   首屏预热（受速率限制，不受发现配额）
```

### 4.2 三条硬规则

1. `firstPending != 0` **只挡 discovery/bootstrap**，不挡 recovery/revalidation
2. 同源速率上限（`reads >= rateLimit`）只挡「发起新探测」，**不挡 recovery/overdue/manual**
3. `failure_class = account` 时：只写该账号退避（`token_gateway_settings` 或新列），**不写 `model_pool_gates`**，且该次请求不计入同源共享额度扣减

### 4.3 排期

- `passed` → `valid_until = now + ProbeValidityHours`，`due_at = now + validity*2/3`，`next_at = due_at`
- 剩余有效期 < validity/6 且未复审 → 标记 `overdue`，优先级提到 P2 队首
- 复审失败按 `fail_count` 指数退避，但**退避结束后仍回到 P2**

### 4.4 新配置项（`domain.ModelPoolConfig`）

| 字段 | 默认 | 含义 |
|---|---|---|
| `ProbeRatePerMinute` | `0`（不限） | 同站点每分钟探测请求上限（多账号共享，按账号轮转）；只有显式写正数才生效 |
| `DiscoveryDailyLimit` | `0`（不限） | 每 Key 每日「新模型发现」上限（**不再是总上限**）；只有显式写正数才生效 |
| `RevalidateBeforeHours` | `0` | 0 表示用 `validity/3` 作为提前量 |

`ProbeDailyLimit` 保留字段但**默认 0（不限）**。整个探测预算线都已取消：每日、发现配额、每小时（`originHourlyProbeLimit=0`）与每分钟（`ProbeRatePerMinute` 默认 0）都不设上限，`pacing` 只在频率为正数时才写；迁移 `probe_limits_off_v1` 清零存量配置。仍生效的是失败退避与冷却，不是额度。

---

## 5. API 契约（C 组实现，D 组消费）

所有接口前缀 `/api/v1/admin/probe-flow`，需要管理员鉴权。

### 5.1 `GET /overview`

```json
{
  "generatedAt": "2026-12-06T02:40:00+08:00",
  "keys": [{
    "siteId": 3, "siteName": "自己",
    "accountId": 4, "accountName": "zf",
    "tokenId": 7, "tokenName": "zf",
    "tier": "revalidation",
    "queueLen": 3, "overdueCount": 1,
    "discoveryUsed": 4, "discoveryLimit": 12,
    "revalidationToday": 12,
    "ratePerMinute": 2, "rateUsedLastMinute": 1,
    "blockedBy": "", "blockedByText": "",
    "nextActionAt": "2026-12-06T02:41:00+08:00",
    "lastEventAt": "2026-12-06T02:39:12+08:00",
    "okLastHour": 8, "accountFailedLastHour": 1, "modelFailedLastHour": 0
  }]
}
```

### 5.2 `GET /matrix?siteId=3`

```json
{ "models": ["gpt-5.6","deepseek-v4-pro"],
  "accounts": [{"accountId":4,"name":"zf","tokenIds":[7]}],
  "cells": [{"model":"gpt-5.6","accountId":4,"tokenId":7,
             "state":"ready|probe_required|blocked",
             "failureClass":"", "lastError":"", "errorText":"",
             "verifiedAt":"...","dueAt":"..."}] }
```

### 5.3 `GET /timeline`

查询参数：`siteId, accountId, tokenId, model, status, failureClass, from, to, limit(默认200,最大1000)`（时间用 RFC3339）

```json
{ "items": [{"kind":"event|decision", "at":"...", "tokenId":7, "tokenName":"zf",
  "model":"gpt-5.6", "tier":"revalidation", "status":"passed", "httpStatus":200,
  "failureClass":"", "errorCode":"", "durationMs":820, "decision":"", "reason":"",
  "reasonText":"", "queueLen":0, "id":123}] }
```

events 与 decisions **合并按 `at` 倒序**返回，`kind` 区分。

### 5.4 `GET /events/{id}`

返回 5.3 的单条 event 全字段 + `detail`（原始 JSON 字符串）。

### 5.5 `GET /export?...` 同 timeline 参数，返回 `text/csv`（UTF-8 BOM，Excel 直接打开）。

---

## 6. 中文文案契约（D 组实现，前后端共用一份映射）

| key | 文案 |
|---|---|
| `passed` | 通过 |
| `failed` | 失败 |
| `retry` | 待重试 |
| `aborted` | 已中止 |
| `account` | 账号受限 |
| `model` | 模型不可用 |
| `transport` | 网络异常 |
| `bootstrap` | 首屏预热 |
| `revalidation` | 定期复审 |
| `discovery` | 新模型发现 |
| `recovery` | 冷却复测 |
| `manual` | 人工触发 |
| `not_due` | 未到复审时间 |
| `queue_empty` | 暂无待办 |
| `budget_discovery` | 今日新模型探测额度已用尽 |
| `budget_rate` | 同站点速率上限，已排队 |
| `gate_cooldown` | 站点冷却中 |
| `backoff` | 该账号退避中 |
| `first_pending` | 首检队列有未完成项 |
| `upstream_status` | 上游状态过期，请同步账号 |
| `billing` | 计费证据失效，请核验计费 |
| `account_unavailable` | 账号额度不足或被限流 |
| `disabled` | 站点/账号/Key 已停用 |

**禁止**：任何接口直接返回给界面的英文 key 不得裸露（必须有中文映射）。

---

## 7. 前端契约（D 组）

- 一级菜单新增：`{key:'/probe-flow', label:'探测流程'}`，位置在「模型池与路由」之后
- 页面 3 个 Tab：`总览` / `模型 × 账号矩阵` / `时间线`，Tab 状态在 query `?tab=`
- 筛选条件全部反映在 query（可深链接、可分享、刷新不丢）
- 反向入口：
  - `ModelPoolCard` 每个模型行 → 「探测记录」→ `/probe-flow?tab=timeline&tokenId=7&model=gpt-5.6`
  - `Routing` 候选为空的行 → 「查看探测」→ 同上
  - 模型池卡片不可用状态 → 「为什么不可用」→ 同上 + `&status=failed`
- 颜色：绿=通过、黄=账号受限、红=模型不可用、灰=待验证、蓝=人工/救急
- 顶部「状态机说明」抽屉：四档 + 三分类 + 优先级（用文字+箭头图，不引第三方图库）

---

## 8. 分组与写域（并行时不得越界）

| 组 | 内容 | 写域 |
|---|---|---|
| **A** | 四档调度、失败三分类、账号隔离、无配额复审、排期 2/3、新配置项 | `persistence/modelpool.go`、`persistence/recovery.go`、`domain/modelpool.go` |
| **B** | 两张新表 + `model_pool_probes` 扩展 + 写入接口 + 去重 + 定时清理 + 配置项 | `persistence/probe_events.go`(新)、`persistence/store.go`(仅迁移列表与 prune 调用)、`config/*.go` |
| **C** | 5 个查询接口 + CSV | `httpapi/probeflow.go`(新)、`httpapi/server.go`(仅路由注册) |
| **D** | 新页面 + 菜单 + 映射 + 反向入口 | `web/src/pages/ProbeFlow.tsx`(新)、`web/src/api.ts`、`web/src/App.tsx`、`web/src/pages/{ModelPool,ModelPoolCard,Routing}.tsx` |

依赖关系：**B 先落地表与写入函数签名**（可先给空实现），A 与 C 可并行，D 依赖 C 的响应结构（按 §5 契约先行开发，用 mock）。

---

## 9. 验收标准（每组）

- **A**：单测覆盖「16 模型 + 发现额度 12」两轮内全部复审完成；`firstPending` 存在时复审仍推进；账号级失败不写站点 gate；overdue 绕过配额。`go test ./internal/persistence ./internal/modelpool -count=1`
- **B**：迁移可重复执行；去重写入生效（连续同 reason 只增 1 行）；`PruneProbeHistory` 按保留期删除且可配置。`go test ./internal/persistence -count=1`
- **C**：5 个接口的契约字段齐全、参数校验、空数据返回空数组而非 null。`go test ./internal/httpapi -count=1`
- **D**：`npm --prefix web run typecheck`、`npm run build`、`node --test web/tests/*.mjs` 全绿；三 Tab 可深链接；中文映射无英文 key 裸露。
