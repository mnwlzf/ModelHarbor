# P0 修复报告：模型级 Key 授权与 5xx 容量安全重试

- 日期：2026-12-08
- 范围：单平台 Sub2API 内的聚合语义；不改平台 driver
- 状态：代码、测试、快照 E2E 完成；live Key 65 迁移待重启后执行；未提交

## 1. 审计结论

近 1 小时 200 个请求（2026-12-07 22:55–23:53 CST）：

| 指标 | 实测 |
|---|---|
| 请求结果 | 169 成功 / 28 upstream_error / 2 outcome_unknown / 1 rejected |
| 错误构成 | 28 = 21 个 429 + 7 个 502 |
| 尝试次数 | 199 个请求 1 次，1 个 0 次；没有请求发生第 2 次尝试 |
| 活跃 Key | 只有 Key 65，`siteIds=[3] accountIds=[4] tokenIds=[10]` |
| 路由 | route 3/4 各有 token 8/10/14 三个 channel，`maxAttempts=3` |

根因不是重试代码缺失，而是单候选 scope 让已有 failover 无法生效：token 8 被 `tokenIds` 排除，token 14 被 `accountIds` 排除。

## 2. 改动

### KEY-10 模型级授权

- `domain.KeyPolicy` 新增 `Models []string`（JSON `models`）；空数组=不限，非空按 route name 精确匹配。
- `RouteAllowed` 改为按 `r.Name` 检查；`/v1/models`、请求选路、Responses 续接统一生效。
- 新增 `PUT /api/v1/admin/downstream-keys/{id}`，整体替换可变策略，保留 secret/prefix/createdAt/enabled/revoked/deleted_at 与历史。
- create/update 共用 `keyPolicyLimitProblem`、`normalizeKeyModels`、`keyModels`、`keyScopeProblem`。
- `continuation.go` 补选 `r.name`，避免 models 非空时误拒续接。
- 前端签发抽屉增加“允许的模型”多选，详情增加“模型范围”；`models:null`/缺失按不限兜底。

### PROXY-09 容量 5xx

- 新增 `classifyCapacity`，只匹配能证明“未执行”的强容量文案：`channel busy`、`channels are busy`、`no available channel`、`overloaded`、`over capacity`、`capacity exceeded`、`queue full`。
- 502/503 命中时：`upstream_capacity_limited`、`Retry=true`、`NoCost=true`，按 channel 冷却（上游 `Retry-After` 优先，否则 5s），切下一候选。
- 普通 502/503 仍不重放；裸 `busy`、`rate limit`、`temporarily unavailable`、`try again later` 不做容量判定。
- 最终 429/容量 503 设置 `Retry-After`，429 优先上游值。

## 3. 验证

```
go test -count=1 ./...   # 全绿
go vet ./...             # 通过
cd web; npx tsc --noEmit # 通过
cd web; npm test         # 73/73
cd web; npm run build    # 通过
```

新增测试：

- `internal/domain/keypolicy_test.go`
- `internal/httpapi/downstream_key_scope_test.go`
- `internal/persistence/downstream_policy_test.go`
- `internal/gateway/model_scope_test.go`
- `internal/gateway/capacity_test.go`

## 4. 快照 E2E

环境：live DB 的 `-snapshot` 副本，`127.0.0.1:18083`，`MODELHARBOR_DISABLE_WORKERS=1`，未触 live。

迁移前 Key 65 对 route 4：

```
token 19 (token 8)  eligible=false reason=upstream_key_not_allowed
token 20 (token 10) eligible=true  reason=eligible
token 38 (token 14) eligible=false reason=account_not_allowed
```

执行 `PUT /downstream-keys/65`：

```json
{"name":"测试","models":["deepseek-v4-pro","deepseek-v4.1-flash"],
 "siteIds":[3],"accountIds":[],"tokenIds":[],
 "maxRpm":0,"maxInflight":0,"strategy":"","expiresAt":""}
```

迁移后：

```
token 19 eligible=true
token 20 eligible=true
token 38 eligible=true
secret 未变
/v1/models = deepseek-v4-pro, deepseek-v4.1-flash
收窄到单模型后 /v1/models = deepseek-v4-pro
```

## 5. 风险与未做

1. `NoCost` 假设：容量文案=未执行。已排除泛化的 `temporarily unavailable`/`try again later`；`overloaded` 等仍需观察是否会被“已执行后失败”的上游误用。
2. 容量错误最多打 3 次上游，队列饱和时会增加同站 QPS；靠 channel 冷却和换候选缓解，未做有界等待队列。
3. live Key 65 仍是旧策略；需更新二进制并重启后执行上面的 PUT。服务运行中不要直接改 SQLite。
4. 真实 DSH/Codex/Claude Code E2E、原生 Messages/Responses 上游证据仍未完成；本次只证明本地模型授权与快照选路。
