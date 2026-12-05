# 缺陷清单核验结果（对照当前代码）

- 核验时间：2026-12-05 00:40（北京时间）
- 被核验对象：外部提交的缺陷清单（其路径为 `g:/My_Project/Go/ModelHarbor`，与当前仓库不是同一检出）
- 核验基准：当前 `main` = `a133d64`（含本轮 `9cbc51f` 的请求链路与流式修复）
- 方法：逐条读代码 + grep 符号与 SQL 约束，只读不改

结论概览：**7 个 P0 全部成立**（个别证据位置需修正）；**14 个 P1 中 11 条完全成立、3 条部分成立**（其中 P1-8.1 已被本轮修复）；**P2 中多数成立，个别不成立**。

---

## 一、P0（7 条）

| 编号 | 结论 | 关键证据 | 说明 |
|---|---|---|---|
| P0-1 首次探测风暴/缺分组保护 | **存在** | `import_defaults.go:27-28` 无条件 `Enabled,AutoProbe=true`；`:48` 无条件入队；`keygroups.go:143-148` createMissing 不看 group.Status/SubscriptionType；`modelpool_first.go:86` 首检上限 `MaxTokenModels*4`（4000），无日配额/同源小时限额；`modelpool.go:536` 失败固定 `+30min` 重排 | 1.3 的"无上限"成立但实际受 1 秒/同源 + ValidUntil 1 小时约束；1.4 有每 Key 日 12 次探测兜底，但失败模型会持续占用该预算 |
| P0-2 同步不续期 token_gateway_settings | **存在** | `management.go:318` 仅新建分支写默认值；`:324` 已存在 Key 只更新 upstream_id；`import_defaults.go:41` 是 `DO NOTHING`、`:57/94` `until=now+1h`；`management.go:193` 换凭证置 unknown 后无恢复路径；`upstream_status.go:75-92` group_id=null 时返回空原因 | 后果：自动导入 Key 一小时后失去探测与调度资格，直到人工核验。`docs/management-sync.md:52` 已把"不自动续期"写成已知取舍 |
| P0-3 跨账号归属隔离 | **存在** | `sessions.go:69` 建表无 site 维度唯一约束；仅 `:133-139` CreateSessionAccount 校验；`BindSessionIdentity`/`PatchSessionCAS` 只比本账号旧值；`management.go:186-193` 换凭证删 session/snapshot 但保留 account_tokens，且身份校验依赖已清空的旧快照 | 同一上游用户可绑定到同站点两个本地账号；换绑后新旧用户 Key 混入同一账号（12afe0d 只做了 upstream_id=0 的缓解） |
| P0-4 恢复探活牵连整账号 | **存在** | `recovery.go:45` 无 status 过滤且 `ORDER BY p.model,p.protocol`；`:96` 失败即把 `account:`/`token:` 冷却推到 +15min；`engine.go:326-344` 过期冷却仍判 `upstream_recovery_pending` | 不是紧循环（每轮先 catalog 再探活），但跨天持续不自愈；日预算耗尽后当天完全无法恢复 |
| P0-5 高级探测失败分类缺失 | **存在** | `worker.go:183-185` 有 4xx→failed 分类，`coding.go:204`、`continuation.go:47` 均为 `status,code := "retry"`；`protocol_evidence.go:83` retry 保留旧 valid_until、`:124` 未过期 retry 升级为 passed | 上游明确拒绝后网关仍按"已验证"放行，两个缺陷互为因果 |
| P0-6 预算/TOCTOU/并发泄漏 | **存在** | `engine.go:279-284` 只比单次上限与价格是否已知，不查剩余总额度；`persistence/gateway.go:343` 的额度检查只在写事务；`Admit` 无预算判断（零额度 + 零预占可穿透）；`RecordAttemptStart` 事务内不复检冷却/路由/模型/上游状态；`handler.go:503` Acquire 与 `:640` 的 defer Release 之间无保护；本地 continue 仍消耗 maxAttempts | 5 个子项全部成立；零额度穿透需"价格未知 → ReservedMicro=0"这一前提 |
| P0-7 原生思考字段误杀 + 头漏封 | **存在** | `validate.go:186` 拒 `thinking.signature`、`:229` default 拒 `redacted_thinking`；`handler.go:993` 拒 `encrypted_content`、`:862` 拒 `thoughtSignature`；`request.go:130-135` CanSend 仅在跨协议限制，但 `:52` 的校验先于选路；`site_options.go:58` 禁用表缺 `x-goog-api-key`/`x-request-id`/`x-client-request-id`，而 `relay.go:111` 用 `x-goog-api-key` 注入 Gemini 凭证、`site_options.go:171-175` 允许覆盖 | encrypted_content 与 thoughtSignature 的实际拦截点在 handler 的 hasStateReference/textCostOnly，不在 validate.go（证据位置需修正） |

---

## 二、P1（14 条）

| 编号 | 结论 | 关键证据 |
|---|---|---|
| P1-1 单模型失败冻结整站探测 | **存在** | `modelpool.go:572` delay=15min、`:591` 写 `model_pool_gates(origin)`，对任意 `status != passed` 都调用；`:295-301` 闸门命中即放弃整次预约 |
| P1-2 端点未绑定/配置失效 | **存在** | `model_pool_probes` 无 endpoint 列（`modelpool.go:34`）；放行只比 credential（`:599`）；`site_options.go:67-73` 改配置只重置探针与 catalog_version，不置 `available=0`、不重置首检队列、不即时 reconcile；整段 options 哈希含 GlobalWeight（`protocol_evidence.go:29-30`） |
| P1-3 退池丢人工权重/价格 | **存在** | `modelpool_routes.go:183` 先 retired=1，`:186` 清空 cfg.Channels 后按 `old[cid]` 重建；被退休那轮已把不含该通道的 JSON 写回，恢复时只能拿默认 `Weight:1`、价格全 nil |
| P1-4 被动观测破坏能力隔离 | **存在** | `business_evidence.go:26-53` stream 时同时写 basic/tools/reasoning，纯 tool_calls 无正文也认证 basic；`protocol_runtime.go:116-125` 仅凭 call_hash 命中即 passed，且不写 observation；`:86` 缺 DurationMs 并覆盖 `model_pool_probes.usage` |
| P1-5 探测队头阻塞/无续探/预算死锁 | **存在** | `protocol_probe.go:59-70` 任一特征 30 分钟内失败即 `break` 整条链；`modelpool.go:342` 日配额判断在 `reserveRecovery` 之前；`protocol_evidence` 无 next_at 半衰期机制（对比基础探活 `:538-540` 有 validity/2） |
| P1-6 单 Key 删除死锁/手动刷新/批量重复 | **存在** | `store.go:640/654` 不过滤 retired=0；`tokenwrite.go:202-221` 先删上游再删本地；`store.go:725-732` 手动刷新不写 model_pool_probes；`keygroups.go:170-192` 整个循环在 Auth.Do 内，401 刷新会重跑已建分组 |
| P1-7 Gemini | **部分存在** | thinkingConfig 确实漏检（`request.go:117` 只看 thinking/reasoning/reasoning_effort），但后果是转换白名单报 400 而非静默降级；`relay.go:179` 写死 `target != protocol \|\| target == "gemini"`，`stream.go:422-446` 遇 thought/SAFETY 中断并丢原生字段；`GET /v1beta/models` 未挂载；`site_options.go:183-185` 对所有协议平铺注入 OpenAI 风格参数 |
| P1-8 盲递归误杀/漏检 | **部分存在** | 8.1 Schema 参数名误杀**已被 9cbc51f 修复**（`handler.go:834-838/856-858`，有回归测试）；8.2 `tool_use.input` 等实际入参仍被下钻误杀；8.3 漏检 web_search_options / Responses prompt/container / Anthropic container/mcp_servers |
| P1-9 转换丢字段与流式终态 | **部分存在** | 1/3/4/5/7 成立（工具外层扩展键、toolConfig、callNames 覆盖、stop_reason 无 default、半截帧先刷）；2 部分（messages/gemini 静默丢，chat 来源畸形化）；6 部分——初始 Finish:"stop" 与空 [DONE] 判成功成立，但"断流也判 succeeded"不成立（`End()` 会报 incomplete） |
| P1-10 预占重复累计/端点未钉死 | **存在** | `handler.go:600/628` totalReserve 不回退、`671-684` 只减局部 reserved；`protocol_evidence.go:19/28-30` 快照只有整站哈希，`continuation.go:116` 无 base URL 列 |
| P1-11 AttachBilling 聚合错误 | **存在** | `billing.go:106-110` 显式拒绝写成 not_applicable 且带零金额 → `:325` 判 all=true → `:337-341` 改写成 matched/0/actual_cost；`:343-349` 首个终态即 break 掩盖后续 pending；`:341` 硬编码 actual_cost 覆盖 quota_derived |
| P1-12 非 AutoManaged 跳过能力门控 | **存在** | `protocol_plan.go:76-127` 全部高级能力校验在 `if c.AutoManaged` 内；`routes.go:299-300` ChangeRouteState 读出 managed 后未使用 |
| P1-13 上游密钥明文回显 | **存在** | `tokens.go:81/95` 解密返回完整明文；`server.go:96` 路由存在；`Sites.tsx:94/152` 前端复制按钮 |
| P1-14 前端状态语义 | **部分存在** | a 成立（`AccountManagement.tsx:40` 用 value 而非 limitText，0 显示成 "0"）；b 部分（上游 status/expiresAt/quota 确实缺失，但分组/倍率仍来自快照）；c 部分（PoolStatus 判 ready 不看计费/冷却成立，但卡片数据源是 overview 而非 PoolStatus，真实问题是文案把"受阻"说成"尚无验证"） |

---

## 三、P2（本人复核）

| 条目 | 结论 | 证据 |
|---|---|---|
| 超时未贯通 | **存在** | `relay.go:53` `ResponseHeaderTimeout = 60*time.Second`、`:132` idleBody 60s，与路由 TimeoutSeconds 最高 1800s 不匹配 |
| 无候选消耗 RPM | **存在** | `Admit` 在选路前（`handler.go:316` 附近） |
| 转换失败与冷却都 400 | **不成立（已被本轮映射修复）** | `downstreamStatus` 只把 `protocol_conversion_unsupported` 映射 400，冷却类码落 503 |
| `"max_tokens": null` | **存在** | `handler.go:205-219` 对 null 解出 0 → `n < 1` → 400 invalid_output_limit |
| Chat 省略上限硬塞 4096 | **存在** | `handler.go:224-233` |
| 未知模型 403 | **存在** | `model_not_allowed` |
| Gemini 缺 candidatesTokenCount 忽略 thoughts | **存在** | `relay.go:573/585`，thoughts 只在 `out != nil` 内累加 |
| Anthropic 单边 ephemeral 缓存写 | 待复核 | 未在本次核验范围内确认 |
| Worker.Tick 单 Key 报错中断整轮 | **存在** | `worker.go:54-61` `return err` |
| 失败证据不清理 | **部分存在** | `protocol_evidence.go:83` 会更新 tested_at/error_code，但 `observation` 不清 |
| editAccount 缺 TrimSpace | **不成立** | `management.go:257` 已有 TrimSpace |
| KeyPatch.validate 值接收者 | **存在** | `keyadmin.go:47` |
| DetectSite 跨源重定向 | **存在** | `detect.go:36` `CheckRedirect = nil`，且站点自定义头会被带上 |
| ProxyURL 明文 | **存在** | 存于 `sites.options` JSON，原样返回 |
| EnableNew 无效 | **存在** | `domain/modelpool.go:12` 定义后无生产读取点（`RefreshTokenModels` 的同名参数是另一回事） |
| 基础探测 max_tokens=32 | **存在** | `worker.go` probePayload 固定 32，推理模型易 `length` |
| 模型目录只拉 /v1/models | **存在** | `platform/models.go:49` |

---

## 四、建议修复顺序（按"止血 → 结构 → 体验"）

**第一批（数据与归属安全）**
1. P0-3.2 换管理凭证前校验 `/auth/me` 身份；身份不一致直接拒绝
2. P0-3.1 `account_sessions` 加 `site_id` + `UNIQUE(site_id, upstream_user_id)`
3. P0-2.1/2.2 同步时对 `BillingSource` 属导入/换绑的 Key 重算并续期 `token_gateway_settings`
4. P1-13 下线明文密钥接口与前端复制（或改为一次性短 TTL + 审计）

**第二批（探测与冷却隔离）**
5. P0-5 高级探测补 4xx→failed 分类，`valid_until` 清零
6. P0-4 `reserveRecovery` 只挑已验证组合、按 tested_at 轮换；单模型失败不顺延账号级冷却
7. P1-1 只对站点级异常施加 origin 退避
8. P1-5 特征链只对强依赖 break；给半开恢复独立配额；evidence 半衰期续探
9. P0-1 分组/模态过滤（默认排除画图/视频/音频/embedding）+ 首检配额

**第三批（网关正确性）**
10. P0-6 `Plan` 查剩余额度、事务内复检、`defer Release` 前移、本地 continue 不耗尝试预算
11. P1-10 零费用拒绝回退 totalReserve 与 DB 预占；续接钉死实际端点
12. P1-11 AttachBilling 聚合优先级修正
13. P1-12 能力门控移出 `AutoManaged`；ChangeRouteState 校验 managed

**第四批（协议保真与体验）**
14. P0-7 放行原生不透明思考；补 `x-goog-api-key` 等禁用头
15. P1-7/9 Gemini 原生流式与转换严格性
16. P1-8.2/8.3 结构感知扫描 + 补漏检字段
17. P1-2/3/4/6 端点绑定、退池保留配置、观测隔离、删除与批量创建
18. P1-14 + P2 全部

---

## 五、与上一轮结论的关系

- 上一轮（`9cbc51f`）修的是**请求热路径**：预算释放、RPM 计数、拆锁、去重 Plan、模型可见性、连接复用、错误码映射、SSE 传输、服务端工具透传。
- 本清单暴露的是**另一层**：探测/冷却状态机、归属唯一性、同步续期、转换保真、账单聚合。两者不重叠，因此清单里绝大多数条目仍然成立。
- 唯一被本轮顺手修掉的是 **P1-8.1**（Schema 参数名误杀）。
