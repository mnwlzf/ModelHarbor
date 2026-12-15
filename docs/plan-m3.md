# 跨协议转换与调度策略补齐实施计划（M3 · Wave B）

| 项 | 内容 |
|---|---|
| 目标 | 交付成对协议桥（chat / messages / responses / gemini 之间 12 个方向）、转换链探测证据、转换受限下的规划/转发/流式/可观测，以及六种调度策略的完整实现（GAP-21、GAP-23） |
| 上位文档 | [docs/README.md](README.md)、MH-SPEC-04、MH-SPEC-05、MH-SPEC-06、MH-SPEC-10、MH-SPEC-11、MH-SPEC-13/14/15 |
| 决策记录 | [DEC-001](decisions/DEC-001-协议内核-原生直通与成对桥接.md)、[DEC-005](decisions/DEC-005-M0主链路范围.md)、[DEC-008](decisions/DEC-008-M3跨协议转换与调度策略补齐.md)；本计划新增差异见 §10 |
| 状态 | 已完成（M3 Wave B · 2026-12-15） |
| 不属于本波 | 管理快照/会话/写回（GAP-22）、管理代次（GAP-32）、ent 迁移（GAP-28）、11 维能力矩阵（GAP-04）、倍率漂移门（GAP-35）、人工释放预留（GAP-13）、Responses 续接（FR-RT-041~046）、OpenAI/Anthropic/Gemini 官方 SDK 真机验收（GAP-18） |

> 本文是**实施计划与进度**，不是需求。需求以 `docs/05`、`docs/06`、`docs/10`、`docs/13~15` 为准；
> 两者冲突时以分册为准，并按 `AGENTS.md` §9 登记差异。本波只读参考实现，不修改 `E:\zf\ModelHarbor`。

---

## 1. 范围

### 1.1 交付内容

1. **成对协议桥（FR-PROTO-013~020）**：`chat ↔ messages ↔ responses ↔ gemini` 共 12 个方向（`from != to`），
   覆盖请求、非流式响应、SSE 流式事件；成对直连转换，不引入跨协议全局 IR（内部仅用受限的包内结构做
   解码/编码，无法表达的语义**拒绝**）。
2. **转换准入（FR-PROTO-011/013/033、FR-RT-011/013）**：转换候选只在
   `route.allowConversion=true` **且**上游协议有原生支持证据 **且**该 `(客户端协议 → 上游协议)` 链有转换证据
   **且**请求体可被转换时可选；原生候选永远排在转换候选之前。
3. **转换链探测（FR-POOL-024/025/029~033）**：新增定向转换探测（不走真实请求路径），为
   `(token, model, clientProtocol, upstreamProtocol, basic)` 生成独立证据；只在路由开启 `allowConversion` 且
   该客户端协议无原生支持、上游协议有原生支持时排期。
4. **网关执行**：转换请求转发、非流式响应转换、SSE 事件驱动转换、上游 usage 计费保持原口径、转换失败
   不重放、请求详情记录 `clientProtocol → upstreamProtocol / converted / diagnosticCode`。
5. **六种调度策略完整实现（GAP-21 / FR-RT-011/014）**：`priority`、`round_robin`（分层）、`fair_share`（分层公平轮转）、
   `cost_first`（已知价 + 平滑成功率门槛）、`stable_first`（平滑成功率/样本/综合分）、`balanced`（综合分 + 站点加权轮转）；
   成功率样本来自 `proxy_attempts`，TTFT 取实报值。
6. **管理台**：请求详情展示转换与诊断码；路由设置移除「跨协议转换尚未实现」的过期提示；预演/原因码补齐
   新原因；运行时页展示转换探测与证据。

### 1.2 明确不做（登记为差距，见 §10）

| 项 | 原因 |
|---|---|
| 跨协议转换承载服务端工具（`web_search` 等 provider tool） | 成对桥只承载函数工具；原生路径仍原样透传（FR-PROTO-017 不变） |
| 结构化输出（`response_format`/`json_schema`）跨协议转换 | 各协议形状不可无损表达；明确拒绝（`protocol_conversion_unsupported`） |
| 签名/加密思考、Gemini thought 跨协议转换 | 规范明确拒绝（FR-PROTO-016） |
| 音频/视频/文件/PDF 跨协议转换 | 明确拒绝（`media_conversion_unsupported`）；内联图片按 §2 支持 |
| `parallel_tool_calls` 等专属开关跨协议 | 白名单外字段拒绝，不静默丢弃 |
| Responses 续接、`store=true`、`conversation`、后台任务 | 仍按 FR-PROTO-031/045 明确拒绝 |
| Gemini 原生探测默认开启 | 默认探测协议仍是 `chat/messages/responses`；可显式配置 |
| 真实上游/固定客户端验收 | 人工项（GAP-18）；本波只做本地 mock 与单测 |
| 能力矩阵 11 维、管理快照、ent、漂移门 | 各自独立波次（GAP-04/22/28/35） |

---

## 2. 转换规则（`internal/protocol` · T1/T2）

### 2.1 对外 API（冻结；T1 实现请求/响应，T2 实现流式）

```go
// internal/protocol/convert.go（T1）
type ConversionError struct {
    Code   string // 稳定细码，见 §2.3
    Media  bool   // true 仅 media_unsupported
    From, To Kind
    Detail string // 仅供诊断/日志，不含用户数据
}
func (e *ConversionError) Error() string
func AsConversionError(err error) (*ConversionError, bool)

// SupportedConversion 报告 from→to 是否存在桥；from==to 返回 true；四个协议之间 12 个方向全部返回 true。
func SupportedConversion(from, to Kind) bool

// ConvertRequest 把下游 from 协议请求体转换为上游 to 协议请求体，model 写为 upstreamModel。
// from==to 时不得重编码：返回仅改写 model 的原体（保证原生路径字节不变，DEC-001 D2）。
func ConvertRequest(from, to Kind, body []byte, upstreamModel string) ([]byte, error)

// ConvertResponse 把上游 from 协议响应体转换为下游 to 协议响应体，公开模型名写为 publicModel。
func ConvertResponse(from, to Kind, body []byte, publicModel string) ([]byte, error)
```

```go
// internal/protocol/convert_stream.go（T2）
type StreamConverter interface {
    // Push 消费一个完整的上游 SSE 事件块：若干 event:/data:/id:/retry:/注释行，
    // 行以 \n 连接、不含结尾空行；返回要写给客户端的完整 SSE 帧（每帧以 "\n\n" 结尾）。
    Push(rawEvent []byte) ([][]byte, error)
    // End 在上游正常结束（EOF 或 [DONE]）后调用一次，返回收尾帧；幂等。
    End() ([][]byte, error)
}
func NewStreamConverter(from, to Kind, publicModel string) (StreamConverter, error)
```

- `[DONE]` 由网关识别，**不喂**给 `Push`；`messages` 的 `message_stop`、`responses` 的
  `response.completed/incomplete` 等终止事件**会**喂给 `Push`；`End()` 必须补齐客户端协议的终止帧
  （chat 的 `data: [DONE]` 只出现一次；gemini 无终止事件）。
- 流式转换器是**单向单状态机**（DEC-001 D1：不双跳）；每个客户端协议只有一种错误事件形状（FR-PROTO-020）。
- 公开模型名写入全部响应/事件中的模型字段（chat/messages 的 `model`，responses 的 `response.model`，gemini 的 `modelVersion`）。

### 2.2 语义与字段（FR-PROTO-015/016/019）

| 能力/字段 | 方向 | 规则 |
|---|---|---|
| system / instructions | 全部 | chat 的 `system`/`developer` 消息、messages 的 `system`、responses 的 `instructions` 与 `role=system/developer` 输入、gemini 的 `systemInstruction` 互转；多条系统文本用 `\n` 拼接 |
| 多轮 user/assistant | 全部 | 文本内容互转；空的 assistant 消息保留为占位文本（仅当原请求为空内容时），不丢轮次 |
| 函数工具声明 | 全部 | chat `tools[].function` ↔ messages `tools[]`（`input_schema`）↔ responses `tools[]`（`parameters`、`strict`）↔ gemini `functionDeclarations`；只支持 `type=function` 类工具 |
| 工具调用 | 全部 | chat `tool_calls`、messages `tool_use`、responses `function_call`、gemini `functionCall` 互转；`arguments` 为 JSON 字符串 ↔ 对象；非法 JSON → 拒绝（`tool_arguments_invalid`） |
| 工具结果 | 全部 | chat `role=tool`、messages `tool_result`、responses `function_call_output`、gemini `functionResponse` 互转；缺少调用 ID 时按协议生成稳定 ID 并在结果处引用 |
| `tool_choice` | 全部 | `auto` / `none` / `required`（messages `any`、gemini `ANY`） / 指定函数；其余约束（`allowed_tools`、`VALIDATED`、`parallel_tool_calls` 等）拒绝 |
| 生成参数 | 全部 | `max_tokens`（chat `max_completion_tokens`/responses `max_output_tokens`/gemini `maxOutputTokens`）、`temperature`、`top_p`、`stop`（messages `stop_sequences`、gemini `stopSequences`）互转；**`stop` 到 Responses 目标拒绝**（Responses API 无该参数，`unsupported_semantics`，不静默丢弃）；其余采样参数不在白名单 → 拒绝 |
| 明文思考 | chat ↔ messages ↔ responses | chat `reasoning_content`、无签名 messages `thinking`、responses `reasoning.summary` 明文互转；签名/加密/红acted/Gemini thought → 拒绝（`reasoning_unsupported`） |
| 内联图片 | 全部 | data URL（base64）在 chat `image_url`、messages `image`（base64 source）、responses `input_image`、gemini `inlineData` 间互转；URL 外链 / 非 data URL → 拒绝（`media_unsupported`）；图片在 system 消息中 → 拒绝；仅响应侧不回传图片 |
| 结构化输出 | 全部 | 拒绝（`unsupported_semantics`） |
| 服务端工具/provider tool | 全部 | 拒绝（`unsupported_semantics`）；原生路径不受影响 |
| `cache_control` | 全部 | 请求侧出现即拒绝（`unsupported_semantics`）；usage 侧缓存读写计数照常映射（`cache_usage_unrepresentable` 仅当上游给了目标协议无法表达的缓存写入语义） |
| 流式 | 全部 | 文本增量、思考增量、工具调用增量、usage、终止原因、错误；语义不可表达时 `Push` 返回 `ConversionError`（网关按 §5 处理） |
| 未知/扩展字段 | 全部 | **白名单解码**：非空且不在允许集合内的字段 → 拒绝（`unsupported_semantics`），不静默丢弃（FR-PROTO-014） |

> 字段白名单（顶层）：
> - chat：`model, stream, messages, temperature, top_p, max_tokens, max_completion_tokens, stop, tools, tool_choice, stream_options, reasoning_effort?`（`reasoning_effort` 不在本波转换白名单，出现即拒绝）；
> - messages：`model, stream, max_tokens, temperature, top_p, stop_sequences, system, messages, tools, tool_choice, thinking?`（**仅无签名明文 thinking 块允许；`thinking` 请求参数拒绝**）；
> - responses：`model, stream, input, instructions, max_output_tokens, temperature, top_p, tools, tool_choice, store`（仅允许 `store=false`/缺省；`store=true` → 拒绝）；
> - gemini：`contents, systemInstruction, generationConfig, tools, toolConfig`（`generationConfig` 仅允许 `maxOutputTokens, temperature, topP, stopSequences`；`toolConfig` 仅允许 `functionCallingConfig` 的 `AUTO/NONE/ANY`）。

### 2.3 `ConversionError.Code` 与诊断码（FR-PROTO-014）

| Code | 含义 | 网关诊断码（`attempt.data.diagnosticCode`） |
|---|---|---|
| `media_unsupported` | 媒体/图片不可转换 | 请求侧 `request_conversion_media_unsupported`；响应侧 `upstream_response_conversion_failed` |
| `reasoning_unsupported` | 签名/加密/红acted 思考或 Gemini thought | 响应侧 `upstream_response_conversion_unsupported_reasoning` |
| `tool_arguments_invalid` | 工具参数非法 JSON | 响应侧 `upstream_response_conversion_invalid_tool_arguments` |
| `cache_usage_unrepresentable` | 缓存用量无法表示 | 响应侧 `upstream_response_conversion_cache_usage_unrepresentable` |
| `terminal_state_unsupported` | 终止原因无法映射 | 响应侧 `upstream_response_conversion_terminal_state_unsupported` |
| `unsupported_semantics` | 其它不可表达语义/字段 | 响应侧 `upstream_response_conversion_unsupported_semantics` |
| `invalid_request` / `invalid_response` | 报文非法 | 响应侧 `upstream_response_conversion_invalid_response` |
| 其它 | 兜底 | 响应侧 `upstream_response_conversion_failed` |

- 请求侧任何 `ConversionError` 映射为候选原因 `media_conversion_unsupported`（`Media=true`）或
  `protocol_conversion_unsupported`；不发起上游调用。请求侧诊断码为 `request_conversion_<code>`，
  未知/偏离白名单的细码兜底 `request_conversion_failed`（`web/src/locales/<lang>/errors.json` 已登记）。
- 诊断码只进尝试记录与日志，不进客户端错误信封；客户端只看到稳定 `errorCode`。

---

## 3. 转换链证据与探测（`internal/modelpool` · T5）

### 3.1 证据身份（FR-POOL-024）

- 原生证据：`(token, model, P, P, basic) = supported`（现有，不变）。
- 转换证据：`(token, model, C, P, basic) = supported`，`C != P`，`source = conversion_probe` 或 `runtime`；
  通过=永久（`valid_until=2100-01-01`）；明确拒绝（400/404/405/422/响应不可转换）=`unsupported`，
  `valid_until = now + 24h`；账号/传输类失败不写链证据（只退避重试）。
- **不能用原生通过推断转换通过**；也不能用 `C→P` 通过推断 `C→Q` 或 `P→C`。

### 3.2 排期规则（仅按需）

- 触发条件：存在路由 `route.Name == model` 且 `route.settings.allowConversion == true`，且该路由有
  `channel.tokenId == token` 的渠道；该 `(token, model)` 的原生支持集合 `S` 非空。
- 对每个客户端协议 `C ∈ {chat, messages, responses, gemini}` 且 `C ∉ S`，对每个 `P ∈ S`、`P != C`：
  若不存在受支持的转换证据 `(C, P, basic)` 且没有未来 24h 内到期的失败证据，则确保
  `model_pool_conversion_probes` 有一行 `pending`。
- 已开启 `allowConversion` 的模型才探测；不开启不花探测预算。关闭后已有行保留（不删证据）。
- 每 Key 每轮（`RunOnce`/`RunFirstOnce`）仍最多 1 件工作：原生探测优先，其次转换探测；
  四档：manual > recovery（failed/retry 且 `next_at` 到期）> discovery（pending）；conversion 探测不占
  `discoveryDailyLimit`，但占同源 probe 预算（`kindProbe`）、站点闸门、账号退避与工作租约。
  **manual 档合并顺序（实施口径）**：原生 pending/失败到期 → 转换 pending/失败到期 → 原生已通过复审
  （原生未测行的旧顺序保留，以不破坏 M2 billing e2e）；即 manual 窗口内转换探测不会被原生已通过复审饿死。
  非 manual 档：原生 recovery > 原生 revalidation > 原生 discovery；原生无工作时转换 recovery > discovery。
- 排期证据模型键用 `channel.UpstreamModel`（空则 `route.Name`；自动生成路由两者相同），与规划器
  facts 按 `channel.UpstreamModel` 查证据保持一致。
- 新表 `model_pool_conversion_probes`（Lead 建）：`(token_id, model, client_protocol, upstream_protocol)` 主键，
  `status(pending|passed|failed|retry), tested_at, next_at, fail_count, error_code`。

### 3.3 探测执行

- 复用挑战请求（`buildProbeRequest`）生成 `C` 协议的最小请求体；用 `ConvertRequest(C, P, body, model)` 得到
  上游 `P` 协议体；按 `P` 的路径/头发送；2xx 且 `ConvertResponse(P, C, respBody, model)` 成功且
  `probeBodyHasContent(C, converted)` 为真 → 通过。
- 失败归因沿用三分类：401/403/429 → account（不写链证据，账号退避 15m）；5xx/网络/超时 → transport
  （退避阶梯，不写链证据）；400/404/405/422、2xx 但响应不可转换/为空 → model（写 `unsupported` 链证据 24h，
  行 `failed`，`next_at=+24h`）；404/405 不再给 30 天（那是原生端点不存在的语义）。
- 探测事件：写 `model_pool_probe_events`，`protocol=P`、`client_protocol=C`（新列，旧库幂等 ALTER）；
  通过/失败都写事件与决策，正文与凭证不落库（FR-POOL-013）。
- 转换探测通过**不**调用 `OnPassed`（不建路由/渠道；渠道的 `protocols` 仍只表示原生支持集合）。

---

## 4. 规划与调度（`internal/routing` · T3）

### 4.1 输入契约

```go
// internal/routing/contract.go
type Input struct {
    Key            domain.KeyPolicy
    KeyID          int64
    Model          string
    ClientProtocol string
    InputTokens    int64
    OutputTokens   int64
    RequestBody    []byte          // 真实请求体（预演可缺省）；用于转换可行性判定
    Attempted      map[string]bool // key = domain.CandidateKey(channelID, upstreamProtocol)
    BusyTokens     map[int64]bool  // 并发已满（FR-RT-029）
    TokenInflight  map[int64]int   // 上游 Key 在途数（balanced 负载项；预演可缺省）
    Now            time.Time
}
```

- `domain.CandidateKey(channelID int64, upstreamProtocol string) string`（Lead 提供，`"<id>/<protocol>"`）。
- `domain.Candidate` 新增可解释字段：`samples`、`successRate`、`averageTtftMs`（`omitempty`；`score` 已有）。

### 4.2 候选生成（每个渠道）

1. 先做渠道级硬过滤（顺序沿用 MH-SPEC-05 §4.3：Key 状态、路由授权/启停、渠道停用、三级启停、模型手动禁用、
   来源、订阅/计费、已尝试、倍率窗口、目录可用性、价格/预算、并发、冷却）。渠道级任一失败 → 该渠道只产出一条
   被排除候选（与现有行为一致），不展开协议路径。
2. 渠道的**上游协议集合** `U`：`settings.protocols` 非空取它；否则 `settings.protocol` 非空取单元素；都空取 `[client]`。
3. **原生路径**：`client ∈ U` 且原生证据 `(token, model, client, client, basic)` 有效 → 可用。
4. **转换路径**：仅当 `route.settings.allowConversion == true`。对每个 `P ∈ U`、`P != client`：
   - 原生证据 `(token, model, P, P, basic)` 必须有效（上游确实会说 P）；
   - 转换证据 `(token, model, client, P, basic)` 必须有效（`supported` 且在有效期）；
   - `protocol.SupportedConversion(client, P)` 为真；
   - `RequestBody` 非空时，`protocol.ConvertRequest(client, P, body, upstreamModel)` 必须成功；
   - 全部满足 → 可用转换路径（`upstreamProtocol=P`, `converted=true`）。
5. **候选产出**：
   - 有 ≥1 条可用路径 → 每条可用路径各产出一条 `eligible` 候选（原生路径在前，转换路径按 `U` 顺序）；
     路径间同一渠道共享其它字段。
   - 无可用路径 → 只产出一条被排除候选，原因按优先级：`media_conversion_unsupported` >
     `evidence_failed`（存在有效但为 `unsupported` 的转换证据）> `protocol_conversion_unsupported`；
     若 `allowConversion=false` 且 `client ∉ U` → `protocol_conversion_unsupported`。
   - 原生候选的 `upstreamProtocol=client`、`converted=false`；转换候选 `upstreamProtocol=P`、`converted=true`。
6. `already_attempted` 按 `domain.CandidateKey(channel.ID, path.upstreamProtocol)` 判定。

### 4.3 排序（FR-RT-011/012/013/014）

- 分层：`eligible` 先按 **原生层 / 转换层**（FR-RT-013：原生层全部不可用才用转换层），层内按
  `priority` 升序分层，层内再应用策略；`blocked` 稳定排在最后（`priority` 升序、`channelId` 升序）。
- 策略（层内）：
  - `priority`：稳定顺序（priority 升序、channelId 升序）。
  - `round_robin`：按站点 → 账号 → 上游 Key 分层轮转；每层一个进程内游标，**每次 Plan 每个相关游标前进一次**
    （与现有 `RoundRobin` 一样按路由隔离）。
  - `fair_share`：与 `round_robin` 相同的站点/账号公平轮转；**不按 Token 或消费均摊**（FR-RT-011）。
  - `cost_first`：准入附加门槛（在候选生成阶段判定）：`EstimatedMicro == nil` → `cost_requires_known_price`；
    平滑成功率 `< 0.90` → `cost_reliability_below_floor`。层内按 `EstimatedMicro` 升序，同价按 `SuccessRate` 降序。
  - `stable_first`：`SuccessRate` 降序 → `Samples` 降序 → `Score` 降序。
  - `balanced`：`Score = 0.5·SuccessRate³ + 0.25·costScore + 0.10·latency + 0.15·max(0, 1-load)`；
    其中 `costScore = 0.4`（未知价）或 `1/(1+EstimatedMicro/20000)`；`latency = 0.5`（无 TTFT）或
    `1/(1+AverageTTFTMs/1000)`；`load = TokenInflight[token]/concurrency`（上限>0 时，否则 0）。
    站点级平滑加权轮转（权重 = `max(Score × max(0.1, weight))`，固定点 ×1000，按路由保存信用）；
    选定站点后账号轮转；站点内按 `Score` 降序、同分按稳定顺序。
  - Key 级覆盖（FR-RT-019）仍优先于路由策略。
- 统计口径（`internal/persistence/route_stats.go`，T3；`Store.ChannelHistoryStats(ctx, channelID, limit)`）：
  - 取该渠道最近 `limit=50` 条尝试（`proxy_attempts` 联合 `proxy_requests` 按 `started_at DESC, attempt id DESC`），
    解析 `data`；按候选的 `(upstreamProtocol, upstreamModel)` 过滤。
  - 计入：`succeeded`（成功）；`outcome_unknown`（失败）；`failed` 且 `errorClass ∈ {network, timeout, upstream_error, invalid_response}`。
  - 不计入：`auth/rate_limit/protocol_unsupported/upstream_rejected/credential/capacity/cancelled/storage`（渠道级/本地原因）。
  - `SuccessRate = (success + 19) / (total + 20)`（冷启动先验 19/20；FR-RT-011）；`AverageTTFTMs` 只取 `ttftMs > 0`；
    `Samples = total`。
- `all_cooling_fallback`（FR-RT-018）保持不变：无 eligible 时在 `cooldown_active` 候选中取最健康者，
  `degraded=true`。

### 4.4 预演（FR-RT-010/020）

- `POST /routes/{id}/gateway-preview` 增加可选字段 `body`（任意 JSON 对象，即客户端协议请求体）；
  提供时按真实请求同一套算法做转换可行性判定，缺省时只按协议对/证据判定。
- 预演返回的候选含 `upstreamProtocol`、`converted`、`reason`、`score`、`successRate`、`samples`、`averageTtftMs`。

---

## 5. 网关执行（`internal/gateway` · T4）

1. **规划输入**：`RequestBody=meta.body`、`Attempted=map[string]bool`（`domain.CandidateKey`）、
   `TokenInflight`（`Capacity.TokenInflight` 按 token 汇总，新增 `Capacity.TokenLoads()`）。
2. **候选选择**：`nextCandidate` 按候选顺序取第一个 `eligible`/`all_cooling_fallback` 且未尝试；
   **不再跳过 `converted`**（原生优先由规划器排序保证）。每次请求每个 `(channel, upstreamProtocol)` 最多一次。
3. **请求构造**：
   - 原生：`protocol.RewriteModel` 原样转发（字节不变，DEC-001 D2）。
   - 转换：`protocol.ConvertRequest(clientKind, upstreamKind, meta.body, cand.UpstreamModel)`；
     `upstreamKind` 取 `cand.UpstreamProtocol`（空则 `clientKind`）。
     请求头：`Content-Type: application/json`；`Accept` 按流式；协议协商头沿用白名单（FR-PROTO-002）；
     `upstreamKind == messages` 且缺少 `anthropic-version` 时补 `2023-06-01`（原生 messages 路径缺头时同样补，
     不改变 body 字节）。
     路径：`upstreamPath(upstreamKind, cand.UpstreamModel, meta.stream)`。
     **流式 usage**：`converted && meta.stream && upstreamKind == chat` 时，对转换后的上游请求体副本合并
     `stream_options.include_usage=true`（保留已有其它键）；原生 chat 路径不注入（保持客户端语义与字节不变），
     非流式与 messages/responses/gemini 上游不注入。目的：chat 上游流式默认不报 usage，转换流式会长期
     `settled=nil` 占预留（FR-RT-028/036）。
     **Gemini 源 stream 载体**：Gemini 的流式标记在路径上；网关只在转换路径的请求体副本注入可选布尔
     `stream` 供转换器编码目标协议体（`internal/protocol` 对 gemini 源接受该可选字段）；原生 `meta.body` 不变。
   - 请求侧转换失败（规划器已校验但兜底）：未发往上游 → 记一条 `failed` 尝试
     （`errorCode=protocol_conversion_unsupported`/`media_conversion_unsupported`，`diagnosticCode=request_conversion_<code>`），
     返回 `final=false` 换候选（未执行，安全）。
4. **非流式响应**：
   - `usage := protocol.UsageFromResponse(upstreamKind, body)` → `settle(cand, usage)`（口径不变，FR-RT-035）；
   - 转换：`out := protocol.ConvertResponse(upstreamKind, clientKind, body, meta.model)`；
   - 转换失败：不重放；`settled = settle(cand, usage)`（可能已知也可能 `nil`）；请求状态 `outcome_unknown`；
     写客户端错误信封 `502` + `protocol_conversion_unsupported`（`media` 不适用于响应侧，统一为 protocol_conversion_unsupported）；
     尝试记录 `status=outcome_unknown`、`errorCode=protocol_conversion_unsupported`、
     `errorClass=invalid_response`、`diagnosticCode=upstream_response_conversion_*`。
5. **流式响应（转换路径）**：
   - 逐事件读取（按空行切分；单行/单事件/总字节上限沿用 FR-RT-029）；`[DONE]` 不喂转换器；
     上游错误事件 → 不再喂转换器，写一条客户端协议的 `StreamErrorEvent(client, upstream_request_rejected)`，
     状态 `failed`、`settled` 按 usage（缺失则 `nil`），`sawError=true`；
   - 其它事件：`frames, err := conv.Push(rawEvent)`；`err != nil` → 已提交，写客户端
     `StreamErrorEvent(client, protocol_conversion_unsupported)`，状态 `outcome_unknown`，
     `settled=settle(cand, usage)`，记录 `diagnosticCode`；不得重放；
   - 每帧写入并 flush；`usage` 用 `protocol.UsageFromSSE(upstreamKind, rawEvent)` 累积；
   - 结束后 `conv.End()` 写收尾帧；上游终止标记判定沿用上游协议（chat `[DONE]`、messages `message_stop`、
     responses `response.completed/incomplete`、gemini 以 EOF 为准）；缺失终止标记 → 断流（`outcome_unknown`，错误事件）。
   - 客户端断开：同现有（`cancelled`，不重放，保留预留）。
6. **证据与流量**：
   - 转换路径成功（非流/流式均含）→ 写 `(token, model, client, upstream, basic)=supported`，`source=runtime`，
     永久有效（真实流量证据，FR-POOL-024/026）；写失败只记日志，不影响响应。
   - `touchTraffic` 的 protocol 记 `upstreamKind`（流量新鲜期按 Key 聚合）。
   - 404/405：记**上游协议**不支持证据 `(token, model, upstream, upstream, basic)=unsupported`，
     30 天，不冷却，换候选（`recordUnsupportedEvidence` 改按 `upstreamKind`）。
7. **请求详情**：`AttemptData` 写 `clientProtocol=clientKind`、`upstreamProtocol=upstreamKind`、
   `converted`、`diagnosticCode`；请求整体 `data.protocol` 仍是客户端协议。
8. **错误码**：无可用候选时，若候选原因含 `media_conversion_unsupported` → 媒介码；含
   `protocol_conversion_unsupported`/`evidence_failed` → `protocol_conversion_unsupported`；否则
   `no_eligible_upstream`（`cost_*` 原因归 `no_eligible_upstream`）。`messageFor` 补新原因文案不泄漏细节。

---

## 6. 接口与数据

### 6.1 数据（Lead 在 T0 落定 `internal/persistence/schema.go`）

- 新表 `model_pool_conversion_probes`（§3.2）。
- `model_pool_probe_events` 增列 `client_protocol TEXT NOT NULL DEFAULT ''`（旧库 `ensureColumns` 幂等补列）。
- 不新增计费相关表；`billing_*` 口径不变（转换尝试仍按上游 usage 结算与对账）。
- `proxy_attempts.data` 增字段 `diagnosticCode`（JSON，无需改列）；`Candidate` 增 `samples/successRate/averageTtftMs`。

### 6.2 接口

- `POST /api/v1/admin/routes/{id}/gateway-preview`：请求增可选 `body`（§4.4）；响应候选字段自动带新字段。
- `GET /api/v1/admin/probe-flow/overview`：增 `conversion: {total, passed, pending, failed, retry}`；
  `evidence.total/supported/unsupported` 现有口径已含转换证据。
- `GET /api/v1/admin/probe-flow/timeline`：事件项增 `clientProtocol`（原生事件为空/缺省）。
- `POST /api/v1/admin/routes/{id}/gateway` 等路由设置接口：`allowConversion` 已存在，语义由"仅记录不可用"改为真实生效。
- 无新增管理端点；无新增环境变量。

### 6.3 错误码与原因码登记（docs/10 §5）

- 候选原因新增：`cost_requires_known_price`、`cost_reliability_below_floor`（FR-RT-014）。
- 诊断码：§2.3（进 `attempt.data.diagnosticCode`，不进错误信封）。
- 网关错误码沿用：`protocol_conversion_unsupported`、`media_conversion_unsupported`、`no_eligible_upstream`。
- 管理面错误码不变。

---

## 7. 管理台（`web/src` · T6）

- **路由设置**（`/routing`）：移除 `m0LimitConversion`（"跨协议转换尚未实现"）过期提示；`allowConversion`
  说明改为"需要探测证据与请求可转换；原生优先"；六策略说明与实现一致（`fair_share` 不按 Token 均摊等）。
- **预演**（`RouteEligibilityPreview`）：展示 `converted` 标签、`client → upstream`、新原因码本地化；
  文案说明转换候选依赖转换证据。
- **请求详情**（`RequestDetailDrawer`）：尝试行展示 `client → upstream`、`converted` 标记与
  `diagnosticCode`（未知/空不显示）；候选表展示新原因码与 `successRate/samples`（可选，缺省不显示）。
- **运行时页**（`/runtime`）：概览增转换探测计数（总/通过/待/失败/重试）；时间线事件带
  `clientProtocol` 时显示 `client → upstream`。
- 所有文案进 `locales/<lang>/{common,routing,runtime,traffic,status}.json`（`zh-CN` 源、`en-US` 完整、`pseudo` 自动）；
  禁止 TS/TSX 写 CJK、内联 style、颜色字面量、Tailwind 任意值。
- `web/tests/` 增纯函数/标签映射测试；`scripts/browser-smoke.mjs` 走查更新（如运行时页/请求详情）。

---

## 8. 任务拆分、写入范围与验收

| 任务 | 负责人 | 写入范围（互不重叠） | 验收 |
|---|---|---|---|
| T0 契约/域/表/迁移/计划 | Lead | `docs/plan-m3.md`、`docs/decisions/DEC-008-*.md`、`internal/domain/{types,conversion}.go`(+test)、`internal/persistence/schema.go`、`internal/persistence/schema_m3_test.go`、`internal/app/app.go` | `go build ./internal/domain ./internal/persistence ./internal/app`；旧库迁移测试 |
| T1 转换内核：请求/响应 | proto-core | `internal/protocol/convert.go`、`convert_request.go`、`convert_response.go`、`convert_media.go`、`convert_common.go`、`convert*_test.go`（**不含** `convert_stream*.go`） | `go test ./internal/protocol`；12 方向请求/响应契约；白名单拒绝；模型名回写；`from==to` 字节不变 |
| T2 流式转换 | proto-stream2（原 proto-stream 因上下文耗尽未产出，任务释放后由接替者完成） | `internal/protocol/convert_stream.go`、`convert_stream_*.go`、`convert_stream*_test.go` | `go test ./internal/protocol`；12 方向 SSE 事件映射；终止帧唯一；usage/思考/工具/错误；`End` 幂等 |
| T3 规划器：转换候选 + 六策略 | planner | `internal/routing/**`、`internal/persistence/route_stats.go`(+test)、`internal/httpapi/routeapi/routes.go`、`internal/httpapi/routeapi/api_test.go`（仅预演相关） | `go test ./internal/routing ./internal/persistence ./internal/httpapi/routeapi`；原生优先、证据门槛、同渠道协议回退、六策略排序与原因码、预演带/不带 body |
| T4 网关转换执行 | gateway | `internal/gateway/**`（含 `capacity.go` 新 `TokenLoads`） | `go test ./internal/gateway`；非流/流式转换、失败不重放、证据写入、诊断码、attempt 字段、原生路径字节不变 |
| T5 转换链探测与证据 | probe | `internal/modelpool/**`、`internal/persistence/conversion_probe.go`(+test)、`internal/persistence/probe.go`、`internal/persistence/probe_billing.go`、`internal/httpapi/routeapi/probeflow.go`(+test)、`internal/mockupstream/**`（仅必要处） | `go test ./internal/modelpool ./internal/persistence ./internal/httpapi/routeapi ./internal/mockupstream`；按需排期、四档、失败分类、证据写入、事件 `client_protocol` |
| T6 管理台 | frontend | `web/src/**`、`web/tests/**`、`scripts/browser-smoke.mjs`（仅必要处） | `cd web && npm run check`、`npm run build`；`node scripts/check-spec.mjs --code web/src` |
| T7 集成/e2e/文档/提交 | Lead | `internal/e2e/**`、`internal/app/**`、`docs/**`、`README.md`、`scripts/**` | `.\scripts\verify.ps1`、`.\scripts\e2e.ps1`、`.\scripts\smoke.ps1`、`.\scripts\web-smoke.ps1`、`node scripts/check-spec.mjs --strict`；中文 Conventional Commit |

**约束**：子智能体不改 `internal/app/app.go`、`internal/domain/**`、`internal/persistence/schema.go`、`docs/**`、
`E:\zf\ModelHarbor`；跨范围需要改动时在交付说明里列出，由 Lead 合入。共享文件（如 `internal/protocol` 包内
不同文件）按上表文件名切分；包内辅助函数用文件前缀（T1 `cv*`，T2 `st*`）避免重名。工作区并发开发时
其它包可能短暂编译不通过：只构建/测试自己的包，不修改别人的文件，契约缺失时先报告。

---

## 9. 验收命令

```powershell
.\scripts\go.ps1 test ./internal/protocol ./internal/routing ./internal/gateway ./internal/modelpool ./internal/persistence ./internal/e2e -count=1
.\scripts\go.ps1 vet ./...
node scripts/check-spec.mjs --code internal
node scripts/check-spec.mjs --code web/src
cd web; npm run check; npm run build
.\scripts\e2e.ps1            # 含转换 e2e：chat-only 上游 + 路由开启转换 + 转换探测 + /v1/messages 非流/流式
.\scripts\smoke.ps1
.\scripts\web-smoke.ps1
.\scripts\verify.ps1
```

e2e（Lead）至少断言：

- 只支持 chat 的 mock 上游（messages/responses 返回 404）：原生探测后 `messages` 请求在未开转换时返回
  `protocol_conversion_unsupported`；开启 `allowConversion` 并跑转换探测后，`/v1/messages` 非流式与流式均成功，
  响应形状为 messages、模型名为公开名、尝试记录 `converted=true`、`upstreamProtocol=chat`；
- 带签名思考的 messages 请求 → 转换不可用，返回 `protocol_conversion_unsupported` 且**不发往上游**；
- 请求详情/`/probe-flow/timeline` 可见转换信息；
- 转换成功写入 runtime 证据（`protocol_evidence (token, model, messages, chat, basic)` 为 supported）。

单测覆盖：12 方向请求/响应/流式；白名单拒绝；原生优先与转换回退；六策略排序与原因码；统计口径；
转换探测排期/四档/失败分类；网关非流/流式/断流/错误事件/不重放/证据；迁移幂等。

---

## 10. M3 计划内差异登记（汇总到 docs/11 §4）

| 编号 | 差异 | 处置 |
|---|---|---|
| GAP-M3-01 | 跨协议转换不承载服务端工具/pro 工具与结构化输出；白名单外字段拒绝 | 按 FR-PROTO-014 保真优先；原生路径仍透传（FR-PROTO-017）；在 06/11 标注 |
| GAP-M3-02 | 转换链证据来自定向基础对话探测 + 真实流量；不覆盖工具/思考/图片专链证据（只能由真实流量补充） | 记录为部分实现；11 登记 |
| GAP-M3-03 | 服务端原生不支持的协议（Gemini）默认不探测，需显式配置 `protocols`；否则只能作为客户端协议转换 | 沿用 FR-POOL-029；文档说明 |
| GAP-M3-04 | `balanced` 的负载项只用 Token 在途/并发上限；账号级并发（FR-UP-039）与首响应时间样本缺失时为默认值 | 明确公式；11 登记 |
| GAP-M3-05 | 预演不带 `body` 时只做协议对/证据判定，不校验具体字段可转换性 | 页面注明；带 `body` 时与真实一致 |
| GAP-M3-06 | 同渠道转换回退依赖规划器一次产出多路径候选；跨请求的协议不可用证据仍由 404/405 写入（30 天） | 按 FR-POOL-032 实现；边界见 05/06 |
| GAP-M3-07 | 未做真实 OpenAI/Anthropic/Gemini SDK 与固定客户端验收 | 人工项（GAP-18）；模拟层通过不替代真机 |

---

## 11. 进度看板

| 任务 | 状态 | 证据 |
|---|---|---|
| T0 契约/域/表/迁移/计划 | ✅ 完成 | 本文件、DEC-008、`internal/domain/{types,conversion}.go`、`internal/persistence/{schema,store}.go`、`schema_m3_test.go` |
| T1 转换内核（请求/响应） | ✅ 完成 | `internal/protocol/convert{,_common,_media,_request,_response}.go` + `convert_request_test.go`/`convert_response_test.go`；`go test ./internal/protocol` 全绿 |
| T2 流式转换 | ✅ 完成 | `internal/protocol/convert_stream{,_chat,_messages,_responses,_gemini}.go` + `convert_stream_test.go`；12 方向文本/工具/思考/usage/终止/拒绝矩阵 |
| T3 规划器：转换候选 + 六策略 | ✅ 完成 | `internal/routing/{contract,planner,strategies,stats}.go`、`planner_m3_test.go`、`strategies_test.go`、`internal/persistence/route_stats.go`(+test)、`routeapi/routes.go`(+`api_test.go`)；预演 `Preview=true` 不推进游标 |
| T4 网关转换执行 | ✅ 完成 | `internal/gateway/{relay,gateway,capacity,errors}.go`、`conversion_test.go`、`capacity_test.go`；`include_usage` 注入与诊断码映射 |
| T5 转换链探测与证据 | ✅ 完成 | `internal/modelpool/{maintain,worker,probe}.go`、`conversion_probe_test.go`、`internal/persistence/conversion_probe.go`(+test)、`probe.go`/`probe_billing.go`、`routeapi/probeflow.go`(+test) |
| T6 管理台 | ✅ 完成 | `web/src/features/{routing,requests,runtime}/**`、`web/src/lib/{protocol-chain,candidate-display}.ts`、`web/src/features/{requests/attempt-display,runtime/probe-display}.ts`、`web/tests/conversion.test.ts`、locales；`npm run check` 47 测试、`npm run build` 通过 |
| T7 集成/e2e/文档/提交 | ✅ 完成 | `internal/e2e/conversion_test.go`、`docs/{04,05,06,10,11,README,plan-m3,plan-mainline,decisions/README}`、`README.md`；`verify/e2e/smoke/web-smoke` 与 `check-spec --strict` 通过 |

## 12. 交付口径细化与偏差（实施后回填）

以下细化不改变需求编号，已在代码/测试与文档中固化；与上文有出入处以本节为准，并同步到 `docs/05`、`docs/06`、`docs/10`、`docs/11`。

1. **请求侧诊断码**：所有请求侧 `ConversionError` 映射 `request_conversion_<Code>`；非 `ConversionError` 兜底
   `request_conversion_failed`（防御性路径；`errors.json` 已登记全部 16 个诊断码）。`media_unsupported`
   （`Media=true`）映射 `errorCode=media_conversion_unsupported`，其余请求侧 `protocol_conversion_unsupported`。
2. **响应侧诊断码**：`reasoning_unsupported`→`upstream_response_conversion_unsupported_reasoning`；
   `tool_arguments_invalid`→`..._invalid_tool_arguments`；`cache_usage_unrepresentable`→`..._cache_usage_unrepresentable`；
   `terminal_state_unsupported`→`..._terminal_state_unsupported`；`unsupported_semantics`→`..._unsupported_semantics`；
   `invalid_request`/`invalid_response`→`..._invalid_response`；其它/媒体→`..._failed`。
3. **统计口径细化**：`failed` 且 `httpStatus ∈ {400,404,422}` 不计入成功率分母（上游明确拒绝，不是渠道健康）；
   `AverageTTFTMs` 只统计 `succeeded` 且 `ttftMs>0` 的尝试；`ChannelHistoryStats` 取每渠道最近 50 条
   （`started_at DESC, attempt id DESC`），按候选 `(upstreamProtocol, upstreamModel)` 过滤；`outcome_unknown` 计入分母。
4. **按需统计**：仅 `cost_first`/`stable_first`/`balanced` 查询历史并返回 `samples/successRate/averageTtftMs/score`；
   `priority`/`round_robin`/`fair_share` 不查库、不填这些字段（预演同理）。
5. **balanced 权重**：有效权重 `max(0.1, channelWeight × siteGlobalWeight)`；渠道/站点权重未设置（0）按 1 处理；
   固定点 ×1000 四舍五入且每站点至少 1 单位；选定站点后账号轮转、账号内按 `Score` 降序（同分稳定）再按 Key 轮转；
   其它站点按 Score 降序稳定输出（不再消耗游标）。
6. **预演不占轮询位置**：`routing.Input.Preview=true`（`gateway-preview` 传）时游标与 balanced 信用只读
   （`NextKey` 的 Peek 语义），返回"下一个真实请求会选到"的同一顺序；真实请求零值=推进。
7. **渠道级失败候选的路径投影**：渠道被倍率/目录/价格/并发/冷却排除时只产出一条被排除候选，但保留首条可用
   协议路径的 `upstreamProtocol/converted` 投影，使全冷却兜底（`all_cooling_fallback`）按正确协议/转换路径转发。
8. **同渠道多路径已尝试**：`already_attempted` 按 `CandidateKey(channelID, upstreamProtocol)`；部分路径已尝试时，
   已尝试路径单独产出 `already_attempted`，未尝试路径仍可 `eligible`；全部路径已尝试 → 只产出 `already_attempted`。
9. **转换成功/失败证据**：成功（非流/流式）写 `(token, model, client, upstream, basic)=supported`（`source=runtime`，永久）；
   真实流量响应/流式转换失败**不写**链 `unsupported` 证据（链级 `unsupported` 由探测写，24h）；404/405 按上游协议写
   原生 `unsupported` 30 天。
10. **流式 usage 与终止**：转换流式到 chat 上游由网关在请求体副本注入 `stream_options.include_usage=true`
    （原生不注入）；`[DONE]` 不喂转换器，messages `message_stop`/responses `response.completed|incomplete`
    喂给转换器，终止帧只在 `End()` 产出且唯一（gemini 无终止事件）；messages 上游流缺 `finishReason` 时按
    "已提交转换失败"（`outcome_unknown` + 客户端错误事件）处理。
11. **Gemini 源 stream 载体**：转换路径在请求体副本注入可选布尔 `stream`；规划器用原始 body 校验（stream 可选，
    不影响准入）；原生 `meta.body` 不变。
12. **`anthropic-version` 默认值**：`upstreamKind==messages` 且客户端未带该头时补 `2023-06-01`（原生与转换路径
    均补，body 字节不变）。
13. **转换探测排期细化**：manual 档顺序为「原生 pending/失败到期 → 转换 pending/失败到期 → 原生已通过复审」；
    非 manual 原生优先；排期模型键用 `channel.UpstreamModel`（空则 `route.Name`）；转换探测不占
    `discoveryDailyLimit`；内部探测码 `probe_conversion_request_unsupported`/`probe_conversion_response_unsupported`
    只进探测事件，不进客户端信封/`docs/10 §5`。
14. **转换链证据粒度**：`(C, P, basic)` 只证明基础文本对话走桥可用；工具/思考/图片链证据只能由真实成功流量写入
    （GAP-M3-02）；Gemini 原生协议默认不探测，需显式配置 `protocols`（GAP-M3-03）。
15. **前端 i18n 归属**：16 个转换诊断码放 `locales/<lang>/errors.json`（按 FR-I18N-006 错误码本地化），
    而非 `traffic`/`status` 命名空间；`i18n:check` 通过。
16. **测试无 race**：`go test -race` 仍不可用（无 cgo，GAP-17）；并发由 worker 互斥、单连接 SQLite 与规划器/网关
    的单进程游标保证。
17. **转换边界补充（实施口径）**：
    - `stop` 只在 chat/messages/gemini 之间互转；**Responses 目标拒绝**（`unsupported_semantics`）。
    - `max_tokens` 缺省时仅 **messages 目标**补 `4096`（协议必填，对齐 FR-PROTO-036）；chat/responses/gemini
      目标缺省不伪造。
    - **响应顶层元数据容错**：响应体顶层回显/元数据（`object`、`created_at`、`instructions`、`store`、`tools`、
      `temperature`、`metadata`、gemini `safetyRatings` 等）忽略而不拒绝；语义载荷（`output`/`content`/`parts`/
      `choices`）仍严格白名单。请求侧无此宽容。
    - 空 user 轮次在 messages/gemini 目标用单空格占位（防上游拒绝）；assistant 空轮次用占位文本；chat/responses 保持空串。
    - `from==to` 的 gemini 响应可回写 `modelVersion`（原生路径仍走既有 `RewriteModel`，不受影响）。
    - chat 请求 `stream_options` 只接受 `include_usage`；跨协议不写入目标体，流式 chat 上游由网关注入（§12.10）。
    - messages 源缓存写入 `>0` 且目标非 messages → `cache_usage_unrepresentable`（规格优先于参考实现的"折入 input"）。
