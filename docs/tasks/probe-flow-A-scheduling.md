# 任务 A：探测调度核心（四档调度 + 失败三分类 + 账号隔离 + 到期必复审）

> **先读 [`docs/probe-flow-contract.md`](../probe-flow-contract.md)**，本任务的所有枚举、表结构、字段名以该契约为唯一依据。本文件只描述"要做什么"和"怎么验收"。

## 目标

修复「首次探测完成后直到有效期过期都没能开启第二次探测」的根因：

1. 每天 12 次的硬配额与「模型数 × 2」的实际需求矛盾
2. `firstPending` 与同源速率上限会**整体冻结**该 Key，连到期复审也一起停
3. 账号级失败（余额不足 / 限流）会污染站点级闸门，导致健康账号一起不可用

## 写域（不得越界）

```
internal/persistence/modelpool.go
internal/persistence/recovery.go
internal/domain/modelpool.go
```

**不得修改**：`internal/persistence/probe_events.go`（B 组）、`internal/httpapi/**`（C 组）、`web/**`（D 组）、`internal/gateway/**`。

## 要做的事

### 1. 四档调度（契约 §4.1）

改写 `ReservePoolWork` 的选择顺序，按优先级取工作：

```
P0 manual        manual_until > now（已存在，保留）
P1 recovery      冷却到期复测（recoverRecovery 现有逻辑）
P2 revalidation  到期/逾期复审  ← 新增，不受发现配额限制
P3 discovery     未验证模型（受 DiscoveryDailyLimit）
P4 bootstrap     首屏预热（受速率限制，不受发现配额）
```

实现建议：在现有「目录分支 / 探测分支」之外，把探测分支内部再分档；`PoolWork` 增加 `Tier string` 字段（值见契约 §2.1），后续 B 组埋点要用。

### 2. 三条硬规则（契约 §4.2）

| 规则 | 现在的行为 | 改为 |
|---|---|---|
| `firstPending != 0` | 整个 Key 直接返回 | **只跳过 discovery/bootstrap**，recovery/revalidation 照常 |
| `reads >= rateLimit`（同源速率） | 整体返回 | **只挡新探测发起**，不挡 recovery / overdue / manual |
| 账号级失败（401/402/403/429） | 写 `model_pool_gates`（站点级）+ 计入共享额度 | **只写该账号退避**；不写站点 gate；该次请求不计入 `model_pool_origin_reads` |

### 3. 失败三分类（契约 §2.3）

新增导出函数（B 组的写入与 C 组的查询都会用）：

```go
// ClassifyProbeFailure 按 HTTP 状态与错误码判定失败归属。
// 返回值必须是契约 §2.3 的四个值之一：account / model / transport / none。
func ClassifyProbeFailure(httpStatus int, errorCode string) string
```

映射建议：

| 条件 | 分类 |
|---|---|
| `401 / 402 / 403 / 429`，或 error_code ∈ {`upstream_auth_rejected`,`billing_required`,`upstream_rate_limited`} | `account` |
| `400 / 404 / 422`，或 error_code ∈ {`model_missing`,`model_disabled`,`upstream_request_rejected`} | `model` |
| 超时/连接失败/`upstream_http_error` 且无明确状态码 | `transport` |
| 成功 | `none` |

### 4. 排期（契约 §4.3）

`CommitPoolProbe` 里：

| 结果 | 现在 | 改为 |
|---|---|---|
| `passed` | `next_at = now + validity/2` | `valid_until = now + validity`；`due_at = now + validity*2/3`；`next_at = due_at` |
| `failed` | `next_at = now + probeRetryDelay(fail_count+1)` | 保留，但**退避结束后回到 P2**，且退避期间该行仍算 overdue（见下） |
| 复审 overdue | 无 | `valid_until - now < validity/6` 且未复审 → 优先级提到 P2 队首 |

新增 `model_pool_probes.due_at`、`last_event_id` 两列（`requireColumns` 迁移，契约 §3.3）。

### 5. 配置项（契约 §4.4）

`domain.ModelPoolConfig` 增加：

```go
ProbeRatePerMinute   int // 同站点每分钟探测上限，默认 2，多账号共享并按账号轮转
DiscoveryDailyLimit  int // 每 Key 每日「新模型发现」上限，默认 12
RevalidateBeforeHours int // 提前多久复审，0 表示用 validity/3
```

`ProbeDailyLimit` 降级为安全阀：默认 `max(48, 模型数×3)`，仅在防止无限循环时生效。

## 验收（必须全部满足）

```bash
go test ./internal/persistence ./internal/modelpool -count=1
go vet ./...
```

必须新增的回归测试：

1. **「16 模型 + DiscoveryDailyLimit=12」两轮内全部完成复审**：构造 16 个模型，第一轮发现用掉 12 次（其余 4 个走次日或 bootstrap），随后推进到 `due_at` 之后，验证复审**不受** `DiscoveryDailyLimit` 限制、且 2 轮 tick 内全部 `passed`
2. **`firstPending` 存在时复审仍推进**：插入一条 `model_pool_first_queue` pending 行，验证 `ReservePoolWork` 仍返回 `Tier=revalidation` 的工作
3. **账号级失败不写站点 gate**：模拟 402，验证 `model_pool_gates` 无该 origin 记录、该账号有退避、其他账号仍能拿到工作
4. **overdue 绕过配额**：把某行的 `valid_until` 设到 validity/6 之内、`DiscoveryDailyLimit` 设为已用尽，验证仍返回该模型的工作

## 约束

- 不向任何真实上游或画图/音视频分组发起调用
- 不修改契约文件；如需改枚举或字段，先改 `docs/probe-flow-contract.md` 并在提交信息里说明
- 完成后在提交信息里写清：`feat(探测): 组A 四档调度与账号隔离`（或 `fix`，视实际改动性质）
