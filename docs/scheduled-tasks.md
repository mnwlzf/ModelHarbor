# 定时任务总览：频率 × 时间点 × 功能

更新：2026-12-10。本文把 ModelHarbor 目前所有「依赖时间推进」的机制集中到一处，按**频率/时间点**分组，每项写明**做什么、被什么门禁拦住、失败后多久再来、代码在哪、能不能关**；§8 再把「哪些数据必须从上游读」逐项列出，供改造决策。

结论先行：本项目没有统一调度器，时间语义散落在三层：

1. **进程内 ticker**（6 个循环 + 1 个批量刷盘），节拍硬编码在各包里；
2. **数据库到期时间列**（`next_at` / `next_refresh` / `lease_until` / `backoff_until` / `manual_until` / `expires_at`…），由 ticker 扫到期，真正决定"什么时候做"；
3. **请求路径上的即时判定**（冷却、RPM 窗口、能力软熔断），不产生任务但会让任务形同虚设。

整合时不要把这三层揉成一个 cron：第一层是"心跳"，第二层才是"计划"，第三层是"准入"。

---

## 1. 一张总表（进程内循环）

| # | 任务 | 触发 | 节拍/时间点 | 做什么 | 门禁与预算 | 失败后 | 代码 | 可关 |
|---|---|---|---|---|---|---|---|---|
| 1 | 观测事件刷盘 | ticker + 批量满 | 200ms 或满 100 条 | 把内存队列批量写入 `observability_events` | 队列 2048，满即丢弃（计数） | 只计失败数，**不重试** | `internal/observability/observability.go:57-59`、`:156-198` | 否（Sink 未注册时空转） |
| 2 | 首批发现队列 `TickFirst` | ticker | **1 秒** | 新导入 Key 的第一次目录读取 + 首次基础探测，独立车道 | 独立同源门 `model_pool_first_gates`（1s 间隔 / 5min 租约）、队列 24h 过期、每对（模型×协议）一次 | 探针行 `next_at=+30min`，队列不重排 | `internal/modelpool/first.go:16-29`、`:31-75` | `MODELHARBOR_DISABLE_WORKERS` |
| 3 | 账单对账 `Tick` | ticker | **10 秒** | 播种待对账 → 本地缓存匹配 → 逐页读上游账本 | 账号 12 次/时、同源 30 次/时、页间隔 60s+抖动 | 分级退避（见 §4） | `internal/billing/worker.go:35`、`:48-180` | `MODELHARBOR_DISABLE_WORKERS` |
| 4 | 模型池维护 `Tick` | ticker | **15 秒** | 清协议上下文 → 清探测历史（1h 节流）→ 池对账 → 逐 Key 探测（并发 3） | 四层优先级 + 每分钟/每小时/每日/发现配额 | 通道阶梯 10→20→40→60min | `internal/modelpool/worker.go:67-80`、`:81-114` | `MODELHARBOR_DISABLE_WORKERS` |
| 5 | 管理凭证续期 `RefreshDue` | ticker + 启动即跑一次 | **1 分钟** | access token 到期前 120s 续期，并核验上游身份 | 退避中跳过；`RefreshRecoveryRequired` 跳过 | 5min·2ⁿ，上限 6h | `internal/managementauth/manager.go:21`、`:258-270` | `MODELHARBOR_DISABLE_WORKERS` |
| 6 | 管理端同步扫描 | ticker | **1 分钟** | 找出到期（`last_attempt_at + intervalMinutes + 0–5 分钟抖动`）的账号并同步；自动同步始终开启 | 单账号互斥、整次 90s 超时、仅 sub2api | 失败写 `sync_failed`，按 interval 再来 | `internal/httpapi/management.go:83-123` | `MODELHARBOR_DISABLE_WORKERS` |
| 7 | 观测保留期清理 | ticker | **1 小时** | 删过期/超额事件行 | store 内 1h 节流、单批 2000 行 | 无 | `internal/httpapi/observability_sink.go:21`、`:74-87` | **不可关** |

`MODELHARBOR_DISABLE_WORKERS` 只跳过 2–6（`cmd/modelharbor/main.go:171-199`），第 1、7 项由 `Server.Handler()` 注册，验收/只读实例照样运行（`internal/httpapi/server.go:85`）——这是当前最容易踩的"以为关了其实没关"。

---

## 2. 按频率/时间点分组

### 2.1 亚秒级：200 ms

- **观测事件刷盘**。`Emit` 只入队不阻塞；200ms ticker 或凑满 100 条就落库，落库超时 5s，失败只累加 `failed`。这是"观测不能拖慢业务"的硬约束，不要给它加重试。
  位置：`internal/observability/observability.go:56-60`、`:156-213`。

### 2.2 每秒：1 s

- **首批发现车道**。扫 `model_pool_first_queue`（`status='pending'`、未过期、凭据未变），一次只跑一个执行体，避免把整站打满。队列 24 小时过期（`internal/persistence/modelpool_first.go:15-18`、`:21`），创建点在导入与站点配置变更时（`internal/persistence/import_defaults.go:91`、`internal/persistence/site_options.go:173`）。
  这条车道有自己的同源门 `model_pool_first_gates`：1 秒间隔、5 分钟租约、每分钟 rate 预算只统计本车道（`internal/persistence/modelpool_first.go:80-110`、`:272-276`）。**免费**的首次目录读取不计预算；**付费**的首次探测共享该 Key 的每日安全阀 `probeSafetyLimit`（默认 0 = 不限），但不消耗「发现配额」，且每个（模型 × 协议）只尝试一次（`:185-201`、`:234`）。计费确认临时过期时不烧掉这次机会，而是 15 分钟后再试（`:142-150`）。

### 2.3 10 秒：账单对账

每个 tick 固定三步，顺序不能换（`internal/billing/worker.go:52-64`）：

1. `SeedBillingPending`：把已完成但未入队的上游尝试批量（500 条）播种为待对账；顺带把 7 天前的 `pending` 判死（`internal/persistence/billing.go:49`、`:114`）。首次任务 `next_at = now + 90s`，给上游留出入账延迟；活动窗口 `active_until = now + 24h`（`:153`）。
2. `MatchCachedBilling`：只用本地缓存匹配，不碰网络（`internal/persistence/billing_incremental.go:252-273`），所以在上游暂停期间也能继续收敛。
3. `DueBillingTasks`：取 `next_at<=now` 且仍活跃的任务，一次最多 30 条，未打完的轮次优先（`internal/persistence/billing.go:190-196`）。

预算与节流都写在 `ReserveBillingRead`（`internal/persistence/billing.go:215-286`）：同一个 origin 的所有账号共享 30 次/时，单个账号 12 次/时，页间隔 `1 分钟 + 抖动`。抖动来自 worker：默认 `0–20s` 随机（`internal/billing/worker.go:86-91`）。

### 2.4 15 秒：模型池维护

`Tick` 的顺序是刻意排的（`internal/modelpool/worker.go:81-114`）：

1. `PruneProtocolContexts`：删掉过期的协议探针轮次、探针状态、被动工具调用，并把轮次表压到最多 1000 行（`internal/persistence/protocol_runtime.go:278-292`）。这些表的 TTL 是 30 分钟（`internal/persistence/protocol_probe.go:455`、`internal/persistence/protocol_runtime.go:175`）。
2. `MaybePruneProbeHistory`：探测事件/决策历史，按 `MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES`（默认 60 分钟）节流，保留 168 小时（`internal/persistence/probe_events.go:22-27`、`:310-325`）。
3. `ReconcileModelPools`：先删过期续接绑定与探针状态，再把「证据 + 启停开关」折叠成路由通道（`internal/persistence/modelpool_routes.go:22-28`、`:16`）。续接绑定的 TTL 为 1 小时，尚未就绪的工具往返为 5 分钟（`internal/persistence/continuation.go:163-167`）。
4. 逐 Key 取工作，并发上限 3（`internal/modelpool/worker.go:26`），每个探测 45 秒超时（`:206`）。

真正的"做不做"由 `ReservePoolWork`（`internal/persistence/modelpool.go:1177-1380`）决定，见 §3.1。

### 2.5 30 秒 / 5 分钟：缓存与批处理（不是任务，但决定"多久重算"）

- 路由快照 `catalog.Holder` 默认 TTL 30s，正常靠写操作 `Bump()` 失效，TTL 只是兜底（`internal/catalog/catalog.go:24-27`）。
- `/v1/models` 列表 memo 5 分钟或随目录版本失效（`internal/gateway/models_memo.go:26`）。
- 探测决策去重心跳 5 分钟：同一个 Key 状态没变就不重复落决策行（`internal/persistence/modelpool.go:1394-1443`）。

### 2.6 1 分钟：两条管理循环

- **凭证续期**：进程启动先跑一次 `RefreshDue`，之后每分钟一次；`due()` 的判据是 access token 在 `now + 120s` 内过期，或到期时间未知（`internal/managementauth/manager.go:52-54`、`:258-270`）。**注意**：提前量 120s 减去 60s 的 ticker，正常路径上最迟在到期前约 60 秒才开始续期；一旦这次续期失败，余量就没了，只能等退避阶梯。
- **管理端同步**：每分钟遍历站点/账号，只处理启用、有管理凭证的 sub2api 账号（自动同步没有开关）；是否到期看 `LastAttemptAt + intervalMinutes + 抖动`（`internal/httpapi/management.go:114-140`，抖动上限 5 分钟、按账号确定性计算）。默认间隔 15 分钟。同步本身串行到单账号（`syncing` 互斥，`:41-44`），整次 90s 超时（`:45`），失败只写一次 `sync_failed` 并且**同样刷新 `last_attempt_at`**（`internal/persistence/management.go` 的 `RecordManagementFailure`），所以"失败按所设间隔重试，不立即循环"是设计而非偶然。

### 2.7 1 小时：保留期清理两条

- 探测历史：默认 168 小时保留、默认 60 分钟节流（可配）。
- 观测事件：默认 168 小时保留、1 小时节流、单批 2000 行、硬上限 50 万行（`internal/persistence/observability_store.go:31-50`）。

两者的启动行为不同：模型池 tick 是"先做后睡"，进程一起来就会尝试清理（再由 60 分钟节流压住）；观测清理是 `for range ticker.C` 的"先睡后扫"，进程若每小时重启就永远轮不到清理（`internal/httpapi/observability_sink.go:74-87`）。

### 2.8 更长的节拍：全部由到期时间列决定

| 周期 | 含义 | 值 | 位置 |
|---|---|---|---|
| 目录刷新 | 重新读一次 Key 的模型列表（不重测模型） | `RefreshMinutes`，默认 30，可设 5–1440 | `internal/persistence/modelpool.go:830-835`、`ValidPoolConfig` |
| 冷通道预热 | 证据超过 24h 且期间无真实流量才补测 | `coldWarmAge = 24h` | `internal/persistence/modelpool.go:178`、`:1729` |
| 通道恢复阶梯 | 失败通道重测 | 10 → 20 → 40 → 60 分钟（+≤10% 抖动） | `:171-231` |
| 能力探测阶梯 | `coding` 档的逐特征重测 | 30min 起、每次翻倍，6 次后停 7 天 | `:153`、`:162-164`、`:604-615` |
| 账号退避 | 401/402/429/余额耗尽的账号级暂停 | ≥15 分钟 | `:159` |
| 目录失败暂停 | 该 Key 不再读目录也不再探测 | ≤1 小时（失败延迟硬顶） | `:2218-2236`、`:2260-2268` |
| 上游不支持复审 | 协议被判「不存在」后重试一次 | 30 天 | `internal/domain/modelpool.go:62-76` |
| 手动探测窗口 | 操作员重置后，该 Key 跳过所有预算与 pacing | 10 分钟 | `internal/persistence/modelpool.go:751-752` |
| 账单缓存 | 已读到的账本行本地保留 | 24 小时 | `internal/persistence/billing_incremental.go:17` |
| 账单页/轮 | 页间 / 整轮完成 / 找不到检查点 | 1 分钟 / 5 分钟 / 30 分钟 | `internal/persistence/billing_incremental.go:172`、`:185`、`:197` |
| 上游状态有效期 | 管理快照能支撑选路多久 | `max(15min, 2×interval)`，上限 24h（默认 15 分钟 → 1 小时） | `internal/persistence/import_defaults.go:20`、`:295-297`、`:338-356` |

---

## 3. 三层时间语义（整合时最需要分清的部分）

### 3.1 到期队列：探测器的四层优先级

DB 里每个（Key × 模型 × 协议）一行，`next_at` 是"下一次可以碰它"的时间。每 15 秒每个 Key 只允许取 1 件工作，按优先级（`internal/persistence/modelpool.go:1517-1617`）：

| 优先级 | 名称 | 触发条件 | 是否受 pacing/小时/日预算约束 |
|---|---|---|---|
| P0 | manual | `manual_until > now`（操作员刚点过重置） | 全部豁免 |
| P1 | recovery | 通道被熔断，冷却是"到期"而非"还在" | 豁免 pacing，受每日硬顶 |
| P2 | revalidation / cold warm | 规划复查时间已到；或证据 >24h 且无真实流量 | 受 pacing，不受发现配额 |
| P3 | discovery | `tested_at=0` 的从未验证模型 | 受 pacing + 发现配额（12/日） |

默认**不设任何上限**：`ProbeRatePerMinute`、每小时、每日、发现配额都是 0（不限），迁移 `probe_limits_off_v1` 会把存量配置一起清零；只有操作员后来显式写回正数，才重新按 `rate` 做每分钟判定与 `pacing = 60s / rate`（+≤5s 抖动，写 `model_pool_gates` 且用 `MAX()` 更新）。仍生效的只有失败退避——**手动/恢复探测也不许把这个站点门往后"拨近"**。

一个通过探测的通道**不再计划复查**（`valid_until` 直接写成 2100 年），健康由真实流量与失败后的恢复阶梯负责（`:2019-2028`）。这与旧文档"每 24 小时全市重测"相反，是当前最大的行为差异。

### 3.2 到期队列：账单任务

`billing_tasks` 每行是（账号 × 模型 × 业务日期，默认 `Asia/Shanghai`）。检查点是「时间 + 唯一 ID 同时相等」，所以一次任务可能是多页、跨小时预算、跨进程重启的。真正决定节奏的是三处 `next_at` 赋值（见 §2.8 表）与 `billing_gates`（`cooldown` / `paused` / `next_at`）。

失败分级（`internal/persistence/billing.go:288-325`、`internal/billing/worker.go:140-165`）：

| 失败 | 作用域 | 退避 |
|---|---|---|
| `management_credential_required` / `upstream_unauthorized` | 单账号，且 `paused=1` | 15 分钟，需要人手恢复 |
| `management_refreshed_deferred` | 单账号 | 1 分钟 |
| `upstream_unavailable` | 同源 | `5min × 2^min(failures,5)` → 5/10/20/40/80/160 分钟 |
| 其他 | 同源 | ≥1 分钟，按调用方给的延迟 |

### 3.3 请求路径的即时判定

这些不是任务，但会决定"任务做了也没用"：

- 通道/账号/Key 冷却表 `gateway_cooldowns`：429 → 账号 ≥30s（或 `Retry-After`）；402 → 账号 15 分钟（`billingCooldown`）；容量拒绝 → 通道 5s（`capacityCooldown`）；5xx/中断 → 通道 15s（`internal/gateway/handler.go:34-44`、`:977-1059`）。
- 能力软熔断：同一条链路连续 2 次可归因的请求体拒绝 → 该能力 1 小时不参与准入（`internal/gateway/degrade.go:30-40`、`:502-527`），路由判定由持久化证据支撑（`SoftCapabilityWindow = 1h`，可用 `capability.softTtl` 调整，`internal/persistence/gateway.go:1042`、`:788-820`）。
- 分发 Key 的 RPM：以插入请求行的事务做「最近 60 秒」计数（`internal/persistence/gateway.go:597-612`）。
- 每日额度/预算：探针预算按**业务时区 00:00** 翻页（默认 `Asia/Shanghai`），手动重置可以在当天把起点往后挪（`internal/persistence/modelpool.go`）。

### 3.4 两条真实时间线（把"时间点"落到秒）

**A. 新 Key 导入后的前 24 小时（首批车道）**

| 时刻 | 发生什么 | 依据 |
|---|---|---|
| T+0 | 同步提交快照，写 `model_pool_first_queue(status=pending, expires_at=T+24h)`，并建池 | `internal/persistence/import_defaults.go:91` |
| T+1s | `TickFirst` 取到工作，读一次目录（免费上游读，不计付费预算） | `internal/modelpool/first.go:16-29`、`internal/persistence/modelpool_first.go:152`、`internal/modelpool/worker.go:208-226` |
| T+≥1s | 逐个（模型 × 协议）做首次探测；同源门 1s 间隔、每分钟 rate 上限、并发 1；每对只试一次 | `internal/persistence/modelpool_first.go:80-110`、`:185-201` |
| 失败 | 探针行 `next_at=+30min`，队列不重排；账号级拒绝仍按 15 分钟账号退避 | `:234`、`:353-358` |
| 计费未就绪 | 队列 `next_at=+15min`，不消耗这唯一一次机会 | `:142-150` |
| T+24h | 仍未跑完 → `status='expired'`，交给常规维护 | `:15-18` |

**B. 一次真实请求的账单（T 为 attempt 结束）**

| 时刻 | 发生什么 | 依据 |
|---|---|---|
| T+0…10s | 下一个对账 tick 的 `SeedBillingPending` 把它入队，`next_at≈T+90s`、`active_until=T+24h` | `internal/persistence/billing.go:153` |
| T+90s | 第一页读取（先过账号 12/h、同源 30/h、1 分钟门与抖动） | `:215-286` |
| 命中检查点 | 本轮结束，5 分钟后开下一轮（新请求会在下一轮补上） | `internal/persistence/billing_incremental.go:185` |
| 未命中且已到末页 | 保留旧检查点，标 `checkpoint_missing`，30 分钟后再试 | `:190-197` |
| 上游不可达 | 5/10/20/40/80/160 分钟退避（按门上的失败次数） | `internal/persistence/billing.go:311-313` |
| 鉴权失败 | 15 分钟 + `paused=1`，等下一次续期/同步恢复 | `internal/billing/worker.go:80`、`:153-155` |
| T+7d | 仍未匹配 → `expired`（`reconciliation_window_expired`） | `internal/persistence/billing.go:49`、`:114` |

---

## 4. 退避阶梯总表（现在一共 8 套）

| 场景 | 阶梯 | 上限 | 位置 |
|---|---|---|---|
| 探测通道恢复 | 10m → 20m → 40m → 60m（+≤10% 抖动） | 60m | `internal/persistence/modelpool.go:171-231` |
| 能力探测（coding） | 30m 起、每次 ×2，6 次后停 7 天 | 7d | `:153`、`:162-164`、`:604-615` |
| 账号级拒绝 | 15m 起（`minAccountBackoff`），挑战失败取 10m | 受日预算 | `:159`、`:2218-2225` |
| Key 目录失败 | 调用方给的延迟，取最大值 | 1h 硬顶 | `:2218-2236` |
| 账单不可达 | 5m·2ⁿ（failures 0–5） | 160m | `internal/persistence/billing.go:311-313` |
| 账单鉴权失败 | 15m + `paused=1` | 需人工 | `internal/billing/worker.go:80`、`:153-155` |
| 管理凭证续期 | 5m·2ⁿ（n≤7） | 6h | `internal/managementauth/manager.go:171-192` |
| 管理端同步 | 无独立阶梯，按 `intervalMinutes` | 1440m（UI）/ 10080m（存储） | `internal/httpapi/management.go:115`、`internal/persistence/management.go:123` |

没有阶梯的两处：观测写入（只计数）、探测历史清理（下一小时再来）。

---

## 5. 时区与"日"的边界

全部"日"都由 `MODELHARBOR_BUSINESS_ZONE` 决定（默认 `Asia/Shanghai`），单一时区来源是 `internal/bizclock`，细节见 [business-timezone.md](business-timezone.md)。

- 探测预算、发现配额按**业务时区 00:00** 翻页，与网关日额度一致；页面渲染也用同一个时区，不再跟随浏览器（`internal/persistence/modelpool.go`、`internal/httpapi/probeflow.go`）。
- 账单任务按业务日期切分窗口（`internal/persistence/billing.go`），跨业务日界的一次请求会在两个日期各建一条任务——这是有意的，否则跨零点的请求会被记到错误的一天。
- 上游 usage 查询同时带 `start_date`/`end_date` 与 `timezone=<业务时区>`（`internal/platform/usage.go`）。
- 其余时间（`next_at`、冷却、TTL）全部是绝对 Unix 时间，与本地时区无关；存储也仍是 UTC 时刻。
- Key 的到期时间字符串（`expiresAt`）允许带时区；不带时区时按业务时区解释，提示语里的后缀跟着配置走（`internal/httpapi/timeparse.go`）。

---

## 6. 现状：为什么会觉得"各自为战"

下面 12 条是读代码时可以直接验证的摩擦点，也是整合时要逐条决定「保留/统一/删除」的清单。

1. **节拍硬编码在 6 个包**：200ms、1s、10s、15s、1min、1h 各自 `time.NewTicker`，没有一张表能一眼看全。
2. **`DISABLE_WORKERS` 覆盖不全**：只跳 2–6 项，观测刷盘/清理照跑（`cmd/modelharbor/main.go:171-199` vs `internal/httpapi/server.go:85`）。
3. **两套"同源预算"互不相识**：探测读 `model_pool_gates`（2/分、30/时），账单读 `billing_gates` + `billing_reads`（30/时），同一个 origin 合计最多 60 次/时，谁也不知道谁（`internal/persistence/modelpool.go:1242-1266` vs `internal/persistence/billing.go:241-267`）。
4. **"下一次"至少 8 种写法**：`model_pool_config.next_refresh`、`model_pool_probes.next_at`、`model_pool_gates.next_at`、`billing_tasks.next_at`、`billing_gates.next_at`/`cooldown`、`model_pool_first_queue.next_at`/`expires_at`、各表的 `expires_at`、以及藏在 `account_sessions.metadata` JSON 里的 `refreshRetryAt`（`internal/persistence/sessions.go:31`）。读一个 Key 的状态要在 5 张表之间拼。
5. **同一张表两种语义**：`model_pool_probes.next_at` 既表示"重试槽位"也表示"计划复查"，而 `due_at` 只是它的展示副本（`internal/persistence/modelpool.go:2037-2040`）。
6. **配置范围三处不一致**：同步间隔 UI 校验 5–1440（`internal/httpapi/management.go:135`），存储层 1–10080（`internal/persistence/management.go:123`），而账单窗口换算又假设 `interval×2 ≤ 24h`（`internal/persistence/import_defaults.go:338-356`）。
7. **文档与代码的每日配额不一致**：`docs/management-sync.md:52` 说"每日默认 12 次"，代码实际是安全阀 48 + 发现配额 12（`internal/domain/modelpool.go:48-51`）。
8. **前置量的边界很薄**：续期提前 120s、ticker 60s，正常路径还剩约 60s 余量；但一次续期失败就会吃掉全部余量，之后才进入 5 分钟起的退避（`internal/managementauth/manager.go:21`、`:52-57`、`:258-270`）。
9. **抖动算法三套**：站点门 `visitID%5` 秒、账单 `0–20s` 随机 + `1 分钟`固定间隔、探测恢复 ≤10% 确定性抖动。同样的"避免蜂拥"，三种实现。
10. **启动行为不对称**：续期与模型池 tick 先执行再睡，账单先睡 10 秒，观测清理"先睡后扫"。重启频繁时账单会明显滞后。
11. **前端轮询与后端节拍不对齐**：日志 10s、总览 30s、探测/观测/账单 15s，最坏情况看到的是 15–45 秒前的状态，而看板文案仍按"实时"解释。
12. **手动触发的时间窗口藏得深**：`manual_until = now + 10min` 是"操作员说话"的唯一凭据，但它只在 `model_pool_config` 一列里，接口文档没有把它当作可见状态暴露。

---

## 7. 整合建议（按可落地顺序）

目标形态不是"一个大 cron"，而是**一份声明式任务表 + 一个心跳 + 一套统一的到期/预算语义**。

先给每个现有循环一个处置结论，后面的阶段才不至于"整合成更大的混乱"：

| 循环 | 处置 | 理由 |
|---|---|---|
| 观测刷盘（200ms） | **不进调度器**，保留独立 goroutine | 延迟敏感且不碰 DB 预算；进调度器只会引入时钟误差 |
| 模型池维护 + 探测历史清理（15s / 1h 节流） | 保留为 `pool.maintain`，清理降级为子步骤 | 两者已在同一 tick 内，拆开反而要两份租约 |
| 观测清理（1h） | 挪进调度器，改"先做后睡"为"启动即尝试 + 26h 幂等" | 当前频繁重启的实例永远不清理 |
| 首批发现（1s） | 保留独立车道与并发 1，但**并入同源预算** | 现在两套 origin 门互不可见（§6.3） |
| 账单对账（10s） | 保留节拍，读之前也看 `model_pool_gates` | 同源 30/时 应是真门，不是两份各自 30 |
| 凭证续期（1min） | 保留节拍，提前量 120s → **≥180s** | 消除 §6.8 的薄边距（ticker 60s + 一次失败就会吃掉余量） |
| 管理同步（1min） | 保留节拍，间隔范围收敛到一处并写进接口文档 | §6.6 的三处不一致 |

### 阶段 1：把节拍集中（不改语义，1 天量级）

- 新增 `internal/scheduler`：只做
  ```go
  type Task struct {
      Name    string        // billing.reconcile / pool.maintain / probe.first ...
      Every   time.Duration // 心跳；0 表示只按到期队列
      Jitter  time.Duration
      Once    bool          // 启动即跑（续期、池维护是 true，账单是 false）
      Run     func(ctx context.Context, now time.Time) error
  }
  ```
- 6 个循环搬进同一张表，日志统一成 `scheduler.tick` / `scheduler.skip`（带 `name`、`duration_ms`、`next_at`）。
- 验收：`go test ./...` 不动，`log` 里能按名字筛出一个循环的全部行为。

### 阶段 2：统一到期与优先级的命名（不改行为）

- 全库保留一个对外视图 `due_at`，内部把 `next_refresh` / 各类 `next_at` / `due_at` 收敛成四个概念：`due_at`（何时可以开始）、`lease_until`（谁在做，5 分钟）、`backoff_until`（失败暂停）、`expires_at`（证据失效）。
- 每个到期队列加 `scanned_at`，让"扫过但没轮到"可以被页面解释，而不是显示成"空闲"。
- 验收：`/api/v1/admin/probe-flow/*` 与账单页的字段含义不变，但内部不再有 8 种名字。

### 阶段 3：统一预算层（这一步收益最大，风险也最大）

- 抽 `Budget` 接口：`Allow(scope origin|account|token, kind probe|billing, now)`。
- 探测与账单共用一张 `origin_reads`（或至少让账单读之前也检查 `model_pool_gates`），把"同源 30/时"变成真正的一个数，而不是两个各自 30。
- 发现配额与账单页预算保留各自额度（每日探测额度已取消），但走同一套业务日翻页与抖动函数。
- 验收：新增用例锁住"探测 + 账单合计不超过 30/时/源"，并保留现有 `p5_*`、`billing_*` 回归。

### 阶段 4：可观测与开关（让"混乱"变成可查）

- `GET /api/v1/admin/scheduler`：每任务 `last_run`、`duration_ms`、`next_run`、`skipped_reason`、`budget_used`。
- `MODELHARBOR_DISABLE_WORKERS` 改成 `MODELHARBOR_DISABLED_TASKS=credential_refresh,pool_probe,...`，缺省仍等价于今天的"全关"，但观测清理也能被关。
- 前端把 `REFRESH_MS` 统一到一个常量文件，并在界面上写明"数据每 N 秒刷新"，替代"实时"话术。

### 阶段 5：把"窗口"从任务里剥离

冷却、RPM 窗口、能力熔断、上游状态 TTL 属于准入，不属于调度。建议放 `internal/policy`，输入只有 `(now, evidence, cooldown, window)`，这样调度器只回答"什么时候做"，准入只回答"能不能做"——现在两者混在 `ReservePoolWork` 与 `SyncManagement` 里，是难读的主要来源。

### 不建议

- 用操作系统 cron/quartz 替换进程内循环：这些任务共享 DB 单写连接、租约和预算，分布式调度会引入新的竞态，且验收副本（`MODELHARBOR_DISABLE_WORKERS`）语义会失效。
- 把探测改成"固定每 N 分钟全量"：正是被 §3.1 淘汰的旧模型，会重新制造探测花费爆炸。

---

## 8. 上游数据获取事项（改造决策清单）

§1–§7 回答"什么时候做"，本节回答"**做的时候向上游要什么**"。所有出网点都在 `internal/platform`，分四条鉴权通道：

| 通道 | 凭什么鉴权 | 用途 | 端点前缀 |
|---|---|---|---|
| 管理面 | 管理 Access Token（`Bearer`） | 快照同步、账单核验、Key 写、会话 | `/api/v1/...` |
| Key 面 | 上游 Key 密钥（`Bearer` / `x-api-key` / `x-goog-api-key`） | 模型目录、按 Key 计费口径 | `/v1/models`、`/v1beta/models`、`/v1/sub2api/billing` |
| 账本面 | 管理 Access Token | 逐条消费记录 | `/api/v1/usage` |
| 推理面 | 上游 Key 密钥 | 业务转发、主动探测 | 协议推理路径 |

所有客户端都**不跟随重定向**、限制响应体大小、只在 `SiteClient`/`ManagementClient` 里注入代理与自定义头（`internal/platform/site_options.go:143-180`、`:328-330`）。

### 8.1 总表

| 编号 | 事项 | 要什么数据 | 端点（鉴权） | 触发/频率 | 单次请求数 | 结果落库 | 能否省掉 |
|---|---|---|---|---|---|---|---|
| U0 | 业务转发 | 模型回答 | 协议推理路径（Key） | 每个下游请求 | 1 次/尝试，≤`MaxAttempts`（continuation 固定 1） | `proxy_requests`/`proxy_attempts` | 这是产品本身 |
| U1 | 模型目录 | 该 Key 可用模型名 | `/v1/models` → `/v1/models?limit=1000` → `/v1beta/models?pageSize=1000`（Key） | 目录到期（`RefreshMinutes`=30）、首批车道、手动按钮 | 1，最多 3（回退） | `token_models` + `model_pool_probes` | 否（模型集合唯一来源） |
| U2 | 主动探测 | 该（Key×模型×协议）能不能真跑 | 协议推理路径（Key） | P1 恢复 / P2 冷启动 / P3 首次发现 / P0 手动 | 1（`coding` 档每维度 1 次；continuation 2 次） | `model_pool_probes`、`protocol_evidence`、`probe_events` | 部分可（已被真实流量替代大半） |
| U3 | 管理快照 | 身份、余额、分组与倍率、Key 列表、今日统计 | `/auth/me`、`/groups/available`、`/groups/rates`、`/usage/dashboard/stats?timezone=Asia/Shanghai`、`/keys`（管理） | 1 分钟扫描 × 账号 `intervalMinutes`（默认 15，另加 0–5 分钟抖动）；手动同步 | 5 + 分页（每页 100，最多 100 页 / 10000 项） | `account_management.snapshot` → `token_gateway_settings`、`token_models` | 余额/Key 状态/分组倍率不可省；今日统计可省 |
| U4 | 账单核验 | 这把 Key 的计费模式与**实际倍率** | `/api/v1/keys/{id}` + `/v1/sub2api/billing`（管理 + Key） | 手动同步并确认计费、`POST /tokens/{id}/inspect-billing` | 2（第二次失败不致命） | `token_gateway_settings` | 第一次 GET 与 U3 的 `/keys` 重叠，可减 1；实际倍率不可省 |
| U5 | 消费账本 | 逐条账单（金额、Token、倍率） | `/api/v1/usage?model&start_date&end_date&page`（管理） | 账单任务到期（10s tick × 预算） | 1/页 | `billing_ledger` → `billing_pending`/`billing_matches` | 否（费用唯一权威） |
| U6 | 会话续期 | 新 Access Token + 身份确认 | `/auth/refresh` + `/auth/me`（管理） | 1 分钟 tick，到期前 120s | 2 | `account_sessions` | 否 |
| U7 | 会话验证/绑定 | 该凭证属于哪个上游用户 | `/auth/me`（管理） | 连接账号、改管理凭证、绑定刷新令牌 | 1 | `account_sessions`、`upstream_user_id` | 可与 U6 的验证结果合并 |
| U8 | 上游 Key 写 | 创建/改名/改额度/删除 Key | `POST /api/v1/keys`、`GET/PATCH/DELETE /api/v1/keys/{id}`（管理） | 操作员新建（单个或按分组批量）、改、删 | 写 1 + 写前身份校验 1 | 本地 `account_tokens`（密文） | 功能不可省；身份校验可复用缓存 |
| U9 | 站点探测 | 这个地址是什么平台 | `/api/v1/settings/public`、`/api/status`（无鉴权） | 添加站点时 `POST /sites/detect` | 2 | 不回填，只给操作员看 | 可省（首次同步也能判平台） |
| U10 | 通知推送 | 探测结果通知 | NapCat HTTP（**不是上游站点**） | 事件驱动 | 1 | — | 与上游无关，列此仅为边界清晰 |

### 8.2 逐项说明（含失败语义与可省性判断）

**U0 业务转发**：唯一产生收入、也是"通道健康"的最强证据；成功且能抽出 basic/streaming/… 时会续期池内证据（`internal/persistence/protocol_runtime.go:88-102`）。换候选重试的条件是：401/403/429/402，以及带容量措辞的 502/503；400/404/422 与普通 5xx 不重试，流一旦开始输出也不再重试（`internal/gateway/relay.go:200-235`、`internal/gateway/handler.go:477-479`、`:1071-1078`）。**不建议改动**。

**U1 模型目录**：`ModelsForSite` 20s 总超时、4 MiB 上限；`/v1/models` 返回空或 400/401/403/404/405 时才回退到 Anthropic/Gemini 形状（`internal/platform/models.go:54-118`）。目录读取计费为零但**计入站点 30/小时桶**（与 U2 共用，`internal/persistence/modelpool.go:1252`、`:1266`）。触发器三处：维护 tick、首批车道、`POST /tokens/{id}/models`（`internal/httpapi/server.go:129`）。

**U2 主动探测**：每次访问 45s 超时、并发 3；默认路径是**一道随机算术题**（一次证明对话 + 流式），`coding` 档才逐维探测（`internal/modelpool/worker.go:206-255`）。这是**唯一付费的只读操作**：默认**不受任何额度限制**（频率/每小时/每日/发现配额均为 0 = 不限），节奏由调度轮次与失败退避决定（`internal/persistence/modelpool.go:1247-1300`、`:1650-1670`）。可省空间：首次发现与恢复探测无法省；冷启动预热可继续降低（现在 24h 无流量才补一次）。

**每次探测的消耗会被记账**：事件行直接保存输入/输出/缓存 token 与上游返回的 client request id；探测完成后为「账号 × 小写模型 × 业务日」补一条账单任务（不改动已有任务的页码），对账命中后把**账本实报金额与倍率**写回事件（cost_source=actual）。未命中时保持空金额，页面显示「金额待对账」，不会显示 0。实现见 internal/persistence/probe_billing.go，页面在「运行 → 一次检查的细节」与 CSV 导出里可见。

**U3 管理快照**：一次成功同步 = 5 类 GET，其中 `/keys`、`/groups/available` 是分页（每页 100、最多 100 页、总计 ≤10000；`internal/platform/management.go:203-248`）。平台层整体 60s 超时（`:40`）、单请求 15s（`internal/platform/site_options.go:329`）、响应 4 MiB 上限（`internal/platform/management.go:20`）。**没有任何站点级预算**——这是当前最明显的缺口：账号多时每账号每小时 5+ 个 GET，完全在 30/h 桶之外（`internal/httpapi/management.go:83-123`）。可省空间：`/usage/dashboard/stats` 的"今日/累计"与 U5 的逐条账本口径不同，若页面允许用账本聚合，可省掉这一次（以及 timezone 参数带来的困惑，`internal/platform/management.go:100-105`）。

**U4 账单核验**：先 `GET /api/v1/keys/{id}` 取分组与倍率，并用常量时间比较确认返回的 `key` 就是本地密文（`internal/platform/billing.go:67-90`）；再 `GET /v1/sub2api/billing` 取 **effective_rate_multiplier**（`schema_version=1`、`billing_scope=token` 才采信，`:108-122`）。第二次失败不致命，只保留分组倍率。触发点：手动同步时的逐 Key 确认（`internal/httpapi/sitesync.go` `confirmAccountBilling`）与 `POST /tokens/{id}/inspect-billing`（`internal/httpapi/server.go:164`）。**浪费点**：U3 的 `/keys` 已经给了 `group_id`、`quota`、`status`，理论上第一次 GET 只在"需要确认 Key 密钥归属"时才必要。

**U5 消费账本**：`/api/v1/usage` 固定带 `model`、`start_date=end_date=<业务日>`、`timezone=<业务时区>`、`sort_by=created_at&sort_order=desc`；8 MiB 上限；401→暂停 15 分钟、403→暂停 1 小时、429→15 分钟或 `Retry-After`（≤1 天）、非 JSON→判定为上游防御并暂停 1 小时（`internal/platform/usage.go`）。**这是唯一需要"时间 + 唯一 ID 双字段"检查点的读取**，也是唯一有完整双层预算（账号 12/h、同源 30/h）的读取（`internal/persistence/billing.go`）。不可省。

**U6 会话续期**：`/auth/refresh` 成功后必须再 `GET /auth/me` 核对上游用户 ID 未变，否则一律 `reauth_required`（`internal/managementauth/manager.go:194-208`）。`sessionRequest` 15s 超时；5xx 与网络错误视为"结果未知"，绝不重放（`internal/platform/session.go:37-70`）。**这 2 次是保障其他所有管理读的前提**。

**U7 会话验证/绑定**：`POST /sites/{id}/accounts/connect|verify`、`PUT /accounts/{id}/credential`、`PUT /accounts/{id}/session` 都走 `/auth/me`（`internal/httpapi/sessions.go:48`、`:82`；`internal/httpapi/identity.go:81-85`；`internal/httpapi/server.go:394`）。**与 U6 的第二次 GET 完全相同**，可共用一次结果。

**U8 上游 Key 写**：写前必须 `GET /api/v1/keys/{id}` 校验密钥归属（`internal/platform/keyadmin.go:32-90`），然后 `POST /api/v1/keys` 或 `PATCH/DELETE /api/v1/keys/{id}`（`:93-160`）。批量建 Key 按分组循环，每个分组 1 次写，失败的分组不重试（避免重复创建，`internal/httpapi/keygroups.go:214-232`）。**与 U4 的第一次 GET 是同一个端点**。

**U9 站点探测**：6s 超时、512 KiB 上限，命中 `settings/public` 或 `/api/status` 的标记即判平台（`internal/platform/detect.go:31-110`）。**纯辅助**：同步一旦成功，平台已经确定。

### 8.3 重复与可合并点（按"省多少次请求"排序）

| # | 重复 | 现状 | 合并后 | 省 |
|---|---|---|---|---|
| D1 | `/auth/me` 被 U3、U6、U7 各调一次 | 每次续期 1 次 + 每次绑定 1 次 + 同步内 1 次 | 会话生命周期维护一份"已验证身份 + 校验时间"，30s 内复用 | 每账号每次续期 1 次；每次改凭证 1 → 0 |
| D2 | `/api/v1/keys/{id}` 被 U4、U8 各调一次 | 核验与写前校验各读一次 | 60s 缓存（键 = 上游 Key ID + 管理代次） | 每 Key 每次核验 1 次 |
| D3 | U3 的 `/keys` 已含 `group_id`/`quota`/`status` | U4 又读一次 Key 详情 | U4 只读 key-scoped 的 `/v1/sub2api/billing` | 每 Key 每次核验 1 次 |
| D4 | U3 的 `/usage/dashboard/stats` 与 U5 账本 | 两套"今日消费"口径 | 页面若接受账本聚合，删掉这次 GET | 每次同步 1 次 |
| D5 | U9 与 U3 | 探测平台 + 同步成功都能判平台 | 添加站点时不做 U9，首次同步后回填 | 每次建站 2 次 |

### 8.4 三个隐形成本

1. **管理通路没有预算**：U3（5+/账号/周期）+ U4（2/Key）+ U8 全部不计入任何 origin 桶；只有 U5 有 12/h、30/h（`internal/persistence/billing.go:248`），U1/U2 有 2/min、30/h（`internal/persistence/modelpool.go:1266`）。同一个站点可以同时跑这三套互不可见的配额。
2. **401 会放大请求**：走 `Auth.Do` 的管理读（U3、U4、U7、U8）拿到 401 会先续期（U6，2 次）再重放原请求（1 次），一次凭证过期实际结算 3 次；U5 走 `DoOnce`，续期后当前页报 `management_refreshed_deferred` 延迟 1 分钟，不重放（`internal/billing/worker.go:150-152`）。
3. **探测是唯一花钱的读**：U1 免费、U5 免费、U3/U4/U6 免费（管理面），只有 U2 会真实计费；所以"降低上游请求数"和"降低上游花费"是两个不同的目标，别混在一个指标里。

**不要算进来的本地操作**（很容易被误当成"上游读"）：

- 下游客户端调 `/v1/models`：读本地 `catalog.Holder` 快照 + 5 分钟 memo，不出网（`internal/gateway/handler.go:1517-1543`、`internal/gateway/models_memo.go:26`）。
- `GET /routes/{id}/health`：只读本地冷却与证据。
- 启动时的 `ValidateCredentials`：只做本地密文解密校验，不出网（`internal/persistence/store.go:947-975`）。
- 探测历史/观测事件清理：纯本地删行。

### 8.5 改造选项（供决策，本文不实施）

| 选项 | 做法 | 改动面 | 收益 | 风险 |
|---|---|---|---|---|
| **A 保持现状** | 只补文档与预算可视化 | 无 | 无 | §8.4 的三处缺口继续存在 |
| **B 合并同类读** | 落地 D1–D3 | 会话层 + 账单核验层，不动调度 | 每账号每周期少 1–2 次、每 Key 每次核验少 1 次 | 缓存要与"管理代次"绑定，否则会读到旧身份的 Key |
| **C 管理面纳入预算** | 把 `model_pool_origin_reads` 升格为统一账本，U3/U4/U8 也记账 | 预算层重构（即 §7 阶段 3） | 一个站点一个真上限，最多 30/h | 账号多时同步会排队，需要显式优先级 |
| **D 减少付费探测** | 冷启动预热从 24h 放宽到 72h；`coding` 档默认关闭（已是） | 只改常量与默认配置 | 直接降花费 | 静默失败（Key 被吊销）发现更晚 |
| **E 删除冗余读** | 删 U9；U3 去掉 stats；U4 合并进 U3 | 小 | 每次建站 2 次、每次同步 1 次、每次核验 1 次 | 页面少两个字段，需要 UI 一起改 |
| **F 按需同步** | 同步只在"余额低于阈值 / Key 状态可疑 / 证据将过期"时触发（需要先给同步加条件，当前是固定间隔） | 调度 + 快照 TTL | 同步次数可降一个数量级 | 余额变化的发现变慢；`upstream_status` 会先过期 |

如果只能选一个，建议 **B + C**：先把重复读去掉（无行为风险），再把管理面纳入统一预算（一次把 §6.3 的双桶问题一起解决）。

### 8.6 与 `docs/upstream-request-inventory.md` 的差异

那份文档的**分类**仍然有效（A–H 八类），但下列数值已被本文与代码取代，阅读时以本文为准：

| 旧文档 | 代码实际 | 依据 |
|---|---|---|
| 同步间隔默认 **60** 分钟 | **30** 分钟 | `internal/persistence/management.go:97`（`ManagementState` 默认 `IntervalMinutes: 30`）、`:65`（存储默认 JSON 也是 30） |
| 快照整体超时 60s | 平台层 60s，**上层 90s**（`SyncManagement` 的 ctx） | `internal/platform/management.go:40`、`internal/httpapi/management.go:45` |
| 到期复检：有效期 24h、临期提前 1/3 | **通过即永久**；只剩首次、恢复、冷启动 | `internal/domain/modelpool.go:67`、`internal/persistence/modelpool.go:2019-2028` |
| "首次队列不占每日配额" | 首次**目录读**不占；首次**付费探测**共享每日安全阀（默认不限） | `internal/persistence/modelpool_first.go:185-196` |
| 一次快照约 5 个 GET | 5 类 + 分页（`/keys`、`/groups/available` 每页 100，最多 100 页） | `internal/platform/management.go:60`、`:108`、`:203-248` |
| 站点门抖动 0–4s | `visitID % 5` 秒（确定性，非随机） | `internal/persistence/modelpool.go:1359` |

---

## 9. 附录

### 9.1 关键常量速查

| 常量 | 值 | 位置 |
|---|---|---|
| 观测刷盘 | 200ms / 100 条 / 队列 2048 | `internal/observability/observability.go:56-60` |
| 首批发现节拍 | 1s | `internal/modelpool/first.go:17` |
| 账单节拍 | 10s | `internal/billing/worker.go:35` |
| 账单首读延迟 | 90s | `internal/persistence/billing.go:153` |
| 账单页间隔 | 1min + 0–20s | `internal/persistence/billing.go:276-280` |
| 账单轮间隔 | 5min | `internal/persistence/billing_incremental.go:185` |
| 账单检查点缺失 | 30min | `:197` |
| 账单预算 | 12/h·账号、30/h·源 | `internal/persistence/billing.go:248` |
| 账单缓存 | 24h | `internal/persistence/billing_incremental.go:17` |
| 模型池节拍 | 15s | `internal/modelpool/worker.go:68` |
| 池探测并发 | 3 | `internal/modelpool/worker.go:26` |
| 探测超时 | 45s | `internal/modelpool/worker.go:206` |
| 工作租约 | 5min | `internal/persistence/modelpool.go:1353` |
| 每分钟探测 | 2（默认） | `internal/domain/modelpool.go:48` |
| 每小时探测 | 30 | `internal/persistence/modelpool.go:336` |
| 每日 / 每小时 / 每分钟 / 发现配额 | 全部 0（不限）；迁移 `probe_limits_off_v1` 清零存量 | `internal/persistence/modelpool.go:296-310`、`probe_limit.go` |
| 发现配额 | 12/日 | `internal/domain/modelpool.go:49` |
| 通道恢复 | 10/20/40/60min | `internal/persistence/modelpool.go:172-183` |
| 账号退避 | 15min | `:159` |
| 冷通道 | 24h | `:178` |
| 通过 = 永久 | 2100-01-01 | `internal/domain/modelpool.go:67` |
| 不支持复审 | 30d | `:72` |
| 目录刷新 | 30min（5–1440） | `internal/persistence/modelpool.go:830-835` |
| 手动探测窗口 | 10min | `:752` |
| 续期提前量 | 120s | `internal/managementauth/manager.go:21` |
| 续期节拍 | 1min | `:260` |
| 续期退避 | 5m·2ⁿ ≤ 6h | `:181-184` |
| 同步节拍 | 1min | `internal/httpapi/management.go:84` |
| 同步超时 | 90s | `:45` |
| 观测保留 | 168h / 50 万行 | `internal/persistence/observability_store.go:32-33` |
| 路由快照 TTL | 30s | `internal/catalog/catalog.go:27` |
| 列表 memo | 5min | `internal/gateway/models_memo.go:26` |
| 手动计费窗口 | 30d | `internal/persistence/import_defaults.go:20` |
| 自动计费窗口 | max(1h, 2×interval) ≤24h | `:338-347` |

### 9.2 相关文档

- 探测契约与调度语义：`docs/probe-flow-contract.md`、`docs/probe-flow.md`、`docs/probe-redesign.md`、`docs/automatic-model-pools.md`
- 账单采集：`docs/billing-window-scan.md`、`docs/billing-protocol-update.md`
- 管理同步：`docs/management-sync.md`、`docs/sub2api-account-connection.md`
- 观测契约：`docs/probe-observability.md`
- 上游请求总账（A–H 分类，数值以本文 §8 为准）：`docs/upstream-request-inventory.md`

### 9.3 待确认项

以下三处本文仍按代码为准，但与文档/直觉存在偏差，整合时应先定口径：

1. `docs/management-sync.md:52` 的"每日 12 次"与代码 48（安全阀）+12（发现）的关系。
2. 同步间隔允许范围到底是 5–1440 还是 1–10080（两处校验不一致，见 §6.6）。
3. 首批发现车道的"一次性模型/协议尝试"上限（`internal/modelpool/first.go` 中按 `MaxTokenModels×4` 与单次请求计数约束），是否需要在 UI 上明示。

---

## 10. 后台任务卡（页面同款说明）

管理端「设置 → 后台任务」的每一行展开后就是下面这张卡：表格回答「跑没跑、跑成没有」，
卡片回答「它做什么、什么时候算到期、服务于谁、每次产出什么、停掉会怎样」。

前端的唯一出处是 `web/src/features/settings/task-catalog.ts`，接口只提供运行时数据
（`GET /api/v1/admin/scheduler` 的 `runs`/`lastRunAt`/`lastDurationMs`/`lastError`/`nextRunAt`）。
改这里的描述时请同步那个文件，反之亦然；`web/tests/settings.test.mjs` 会检查五个任务都有
`duty/due/serves/result/failure/impact` 且「服务于」的链接都指向现有路由。

| 任务 | 做什么 | 服务于（结果去哪看） | 每次产出 | 失败后 | 停掉会怎样 |
|---|---|---|---|---|---|
| `billing.reconcile` 账单对账（每 10 秒） | 把已完成的上游调用播种成待对账任务，逐页读上游 usage 账本，把实际金额、Token、倍率写回请求 | 流量 → 金额（对账覆盖度、逐笔金额）；流量 → 请求（单笔账单状态） | 每页写一份账本缓存；命中后落「已对账」，未命中保留检查点等下一轮，不重复读同一页 | 上游不可达 5→160 分钟退避；鉴权失败 15 分钟并暂停该账号，需续期或人工恢复 | 新请求的「上游实报金额」不再更新，金额页只看到已对账的部分 |
| `pool.maintain` 模型池维护（每 15 秒） | 清过期协议上下文与探测历史，重算模型池到路由通道，再给每把 Key 挑一件到期工作（首次/恢复/冷启动） | 分发 → 模型池与路由（可达性与卡点）；运行 → Key 状态（队列、逾期、下次动作） | 每轮最多给每个 Key 发一次访问（目录读取或一次探测），结果写探测证据与事件，通道状态随之变化 | 通道失败按 10→20→40→60 分钟阶梯重测；目录失败只暂停该 Key，最长 1 小时 | 模型可达性不再更新：新模型不会被发现，失败通道不会自愈 |
| `pool.first` 首批发现（每 1 秒） | 扫新 Key 的首次队列：读一次目录，再逐个（模型 × 协议）首次探测，每个组合只试一次 | 上游 → 调用 Key（目录与探测是否跑过）；分发 → 模型池与路由（新模型出现） | 写模型目录与首批探测结果；队列 24 小时过期后交给常规维护 | 单个组合失败排到 30 分钟后，不重排队；账号级拒绝沿用 15 分钟账号退避 | 新导入的 Key 只有空目录，模型不会自动出现 |
| `credential.refresh` 凭证续期（每 1 分钟） | 检查上游管理会话，access token 到期前 120 秒续期，并用 `/auth/me` 核对仍是同一上游用户 | 上游 → 账号（会话状态、上次续期时间、错误） | 更新会话的 access/refresh 与过期时间；续期成功会顺带解除账单侧鉴权暂停 | 5 分钟起翻倍退避，上限 6 小时；refresh 失效标记 `reauth_required`，需重新绑定 | 管理读取会在 token 过期后集体 401，管理同步与账单对账先停 |
| `management.sync` 管理端同步（每 1 分钟） | 找出已到期（间隔 + 0–5 分钟抖动）的账号，拉身份、余额、分组倍率、Key 列表与今日统计，整份快照成功才提交 | 上游 → 站点与账号（余额、Key 状态、快照新鲜度）；分发 → 模型池与路由（倍率与计费证据）；设置 → 准入与熔断（同步间隔） | 提交一份快照，并据此刷新 Key 的计费模式、倍率与有效期；失败只记 `last_error`，保留上次有效数据 | 不立即重试，按账号设定的间隔再来；上游身份变了拒绝写入而不是覆盖 | 余额、Key 状态与倍率停在旧快照，超过有效期会按「上游状态已过期」拒绝选路 |

### 10.1 「到期」到底怎么判

这是最容易被误解的一环：「没跑」通常不是坏了，而是**还没到期**。每个任务都有自己的到期判据：

- **账单对账**：`billing_tasks.next_at` 已过，且这一条仍活跃（还有待对账请求、`active_until` 未过，或已冻结本轮头部）。`next_at` 来自：首次入队 +90 秒、页间 +1 分钟、整轮完成 +5 分钟、找不到检查点 +30 分钟；此外还要过账号 12 次/时、同源 30 次/时的预算与冷却门（`internal/persistence/billing.go:190-196`、`:215-286`、`internal/persistence/billing_incremental.go:172-203`）。
- **模型池维护**：每把 Key 每轮只取一件到期工作——恢复＝冷却已到期；冷启动＝证据超过 24 小时且这 24 小时没有真实流量；首次发现＝`tested_at=0` 且 `next_at` 已过。取出后还要过每分钟/每小时/每日预算与站点 pacing（`internal/persistence/modelpool.go:1517-1617`）。
- **首批发现**：队列行 `status=pending`、`expires_at` 未过（创建后 24 小时）、`next_at` 已过、凭据未变；计费确认暂时未就绪时推迟 15 分钟而不是消耗机会（`internal/persistence/modelpool_first.go:15-21`、`:142-150`）。
- **凭证续期**：access token 到期时间未知，或距到期 ≤120 秒，且不在退避中、不需要重新授权（`internal/managementauth/manager.go:52-57`）。到期时间未知也算到期，否则一个没有 `expires_at` 的会话永远不会被续期。
- **管理端同步**：站点与账号都启用、有管理凭证、平台是 sub2api，并且「上次尝试」为空（从未尝试）或 `now − 上次尝试 ≥ 间隔 + 抖动`。抖动是 **0–299 秒、按账号固定**（`internal/httpapi/management.go:100-147`）；手动同步也会刷新上次尝试，所以会把下一次自动同步顺延。

读这张卡时的两个常见误判：

- **`runs` 为 0**：不是坏了。循环在进程启动后才注册，且「先睡后跑」的循环要等满一个节拍；`workersDisabled` 为真时永远为 0。
- **`lastError` 有值但服务正常**：错误分类是**这一轮**的结果（例如某次上游 502）。循环不会因此停下，下一轮照跑；只有 `paused` 类（账单鉴权失败）才需要人工。
