# 剩余未修复清单（截至 ee30fbc）

- 生成时间：2026-12-05 13:25（北京时间）
- 基准：`ee30fbc`（已含 P0-4/5/6/7、P1-1/2/3/6/11/12/13 修复）
- 说明：仅列**当前代码仍存在**的问题；每项附代码位置与建议

## 一、P0 剩余（3 项）

| # | 问题 | 位置 | 影响 | 建议 |
|---|---|---|---|---|
| 1 | 永久失败的模型仍固定 30 分钟重试，无指数退避、无失败上限 | `internal/persistence/modelpool.go:555`（`next := now.Add(30*time.Minute)`） | 非对话/已下线模型持续占用每日探测预算，永不自我终止 | 按连续失败次数做指数退避（30m→1h→2h→…封顶 24h），达到阈值后置 `failed` 不再重排 |
| 2 | Key 被移出分组（`group_id = null`）时视为健康 | `internal/persistence/upstream_status.go:92` | 本地旧 `balance` 计费与旧倍率继续生效，可能放行已失效 Key | 绑定 Key 的 `group_id == nil` 时返回阻塞原因（如 `upstream_group_unavailable`） |
| 3 | 表结构无 `site_id` 列与 `UNIQUE(site_id, upstream_user_id)` | `internal/persistence/sessions.go` 建表 | 唯一性仅靠代码校验，并发/直接改库可绕过 | 迁移加 `site_id` 列 + 部分唯一索引（`upstream_user_id IS NOT NULL`），保留代码校验做双保险 |

## 二、P1 剩余（11 项）

| # | 问题 | 位置 | 影响 |
|---|---|---|---|
| 4 | `tool_roundtrip` / `reasoning_tools` 只看返回的 tool-result ID 命中，不校验第二轮是否产出正文/思考，且不写 `observation` | `internal/persistence/protocol_runtime.go:73`、`:121-125` | 能力证据偏乐观；观测面板缺这类样本 |
| 5 | 已通过的 `protocol_evidence` 无半衰期主动续探 | `internal/persistence/protocol_probe.go` | 只能等过期后线上请求被拒再补探，出现周期性 400 |
| 6 | `GET /v1beta/models` 未挂载 | `internal/httpapi/server.go` 路由表 | Gemini SDK 列模型直接 404 |
| 7 | `web_search_options` 未检测；无独立多模态能力维度 | `internal/gateway/handler.go`（`textCostOnly`/`hasStateReference`） | 服务端搜索计费字段无感知；多模态仍入口一刀切 400 |
| 8 | Chat 工具外层扩展键、未知 `tool_choice` 静默丢弃 | `internal/protocol/convert.go:72-75`、`:108`、`:159`、`:216`、`:286` | 客户端自定义字段与新模式在转换后消失且无提示 |
| 9 | Gemini `toolConfig` 扩展键 / `VALIDATED` 模式被忽略 | `internal/protocol/convert.go` gemini 分支 | 工具调用模式降级，行为与上游不一致 |
| 10 | 同名并发无 ID `functionCall` 靠 `callNames[name]` 覆盖 | `internal/protocol/convert.go:305`、`:332` | 并发同名工具调用 `ToolID` 错配，回传结果串号 |
| 11 | `cache_creation_input_tokens > 0` 在流式转换末尾才失败 | `internal/protocol/convert.go:947` | 正文已发给客户端后才报错，用户看到半截响应 |
| 12 | 多端点站点的有状态续接未钉死 Turn 1 实际命中的 base URL | `internal/persistence/continuation.go`（`response_bindings` 无 base 列） | Turn 2 可能换端点，`previous_response_id` 失效 |
| 13 | `Sites.tsx` 上游 Key 列表缺上游状态/有效期/额度 | `web/src/pages/Sites.tsx` | 只能看到本地开关，无法判断上游是否可用 |
| 14 | `PoolStatus` 判 ready 不看计费/冷却；卡片文案把"受阻"说成"尚无验证" | `internal/persistence/modelpool_overview.go`、`web/src/pages/ModelPoolCard.tsx` | 误导演示状态，排障困难 |

## 三、P2 剩余（15 项）

| # | 问题 | 位置 |
|---|---|---|
| 15 | 头超时/idle 超时硬编码 60s，与路由 `TimeoutSeconds`（180–1800s）不匹配 | `internal/gateway/relay.go:53`、`:132` |
| 16 | 无候选/被拒请求也计入 RPM 窗口 | `internal/persistence/gateway.go:676`（`CountRecentAccepted` 不筛状态） |
| 17 | Chat 省略输出上限时对所有模型硬塞 `max_tokens: 4096` | `internal/gateway/handler.go:233` |
| 18 | 不存在/停用模型返回 `403 model_not_allowed`，语义不准 | `internal/gateway/handler.go` |
| 19 | Gemini 缺 `candidatesTokenCount` 时忽略 `thoughtsTokenCount` | `internal/gateway/relay.go:573`、`:585` |
| 20 | Anthropic 仅单边 `ephemeral_5m`/`ephemeral_1h` 时可能漏计缓存写入 | 未核实（需真实账单样本） |
| 21 | `Worker.Tick` 单 Key 报错中断同轮其余 Key；发网前未补查 `account.Enabled` | `internal/modelpool/worker.go:54-61` |
| 22 | 探测失败时不清空旧 `observation`（失败行仍挂历史 200 与耗时） | `internal/persistence/protocol_evidence.go` upsert 分支 |
| 23 | `editAccountToken` 对未同步的 `quota`/`expiresAt` 修改仍返回 200 | `internal/httpapi/tokenwrite.go:124` |
| 24 | `KeyPatch.validate` 值接收者 | `internal/platform/keyadmin.go:47` |
| 25 | `DetectSite` 允许跨源重定向并透传 `CustomHeaders` | `internal/platform/detect.go:36`（`CheckRedirect = nil`） |
| 26 | `ProxyURL` 含鉴权账密时明文存于 `sites.options` 并原样返回 | `internal/domain/site_options.go`、`internal/platform/site_options.go` |
| 27 | `EnableNew` 字段无生产读取点 | `internal/domain/modelpool.go:12` |
| 28 | 基础探测 `max_tokens = 32`，推理模型易因 `length` 误判失败 | `internal/modelpool/worker.go:205`、`:212` |
| 29 | 模型目录只拉 `/v1/models`，无 Anthropic/Gemini 原生目录 | `internal/platform/models.go:49` |

## 四、建议顺序

1. **协议保真（8/9/10/11/12）**：转换丢字段与续接一致性，直接影响可用性
2. **探测体验（1/5/4）**：退避、续探、终轮校验
3. **隔离收尾（2/3/7）**：分组失效、唯一约束、服务端字段
4. **界面与 P2（13/14 + 15–29）**：状态语义、超时、RPM、目录
