# 探测重构：任务拆分与 worktree 约定

> 依据：[probe-redesign.md](probe-redesign.md)（方案 v3）、[probe-observability.md](probe-observability.md)（观测契约）
> 原则：**契约先行、文件所有权互斥、可独立回滚**。

## 0. 五个工作树

| # | 分支 | 工作树 | 主题 | 拥有文件 |
|---|---|---|---|---|
| W1 | `feat/gate` | `E:\zf\mh-wt\gate` | 准入放行与全挂兜底 | `internal/persistence/gateway.go`、`internal/gateway/engine.go`、`internal/gateway/protocol_plan.go` + 同包测试 |
| W2 | `feat/probe` | `E:\zf\mh-wt\probe` | 探针改造与数据预算 | `internal/modelpool/**`、`internal/persistence/modelpool.go`、`modelpool_first.go` + 测试 |
| W3 | `feat/observe` | `E:\zf\mh-wt\observe` | 观测存储与读接口 | `internal/observability/**`（实现）、`internal/persistence/observability_store.go`、`internal/httpapi/observability.go`、`internal/httpapi/server.go`（仅路由） |
| W4 | `feat/degrade` | `E:\zf\mh-wt\degrade` | 请求内降级与能力归因 | `internal/gateway/handler.go`、`internal/gateway/relay.go`、`internal/gateway/business_evidence.go` + 测试 |
| W5 | `feat/web-observability` | `E:\zf\mh-wt\web` | 观测页面（交给 **minmax-m4**） | `web/**` |

**禁止越界**：每个工作树只能改自己拥有的文件；需要别人文件里的改动，写进报告，由 lead 在合并时处理。

---

## W1 准入与兜底（feat/gate）

### 目标
让"没有探测证据"不再等于"不可用"；所有候选都不可用时放行最健康的一个。

### 实现要点
1. `poolProtocolReadyTx`：从"必须存在 `status IN ('passed','retry')` 且未过期的行"改为"**不在冷却中即为就绪**"。
   - 冷却来源：`gateway_cooldowns`（scope=account/token/channel）。
   - 保留 `gate.policy=strict` 时的旧行为（默认 `balanced`）。
2. `modelProtocolReadyTx`：同上；`autoManaged` 分支不再因为缺证据直接 `false`。
3. `checkAttemptEligible`：能力证据从"必须 `passed`"改为"**只拒绝 `failed` 且未过期**"；`unverified`/`expired` 放行。
4. `engine.Plan`：
   - 全部候选不可选时，返回"**最健康的一个**"（最近成功 > 优先级 > 分数），并置 `Decision.Degraded=true`；
   - 每个候选的 `Reason` 使用契约里的稳定枚举（`eligible` / `unknown_allowed` / `degraded` / `cooldown_active` / `evidence_failed` / `no_model` / `key_not_allowed` / `all_cooling_fallback`）。
5. 写决策事件：`observability.Emit(ctx, Event{Kind: "gate.decision", ...})`，`Fields.candidates` 为候选快照（见观测契约 §2.2）。

### 验收
- 单测：`unknown → 放行`、`failed+未过期 → 排除`、`全挂 → 兜底并标记 Degraded`、`strict → 旧行为`。
- 集成：当前库 `deepseek-v4-pro`（key 64）不再返回 `no_eligible_upstream`；若上游确实不可用，返回上游真实错误。
- `go test -count=1 ./internal/persistence/ ./internal/gateway/` 全绿。

### 依赖
无。事件写入依赖 `internal/observability` 底座（main 上已有 stub，`Emit` 在未注册 sink 时是空实现，不影响编译）。

---

## W2 探针与预算（feat/probe）

### 目标
探针从"每模型每能力一次"改为"每渠道一次随机算术"，并把探测量用三层预算锁死。

### 实现要点
1. `internal/modelpool/coding.go`：
   - 探针 body：随机加减法 few-shot（要求只输出数字）、`stream=true`、`max_tokens=32`、45s 超时、最多读 64KB；
   - 判定 4 态：`healthy`（答对）/ `degraded`（答对但 TTFB ≥ 6s）/ `failed`（答错或空正文）/ `error`（非 2xx 或传输错误）；
   - **探针自身失败不计入业务熔断计数**。
2. `internal/persistence/modelpool.go`：
   - 队列从"全量目录 + 24h 复审"改为"**恢复队列 + 冷渠道预热**"；取消定期复审档；
   - 退避 10m → 20m → 40m → 60m 上限；并发 3；带 jitter；
   - 预算三层闸门：每分钟 2/源站、每小时 30/源站、每天 48/Key（复用 `ProbeDailyLimit`），新模型发现子额度 12（`DiscoveryDailyLimit`）；
   - 消费优先级：恢复探测 > 冷渠道预热 > 新模型发现；
   - 预算耗尽：停止主动探测，写 `budget.pause` 事件；**业务请求不受影响**；UTC 零点自动恢复，管理员可手动重置。
3. 事件：`probe.result`、`channel.state`、`budget.reject`、`budget.pause`/`budget.resume`。

### 验收
- 探针请求体断言（随机数、`stream=true`、`max_tokens=32`）；
- 判定表四态各有单测；答错 → `failed`；TTFB 慢 → `degraded`；
- 预算：把 `dailyPerKey` 调到 2，第 3 次探测被拦、记录 `budget.reject`、业务请求仍 200；
- 退避阶梯与并发上限有测试；
- `go test -count=1 ./internal/persistence/ ./internal/modelpool/` 全绿。

### 依赖
事件字段见观测契约；不依赖 W1/W3 的代码。

---

## W3 观测后端（feat/observe）

### 目标
按 [probe-observability.md](probe-observability.md) 落地存储与 6 个读接口，让流程可复查。

### 实现要点
1. `internal/observability`：实现 `Sink`（批量写入、200ms 或 100 条 flush、失败只计数）；`Register(sink)` 由服务启动时调用。
2. 建表 + 索引 + 保留期清理（默认 7 天、50 万行上限、每小时清理）。
3. 读接口（前缀 `/api/v1/admin/observability`）：
   - `GET /summary?window=1h|24h|7d`
   - `GET /events?kind=&tokenId=&requestId=&outcome=&from=&to=&cursor=&limit=`
   - `GET /channels?window=24h`
   - `GET /channels/{tokenId}/{protocol}/timeline?hours=24`
   - `GET /budget?day=today`（含手动重置 `POST /budget/reset`）
   - `GET /requests/{requestId}/trace`
4. 保留 `/probe-flow/*` 全部现有接口不动。

### 验收
- 6 个接口返回形状与契约逐字段一致（用固定事件样本断言）；
- 分页游标可用；`kind`/`tokenId`/`outcome` 过滤生效；
- 事件丢弃时有 `droppedEvents` 计数；
- 保留期清理有单测（造 8 天前数据 → 被删）；
- `go test -count=1 ./internal/persistence/ ./internal/httpapi/` 全绿。

### 依赖
`internal/observability` 底座（stub 已在 main）。不依赖 W1/W2 的实现，只依赖事件契约。

---

## W4 降级重试与能力归因（feat/degrade）

### 目标
能力不支持时不再直接 503：能剥离的重试一次，不能剥离的换渠道。

### 实现要点
1. 能力归因：上游 400/415/422 且可归因到某个能力（tools / web_search / reasoning / 图片）时，写 `capability.block`（1h 软熔断），**不冷却渠道**。
2. **A 表（可降级）**：`reasoning_effort`/`thinking`、`web_search*`、`stream`、超限 `max_tokens` → 去掉后**同渠道重试一次**；成功则写 `degrade.retry{outcome:success}` 并把结果返回（响应里标注降级项）。
3. **B 表（不可降级）**：`tools`/`functions`、图片输入 → 不剥离，直接换下一个渠道；全部渠道都不支持 → 返回明确的 400 说明。
4. 响应头：读 `Decision.Degraded`，设置 `X-MH-Degraded: 1`；日志写 `degraded_fallback`。
5. 事件：`degrade.retry`。

### 验收
- 带 tools 遇到 400 → 不剥离、换渠道；全不支持 → 明确 400；
- 带 `web_search` 遇 400 → 剥离重试成功，响应标注；
- `stream` 被拒 → 改非流式后本地包成 SSE；
- 全挂兜底时响应头出现 `X-MH-Degraded`；
- `go test -count=1 ./internal/gateway/` 全绿。

### 依赖
W1 的 `Decision.Degraded` 字段（可先约定字段，编译期用零值兜底）。

---

## W5 观测页面（feat/web-observability，交给 minmax-m4）

### 目标
把"探测流程"从一张矩阵变成可下钻的四个视图，任何一次决策都能点开看原因。

### 实现要点
- 按 [probe-observability.md](probe-observability.md) §5 实现 4 个页签 + 决策链抽屉；
- 枚举中文映射进 `web/src/probeFlowText.ts`（新增 `observabilityText`），未知码必须中文兜底；
- 后端未就绪时用 `web/src/api.ts` 的 mock/fixture 先行（可加 `?mock=1` 开关，不要污染生产判断）；
- 状态色：healthy 绿 / degraded 橙 / failed 红 / unknown 灰 / paused 紫。

### 验收
- `node --test web/tests/*.mjs` 全绿（新增页面文案与映射测试）；
- 所有接口字段有 TS 类型；枚举未知值不显示英文；
- 4 个页签空态、加载态、错误态齐备。

### 依赖
观测契约文档（已冻结）。后端接口可后到，前端先按契约写类型与 mock。

---

## 1. 合并与验收

合并顺序：**W3（存储）→ W1（准入）→ W2（探针）→ W4（降级）→ W5（前端）**。

每次合并后由 lead 执行：

```powershell
$env:PATH="E:\tools\gotool\go\bin;$env:PATH"
go build ./...
go vet ./...
go test -count=1 ./internal/...
node --test web/tests/*.mjs
```

整体验收（对应观测契约 §7）：

1. 任取一条历史 503 请求，能在 `/requests/{id}/trace` 看到每个候选的具体排除原因；
2. 任取一次探针，能在 `/events?kind=probe.result` 看到触发原因、耗时、token；
3. 渠道故障→恢复的两次迁移能在时间线里看到；
4. 预算耗尽时 `/budget` 显示 `paused: true`，业务请求仍 200；
5. 发生降级重试时能看到丢弃的参数名与最终结果。

## 2. 提交约定

- 提交信息：`feat(探测): ...`、`feat(观测): ...`、`feat(网关): ...`、`feat(前端): ...`，正文写"改了什么 + 为什么"。
- 每个工作树自测通过后再交给 lead 合并；不要推送到 origin。
- 不修改 `docs/probe-redesign.md` 与 `docs/probe-observability.md`（契约冻结），需要变更先提给 lead。
