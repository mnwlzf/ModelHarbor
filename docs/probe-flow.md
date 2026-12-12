# 探测流程：调度、记录与排查

本文说明自动模型池探测的一次完整路径：**为什么选中这个模型**、**执行了什么**、**结果落到哪里**、**失败后谁受影响**，以及出问题时的排查顺序。

字段、枚举与表结构只在 [探测流程接口契约](probe-flow-contract.md) 中定义。本文不重复维护枚举值，出现枚举时一律以契约为准：

- 探测档位（tier）：契约 §2.1
- 单次结果（status）：契约 §2.2
- 失败归属（failure_class）：契约 §2.3
- 调度决策与阻塞原因（decision / reason）：契约 §2.4
- 表结构与保留策略：契约 §3

配套实现按契约 §8 分组：调度为组 A（`internal/persistence/modelpool.go`、`recovery.go`），落库与清理为组 B（`internal/persistence/probe_events.go`），查询接口为组 C（`internal/httpapi/probeflow.go`，前缀 `/api/v1/admin/probe-flow`），页面为组 D（`/probe-flow`）。本文描述的是数据层与调度语义，C/D 只读取这些记录，不自行推断探测结果。

真实流量与主动探测的关系（什么时候可以用流量代替探测、决策原因 `traffic_fresh` 从哪来、窗口怎么配）见 [真实流量证据](traffic-evidence.md)。

## 全流程

```mermaid
flowchart TD
    A[Worker.Tick 每 15 秒] --> B{有到期/逾期的探测对?}
    B -- 否 --> B1[记录决策 skipped + reason<br/>按 token 去重, 不新增行]
    B -- 是 --> C{四档优先级选档<br/>manual → recovery → revalidation → discovery → bootstrap}
    C -- 被闸门挡住 --> C1[记录决策 skipped + reason<br/>gate_cooldown / backoff / budget_discovery /<br/>budget_rate / first_pending / billing / disabled ...]
    C -- 允许 --> D[租约 + 同源速率闸门<br/>写入 model_pool_visits]
    D -- 拿到租约 --> E[向上游发起一次最小探测请求]
    D -- 未拿到 --> C1
    E --> F{结果判定}
    F -- 响应可用 --> G[status=passed<br/>failure_class=none]
    F -- 账号级: 401/402/403/429 --> H[status=failed<br/>failure_class=account<br/>只写该账号退避]
    F -- 模型级: 400/404/422 --> I[status=failed<br/>failure_class=model<br/>按 token+model 退避]
    F -- 传输级: 超时/连接/DNS --> J[status=retry<br/>failure_class=transport<br/>站点级短退避]
    G --> K[写 model_pool_probe_events<br/>并回填 probes.last_event_id]
    H --> K
    I --> K
    J --> K
    K --> L{排期}
    L -- passed --> L1[valid_until=now+validity<br/>due_at=now+validity×2/3<br/>next_at=due_at]
    L -- failed/retry --> L2[fail_count+1, next_at=指数退避<br/>退避结束仍回 revalidation]
    L1 --> M[每 PruneInterval 到期清理历史]
    L2 --> M
    M --> A
```

阅读要点：

1. **决策先于执行**。每次 tick 只要看过某个 Key，就应该留下一条决策记录；被闸门挡住也必须落一条 `skipped` 原因，否则「为什么没探测」就只剩 stdout 日志。
2. **一次探测只产生一条事件**。事件回答「执行了什么」，决策回答「为什么执行/没执行」，两者在时间线上按 `at` 合并展示。
3. **闸门只挡发起，不挡已到期**。到期复审与人工触发不被发现配额和同源速率冻结（契约 §4.2）。

## 四档调度

调度顺序固定，档位名称与含义见契约 §2.1；下表只补「何时被选中」与「受什么限制」：

| 优先级 | 档位 | 何时选中 | 受什么限制 |
|---|---|---|---|
| P0 | `manual` | 操作员点「重新探测」或同步后立即探测，`manual_until` 未过期 | 不受配额；仍受凭证/启停校验 |
| P1 | `recovery` | 该 Key 处于冷却，冷却到期需要一次复测解除 | 不受发现配额与同源速率 |
| P2 | `revalidation` | 已有成功证据，且 `due_at` 已到或剩余有效期不足 1/6（overdue 提到队首） | **不受**发现配额；同源速率只延后不取消 |
| P3 | `discovery` | 上游目录出现本地未验证的模型/协议组合 | 受每 Key 每日发现额度 |
| P4 | `bootstrap` | 新站点/账号/Key 的首屏预热，从 0 到有模型 | 受同源速率；不受发现配额 |

排期规则（契约 §4.3）：`passed` 后写 `valid_until` 与 `due_at = valid_until - validity/3`，`next_at` 跟 `due_at` 对齐；复审失败按 `fail_count` 指数退避，退避期间该行仍算 overdue，退避结束后回到 P2 而不是重新排队。

## 失败三分类

分类值触发条件见契约 §2.3，这里只说明「谁能恢复、波及谁」——它是排障时最常被搞混的一步：

| 分类 | 波及范围 | 恢复方式 | 排查要点 |
|---|---|---|---|
| `account` | 只影响该账号：该账号退避，**不写站点 gate**，不占同源共享额度 | 充值/换 Key/等限流窗口；退避到期自动复审 | 同站点其他账号应当仍在正常探测；若整站都不动，就不是这一类 |
| `model` | 只影响该 `(token, model, protocol)` 组合：其他账号仍会各自验证一次 | 上游恢复该模型后按退避重试；也可人工重新探测 | 同账号其他模型仍应通过；上游目录里该模型可能已下架 |
| `transport` | 站点级短退避（指数），不影响其他站点 | 网络恢复后自动重试 | 同站所有 Key 一起停 = 大概率这一类，先看站点连通与超时 |
| `none` | 无（成功） | — | 成功但能力未验证（如流式/工具）属于能力维度，不是失败 |

一条经验：**先看 `failure_class`，再看 `reason`**。前者告诉你「谁的错」，后者告诉你「卡在哪一步」。

## 字段含义

### `model_pool_probe_events`（单次执行）

| 字段 | 含义 |
|---|---|
| `site_id` / `account_id` / `token_id` | 该次探测使用的站点、账号、上游 Key；站点/账号可为 0，`token_id` 必有 |
| `model` | 被探测的模型名（与下游对外模型同名） |
| `upstream_protocol` / `client_protocol` | 本次实际请求的上游协议，以及它代表的下游协议；两者不同即跨协议转换链 |
| `feature` | 探测的功能维度：空=基础对话，其它=流式/工具/思考/续接等专项验证 |
| `tier` | 本次探测属于哪一档（契约 §2.1） |
| `started_at` / `finished_at` | 秒级时间戳；`started_at` 也是保留期清理依据与索引键 |
| `status` | 本次结果（契约 §2.2） |
| `http_status` | 上游 HTTP 状态码；0 表示没拿到响应（超时/连接失败） |
| `error_code` | 本地错误码，例如计费/目录/能力未观测到；与上游返回的原文分离 |
| `failure_class` | 失败归属（契约 §2.3）；成功为 `none` |
| `duration_ms` | 从发起请求到拿到结果的耗时 |
| `request_bytes` / `response_bytes` | 收发字节数，用于判断是否是体积/超时问题 |
| `state_before` / `state_after` | 该探测前后该模型的状态（待验证/可用/阻塞），用于解释状态跃迁 |
| `detail` | JSON 摘要，≤4KB：请求参数摘要、token 用量、上游报错原文前 512 字节 |
| `visit_id` | 对应 `model_pool_visits` 的一次访问租约，可回溯同源/预算记录 |

### `model_pool_probe_decisions`（调度决策）

| 字段 | 含义 |
|---|---|
| `site_id` / `account_id` / `token_id` | 决策针对的 Key |
| `at` | 决策时刻；同 Key 连续相同决策会被去重成一行并更新此值 |
| `decision` / `reason` | 契约 §2.4：决定发起哪一档，或为什么跳过 |
| `tier` | 决策想要进入（或当前停在）的档位 |
| `queue_len` | 当时该 Key 的待办探测对数 |
| `discovery_used` / `revalidation_used` | 当日已用的发现额度、当日已做的复审次数 |
| `next_action_at` | 按当前状态推算的下一次可行动时刻；`0` 表示没有排期 |

### `model_pool_probes` 上的两个新列（契约 §3.3）

| 字段 | 含义 |
|---|---|
| `due_at` | 计划复审时刻；`passed` 时按有效期 2/3 写入 |
| `last_event_id` | 最近一次产生本行状态的 `model_pool_probe_events.id`，从状态直接跳到证据 |

## 保留期与清理

历史是磁盘成本，不是业务状态：删掉旧事件/决策**不影响**探测调度、路由与请求链路。策略见契约 §3.4，实现要点：

- 三个环境变量：`MODELHARBOR_PROBE_EVENT_RETENTION_HOURS`、`MODELHARBOR_PROBE_DECISION_RETENTION_HOURS`（默认均为 168 小时）、`MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES`（默认 60）。
- 清理入口 `Store.PruneProbeHistory` 在 `Worker.Tick` 中**按间隔节流**调用：tick 是 15 秒一次，清理默认 1 小时一次。
- 配置成 `0` 或负数会在启动时被拒绝，避免“以为关了清理、其实还在长”。
- 表内以 `started_at`（事件）/ `at`（决策）与保留窗口比较，严格小于窗口才删除。

## 常见阻塞原因对照表

`reason` 的含义见契约 §6；下表是排查动作：

| 现象（timeline 里的 reason） | 说明 | 先查什么 | 处理 |
|---|---|---|---|
| `not_due` | 证据仍有效，未到复审点 | `model_pool_probes.due_at`、`valid_until` | 正常等待；需要立刻验证就用人工触发 |
| `queue_empty` | 该 Key 没有待办探测对 | 上游目录、`token_models` 的 enabled/available | 目录为空先同步账号；模型被人工排除时不会自动回来 |
| `budget_discovery` | 每 Key 每日发现额度用尽 | `discovery_used` 与配置的每日上限 | 等次日重置；复审类探测不受此限 |
| `budget_rate` | 同站点每分钟探测上限已满（排队而非丢弃） | 同站点其他 Key 的最近事件密度 | 正常排队；持续积压说明站点探测预算过低 |
| `gate_cooldown` | 站点级冷却（多来自传输类失败） | 最近 `failure_class=transport` 的事件与站点连通性 | 修网络/上游；到期自动复测一次 |
| `backoff` | 该账号或该 `(token,model)` 仍在退避 | 上一条失败事件的 `failure_class` 与 `fail_count` | 账号类等充值/换 Key；模型类等上游恢复或人工重探 |
| `first_pending` | 首检队列还有未完成项（只挡 discovery/bootstrap） | `model_pool_first_queue` 的 pending 行 | 等首检完成；到期复审不应被它挡住（否则是缺陷） |
| `upstream_status` | 上游状态快照过期，需要同步 | 账号最近同步时间与 `account_management` 快照 | 先同步账号，再看是否恢复 |
| `billing` | 计费证据缺失或过期 | Key 的计费模式与有效倍率/有效期 | 重新核验计费；订阅类 Key 不参与探测 |
| `account_unavailable` | 账号额度不足或被限流（只影响该账号） | 同账号其他 Key 是否正常 | 充值或换 Key；不要当成站点故障 |
| `disabled` | 站点/账号/Key 已停用或自动维护关闭 | 三层 enabled 与 Key 的自动维护开关 | 逐层开启；上层停用会覆盖下层 |

## 排查步骤示例

**1.「这个模型一直是待验证，没被探测过」**

```sql
-- 最近一次决策：为什么没动
SELECT at, decision, reason, tier, queue_len, next_action_at
FROM model_pool_probe_decisions WHERE token_id = ? ORDER BY at DESC, id DESC LIMIT 5;
-- 该模型是否还在目录里、是否被人工排除
SELECT name, enabled, available FROM token_models WHERE token_id = ? AND name = ?;
-- 该探测对的排期
SELECT status, next_at, due_at, valid_until, fail_count
FROM model_pool_probes WHERE token_id = ? AND model = ?;
```

对照顺序：`disabled` → `queue_empty`（目录/排除）→ `budget_discovery` → `first_pending`。若决策一直是 `reserved_probe` 却没有任何事件，问题在执行层（租约/网络），不在调度。

**2.「探测失败，但不知道是谁的问题」**

先看事件的 `failure_class`：`account` 只该退该账号，`model` 只该退该模型组合，`transport` 才该退整个站点。再看 `http_status` 与 `error_code` 分离判断：`http_status=0` 且 `error_code` 为超时/连接类，才是传输问题；`http_status=200` 但 `status=failed` 通常是“响应不可用/能力未观测到”，属于模型或能力维度。

**3.「整个站点都不探测了」**

```sql
SELECT failure_class, status, http_status, error_code, started_at
FROM model_pool_probe_events WHERE site_id = ? ORDER BY started_at DESC LIMIT 20;
```

若最近 20 条集中在 `transport`，查站点连通与超时；若集中在 `account` 而多个账号同时失败，多半是上游整体鉴权/余额问题，仍应按账号逐个处理，不要靠站点闸门“一封了之”。

**4.「时间线上看不到记录」**

按落库阶段确认：调度是否产生决策（`model_pool_probe_decisions`）→ 执行是否产生事件（`model_pool_probe_events`）→ 清理是否把窗口外的记录删掉了（保留期配置与 `MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES`）。历史被清理不影响当前状态，当前状态看 `model_pool_probes` 与路由候选。
