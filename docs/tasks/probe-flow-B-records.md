# 任务 B：探测记录层（事件/决策落库 + 去重写入 + 可配置保留期与定时清理）

> **先读 [`docs/probe-flow-contract.md`](../probe-flow-contract.md)**，表结构、枚举、保留策略以该契约为唯一依据。

## 目标

把「探测执行了什么」和「为什么没执行」都落库，让探测流程可追溯。当前只有 stdout 日志（`model_pool.work_started/finished`），排查时无法回答"这个模型为什么没被验证"。

## 写域（不得越界）

```
internal/persistence/probe_events.go   ← 新建
internal/persistence/store.go          ← 仅迁移注册与 prune 调用
internal/config/*.go                   ← 保留期配置项
docs/probe-flow.md                     ← 新建（流程说明）
```

**不得修改**：`internal/persistence/modelpool.go`、`recovery.go`（A 组）、`internal/httpapi/**`（C 组）、`web/**`（D 组）。

## 要做的事

### 1. 建表（契约 §3.1、§3.2）

用项目既有风格（`CREATE TABLE IF NOT EXISTS` + 独立索引），保证**可重复执行**：

- `model_pool_probe_events`（单次探测事件）+ 4 个索引
- `model_pool_probe_decisions`（调度决策）+ 2 个索引

字段定义**逐字照抄契约**，不要自行增删或改名。

### 2. 写入接口（A 组埋点调用，签名必须一致）

```go
type ProbeEvent struct {
    SiteID, AccountID, TokenID int64
    Model, UpstreamProtocol, ClientProtocol, Feature string
    Tier, Status string          // 契约 §2.1 / §2.2
    StartedAt, FinishedAt int64
    HTTPStatus int
    ErrorCode, FailureClass string // 契约 §2.3
    DurationMS, RequestBytes, ResponseBytes int64
    StateBefore, StateAfter string
    Detail string                // JSON ≤4KB
    VisitID int64
}
func (s *Store) RecordProbeEvent(ctx context.Context, ev ProbeEvent) (int64, error)

type ProbeDecision struct {
    SiteID, AccountID, TokenID int64
    At int64
    Decision, Reason, Tier string  // 契约 §2.4
    QueueLen, DiscoveryUsed, RevalidationUsed int64
    NextActionAt int64
}
func (s *Store) RecordProbeDecision(ctx context.Context, d ProbeDecision) error
```

**决策去重（契约 §3.2）**：取该 token 最近一条记录，若 `decision+reason+tier` 完全相同，则只 `UPDATE` 其 `at`/`queue_len`/`next_action_at`，不新增行。

### 3. 保留期与定时清理（契约 §3.4）

配置项（`internal/config`，环境变量）：

| 变量 | 默认 |
|---|---|
| `MODELHARBOR_PROBE_EVENT_RETENTION_HOURS` | `168`（7 天） |
| `MODELHARBOR_PROBE_DECISION_RETENTION_HOURS` | `168`（7 天） |
| `MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES` | `60` |

```go
func (s *Store) PruneProbeHistory(ctx context.Context, now time.Time, eventHours, decisionHours int64) (events int64, decisions int64, err error)
```

在 `Worker.Tick` 里**按间隔节流**调用（用 `model_pool_config` 或内存时间戳记录上次清理时刻），**不要每 tick 都删**。

### 4. 流程文档（`docs/probe-flow.md`）

必须包含：全流程图（Mermaid）、四档说明、失败三分类、字段含义、常见阻塞原因对照表、排查步骤示例。

> 枚举值请直接引用契约文件，不要重复维护两份。

## 验收

```bash
go test ./internal/persistence -count=1
go vet ./...
```

必须新增的测试：

1. **迁移可重复执行**：连续 `Open()` 两次不报错、不重复建表
2. **去重写入**：同 token 连续写入相同 `decision+reason+tier` 三次 → 表里只有 1 行，且 `at` 为最后一次
3. **不同 reason 会新增行**：插入 reason 变化 → 行数 +1
4. **PruneProbeHistory 按保留期删除**：构造 8 天前/1 天前的数据，`eventHours=168` 时只删 8 天前的；改配置为 `24` 后 1 天前的也被删

## 约束

- 不向真实上游发起任何请求
- 不改契约文件（如需改表结构，先改 `docs/probe-flow-contract.md`）
- 提交信息：`feat(探测): 组B 事件与决策记录、保留期清理`
