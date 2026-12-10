# 上游请求与定时任务总账

> **更新（2026-12-10）**：本文的 A–H 分类仍然有效，但**逐项清单与改造决策已迁移到 [`docs/scheduled-tasks.md`](scheduled-tasks.md) §8**（U0–U10、重复读合并点、改造选项 A–F）。本文下列数值已过期，以新文档为准：
> - 管理同步默认间隔 60 分钟 → 实际 **30** 分钟；快照整体超时 60s → 上层 **90s**。
> - 到期复检「有效期 24h、提前 1/3」→ 现在**通过即永久**，只剩首次/恢复/冷启动探测。
> - 「首次队列不占每日配额」→ 首次**目录读**不占，首次**付费探测**共享每日安全阀。
> - 一次快照「约 5 个 GET」→ 5 类 + 分页（最多 100 页 / 10000 项）。
> - 站点门抖动「0–4s」→ 代码是 `visitID % 5` 秒的确定性抖动。

本文一次性列清项目中**所有会向外部站点发起 HTTP 请求**的逻辑（含后台定时任务）。目的：任何一次“会不会打爆上游 / 为什么打了这么多请求”的疑问，都能在这里定位到唯一来源。

- 覆盖范围：`internal/platform`、`internal/gateway`、`internal/modelpool`、`internal/billing`、`internal/managementauth`、`internal/httpapi` 中真正出网的路径。
- 不含：本地数据库读写、进程内缓存（`catalog.Holder`，TTL 30s，不出网）、观测落库。
- 每个定时器都写成 `tick 间隔 → 每个账号/Key 的实际间隔 → 站点级闸门`，三者缺一不可。

## 一、按用途分类（8 类出网逻辑）

### A. 业务转发（真实流量）

| 项 | 内容 |
|---|---|
| 触发 | 下游 `POST /v1/chat/completions`、`/v1/messages`、`/v1/responses`、`/v1beta/...` |
| 端点 | 站点 `base_url` + 协议路径（可被 `siteOptions.apiEndpoints` 轮转） |
| 次数 | 每次尝试 1 次；一次请求最多按重试策略打多个候选 |
| 预算/闸门 | 冷却（account/token/channel）、并发、RPM、预算、单请求上限、协议与能力证据、准入（来源/模型/倍率） |
| 失败处理 | 同请求换候选；5xx/超时才重试；流已输出不重试；写 `proxy_attempts` |
| 代码 | `internal/gateway/relay.go`、`handler.go`、`engine.go` |
| 说明 | 这是唯一**产生收入**的请求，也是“在用通道”的证据来源：成功且能抽到 basic/streaming/reasoning/tools 时会续期 `model_pool_probes.valid_until`（`protocol_runtime.go:101`） |

### B. 管理快照同步（账号余额 / Key 状态 / 分组 / 分组倍率）

| 项 | 内容 |
|---|---|
| 触发 | 自动：`RunManagementSync` 60s 扫描 + 每账号 `AutoSync` 开关 + `IntervalMinutes`（默认 **60**，5–1440）；手动：`POST /sites/{id}/sync`、`POST /sync` |
| 端点 | `/auth/me`、`/groups/available`、`/groups/rates`、使用统计、`/keys` —— 一次快照约 5 个 GET |
| 超时 | 整次快照 60s（`platform/management.go:40`） |
| 预算/闸门 | **无站点级预算**（见风险 R1）；同一账号有互斥锁 `lockSyncConfirm`；批量同步逐账号串行 |
| 失败处理 | 写 `last_error`；`managementauth` 失效则重新登录；不影响已有快照（按 TTL 判过期） |
| 代码 | `internal/httpapi/management.go`、`sitesync.go`、`internal/platform/management.go` |
| 产出 | 余额、Key 状态/额度/过期、分组状态与倍率 → 合并进 `token_gateway_settings`（已验证倍率不被覆盖，`manual` 优先） |

### C. 计费核验（单 Key 现场问上游）

| 项 | 内容 |
|---|---|
| 触发 | 手动 `POST /tokens/{id}/inspect-billing`；自动：每次快照同步后，对“证据缺失/过期”的 Key 逐个核验 |
| 端点 | Key 详情 + 分组信息（1–2 次 GET） |
| 预算/闸门 | 无独立预算，串行执行；已确认、`manual`、已停用的 Key 跳过 |
| 失败处理 | 计入 `billingFailed`，不阻断同步 |
| 代码 | `internal/httpapi/sitesync.go:207`、`internal/platform/billing.go` |

### D. 消费补账（usage 分页扫描）

| 项 | 内容 |
|---|---|
| 触发 | `internal/billing.Worker` 10s tick（有到期任务才发请求） |
| 端点 | Sub2API usage 分页（`FetchSub2APIUsage`），每页 1 次 GET |
| 超时 | 20s（`billing.New` 的 client） |
| 预算/闸门 | **全局同一时刻只允许 1 个读**；每页间隔 ≥60s + 0–20s 抖动；每账号 **12/小时**、每 origin **30/小时**；一轮扫完 5 分钟后才再扫 |
| 失败处理 | 5min 重试；401/402/429 → 15min 并暂停该 scope；`management_refreshed_deferred` → 1min |
| 代码 | `internal/billing/worker.go`、`internal/persistence/billing.go:215`（`ReserveBillingRead`） |

### E. 模型目录发现

| 项 | 内容 |
|---|---|
| 触发 | modelpool worker 15s tick，按 `RefreshMinutes`（默认 30，5–1440）到期的 Key 各做一次；新 Key 由 `EnableKeyProbing` 建池配置后自动入队；人工刷新按钮 `GET /tokens/{id}/models` |
| 端点 | `/v1/models`、`/v1/models?limit=1000`、`/v1beta/models?pageSize=1000`（按平台回退） |
| 超时 | 探测车道 45s；人工按钮用请求 ctx |
| 预算/闸门 | 计入**站点 30/小时**桶（与探测共用，风险 R2） |
| 产出 | `token_models`（新增 `available=1` + 每个协议插 `model_pool_probes(pending)`；消失的模型置不可用并清证据） |
| 代码 | `internal/modelpool/worker.go:208`、`internal/persistence/modelpool.go:1872` |

### F. 主动探测

| 子类 | 触发 | 说明 |
|---|---|---|
| 首次验证 | 模型 `tested_at=0` | 受 `DiscoveryDailyLimit`（默认 12/天）与总日上限约束 |
| 失败恢复 | 通道失败后 | 阶梯 10 → 20 → 40 → 60 分钟；**免分钟闸门**，只受日上限 |
| 到期复检 | 证据到期/临期 | 有效期 `ProbeValidityHours`（默认 24h），临期提前 1/3 复检 |
| 冷启动预热 | 证据 >24h **且** 24h 内无业务证据 | 忙的通道不探（真实流量即证明） |
| 手动 | `POST /probe-flow/...`（P0 手动） | 绕过闸门与预算 |

- 端点：站点推理接口（默认 random arithmetic challenge，一次证明对话+流式）；`coding` profile 走 9 维能力探测；continuation 走续接探测。
- 超时：单次访问 45s；并发上限 3。
- 预算：Key 日上限 `ProbeDailyLimit`（默认 48）；站点 **2/分钟**（可配，`ProbeRatePerMinute`）、**30/小时**；站点 `next_at = 60s/rate + 0–4s` 抖动；账号级拒绝（401/402/429）退避 ≥15min。
- 非文本：模型名关键词（`dall-e`/`sora`/`tts`/`embedding`…）与分组名/平台关键词命中即**不探测**（`internal/persistence/probe_filter.go`）。
- 代码：`internal/modelpool/{worker,challenge,coding,continuation}.go`、`internal/persistence/modelpool.go`。

### G. 上游 Key 写入（管理面）

| 项 | 内容 |
|---|---|
| 触发 | 新建 Key（可批量按分组创建）、改名称/额度/到期、删除 |
| 端点 | `POST/PUT/DELETE /keys/{id}`（写前先 `VerifySub2APIKeyIdentity` 校验身份） |
| 预算/闸门 | 无（人工操作）；单个账号互斥 |
| 失败处理 | 上游拒绝则不改本地；`ErrKeyGone` 单独处理 |
| 代码 | `internal/httpapi/tokenwrite.go`、`keygroups.go`、`internal/platform/keyadmin.go` |

### H. 会话与发现

| 项 | 内容 |
|---|---|
| 会话续期 | `managementauth.Manager` 1min tick，只在临期时登录/刷新 |
| 会话验证/连接 | `POST /accounts/session/verify`、`connect`、`refresh` |
| 站点探测 | `DetectSite`（连接站点时的平台/模型/端点探测） |
| 代码 | `internal/managementauth/manager.go:260`、`internal/httpapi/sessions.go`、`internal/platform/{session,detect}.go` |

## 二、后台定时任务

| 任务 | tick | 实际上游节拍 | 上游预算 | 代码 |
|---|---|---|---|---|
| 管理快照自动同步 | 60s | 每账号 ≥ `AutoSync ? IntervalMinutes(默认 60) : 不自动` | **无** | `httpapi/management.go:83` |
| 消费补账 | 10s | 全局串行；每页 ≥60s+抖动 | 账号 12/h、站点 30/h | `billing/worker.go:34` |
| 模型池维护 | 15s | 到期 Key 各一次目录读；探测按站点闸门 | 站点 2/min、30/h；Key 48/天 | `modelpool/worker.go:67` |
| 首次发现队列 | 1s | 每 Key 一次引导（catalog + 首批探测） | 与探测共用日上限 | `modelpool/first.go:17` |
| 管理会话续期 | 60s | 仅临期 | 无 | `managementauth/manager.go:260` |
| 观测落库 | 200ms | 不出网 | — | `observability/observability.go:158` |
| 观测维护/清理 | 1h | 不出网 | — | `httpapi/observability_sink.go:20` |
| 探测历史清理 | 60min（可配） | 不出网 | — | `persistence/probe_events.go` |

## 三、并发与互斥

- 业务转发：按 Key 的 RPM/并发 + 账号/Key 级并发上限。
- 探测：进程内信号量 3，且受站点 `model_pool_gates.next_at` 串行化。
- 计费：全局一把锁（同一时刻 1 个分页读）。
- 管理同步：同一账号一把锁（同步 + 计费确认整体互斥），批量逐账号串行。

## 四、预算与闸门汇总

| 记账表 | 管什么 | 谁受它约束 |
|---|---|---|
| `model_pool_visits` / `model_pool_origin_reads` | 站点 2/min、30/h、Key 日上限 | 目录发现 + 探测（共用） |
| `billing_reads` / `billing_gates` | 账号 12/h、站点 30/h、页间隔 | 消费补账（独立） |
| `model_pool_gates` | 站点访问间隔、恢复退避 | 探测（独立） |
| `account_management`（互斥锁，非计数） | 同步/确认互斥 | 管理快照、计费核验（**不计入任何预算**） |

## 五、风险清单（已确认）

- **R1 管理同步无站点预算**：账号多、`AutoSync` 开时，每账号每小时一次约 5 个 GET，且每账号每 Key 再 1–2 次核验；这部分完全在 30/h 桶之外。→ 建议加站点级合并预算（本轮不做）。
- **R2 目录刷新与探测共用 30/h**：Key 多时目录刷新吃满小时额度，探测排队。→ 建议拆桶（本轮不做）。
- **R3 失败模型无限重试**：`FailureModel`（404/400/422/403）仍按 10–60 分钟阶梯永久重试。→ 建议终态停止，等目录刷新（本轮不做）。
- **R4 非文本判定是黑名单**：新命名的图片/视频模型会被当文本探一次。→ 需要“未知模态”策略（本轮不做）。
- **R5 发现与复检共用日上限**：新 Key 接入时发现排队慢。→ 建议分账（本轮不做）。

## 六、本轮范围

本轮只改**规则层**（分发 Key 的来源/模型授权与准入判定），不动上面任何节拍与预算；调度侧改动按 R1–R5 单独排期。
