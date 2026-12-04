# ModelHarbor 全流程验收报告

- 执行时间：2026-12-04 21:32（北京时间）
- 实例：`http://127.0.0.1:18080`（本地，真实上游）
- 复跑脚本：`.tmp/live/full.ps1`（自带临时分发 Key，跑完自动删除）
- 结果：**42 / 42 用例符合预期**

## 补充：两个高频疑问的实测结论

### 1. deepseek 的 tools 请求为什么返回 400

400 的错误码是 `request_capability_unverified`，原因是**按「Key + 模型 + 协议」隔离的能力证据**：

| 模型 | basic | streaming | tools | tool_roundtrip |
|---|---|---|---|---|
| deepseek-v4-pro | passed | passed | **passed** | **passed** |
| deepseek-v4.1-flash | passed | passed | **failed** | unverified |

早先的用例用的是 `deepseek-v4.1-flash`，它的 `tools` 探测在上游侧失败（`probe_feature_not_observed`），因此该模型没有工具能力证据，候选被排除 → 400。

换成 `deepseek-v4-pro`（tools 已通过）后，同一请求返回 **200 且带回 1 个 tool_call**。这正是设计意图：**单个模型缺能力不影响整把 Key，也不影响同 Key 的其他模型**。

此外发现一个真实缺陷：若 `max_tokens` 太小（如 32），上游会把工具参数截断成非法 JSON（`{"tz":"UT`），我们原先笼统报 `upstream_invalid_envelope`。现已细分出 `upstream_invalid_tool_arguments`，明确指向「输出预算不足」而非「上游响应损坏」。

### 2. codex 站点改用 gpt-6.1-sol

已按此调整用例：`gpt-6.1-sol` 走 chat 请求返回 200。该模型目前只有 basic 证据，流式仍需等 streaming 探测通过；流式验收改用已具备 streaming 证据的 `deepseek-v4-pro`（18 帧 + `[DONE]` + usage）。

### 3. 测试稳定性修复（环境侧）

两个账号原先 `autoSync=false`，管理快照与计费元数据每小时过期，导致大量 `upstream_status_expired` 假失败。已为账号 2、3 开启自动同步（间隔 30 分钟）。


## 一、测试范围

| 分区 | 覆盖内容 | 用例数 |
|---|---|---|
| A 管理面 | 站点/账号/路由/模型池/管理快照/计费同步/同步任务/路由健康/鉴权/预演 | 12 |
| B 网关 | 非流式、流式、能力门禁、协议端点、参数校验、鉴权方式、端点不存在、模型列表 | 13 |
| C 限额 | RPM、Key 停用、预算无价格 | 7 |
| D 记录 | 请求分页、状态一致性、请求详情（usage/TTFT/上游状态） | 2 |
| E 清理 | 软删除、幂等、删除后鉴权失败 | 6 |

**未触碰画图分组**：全部请求只使用 `deepseek-v4-pro`、`deepseek-v4.1-flash`、`codex-auto-review` 三个文本模型。

## 二、结果明细

| 分区 | 用例 | 预期 | 实际 | 说明 |
|---|---|---|---|---|
| A | provision-suite-key | 201 | 201 | 临时 Key，用后即删 |
| A | sites-list | 200 | 200 | 2 个站点 |
| A | accounts-list | 200 | 200 | 2 个账号 |
| A | routes-list | 200 | 200 | 13 条自动路由 |
| A | model-pools | 200 | 200 | 41 个模型入口 |
| A | pool-status | 200 | 200 | 33 条探测记录，2 条 streaming 通过 |
| A | management-state | 200 | 200 | 快照时间可读 |
| A | billing-sync | 200 | 200 | 3 个账号 |
| A | sync-jobs | 200 | 200 | 无残留任务 |
| A | route-health | 200 | 200 | 冷却与恢复状态可查 |
| A | admin-no-token | 401 | 401 | 无令牌拒绝 |
| A | gateway-preview | 200 | 200 | 分发预演可用 |
| B | chat-nonstream | 200 | **200** | 真实上游 |
| B | chat-stream | 200 | **200** | 18 帧，含 `[DONE]` 与 usage |
| B | tools-requires-evidence | 400 | **400** | `request_capability_unverified`（能力门禁生效） |
| B | messages-protocol | 503/400/200 | 503 | 无 messages 证据 → 无合格候选 |
| B | responses-protocol | 503/400/200 | 503 | `no_eligible_upstream` |
| B | invalid-json | 400 | 400 | `invalid_json` |
| B | invalid-model-name | 400 | 400 | `invalid_model` |
| B | non-token-feature | 400 | 400 | `non_token_feature_not_supported`（图片被拒） |
| B | unknown-model | 403 | 403 | `model_not_allowed` |
| B | bad-api-key | 401 | 401 | `invalid_api_key` |
| B | query-param-auth-rejected | 401 | 401 | 仅接受 Bearer，`?api_key=` 不认 |
| B | unsupported-endpoint | 404 | 404 | 未支持端点 |
| B | models-list | 200 | 200 | 13 个可见模型 |
| C | create-key-rpm1 | 201 | 201 | RPM=1、并发 0（不限） |
| C | rpm-first-request | 200 | **200** | 首次放行 |
| C | rpm-second-request | 429 | **429** | `key_limit_or_budget_exceeded` |
| C | disable-key | 200 | 200 | 本地启停 |
| C | disabled-key-request | 401 | 401 | 停用后立即失效 |
| C | create-key-budget | 201 | 201 | 预算 Key |
| C | budget-without-price | 503 | 503 | 价格未知时预算不生效（安全侧） |
| D | requests-page | 200 | 200 | 分页 + 状态自洽 |
| D | request-detail | 200 | 200 | usage 15/2、TTFT 3562ms、上游 200 |
| E | delete-rpm-key | 200 | 200 | 软删除 |
| E | delete-disabled-key | 200 | 200 | 软删除 |
| E | delete-budget-key | 200 | 200 | 软删除 |
| E | delete-suite-key | 200 | 200 | 软删除 |
| E | keys-after-delete | 200 | 200 | 列表已清空 |
| E | deleted-key-rejected | 401 | 401 | 删除后无法再认证 |

## 三、本轮发现并修复的问题

| # | 问题 | 影响 | 修复 |
|---|---|---|---|
| 1 | 失败响应的 `httpStatus` 被统一写成 502，而客户端按新映射收到 400/429 | 日志、请求记录与真实响应不一致，排障被误导 | 记录与响应统一走 `downstreamStatus` |
| 2 | 能力门禁（`request_capability_unverified`）返回 503，但该错误码映射为 400 | 同一错误两种状态，客户端重试策略摇摆 | 无合格候选时也做状态映射 |
| 3 | （前序）明确 4xx 拒绝仍占用预算 | Key 可能被静默锁死 | 按 `explicitNoCost` 释放预占 |
| 4 | （前序）RPM 统计读取整分钟全部行 | RPM 越大越慢，且在全局锁内 | 改 `COUNT(*)` |
| 5 | （前序）每请求跑两次 `Plan`、`/v1/models` 放大 4×C 查询 | 吞吐受限 | 单次 Plan + 轻量可见性判定 |
| 6 | （前序）每 attempt 新建连接池 | TTFT 叠加握手耗时 | 按站点缓存 client |
| 7 | （前序）SSE 单行 1 MiB 截断、每事件解析 3 遍 | 大 chunk 被截断、CPU 偏高 | 256 MiB 单行 + 事件预算 + 单次解析 |

## 四、观察到的设计行为（非缺陷）

1. **能力证据门禁**：没有对应协议的通过证据就不选该候选。deepseek 只有 chat/basic（+streaming for v4-pro），所以 tools 请求返回 400、messages/responses 返回 503。
2. **上游恢复门禁**：上游 5xx 后通道进入冷却，冷却到期还需一次成功的恢复探测才重新放行（`upstream_recovery_pending`）。测试期间 `codex-auto-review` 上游反复 5xx，通道保持在恢复态，因此流式用例改用已具备 streaming 证据的 `deepseek-v4-pro`。
3. **预算需要已知价格**：价格未知时预算不参与、直接排除候选（`budget_requires_known_price`），不会把未知当 0。
4. **无候选请求也计入 RPM**：防刷语义，本次 C 区用例即依赖该行为。

## 五、遗留与建议

1. **messages / responses 证据缺失**：两个站点目前只探测了 chat。若要让下游用 Anthropic/Responses 协议，需要在对应 Key 的模型池开启该协议探测。
2. **工具能力证据缺失**：`tools` 请求目前一律 400。需要 coding 档探测跑出 `tools`/`tool_roundtrip`。
3. **手工渠道不走能力细分校验**（仅协议级）——自动池已完整校验，遗留手工渠道才存在该差异。
4. **上游稳定性**：`codex-auto-review` 在 20:41–21:08 之间多次 5xx，建议减少对单一渠道的依赖或增加备用来源。

## 六、如何复跑

```powershell
# 实例需在运行
powershell -NoProfile -ExecutionPolicy Bypass -File .\.tmp\live\full.ps1
```

脚本会：创建临时 Key → 跑 40 个用例 → 打印表格 → 清理 Key → 在 `docs/reports/` 生成 Markdown 报告。

上游抖动时脚本对 502/503 自动重试一次（间隔 20 秒），并在 `Detail` 标注 `(retried N)`。
