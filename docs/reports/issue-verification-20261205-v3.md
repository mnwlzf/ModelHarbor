# 第三轮缺陷核对与分派（对照 883e0ee）

- 核对时间：2026-12-05 16:00（北京时间）
- 基准提交：`883e0ee`
- 方法：逐条读当前代码核验；结论分「成立 / 部分成立 / 已修（不成立）」

## 总览

| 等级 | 条数 | 成立 | 部分成立 | 已修 |
|---|---|---|---|---|
| P0 | 6 | 5 | 1（P0-4 两半各成立，判成立） | 0 |
| P1 | 15 | 13 | 2 | 0 |
| P2 | 4 组 | 4 组均有真项 | — | — |

**其中 3 项是最近两轮修复引入的回归**：P0-1（`ApplyParamOverride` nil map panic）、P0-2（RPM 移出事务）、P1-13（`usd()` 丢整数位）、P1-14（`CostSource` 覆写）——共 4 项，均由「把校验挪出锁/事务」「猜协议」「覆写字段」造成。

---

## 一、P0 核验结论（全部需要修）

| 编号 | 结论 | 关键证据 | 分派组 |
|---|---|---|---|
| **P0-1** `ApplyParamOverride` nil map panic | **成立（新回归）** | `site_options.go:207` 用字段名猜协议；`:215-217` `json.Unmarshal([]byte("null"), &config)` 会把 map 置 nil（已用最小程序复现：`config==nil true` → `assignment to entry in nil map`）；`:221` 直接写 nil map。客户端在 chat 请求里带 `"generationConfig": null` 即可触发（顶层未知键不校验） | **A** |
| **P0-2** RPM 校验在事务外 | **成立（新回归）** | `engine.go:554-563` 先 `CountRecentAccepted`，再 `:571` `BeginProxyRequest`；`persistence/gateway.go` 的 `BeginProxyRequest` 事务内只查预算不查 RPM → 并发可击穿 `MaxRpm` | **B** |
| **P0-3** 日预算耗尽时恢复分支提前 return | **成立** | `modelpool.go:445-457` 直接 `return recovery, true, nil`，跳过 `:514-538` 的 `ProtocolSnapshot`、`model_pool_visits`、租约与 `tx.Commit()`；`worker.go:134` 因 `snapshot != job.ProtocolSnapshot` 立即丢弃 → 冷却仍死锁 | **C** |
| **P0-4** 冷却比较按字符串 + 漏查恢复/证据 | **成立** | `gateway.go:454` `WHERE until_at>?` 比较 `RFC3339Nano` 变长字符串（`.`(46) < `Z`(90)），带小数秒的有效冷却会被判为「已过期」而击穿，整秒的过期冷却反被判为有效；事务内未复核 `AutomaticRecovery`、`ModelProtocolReady`/`PoolProtocolReady`/`ProtocolEvidence` | **B** |
| **P0-5** 身份校验绕过 / Trim / 同用户轮换毁会话 | **成立（4 小项中 3 项确证）** | ① `management.go:75` `AccountConnection` 不加载 `SiteOptions` → 配代理/WAF 头的站点校验必失败，而 `identity.go` 失败即放行；② `httpapi/management.go:258` 校验未 Trim、`:272` 写入未 Trim 的原指针（提交 `"   "` 可绕过）；③ `persistence/management.go:175-199` 只要凭证字符串不同就删 session、清 snapshot、归零 upstream_id、置计费 unknown（同用户换 JWT 也被毁）；④ `migrateSessions` 只回填 `site_id`，未从 snapshot 回填 `upstream_user_id`；⑤ `managementError` 未映射 `ErrSessionAccountDuplicate`（落 502） | **D** |
| **P0-6** 付费服务端工具绕过费用门控 | **成立（新回归）** | `servertools.go` 的 9 种托管工具在 `textCostOnly` 中无条件放行；`web_search_options` 全仓无检测；Gemini `tools[]` 只要带 `functionDeclarations`，同级 `codeExecution`/`googleSearch` 同时绕过 `textCostOnly` 与 `validateTools`；这些工具按次计费，本地 `EstimateCost/ActualCost` 按 0 估算 | **E** |

---

## 二、P1 核验结论

### A 组相关（探测过滤 / 首检 / 站点配置）

| 编号 | 结论 | 证据 |
|---|---|---|
| P1-1 缺模型名模态过滤、首检配额独立 | **成立** | `probe_filter.go` 只有分组名关键词，无模型名（`dall-e-3`/`gpt-image-1`/`sora`/`embedding` 在综合分组仍会被付费探测）；`modelpool_first.go` 用 `kind IN ('first_catalog','first_probe')` 独立统计，与常规通道不共享 |
| P1-2 退池配置只存活 1 个 tick | **成立（我上轮修复不彻底）** | `modelpool_routes.go:166` `previous` 只取 `retired=0`；第 2 个 tick 该通道已 `retired=1`，不在 `previous` 中，于是被丢弃并重写设置 |
| P1-3 改站点配置复活 skipped、不重探、JSON 形状不一致 | **成立** | `site_options.go:159` 无 `AND status<>'skipped'`；未重置 `tested_at`/`model_pool_first_attempts`/`token_models.available`；迁移默认 JSON 只有 3 键（`globalWeight/apiEndpoints/customHeaders`），而 `domain.SiteOptions` 有 6 键 → 首次仅改 `GlobalWeight` 也会全站失效 |
| P1-4 端点哈希整站、6 处查询忽略 endpoint | **成立** | `protocol_evidence.go` 的 `endpointHash` 用「base_url + 整段 options」，多端点站点探测 A 放行 B；`reconcileModelPools`、`PoolStatus`、`ModelPoolOverview`、`ReservePoolWork`、`reserveCodingFeature`、`CommitPoolProbe` retry 分支均未校验 `endpoint` |
| P1-5 `reasoning_tools` 半衰期死循环 + 4xx 被降级 retry | **成立** | `protocol_probe.go:270-278` 对 `status=="failed"`（含 4xx）调 `retainedPassedEvidence` 保留旧 pass，抵消了 4xx 失效修复；`reasoning_tools_start` 写入 `retry` 且推进 `tested_at`，下个 tick 被还原为 `passed`，`refreshCandidate` 又因半衰期未到跳过 Turn 2 |
| P1-6 401/403 仍冻结全站；同步覆盖 EffectiveRate；删除竞态 | **成立** | `recovery.go:47-53` 的 `modelLevelFailure` 不含 `upstream_auth_rejected`/`catalog_unavailable` → 仍写 `model_pool_gates`；`import_defaults.go` 续期把 `EffectiveRate` 覆盖为 nil，`ValidUntil` 固定 1h（`intervalMinutes>=60` 时仍会失效）；`tokenwrite.go` 删除前未即时 reconcile，上游删除与本地检查存在 TOCTOU |

### B 组相关（网关/协议）

| 编号 | 结论 | 证据 |
|---|---|---|
| P1-7 Gemini SSE 提前 break / modelVersion | **成立（部分已修）** | `relay.go:522` `if terminal { break }` 无 `protocol != "gemini"` → 丢弃后续 `usageMetadata` 帧；`:420` 把 `FINISH_REASON_UNSPECIFIED` 也当终止；`modelVersion` 重写**已有**（`:280`），无 `?alt=sse` 未处理 |
| P1-8 ParamOverride 盲注 + Gemini snake_case | **成立（新回归）** | `site_options.go:220` 对 Gemini 仍写 `top_p`/`top_k`（应为 `topP`/`topK`），且与已有 `topP` 共存会 400；对 chat/messages/responses 仍注入全部 5 个参数（`messages`/`responses` 不接受 `frequency_penalty`/`presence_penalty`） |
| P1-9 `hasStateReference` 误杀工具入参 | **成立（新回归）** | `handler.go:1141-1171` 未跳过 `tool_use.input`/`functionCall.args`/`functionResponse.response`（`textCostOnly` 有跳过，`hasStateReference` 没有）→ Claude Code `WebFetch`/`Agent` 带 `prompt`/`container`/`file_id` 参数直接 400；Chat 顶层 `store:true` 未拦截 |
| P1-10 `remaining<0` 哨兵 + 状态映射死代码 | **成立（新回归）** | `engine.go:189` 用 `-1` 当哨兵，超支后 `remaining<0` 使 `:295` 的过滤整体跳过；`handler.go:341` 预置 `HTTPStatus=503`，使 `:854` 的 `if <400 || >599` 恒假 → `ErrBudget` 仍返 503、`continuation_*` 仍 503 而非 400 |
| P1-11 转换/流式终态多处矛盾 | **部分成立** | `content_filter` 解码与 messages 编码**已修**（`convert.go:1056/1274`）；仍存在：`stream.go:25` 初始 `Finish:"stop"` 且无 `finishSeen`；`relay.go:535`/`converted_stream.go` 尾帧刷出未判 `ctx.Err()`，`relay.go:535` 可能二次 `sendEvent()`；`chat→responses` 把 `content_filter` 编成 `completed`；嵌套工具 `description:null` 未剔除；非流式 Gemini 放行 `{"candidates":[null]}` |
| P1-12 软能力投毒 / 观测失效 / servertools 脱节 | **成立** | `business_evidence.go:68` `requestToolResults` 用严格 `DecodeRequest`，带思考/签名的真实流量全部无法沉淀证据；`request.go` 的软能力探测只覆盖 2/9 种 `web_search_*`；`validate.go` 在 `StripServerToolHistory` 之前拒绝 `web_search_call`，使 `stripResponseItems` 成死代码；`PassbackRequired` 前缀漏 Bedrock/Vertex Claude ID |

### C 组相关（账单/消费页/前端）

| 编号 | 结论 | 证据 |
|---|---|---|
| P1-13 `usd()` 丢整数位 | **成立（新回归）** | `web/src/consumption.ts:11` `/[1-9]/.test(fraction)` 未判 `whole` 是否为 0 → `usd("12.00005",4)` 返回 `<$0.0001` |
| P1-14 `CostSource` 覆写 / 账单聚合 / 健康度 | **成立（新回归）** | `handler.go:767` `if !result.Retry` 把 `explicit_rejection` 覆写成 `configured_token_prices` → 400/404/422 全部入队对账；`billing.go` 仍存在「无金额行退回 pending」「new-api 成功请求被标 explicit_rejection」「混合时隐藏 quota_derived」；`consumption.go` 健康度只数 `account:%`，忽略 `origin:%` 站点级暂停 |
| P1-15 前端状态语义残留 | **成立** | `Sites.tsx:24` `quotaText` 对 `quota===0` 显示 `$4.50 / $0.00`；`PoolStatus` 未查 `upstreamStatusReason`/渠道禁用；`ModelPool.tsx` 未汉化 `billing_required`/`upstream_cooldown`/`upstream_recovery_pending`；`modelpool_overview.go` 的 `RuntimeReason` 覆盖导致旧 Key 被标 `Basic=passed` |

---

## 三、P2 核验（均有真实项，可整组打包）

| 组 | 内容 | 证据 |
|---|---|---|
| SSE 边角 | 单行超限返回未包装 `bufio.ErrTooLong`（漏映射 `upstream_stream_line_too_large`）；`TrimRight("\r\n")` 遇 `\r\r\n` 清零计数；`converted_stream` 无数据帧后未重置 `eventType` | `sse.go`、`converted_stream.go` |
| 协议/转发细项 | `RoundTrip` 运行时不拦禁用头；空 `anthropic-version: ""` 覆盖默认值；无用量时输出空 `"usage": {}`；Gemini 纯签名思考块与 `maxOutputTokens:null` 被拒；`AdjustRequestReserve` 成功前就递减内存 `totalReserve`；流式回复仍写入非流式 `tools`/`reasoning` | `site_options.go`、`protocol_headers.go`、`convert.go`、`handler.go`、`business_evidence.go` |
| 探测/目录/管理细项 | `SaveBusinessObservation` 未归零 `fail_count`；`firstPoolWorkFailed` 未递增 `fail_count`；能力探测缺退避上限；`keygroups.go` 401 重试重复写 Skipped/Failed 且漏同步已建 Key；`ModelsForSite` 遇空 `200 {"data":[]}` 不降级、未按 `supportedGenerationMethods` 过滤；`codingPayload` 卡 256 输出上限；`TickFirst` 单 Key 报错中断整轮 | `business_evidence.go`、`modelpool_first.go`、`keygroups.go`、`models.go`、`coding.go`、`worker.go` |
| 消费页/UI 细节 | 选账号下钻下拉禁用；已删站点 404；已删实体渲染 `" / "`；UTC 跨日易 400；每 30s 全窗 6 表 JOIN 且缺索引；10s 对账周期前删 Key 丢账单；`Sites.tsx`/`KeyEditor.tsx` 写死 Sub2API；`DownstreamKeys.tsx` 未注明预算 0；`RouteHealth.tsx` 文案冲突；`TokenGateway.tsx` 未预填 upstreamId | `web/src/pages/*`、`persistence/consumption.go` |

---

## 四、分派建议（3 组）

### 组 1｜网关请求路径（10 项）
**条目**：P0-1、P0-2、P0-4、P0-6、P1-7、P1-8、P1-9、P1-10、P1-11、P2（SSE 边角 + 协议/转发细项）

**写域**
- `internal/gateway/handler.go`（全部）
- `internal/gateway/engine.go`（`Admit`、`Plan` 预算段）
- `internal/gateway/relay.go`、`sse.go`、`converted_stream.go`、`protocol_headers.go`
- `internal/platform/site_options.go`（**仅** `ApplyParamOverride`）
- `internal/persistence/gateway.go`（`BeginProxyRequest`、`checkAttemptEligible`）
- `internal/protocol/{servertools,validate,stream,convert}.go`

**要点**
1. `ApplyParamOverride` 改为显式传协议 + `if config == nil` 兜底（P0-1）
2. `MaxRpm` 计数校验移入 `BeginProxyRequest` 事务（P0-2）
3. 冷却比较改 Go `time.Parse`，事务内补 `AutomaticRecovery`/能力证据复检（P0-4）
4. 托管服务端工具改显式开关，Gemini `tools[]` 拒绝与 `functionDeclarations` 同级键（P0-6）
5. Gemini SSE 读到 EOF、忽略 `FINISH_REASON_UNSPECIFIED`、保留尾帧 usage（P1-7）
6. `remaining` 改用 `hasBudget` 布尔哨兵；`handler.go:854` 无条件按 `downstreamStatus` 映射（P1-10）
7. `hasStateReference` 跳过工具入参/出参载荷；拦非 responses 的 `store:true`（P1-9）
8. 转换终态：`finishSeen`、尾帧 `ctx.Err()`、禁二次 `sendEvent`、嵌套 null 工具键（P1-11）

### 组 2｜探测·冷却·证据（8 项）
**条目**：P0-3、P1-1、P1-2、P1-3、P1-4、P1-5、P1-6、P1-12、P2（探测/目录/管理细项）

**写域**
- `internal/persistence/modelpool.go`、`modelpool_routes.go`、`modelpool_first.go`、`recovery.go`、`protocol_probe.go`、`probe_filter.go`、`import_defaults.go`
- `internal/persistence/site_options.go`（**仅** `UpdateSiteConfiguration`、`sameEndpointOptions`、`endpointHash` 相关）
- `internal/gateway/business_evidence.go`
- `internal/modelpool/{worker,coding,continuation}.go`
- `internal/platform/models.go`、`internal/httpapi/keygroups.go`

**要点**
1. 日预算耗尽时恢复分支合流走完快照/租约/`tx.Commit`（P0-3）
2. 补模型名模态过滤、首检与常规共享配额（P1-1）
3. `previous` 改取全部 `route_channels`（含 retired），退池配置跨 tick 保留（P1-2）
4. `UpdateSiteConfiguration` 不复活 `skipped`、重置 `tested_at`/`first_attempts`/`available`、JSON 归一化后比较（P1-3）
5. 端点按实测 URL 绑定，6 处查询补 `endpoint`（P1-4）
6. `retainedPassedEvidence` 只保留瞬态 retry，4xx 硬拒绝必须撤销；`reasoning_tools_start` 不推进 `tested_at`（P1-5）
7. `upstream_auth_rejected`/`catalog_unavailable` 降级为 Key 级退避；续期不覆盖 `EffectiveRate`，`ValidUntil=max(1h,2×interval)`（P1-6）
8. `requestToolResults` 改宽容解析、软能力表补全、`validate` 与 `StripServerToolHistory` 顺序对齐（P1-12）

### 组 3｜身份·账单·前端（5 项）
**条目**：P0-5、P1-13、P1-14、P1-15、P2（消费页/UI 细节）

**写域**
- `internal/httpapi/identity.go`、`management.go`
- `internal/persistence/sessions.go`、`management.go`、`billing.go`、`consumption.go`
- `internal/persistence/modelpool_overview.go`（仅 `RuntimeReason`/`attachPoolCapabilities` 段）
- `web/src/**`（`consumption.ts`、`pages/*.tsx`）

**要点**
1. `ensureCredentialIdentity` 加载完整 `SiteOptions`；`editAccount` 先 Trim 再校验与写入；同用户续期只更新凭证不清会话/快照/计费；迁移从 snapshot 回填 `account_sessions`；`ErrSessionAccountDuplicate` 映射 409（P0-5）
2. `usd()` 加 `/^0+$/.test(whole)` 前置判断（P1-13）
3. `CostSource` 不再被 `!result.Retry` 覆写；`AttachBilling` 状态与来源修正；健康度纳入 `origin:%` 暂停（P1-14）
4. `Sites.tsx` 的 `quota===0` 显示「不限」；`PoolStatus` 补上游状态/渠道禁用；`ModelPool.tsx` 汉化新状态；卡片文案区分「未验证/受阻」（P1-15）

### 三组之间的共享文件与切分约定

| 文件 | 组 1 | 组 2 | 组 3 |
|---|---|---|---|
| `internal/gateway/handler.go` | 全部 | — | — |
| `internal/gateway/engine.go` | `Admit`、`Plan` | — | — |
| `internal/platform/site_options.go` | `ApplyParamOverride` | `UpdateSiteConfiguration` / 哈希 | — |
| `internal/persistence/site_options.go` | — | 全部 | — |
| `internal/persistence/gateway.go` | 全部 | — | — |
| `internal/persistence/modelpool_overview.go` | — | — | `RuntimeReason` 段 |
| `internal/persistence/management.go` | — | — | `UpdateAccountDetails` |
| `web/src/**` | — | — | 全部 |

**约定**
1. 组 1 与组 2 都碰 `site_options.go`（不同文件各一个函数），合并顺序无冲突，但**不要跨函数顺手改**。
2. `handler.go`、`engine.go`、`persistence/gateway.go` 归组 1 独占；组 2/3 若需改动，通过 PR 评论提出由组 1 承接。
3. 每组必须自带回归测试，重点覆盖单测漏掉的形态：多轮 tick（P1-2）、并发（P0-2：10 并发 + `MaxRpm=1`）、端到端（P0-3：`ReservePoolWork → Worker.execute → CommitPoolProbe`）、边界输入（P0-1 `generationConfig:null`、P1-13 `$12.00005`、P0-4 小数秒 vs 整秒）。
4. 统一验收：`go test ./...`、`go vet ./...`、`node --test web/tests/*.mjs`、前端 `tsc --noEmit`。