# 提案 PROP-001 · 协议处理方案

| 项 | 内容 |
|---|---|
| 提案编号 | PROP-001 |
| 状态 | **已定稿（2026-12-14）** ｜ 首期仅 sub2api · `store=true` 拒绝 · `count_tokens` 不估算 · 原生直通 + 成对桥接 ｜ 已落地 `DEC-001`，MH-SPEC-04/05/06/07 修订中 |
| 日期 | 2026-12-14 |
| 涉及分册 | 06（协议兼容与转换）、05（调度）、04（探测）、07（用量口径） |
| 识别对象（只读） | `E:\switch\new-api-main`、`E:\switch\sub2api-main` |
| 结论一句话 | **能原生就原生透传；跨协议才走成对直连桥（不设统一中间语）。做法对齐 sub2api。** |

---

## 0. 结论摘要

1. 两家上游都是"多协议中转站"，不是单一厂商代理：入站都收 `chat / messages / responses / gemini` 四类。
   → 我们的大部分请求**可以走原生路径**，转换是例外而不是常态。
2. 于是协议层的核心不是"翻译器"，而是三件事：**选对上游路径**、**归一用量与错误**、**把"能不能说这个协议"变成可验证的证据**。
3. 转换采用**成对直连桥**（与 sub2api 一致）：只写真正用到的方向，**不建统一中间语**；
   桥表达不了的语义 → **拒绝该候选**，不静默丢字段。
4. **首期只接 sub2api 一家**：它四种协议都收，于是首期几乎不需要转换，先把"原生直通 + 口径归一 + 拒绝语义"做扎实；
   跨协议转换与第二家平台都留到有明确触发条件时再开（见 §9、§10）。
5. 已确认的三条边界：**只接 sub2api**、**`store=true` 拒绝**、**`count_tokens` 不估算**（有则透传、无则拒绝给原因）。

---

## 1. 识别结果：两家上游分别"说什么"

### 1.1 new-api（`QuantumNous/new-api`，Go + gin，relay 架构）

| 维度 | 事实 | 证据 |
|---|---|---|
| 入站协议族 | 内部以 `RelayFormat` 建模：`openai`、`claude`、`gemini`、`openai_responses`、`openai_responses_compaction`、`openai_alpha_search`、`deepseek_tools`、`openai_audio`、`openai_image`、`openai_realtime`、`rerank`、`embedding`、`task`、`mj_proxy` | `relaykit/types` |
| Chat | `POST /v1/chat/completions`、`POST /v1/completions` | `router/relay-router.go:102-107` |
| Messages | `POST /v1/messages` | `router/relay-router.go:97-99` |
| **count_tokens** | **不可用**：`/v1/messages/count_tokens` 被注释掉；`/v1beta/...:countTokens` 显式按未注册路由 404 | `router/relay-router.go:95-96`、`:194-202` |
| Responses | `POST /v1/responses` 走**插件协议注册表**（`openai_responses.create`）；`GET /v1/responses` 是 **WebSocket**；另有 `POST /v1/responses/compact` | `router/task-plugin-protocol-router.go:29-34`、`relay-router.go:78,110` |
| Gemini | `POST /v1beta/models/*path`（动作在路径里） | `relay-router.go:193-221` |
| 模型列表 | `GET /v1/models` **按请求头返回三种形状**：`x-api-key`+`anthropic-version` → Anthropic 形状；`x-goog-api-key` 或 `?key=` → Gemini 形状；否则 OpenAI 形状 | `relay-router.go:21-44` |
| 其它 | embeddings / audio(3) / images / moderations / rerank / realtime / tasks / midjourney / video | `relay-router.go:127-166,182-244` |

**对我们的三条直接影响**

- 不能假设它有 `count_tokens`；Anthropic 客户端会退回本地估算（这不是我们欠它的功能）。
- Responses 是否可用**取决于站点是否启用了插件协议注册**，所以必须靠探测判定，不能按"平台=new-api ⇒ 有 responses"硬编码。
- 拉模型列表时，**我们自己发的请求头会影响返回形状**，适配层必须固定一套头并解析对应形状。

### 1.2 sub2api（`Wei-Shaw/sub2api`，Go + gin + ent）

| 维度 | 事实 | 证据 |
|---|---|---|
| 入站端点是**统一常量表** | `messages / chat/completions / responses / responses/compact / responses/input_tokens / embeddings / alpha/search / images/* / videos/* / v1beta/models / v1beta/cachedContents / systemone` | `backend/internal/handler/endpoint.go:19-37` |
| 路径归一 | 带前缀的入站路径会被归一到常量集（`/antigravity/v1/messages`、`/openai/v1/responses/foo`→`/v1/responses`），并支持**无 `/v1` 前缀的裸路由** | `endpoint.go:52+`、`handler/gateway.go:392` |
| **count_tokens** | **支持**：`/messages/count_tokens` 已注册；跨族时走桥接/估算；不支持的平台返回 404 而不是伪造数字 | `handler/gateway.go:70-72,221-223` |
| Responses 计数 | `/v1/responses/input_tokens`；不支持的平台明确回 `"Responses input_tokens is not supported for this platform"` | `gateway.go:193` |
| Gemini | `POST /v1beta/models/{model}:generateContent` 与 `:streamGenerateContent?alt=sse` | `gemini_v1beta_handler.go`、`gemini_client_cancel_test.go` |
| 生态扩展 | `composite routes / platform pool`（Anthropic/Kimi/Gemini 混合池）、粘性会话、失败转移 | `composite_*.go`、`failover_loop.go` |

**对我们最重要的一条注释**（他们自己也踩过）：

> OpenAI 口径的 `input_tokens` **包含**缓存读取，Anthropic 口径**不含**。
> —— `composite_pool_attempt_policy.go`

这直接决定我们的规范用量模型必须显式区分，否则同一个请求在两家的账单会差一截。

### 1.3 两家差异汇总（决定适配层的形状）

| 能力 | new-api | sub2api | 我们怎么处理 |
|---|---|---|---|
| chat / messages / gemini | 有 | 有 | 原生直通，不做转换 |
| responses | 插件注册、GET 是 WS、另有 compact | 普通 POST + compact + input_tokens | **靠探测判定**，不按平台硬编码 |
| messages/count_tokens | 无 | 有（部分平台 404） | 有则透传，无则本地估算并标 `estimate` |
| 模型列表形状 | 按请求头三种 | 合并原生+同步模型 | 适配层固定请求头 + 多形状解析 |
| 额外协议族 | embeddings/audio/images/rerank/mj/video | images/videos/systemone | 首期**识别并明确拒绝**，不接 |
| 鉴权 | Bearer / x-api-key / x-goog-api-key | 同上 + 自有 API Key 体系 | 按协议选头，凭证与调用 Key 分离 |

---

## 2. 由定位推导出的设计前提

我们的定位是**聚合分发网关**，不是中转站：上游替我们承担"厂商差异"，我们承担三件事——

1. **准入**：谁能用、用哪些模型、在什么倍率下用（MH-SPEC-03）；
2. **证据**：哪条 `(Key, 模型, 协议)` 真的能用（MH-SPEC-04）；
3. **账目**：花了多少钱、账补齐没有（MH-SPEC-07）。

因此协议层的职责被限定为"**翻译 + 归一 + 判定**"，不得越界：

| 应该由协议层做 | 不该由协议层做 |
|---|---|
| 解析/校验请求、选上游路径、构造头 | 决定用哪个账号（调度层） |
| 字段级保真转换、SSE 帧映射 | 改倍率/价格（计费层） |
| 用量/错误归一 | 重试与冷却策略（调度层） |
| 报告"本候选能否承载本次能力需求" | 记录账单（计费层） |

由此得到 **P1 原则**：*能原生就原生*。原生路径下我们只做四件事——模型名回写、用量抽取、错误归一、SSE 错误帧归一；其余字节透传，避免重新序列化带来的精度与字段损失。

---

## 3. 方案总览

### 3.1 管线（一次请求的协议处理）

```
① 识别入站协议      路径 + 头 → chat | messages | responses | gemini（不猜 body）
② 校验与投影        结构校验、体积/行数上限 → 能力需求 {stream, tools, reasoning, image, websearch, outLimit}
③ 规划              候选 = (key, model, protocol)；原生优先；转换候选需 conversion 证据（MH-SPEC-04）
④ 构造上游请求      协议路径 + 平台鉴权头 + 站点覆盖（headers / paramOverride / apiEndpoints）
⑤ 发送与判定        明确未执行才可换候选；5xx/超时/断流不重放（MH-SPEC-05）
⑥ 响应处理          原生：透传 + 模型名回写 + 用量抽取；转换：上游帧 → 桥 → 客户端帧
⑦ 错误归一          保留上游语义状态，输出我们的稳定 code（MH-SPEC-10 §5）
⑧ 用量归一          规范用量（见 §8），未知保持 null
⑨ 证据回写          协议支持 / 能力 / 健康（MH-SPEC-04）
```

### 3.2 三种处理模式（按需选择，不混用）

| 模式 | 触发 | 做什么 | 不做什么 |
|---|---|---|---|
| **N 原生透传** | 客户端协议 = 上游协议 | 模型名回写、usage 抽取、错误帧归一 | 不重新序列化 body，不改字段顺序 |
| **T 转换** | 跨协议，且该转换链有证据 | 请求按成对桥转到目标协议；响应沿同一桥反向渲染 | 不"尽力而为"地丢字段 |
| **R 拒绝** | 桥无法表达，或能力证据缺失 | 返回稳定错误码 + 候选排除原因 | 不降级成另一种语义 |

### 3.3 转换的落点：成对直连桥（不设统一中间语）

**为什么不做统一中间语**：sub2api 有 3 种协议、6 个方向的桥，并在源码里明确记录了一条经验——
"Anthropic→chat→Responses 的双跳会跑两个状态机"，于是他们专门做了单跳直连
（`openai_gateway_messages_chat_fallback.go` 头部注释：*direct, no Responses intermediary …
every streaming token runs through a single state machine instead of two*）。
双重转换带来的不是优雅，而是**双倍状态机与双倍失真点**。

**我们的选择**：首期一条桥都不写（sub2api 四种协议都收，原生即可）；将来需要某条桥时，
只写那一对方向，并复用下面的字段清单与事件清单作为"桥必须覆盖的语义"——
它是**桥的验收清单**，不是全局中间表示。

**请求**（v1 只覆盖可验证语义）：

```
Request{ model, stream, system[], messages[], tools[], toolChoice, parallelTools,
         maxOutput, temperature?, topP?, stop[], responseFormat?, reasoning?,
         images[]（内联引用）, state{store, continuationRef?}, metadata }
Message{ role, parts[] }
Part{ text | image | toolCall{id,name,args} | toolResult{id,content} | reasoning{kind:plain} }
```

**事件**（流式统一帧）：

```
start(role/model)  partStart(kind)  textDelta  reasoningDelta
toolCallDelta(index,id,name,argsFragment)  toolResult  usage  finish(reason, rawReason)  error(code,retryable)
```

**边界**（任何桥都明确**不**表达，遇到即走 R 模式）：签名/加密思考、结构化输出 `json_schema`、
音频/视频/文件、batch、WebSocket、`store=true` 的后台任务、厂商私有字段（`service_tier` 等）。

> 代价与收益：成对桥是 O(n²)，但**只为你真正需要的那几对付钱**；统一中间语是 O(n) 但要求
> "所有协议都能无损映射到同一形状"——事实证明做不到（签名思考、`cache_control`、`tool_choice` 语义）。
> sub2api 的结论是：先把直通做到零转换，再为缺的那几对写直连桥；我们照此办理。

> 能力判定仍然只有一处：**桥存在不等于能用**，要用必须有该转换链的探测证据（MH-SPEC-04）。

---

## 4. 关键决策（标 ✅ 的已由需求方确认）

| 编号 | 决策 | 推荐 | 理由 | 备选与代价 |
|---|---|---|---|---|
| **D1** ✅ | 转换内核 | **原生直通 + 成对直连桥**（§3.3），不设统一中间语 | sub2api 已验证；其源码明确记录"双跳=两个状态机"的代价并改成单跳 | 统一中间语：协议特有字段无处安放，且必然出现双重转换 |
| **D2** ✅ | 原生路径是否字节透传 | **是**：raw 透传 + 点状修改（`gjson`/`sjson` 风格） | sub2api 的 `*_raw.go` 正是这么做的；保真、保住上游 prompt 缓存 | 全量解析重编码：丢未知字段、改数字格式、破坏缓存前缀 |
| **D3** | 不可表达语义的处置 | **拒绝该候选**（R 模式），附 `protocol_conversion_unsupported` | 半转换会产出"看起来成功但语义错"的结果 | 静默丢弃：会诱导客户端以为功能生效 |
| **D4** | 上游协议能力来源 | **探测证据**，不按平台硬编码 | new-api 的 responses 取决于插件是否启用；sub2api 的 count_tokens 也按平台/账号变化 | 按 `platform` 写死：站点升级/降级即失效 |
| **D5** ✅ | `count_tokens` | **上游支持则透传；不支持则明确拒绝并写明原因，不做本地估算** | 有端点就以它为准；没有时不编数字——Anthropic 系客户端本来就会自行退回本地估算 | 本地估算：与上游计费口径不一致，还会被误当成权威值 |
| **D6** ✅ | 我们自己的 `/v1/models` 形状 | **按端点分形状**：`/v1/models` 走 OpenAI 形状、`/v1beta/models` 走 Gemini 形状（含 `models/` 前缀）；项对象尽量透传；请求头作补充判定 | sub2api 就是分端点分形状（`openai_models_list.go`、`gemini_models_endpoints.go`），并原样透传模型项 | 只回 OpenAI 形状：Anthropic/Gemini SDK 拿不到列表 |
| **D7** | 流式错误与终止 | 每协议**只有一种**文档化错误帧与终止帧；跨协议时由桥把上游终止/错误映射到目标协议那一种 | 客户端只认一种；两套形状必然有客户端解析不了 | 各写一套：长期不可维护 |
| **D8** | 额外协议族（embeddings/audio/images/rerank/video/WS） | **首期识别并明确拒绝**（`unsupported_endpoint`，附"支持什么"的说明） | 控制首期面；避免半成品计费 | 现在接：计费与探测模型都要扩，风险高 |
| **D9** ✅ | `store=true` 与 `previous_response_id` 续接 | **首期拒绝**（`continuation_not_enabled` + "本站默认无状态"说明） | 续接＝按分发 Key 隔离的绑定 + TTL + 容量 + 跨来源钉死，是独立子系统；原样透传会造成路由漂移与跨租户引用 | 首期就做绑定：状态存储、清理、跨实例一致性一并上，风险高 |
| **D10** ✅ | 首期接入的平台范围 | **仅 `sub2api`**；`new-api` 只保留适配缝（profile 接口 + 差异表），不实现第二份 | 参考实现已验证 sub2api；先把手感与口径跑对 | 同期接两家：探测矩阵、兼容矩阵、计费口径同时翻倍 |

### 4.1 四条架构决策的白话解释（评审补充）

**D1 用 IR 还是两两转换**

- 问题在问：我们有 4 种"客户端的说法"和 4 种"上游的说法"，跨协议时怎么翻译。
- 两两转换：直接写"chat↔messages""chat↔responses"……一共 **4×3=12 个翻译器**，每个都要单独测。
- IR：先定一种"中间语"，客户端语言 → 中间语（4 个适配器），中间语 → 上游语言（4 个），共 **8 个**。
  以后加第 5 种协议：两两转换要加 8 个，IR 只加 2 个。
- 代价：中间语装不下的东西（例如 Anthropic 的 `cache_control`、签名思考）会在中间被"吃掉"。
  所以 IR 必须配一条硬规则：**装不下就拒绝，不许丢**。
- sub2api 的实际选择：**先做零转换直通，再为缺的那几对写直连桥**；并且明确把
  "Anthropic→chat→Responses 双跳"优化成单跳（源码注释：两跳 = 两个状态机）。
- 首期结论：**一条桥都不写**（sub2api 四种协议都收）。将来需要时按"成对直连桥"实现，
  每对方向独立测试；不引入统一中间语。

**D2 原生路径要不要字节透传**

- 问题在问：客户端协议和上游协议一致时（例如都是 messages），我们是把原始 JSON 解析成结构体再重新序列化，还是原封不动转发？
- 解析重编码的代价，三个都很实际：
  1. 结构体里没定义的字段会被**静默丢掉**——上游新加的 `some_vendor_flag` 就没了，客户端以为生效了；
  2. 大整数、`null`、数字格式会被改写（`1234567890123456789` 变成科学计数法）；
  3. 字节内容变了，**上游的提示前缀缓存就会失效**——同样的对话每轮多花钱。
- 字节透传的代价：不能深度校验，只能做"点状修改"（主要是改 `model` 名）。
- 首期建议：**透传 + 点状修改**（用能保留原字节的 JSON 编辑器改一个 key），同时另存一份轻量解析结果用于统计与校验；只有需要改多个字段时才整体重编码。

**D6 我们自己的 `/v1/models` 返回哪种形状**

- 三种客户端要三种 JSON：
  - OpenAI：`{"object":"list","data":[{"id":"gpt-x","object":"model"}]}`
  - Anthropic：`{"data":[{"type":"model","id":"...","display_name":"..."}],"has_more":false}`
  - Gemini：`{"models":[{"name":"models/gemini-x","displayName":"..."}]}`
- 只回 OpenAI 形状的后果：Anthropic SDK 的 `models.list()` 解析不到东西；Gemini SDK 找不到 `models/` 前缀。
- 协商的成本很低：三个渲染函数，**共用同一份"可见模型"计算**（只是最后拼 JSON 不同）。
- 首期建议：**按路径（`/v1/models` vs `/v1beta/models`）+ 请求头（`anthropic-version`/`x-goog-api-key`）协商**，与 new-api 的行为对齐。

**P3 什么时候才启用第一格跨协议转换**

- 关键认知：转换不是"早做早好"，而是"有需求才做"。写早了就是维护一堆不知道谁在用的路径。
- 触发条件应该是**证据**，不是日历。具体可执行的门槛建议：
  1. 日志里同一组 `(站点, 模型, 客户端协议)` 每周出现 ≥ 50 次因"协议不可用/无可用上游"被拒；
  2. 该模型在**另一种协议**下已被验证可用（有证据）；
  3. 加上这一格后，客户端能力需求仍可满足（工具/流式/思考逐项对齐）。
- 满足才开一格，并同时具备：该转换链的能力证据 + 一条契约测试 + 请求详情里的 `lossy` 标记。
- 首期结论：**P3 不排期**，只登记触发条件与观测指标。

---

## 5. 上游适配矩阵（能力 × 平台）

`✓` 有 · `~` 取决于站点/账号配置（必须探测） · `✗` 无

> **首期只实现 sub2api 一列**。new-api 一列保留为"已知差异"，只用于把适配缝（platform profile 接口）设计对，**不实现第二份 profile**。

| 能力 | new-api | sub2api | 我们的处理 |
|---|---|---|---|
| chat 原生 | ✓ | ✓ | N |
| messages 原生 | ✓ | ✓ | N |
| responses 原生 | ~（插件注册） | ✓ | 探测后决定 N / T / R |
| gemini 原生 | ✓ | ✓ | N |
| messages/count_tokens | ✗ | ~（部分平台 404） | 透传或本地估算（D5） |
| responses/input_tokens | ✗ | ~ | 同上 |
| 流式 SSE | ✓ | ✓ | N/T |
| 工具调用 | ✓ | ✓ | N；跨协议 T 需证据 |
| 明文思考 | ~（视模型/渠道） | ~ | N/T；签名思考一律 R |
| 内联图片 | ✓ | ✓ | v1 支持单图（原生透传；跨协议需该桥支持） |
| 结构化输出 | ~ | ~ | **R**（v1 不做） |
| 服务端工具（web_search 等） | ✓ | ✓ | 透传；本地不计量 |
| 模型列表 | 三种形状 | 合并形状 | 多形状解析（D6 反向） |
| embeddings/audio/images/rerank/video | ✓ | ✓ | R（首期） |
| WebSocket / realtime | ✓ | ~ | R（首期） |

---

## 6. 字段策略（四态，逐字段可判定）

| 字段 | chat | messages | responses | gemini | 策略 |
|---|---|---|---|---|---|
| system / instructions | `messages[0]` | `system` | `instructions` | `systemInstruction` | **T** 语义等价 |
| 多轮 role | user/assistant/tool | user/assistant | input items | contents.role | **T** |
| tools 声明 | `tools[].function` | `tools[]` | `tools[]` | `tools.functionDeclarations` | **T** |
| tool_choice | string/object | `tool_choice` | `tool_choice` | `toolConfig` | **T**（`required` 语义差异要按目标降级并记录） |
| 并行工具 | `parallel_tool_calls` | 无对应 | `parallel_tool_calls` | 无对应 | **T→缺省允许**，跨协议记录 `lossy` |
| 流式 usage | `stream_options.include_usage` | 帧内 usage | `response.completed.usage` | `usageMetadata` | **T** |
| 思考强度 | `reasoning_effort` | `thinking.budget_tokens` | `reasoning.effort` | `thinkingConfig` | **N 保留原值；T 不改写**（不猜等价） |
| 明文思考 | `reasoning_content` | `thinking`（无签名） | `summary_text` | `thought` | **T** 仅限明文↔明文 |
| 签名/加密思考 | — | `signature` | `encrypted_content` | `thoughtSignature` | **R** |
| 图片 | `image_url`(data/http) | `image` block | `input_image` | `inlineData` | **T**（单图；URL 需可访问性校验） |
| 结构化输出 | `response_format` | 无 | `text.format` | `responseSchema` | **R**（v1） |
| 缓存控制 | 无标准 | `cache_control` | 无 | `cachedContent` | **透传**（不解释、不计量） |
| 状态/续接 | — | 无 | `previous_response_id`、`store` | `cachedContent` | **R**（v1 除显式开启的原生续接） |
| `stop` / `top_k` | ✓ | ✓ | 部分 | ✓ | **T**，目标不支持时记录 `lossy` 而非报错 |

> 规则：**能等价就 T，不能等价就 R；"部分等价"必须显式标记 `lossy`，并在请求详情里可查。**

---

## 7. 流式模型

| 主题 | 规则 |
|---|---|
| 原生流 | 透传上游 SSE，仅做：`model` 回写、错误帧归一、usage 帧提取、行/事件上限（256 MiB 行 / 4096 行，见 MH-SPEC-05） |
| 转换流 | 上游帧 → 桥的状态机 → 客户端帧；**每条桥一个状态机**（sub2api 的经验：两个状态机就是双倍失真点），不允许"补发"已结束的事件 |
| 提交语义 | 一旦写出响应头即不可换候选；因此可判定错误（协议不支持、鉴权、429）必须**在提交前**暴露 |
| 终止 | 每协议一种终止帧（chat `[DONE]` / messages `message_stop` / responses `response.completed` / gemini 结束块） |
| 错误 | 每协议一种错误帧（MH-SPEC-06 FR-PROTO-020） |
| 断流 | 记 `outcome_unknown`，**不重放**，保留预留（MH-SPEC-05 FR-RT-028） |
| 心跳/空闲 | 上游响应头与每次读取 60s 等待；下游写入 30s；超时归一到对应协议的错误帧 |

---

## 8. 用量与错误归一（最容易被两家差异坑到的两处）

### 8.1 规范用量（canonical usage）

```
Usage{ input, cacheRead, cacheWrite, output, reasoning?, source, reported: bool }
```

**硬规则**：`input` **不含**缓存读取；`cacheRead/cacheWrite` 单列。

| 上游口径 | 映射 |
|---|---|
| OpenAI `prompt_tokens`（含缓存） | `input = prompt_tokens − cached_tokens`，`cacheRead = cached_tokens` |
| Anthropic `input_tokens`（不含缓存）+ `cache_read_input_tokens` + `cache_creation_input_tokens` | 直接映射 |
| Responses `input_tokens` + `input_tokens_details.cached_tokens` | 同 OpenAI 口径 |
| Gemini `promptTokenCount` / `cachedContentTokenCount` | 同 OpenAI 口径 |

- 取不到就是 `null`（不补 0），并标 `reported=false`。
- 探测请求的用量单独记，不进业务账（MH-SPEC-07 FR-BILL-016）。

### 8.2 错误归一

| 上游表现 | 我们的处理 |
|---|---|
| 401/403 | 保留状态语义；冷却上游 Key；可换候选（未提交时） |
| 429 | 保留 `Retry-After`；冷却整个账号（≤1h）；可换候选 |
| 404/405（协议路径不存在） | 记"该协议不支持"（30 天后重试），**不冷却渠道**，同渠道换协议继续 |
| 400/422（模型/参数级） | 保留状态；按能力证据处理，不判死整条协议 |
| 5xx / 超时 / 断流 | 不重放；通道短冷却 15s；结果未知保留预留 |
| 上游自定义错误体（如 new-api 插件 `{"code":"1302"}`） | 协议感知解析，取 `status` + 可选 `code`；**原文不落日志** |

---

## 9. 首期范围

**平台**：仅 `platform=sub2api`。`platform=new-api` 的站点一律返回"暂不支持该平台"（不静默降级）。
代码里保留 platform profile 接口与差异表，但只实现一份。

**做**：
- 四协议**原生直通**：chat / messages / responses / gemini。sub2api 四种都收，
  因此首期**基本不需要跨协议转换**（这是"只接一家"带来的最大简化）；
- 规范用量（`input` **不含**缓存读取，`cacheRead`/`cacheWrite` 单列）与错误归一；
- 协议支持与能力证据回写（含 responses 在该站点是否真可用）；
- `count_tokens`：上游有则透传；无则明确拒绝并给原因，**不本地估算**；
- 明文思考与工具调用的原生透传；`/v1/models` 按请求头协商三种形状。

**不做**（一律明确拒绝并写明原因，不静默忽略）：
`store=true` 与 `previous_response_id` 续接（`continuation_not_enabled`）、
签名/加密思考、结构化输出、音频/视频/文件、embeddings/rerank、
images 生成与编辑、videos、batch/后台任务、WebSocket/realtime、`/v1/systemone`。

**跨协议转换的启用条件**（首期默认关闭）：
仅当"客户端协议在该站点不可用"或"某模型只在另一种协议下可用"时才逐个放开；
每放开一格必须同时具备该转换链的能力证据 + 一条契约测试 + 请求详情里的 `lossy` 标记。

---

## 10. 分阶段与验收

| 阶段 | 内容 | 验收要点 |
|---|---|---|
| **P0** 原生四协议（仅 sub2api） | 路径/鉴权/模型名回写/usage/错误/证据回写 | 四协议各跑通一次真实调用；用量满足 §8.1；`input` 与 `cacheRead` 不混算；不支持的平台/端点返回明确码 |
| **P1** 拒绝语义与可解释性 | `store=true`、缺 `count_tokens`、签名思考、结构化输出、额外协议族 | 每个拒绝都有稳定错误码 + 可读原因 + 请求详情可查；**不允许"静默忽略字段"** |
| **P2** 证据与降级 | 协议可用性探测（含 responses 是否启用）、失败换协议、能力证据 | 站点只开部分协议时能自动退回可用协议且不冷却渠道；证据失效能复探 |
| **P3** 按需转换（条件触发） | 按 §6 矩阵逐格放开（先 messages↔chat） | 每格：能力证据 + 契约测试 + `lossy` 标记 + 首字延迟不劣化 |
| **P4** 平台扩展（不在首期承诺） | 补 new-api profile | 只新增 profile，不改内核；差异全部落在差异表里 |

每阶段的"完成"必须包含：一条真实调用证据 + 一条"不可表达即拒绝"的反例 + 用量与错误断言的单测。

---

## 11. 风险

| 风险 | 说明 | 缓解 |
|---|---|---|
| 语义漂移 | 工具参数、思考、stop 序列在跨协议时"差不多但不等价" | 四态矩阵 + `lossy` 标记 + 反例测试 |
| 双计费 | 转换后上游按另一口径计费，我们按本地价格预占 | 本地账与上游账分开（已有）；转换链路成本可能高于原生，价格按渠道配置 |
| 隐式重试 | 转换层自己重试导致重复扣费 | 重试只在调度层；协议层不重试 |
| SSE 缓冲 | 转换层聚合帧导致首字延迟变差 | 逐事件转发，不聚合；TTFT 纳入验收 |
| 平台漂移 | new-api 插件启停改变 responses 可用性 | 证据 + 定期复审；失败即降级为 T 或 R |
| 规格膨胀 | 四协议 × 字段 → 文档失控 | 只对"会影响正确性"的字段列表化；其余以"行为测试"为准 |

---

## 12. 已确认决策与遗留待确认

**已确认（需求方 2026-12-14）**

| 问题 | 结论 | 落地要点 |
|---|---|---|
| 首期接几家 | **只接 sub2api** | `platform=new-api` 返回"暂不支持"；保留 profile 缝，不写第二份实现 |
| `store=true` / 续接 | **拒绝** | 返回 `continuation_not_enabled`，文案说明"本站默认无状态，请每轮发送完整上下文" |
| `count_tokens` | **透传或拒绝，不估算** | 上游有该端点 → 原样透传；无 → 返回 `unsupported_endpoint` 并说明"可由客户端本地估算" |

**架构层（2026-12-14 追加确认）**：D1 成对直连桥、D2 raw 透传 + 点状修改、D6 按端点分形状、P3 有证据才开桥——
**四项均按"参考 sub2api 做"确认**，落地细节见 `docs/decisions/DEC-001-协议内核-原生直通与成对桥接.md`。

---

## 13. 通过后的动作（不在本提案内执行）

1. 把 §3.2/§3.3 与 D1/D2 写成 `DEC-001`（协议内核：原生直通 + 成对桥接）——**已完成**。
2. 修订 MH-SPEC-06：补"三种处理模式"、四态字段矩阵、`/v1/models` 三形状；
   **改 FR-PROTO-039**：`count_tokens` 从"一律 404"改为"有则透传、无则拒绝并说明"；
   **改 FR-PROTO-030/031**：`store=true` 明确拒绝并给出 `continuation_not_enabled`。
3. 修订 MH-SPEC-04：协议可用性探测增加"该站点 responses 是否真可用"；首期只对 sub2api 生效。
4. 修订 MH-SPEC-05：FR-RT-041~046 标注"首期不做续接"，避免被当成已实现。
5. 修订 MH-SPEC-07：把"`input` 不含缓存读取、`cacheRead/cacheWrite` 单列"写成硬规则（§8.1）。
6. 新增契约测试清单（每协议最少 6 条：原生/拒绝/流式/工具/用量/错误归一）。

---

## 14. 变更记录

| 版本 | 日期 | 变更 |
|---|---|---|
| 1.0 | 2026-12-14 | 首版：两家识别、IR + 原生直通、四态矩阵、分阶段方案 |
| 1.2 | 2026-12-14 | 按"参考 sub2api"改定架构：取消统一中间语，改为**原生直通 + 成对直连桥**（D1）；确认 raw 透传（D2）、按端点分形状（D6）、有证据才开桥（P3）；§3.3 改为转换落点说明 |
| 1.1 | 2026-12-14 | 按需求方确认收敛：首期仅 sub2api（D10）、`store=true` 拒绝（D9）、`count_tokens` 不估算（D5）；重写首期范围与阶段；§12 改为已确认决策 |
