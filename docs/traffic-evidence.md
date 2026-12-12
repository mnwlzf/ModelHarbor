# 真实流量证据：什么时候让流量代替主动探测

主动探测（探针）发的是**合成请求**：一条随机的极小请求，用来回答"这条（Key × 模型 ×
上游协议）链路现在能不能跑"。真实业务流量发的是**真实请求**，带着真实的下游 body，
它回答的是同一件事，而且更准确——所以只要流量新鲜，探针就是多余的。

但流量不是探针的严格超集，所以本实现不是"有流量就永远不探"，而是三条规则：

| 层 | 规则 | 一句话 |
|---|---|---|
| L1 写时续期 | 成功的真实请求把池行续成 `passed` | 流量本身就是证据，写进证据表 |
| L2 调度闸 | 窗口内还有成功流量就**推迟**到点探测 | 探针不删，只等流量静默 |
| L3 反向 | 探针失败但流量成功 → 降级 `retry`；流量刚失败 → 提前探一次 | 流量可否决探针，也可触发探针 |

## 数据：`model_pool_traffic`

一行一个 `(token_id, model, protocol)`，只保留**最新**的成功与失败：

```sql
CREATE TABLE model_pool_traffic(
  token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,
  model TEXT NOT NULL,
  protocol TEXT NOT NULL,          -- 上游协议，不是客户端协议
  last_success_at INTEGER NOT NULL DEFAULT 0,
  last_success_http INTEGER NOT NULL DEFAULT 0,
  last_failure_at INTEGER NOT NULL DEFAULT 0,
  last_failure_http INTEGER NOT NULL DEFAULT 0,
  last_error_code TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(token_id,model,protocol));
```

写入点在网关的 `SaveAttempt`（`internal/persistence/gateway.go`）：一次尝试结束就
UPSERT 一行。只有两种终态算上游结论——`succeeded` 写成功列，`upstream_error`（以及
兼容旧词表的 `failed`）写失败列；`running`、`cancelled`、`interrupted`、
`outcome_unknown`、`invalid_request`、`rejected`、`stream_interrupted` 一律不写：
前几种本来就不是上游对通道的判决，`rejected` 是"健康通道上的内容决定"，写成失败会
把正常通道踢出探测门。宁可不写，也不写错一行。探针走 `gateway.Relay`，不经过
`proxy_attempts`，所以这张表天然只含业务流量——把探针结果写进来等于让闸门自己关掉
自己。

读取接口是 `Store.PoolTraffic(ctx, token, model, protocol)`；调度侧的判断全部在
`internal/persistence/modelpool_traffic.go`。

## L1 写时续期

`SaveBusinessObservation`（`internal/persistence/protocol_runtime.go`）在请求同时
观测到 `basic` 或 `streaming`（即上游真的返回了可用正文/流）时，把
`model_pool_probes` 的这一行续成：

- `status='passed'`、`fail_count=0`、`error_code=''`；
- `tested_at = now`；
- `valid_until = MAX(valid_until, now + ProbeValidityHours)`；
- `due_at` / `next_at` 同样 `MAX(...)`。

三条容易踩错的细节：

1. **不再要求 client 协议等于 upstream 协议。** 池行是按上游协议记的，`messages→chat`
   这类转换链路的成功同样证明 `chat` 这条上游链路可用；client 维度的能力由
   `protocol_evidence` 单独记账。
2. **只增不减。** 通过的探针写的是永久有效（`domain.SupportPermanentUntil`）。如果用
   `now+validity` 直接覆盖，会把刚拿到的永久证据缩成 24 小时，忙碌通道反而更快被重探。
3. **只有 `basic`/`streaming` 算。** 只有工具调用、没有正文也没有流的回答不证明"能
   对话"，不能拿它假装通过。

## L2 调度闸（决策原因 `traffic_fresh`）

`reserveStaleProbe`（冷启动/复审档）与 `reserveUnverifiedProbe`（首次发现档）在候选
SQL 里追加了 `trafficFreshCandidateSQL`：窗口内（默认 **10 分钟**）有过成功业务流量、
且池行自身的 `valid_until` 仍然有效时，这个候选**不参与本轮挑选**。

- 只推迟，不取消：所有档位都空时先尝试 `deferTrafficFreshProbes`，把 `next_at` 推到
  `last_success + window`。目标时间从**流量时刻**推导，所以流量一停，最多一个窗口就又
  到点——不会饿死。
- 为什么要求 `valid_until` 仍有效：路由候选存在的条件是
  `status IN ('passed','retry') AND valid_until > now`。证据过期还跳过探测，等于让正在
  服务的通道在 reconcile 时被摘掉路由。
- 失败恢复档（`reserveFailedProbe` / recovery）**不加**这道闸：一条被判失败的链路必须
  由探测或真实流量之一翻案，不能被"有流量"糊过去。
- 手动探测（`probe-trigger`，10 分钟优先窗口）永不经过这道闸。
- 能力复检（`ProbeProfile=coding`）按 feature 判：只有该 `(client, upstream, feature)`
  的 `protocol_evidence` 是 `source=business_request`、`status=passed` 且落在窗口内时，
  才跳过这一条能力维度的复检。

配置项 `trafficFreshMinutes`（`domain.ModelPoolConfig`）：

| 值 | 含义 |
|---|---|
| `0` | 调用方不认识这个字段，按默认 **10 分钟** 处理 |
| 正数 | 窗口分钟数，上限 120，且不超过 `ProbeValidityHours/3` |
| 负数（`-1`） | 显式关闭流量闸与流量否决，回到"每次都探"的旧行为 |

关闭窗口的写法是负数而不是 0，是因为 0 已经被"未设置取默认"占用——否则一次保存就会
把操作员的"关"读回"开"。

## L3 反向：否决与回归档

**流量否决探针失败**（`trafficVetoPoolFailure`）。探针判 `failed` 时，如果同一
`(token, model, protocol)` 在**探针开始之后**仍有成功业务流量（`PoolWork.StartedAt`
起算），说明坏的是合成请求的形状（例如 reasoning 模型被 `max_tokens=32` 截断），不是
通道。此时失败降级为 `retry`：`retry` 仍在路由准入里，所以正在服务的链路不会被摘掉。
鉴权/模型级失败（401/403/404/402 一类）不降级——那是真实的上游拒绝，流量成功也解释
不了。

**流量回归档**（`reserveTrafficRegression`）。最近一次真实结论是失败、而且这次失败晚于
行上的 `tested_at`（还没被确认过）时，挑它作为一条候选提前探测——真实失败比"证据快
过期"更值得一次检查。`tested_at < last_failure_at` 天然去抖：确认过之后 `tested_at`
就晚于那次失败，不会每个 tick 重复触发。404/405（协议不存在）不触发。

## 不变量

1. 跳过探测只改 `next_at`，不改 `status`/`valid_until`/`support_status`。
2. 续期只增不减；永久证据永远保持永久。
3. 窗口有限：`window <= ProbeValidityHours/3`，并且推迟目标是 `last_success + window`。
4. 手动探测永远执行。
5. 失败链路永远不被流量闸豁免。
6. 流量只证明它实际跑过的维度：没有跑过的 tools/streaming/continuation、以及转换链路的
   client 维度，仍然要靠探针或真实请求去证明。

## 排查

```sql
-- 这条链路最近的流量结论
SELECT * FROM model_pool_traffic WHERE token_id=? AND model=? AND protocol=?;

-- 哪些行刚被流量证明、因此没被探测
SELECT p.model,p.protocol,p.status,p.tested_at,p.valid_until,p.next_at,t.last_success_at
FROM model_pool_probes p JOIN model_pool_traffic t
  ON t.token_id=p.token_id AND t.model=p.model AND t.protocol=p.protocol
WHERE p.token_id=? AND t.last_success_at > strftime('%s','now') - 600;

-- 为什么这把 Key 没在探测：最近 5 条调度决策
SELECT at,decision,reason,tier FROM model_pool_probe_decisions
WHERE token_id=? ORDER BY at DESC,id DESC LIMIT 5;
```

看到 `reason='traffic_fresh'` 就是"最近有真实流量，跳过本次检查"，不需要处理。

## 回归测试

- `internal/persistence/pool_traffic_rollup_test.go`：rollup 只写最新成功/失败、窗口解
  析、配置往返、谓词只认成功流量。
- `internal/persistence/pool_traffic_renewal_test.go`：转换链路续期、同协议续期、只有
  tools 不续期、永久证据不被缩短。
- `internal/persistence/pool_traffic_gateway_test.go`：网关终态写入与不写。
- `internal/persistence/pool_traffic_scheduler_test.go`：闸门推迟、自愈、失败流量不豁免、
  手动不受影响、关闭窗口回归旧行为、能力按 feature 隔离。
- `internal/persistence/pool_traffic_veto_test.go`：否决与回归档的选择条件。
