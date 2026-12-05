# 缺陷清单二次核验（对照 42801cf）

- 核验时间：2026-12-05 12:55（北京时间）
- 基准提交：`42801cf`（`fix(网关): 修复账号隔离、探测冷却与预算并发缺陷`）
- 方法：逐条对照清单行号，读当前代码确认；已修复项附证据，未修复项附当前行号

## 总览

| 分组 | 已修复 | 部分修复 | 未修复 |
|---|---|---|---|
| P0（7） | 4（P0-4/5/6/7） | 3（P0-1/2/3） | 0 |
| P1（14） | 5（1/11/12/13 + 无） | 7（4/5/6/7/8/9/10/14） | 2（2/3） |
| P2（约 20 小项） | 3 | 1 | 其余 |

> 注：P1 计数中「已修复」为 P1-1、P1-11、P1-12、P1-13 四项；P1-4/5/6/7/8/9/10/14 为部分修复。

---

## 一、P0

| 编号 | 状态 | 当前证据 |
|---|---|---|
| **P0-1** 分组/模态红线 + 首检风暴 | **部分** | 已修：`probe_filter.go` `ProbeGroupExcluded()`（状态 + 画图/视频/音频/嵌入/重排关键词）用于导入（`AutoProbe=false`、首检 `skipped`）、批量建 Key 过滤、存量 Key 同步时 `enforceProbeExclusion` 单向关闭；`modelpool_first.go` 新增同源 30 次/小时与 `ProbeDailyLimit×4`/天。<br>**未修**：永久失败模型仍是固定 `next := now.Add(30*time.Minute)`（`modelpool.go:547`），无指数退避、无失败次数上限 |
| **P0-2** 同步不续期 | **部分** | 已修：`refreshImportedKeyBilling` 覆盖 `sub2api_management_import` / `sub2api_key_group` / `management_identity_changed`，保留操作员并发上限，`manual`/`unverified` 不动（`import_defaults.go`、`management.go:324`）。<br>**未修**：Key 被移出分组（`group_id = null`）时 `upstream_status.go:92` 仍返回空原因（视为健康），本地旧 `balance` 残留 |
| **P0-3** 归属隔离 | **部分** | 已修：`ensureUniqueBinding` 在 `BindSessionIdentity` 与 `PatchSessionCAS` 事务内校验同站点唯一；换凭证前 `ensureCredentialIdentity` 校验上游身份（快照 → 会话 → 当前凭证反查），不一致 409。<br>**未修**：表结构仍无 `site_id` 列与 `UNIQUE(site_id, upstream_user_id)` 索引（仅代码级校验）；换凭证身份校验是单向的（新凭证无法验证时放行） |
| **P0-4** 恢复探活牵连整账号 | **已修** | `reserveRecovery` 只取 `status IN ('passed','retry')` 且按 `tested_at ASC`；`finishRecovery` 对模型级失败只延长 `channel:` 冷却，`account:`/`token:` 不动；回归测试 `recovery_isolation_test.go` |
| **P0-5** 高级探测失败分类 | **已修** | `coding.go` / `continuation.go` 对 400/401/403/404/422 与 `overflow` 提交 `failed`；测试 `TestProbeFeatureFailure...` |
| **P0-6** 预算 / TOCTOU / 泄漏 | **已修** | `Plan` 按剩余额度过滤（`budget_exceeded`）；`Admit` 拒绝零额度；`checkAttemptEligible` 事务内复检路由/通道/模型/冷却/计费/上游状态；`guard`+`release()` panic 兜底；`sent` 与 `localRetries` 分离；`AdjustRequestReserve` 回退零费用预占 |
| **P0-7** 原生思考误杀 + 头漏封 | **已修** | `validate.go` 放行 `thinking.signature`/`redacted_thinking`；`reasoning.go`/`handler.go` 放行 `encrypted_content`/`thoughtSignature`；`site_options.go` 禁用列表含 `x-goog-api-key`/`x-request-id`/`x-client-request-id` |

---

## 二、P1

| 编号 | 状态 | 说明 |
|---|---|---|
| P1-1 单模型失败冻结整站 | **已修** | `PoolWorkFailed` 对模型级失败（`upstream_request_rejected`/`probe_feature_not_observed`/`catalog_invalid`/模型禁用）不写 origin 闸门 |
| P1-2 端点未绑定 / 配置失效 | **未修** | `model_pool_probes` 仍无 `endpoint` 列；`UpdateSiteConfiguration` 仍不重置 `token_models.available`、不重置首检队列、不即时 reconcile；`protocol_evidence.go:29` 哈希仍含 `GlobalWeight` |
| P1-3 退池丢人工权重/价格 | **未修** | `modelpool_routes.go` 重建时仍丢弃已退休通道的 `ChannelGatewaySettings` |
| P1-4 被动观测破坏隔离 | **部分** | 已修：`replyEvidence` 流式只记 `streaming*`、纯工具调用不记 `basic`、`observeBusiness` 传真实耗时。<br>未修：`protocol_runtime.go:121-125` 对 `tool_roundtrip`/`reasoning_tools` 仍不写 `observation`，也不校验第二轮是否产出正文/思考（仅凭返回的 tool-result ID 命中即通过） |
| P1-5 队头阻塞/续探/配额死锁 | **部分** | 已修：依赖感知跳过（`prereqBlocked`）；配额耗尽仍允许恢复探活。<br>未修：`protocol_evidence` 仍无半衰期主动续探，只能等过期后拒绝线上请求再补探 |
| P1-6 删除/刷新/批量创建 | **部分** | 已修：`TokenRouted`/`DeleteAccountToken` 只计 `retired=0` 且路由未归档的引用，删除时清理历史行与设置。<br>未修：① `tokenwrite.go:216` 仍先删上游再删本地（竞态）；② `RefreshTokenModels` 不插 `model_pool_probes`，新模型不会被探测；③ `keygroups.go:180` 整个分组循环在一次 `Auth.Do` 内，401 重试会重复创建已建分组 |
| P1-7 Gemini | **部分** | 已修：识别 `generationConfig.thinkingConfig`；原生 gemini 流式改为透传并在 `relayStream` 用 `finishReason` 判终止；`ParamOverride` 对 Gemini 写入 `generationConfig`。<br>未修：`GET /v1beta/models` 仍未挂载（Gemini SDK 列模型会 404） |
| P1-8 盲递归误杀/漏检 | **部分** | 已修：Schema 容器与 `tools` 子树跳过；`tool_use.input`/`functionCall.args` 子树跳过；补 `container`/`mcp_servers`/`prompt` 检测；Chat `store` 已强制改写。<br>未修：`web_search_options` 未检测；未引入独立多模态能力维度（入口仍一刀切拒绝多模态） |
| P1-9 转换丢字段/流式终态 | **部分** | 已修：未知 `stop_reason` 报错、`refusal` 映射 `content_filter`；空流不判成功（`sawContent`）；先查读错误再刷尾帧。<br>未修：① Chat 工具外层扩展键与未知 `tool_choice` 仍静默丢弃；② Gemini `toolConfig` 扩展键仍被忽略；③ Gemini 同名并发 `functionCall` 仍靠 `callNames[name]` 覆盖；④ `convert.go:947` 对 `cache_creation_input_tokens > 0` 的非 messages 编码仍在流末尾失败（此时正文已发送） |
| P1-10 预占重复/端点未钉死 | **部分** | 已修：零费用拒绝回退 `totalReserve` 与 DB `reserved_micro`。<br>未修：`response_bindings` 仍不存 Turn 1 实际命中的 base URL，多端点续接仍可能换端点 |
| P1-11 账单聚合 | **已修** | `AttachBilling` 重写：仅全部 matched 才置 matched；全为拒绝保持 `not_applicable`；按优先级取最严重状态；保留 `quota_derived` |
| P1-12 非 AutoManaged 绕过 | **已修** | 能力证据循环移出 `if c.AutoManaged`；`ChangeRouteState` 校验 `managed` |
| P1-13 明文密钥回显 | **已修** | 接口与前端复制按钮均已下线，测试断言 404 且列表不泄露 |
| P1-14 前端状态语义 | **部分** | 已修：`AccountManagement.tsx` 的额度/窗口限额改用 `limitText`。<br>未修：`Sites.tsx` 上游 Key 列表仍缺上游状态/有效期/额度列；`PoolStatus` 判 ready 仍不看计费/冷却，`ModelPoolCard` 文案仍把"受阻"说成"尚无验证" |

---

## 三、P2

| 条目 | 状态 | 说明 |
|---|---|---|
| 超时未贯通（60s 头超时 / idleBody） | **未修** | `relay.go` 仍硬编码 60s，与路由 180–1800s 不匹配 |
| ① 无候选仍消耗 RPM | **未修** | `CountRecentAccepted` 按 `started_at>=` 统计全部请求，不看状态 |
| ② 转换失败 vs 冷却状态码 | **已修** | `downstreamStatus` 已把冷却类映射 503，仅转换失败为 400 |
| ③ `"max_tokens": null` | **已修** | 视同未指定，走默认值 |
| ④ Chat 省略上限硬塞 4096 | **未修** | 仍对所有模型写 `4096`，推理模型易 `length` |
| ⑤ 未知模型返回 403 | **未修** | 仍为 `model_not_allowed` 403 |
| Gemini 缺 `candidatesTokenCount` 忽略 thoughts | **未修** | `relay.go:573/585`，thoughts 仅在 `out != nil` 时累加 |
| Anthropic 单边 ephemeral 缓存写 | **未核实** | 需真实账单样本 |
| `Worker.Tick` 单 Key 报错中断整轮 | **未修** | `worker.go:54-61` 直接 `return err` |
| 失败证据不清 `observation` | **部分** | `tested_at`/`error_code` 会更新，`observation` 仍保留旧值 |
| `editAccount` 缺 `TrimSpace` | **不存在** | 已有 `management.go:257` |
| `editAccountToken` 未同步字段仍返回 200 | **未修** | 返回 `upstreamSynced:false` 但状态码 200 |
| `KeyPatch.validate` 值接收者 | **未修** | `keyadmin.go:47` |
| `DetectSite` 跨源重定向 | **未修** | `detect.go:36` `CheckRedirect = nil` |
| `ProxyURL` 明文存储 | **未修** | 存于 `sites.options` JSON 原样返回 |
| `EnableNew` 无效字段 | **未修** | `domain/modelpool.go:12` 无生产读取点 |
| 基础探测 `max_tokens=32` | **未修** | `worker.go:205/212` |
| 模型目录仅 `/v1/models` | **未修** | `platform/models.go:49` |

---

## 四、剩余工作建议顺序

**第一优先（正确性）**
1. P1-2 探测端点绑定 + 配置变更失效 + 哈希排除 `GlobalWeight`
2. P1-3 退池保留人工权重与价格
3. P1-6b/6c/6d 删除顺序、手动刷新补探测行、批量建 Key 重试幂等

**第二优先（协议保真）**
4. P1-9 ①②③④（工具扩展键、`toolConfig`、`callNames` FIFO、cache write 流式尾部）
5. P1-10② 续接端点钉死
6. P1-7 收尾 `GET /v1beta/models`

**第三优先（探测体验与观测）**
7. P1-5 半衰期续探；P0-1.3 指数退避与失败上限
8. P1-4 终轮校验与 `observation`
9. P0-2.3 `group_id` 为空返回阻塞原因

**第四优先（界面与 P2）**
10. P1-14b/c、P2 全部
