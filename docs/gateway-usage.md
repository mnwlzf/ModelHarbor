# 核心网关首轮使用说明

2026-12-04 路由维护更新：路由仅由模型探测结果自动生成，不提供人工创建；可调整已有渠道顺序/优先级/停用、解除冷却、启停或删除自动路由，配置版本与请求一致快照已实现，操作、API和升级说明以[路由维护与配置版本](routing-lifecycle.md)为准。以下首轮策略表的“稳定候选编号”已改为“保存的同层列表顺序”；历史说明保留供对照。

日期：2026-12-03。本文件描述首轮基线；本日新增的低频账单补全、四协议转换与 Gemini 接入以 [账单与协议更新](billing-protocol-update.md) 为准。当前验证范围：本地模拟上游、自动化测试和生产构建。历史Sub2API11笔费用对账已有证据，最新增量游标、思考/续接和固定版本客户端仍待实测；New API不在当前计划。

## 配置顺序

1. 在“站点与账号”添加站点、账号及该账号下的上游调用 Key。
2. 打开“管理模型”刷新目录。新发现模型默认启用，但这仅表示允许探测；实际请求前仍必须有该 Key、模型及协议的有效探测通过证据。
3. 打开上游 Key 的“计费与并发”。Sub2API 可填写站点中的 Key 编号，通过账号管理凭证自动核验；返回 Key 必须与本地保存调用密钥精确一致。也可人工确认余额类型、实际有效倍率、有效期与并发上限。当前只验收Sub2API，New API仅保留扩展位置。
4. 在上游 Key 打开自动维护与真实探测，探测通过后按模型自动聚合路由及其渠道，不提供手工创建路由、改名或添加渠道。可调整已有渠道的优先级、顺序和停用状态。**数字小的优先级层先使用；同一层请填写相同优先级。** 不同层代表备用关系，层内才应用成本/均衡/轮询等策略。
5. 打开自动路由的调度设置，维护策略、最大尝试次数、全程超时，以及普通输入/输出/缓存的最终价格与有效期；协议资格来自实际探测，不能人工声明。通道健康页可以检查并解除活动冷却；也可删除整个路由，删除后不会被下一轮维护立即重建。
6. 在“分发 Key”签发工具/项目入口，设置可选来源限制、倍率范围、策略覆盖、RPM/并发、有效期和额度；分发 Key 不绑定路由，请求会按模型和各项限制动态筛选候选。RPM/并发设为 0 表示无限制。完整密钥只显示一次。
7. 返回路由调度抽屉，按该分发 Key 和客户端协议预演；查看每条候选为什么参加或被排除。
8. 客户端使用本服务地址与新签发的下游 Key。打开“调用日志 → 转发请求”查看每次尝试链路；不要把“上游分页采集”标签页的未接入状态当作没有本地转发日志。

## 倍率、价格和额度

- 计费类型按上游 Key 核验。订阅/未知/已过期类型都排除；同账号另一个有效余额 Key 可以参与。
- 分组基础倍率与实际有效倍率分开。下游倍率条件只使用经过确认的实际有效倍率，不用基础倍率代替；实际倍率未知时，有倍率限制的分发 Key 不会使用它。
- 价格单位为统一的“记账单位 / 百万 Token”，内部用整数微单位保存。请自行统一美元、人民币或站点额度的口径。当前不自动读取价格、换汇或保证上游实际余额可支付。
- 输入的是包含上游分组/个人/时段倍率与采购换算后的最终价，系统不再次乘倍率。
- 不知道的价格留空；明确免费才填 0。没有有效价格不能参加成本优先，也不能执行有额度保证的请求。
- 消费上限是本地价格计算保护。输入暂按请求字节尺寸加保守余量预估，输出按客户端明确上限（Chat/Responses 未提供时设为 4096）；不将估算 Token 写成上游用量。
- 终身预算核对“已结算 + 所有预留”。单个请求所有尝试都累计预留；鉴权/429 明确拒绝可记为 0，但进行中的保守预留会到请求终结再释放。
- 无 usage、网络结果不明、流中断或进程重启不会被当作零消费；未知费用保留预留。目前尚无人工对账释放界面，应等待对账功能，不能直接改数据库或重放请求解决。

虚拟示例：同一个公开模型下，A 站点的账号甲有 Key A1（余额，实际倍率 0.8）和 Key A2（订阅）；B 站点账号乙有 Key B1（余额，实际倍率 1.2）。
下游项目仅允许 A/B 站点和 A1/B1，实际倍率上限为 1.0，策略为成本优先。结果只有 A1 参与：A2 订阅且不在白名单，B1 超过倍率上限。即使 A1 失败，也不能绕过上限自动转去 B1。详情会记录这些排除原因。

## 策略当前实现

所有策略先做来源限制、计费类型、目录、实际探测证据、协议、价格预算、冷却与并发硬过滤，然后选择最小可用优先级层。上游单 Key 并发与账号并发也支持 0（无限制）；同账号多个 Key 的账号并发取最小正数，全为 0 时无限制，未配置仍使用系统默认值。旧分发 Key 的 routeIds/followModelPool 字段不再参与授权，原有来源、倍率、预算和启停限制继续有效。

| 策略 | 当前行为 |
|---|---|
| 顺序优先 | 同层按稳定候选编号依次选择 |
| 分层轮询 | 先站点，再账号，再 Key，按请求次数轮转 |
| 均匀分摊 | 首轮与分层轮询使用相同的站点/账号公平轮转；尚不按 Token 或消费均摊 |
| 成本优先 | 已知有效价格 + 平滑成功率至少 90%，按本次估计费用升序 |
| 稳定优先 | 近期平滑成功率、样本数及综合评分排序；冷启动先验为 19/20 |
| 智能均衡 | 成功率 50%、估计费用 25%、首响应时间 10%、空闲负载 15%；按站点加权轮转，再在站点内轮转账号/Key |

这是完整方案的首轮实现。暂不包含软粘性、账号余额池、置信区间/尾延迟评分、半开恢复探测及自动成本学习。权重和基准尚需真实样本校准。

## 转发与失败切换边界

支持 POST：

- /v1/chat/completions
- /v1/messages
- /v1/responses

GET /v1/models 只显示下游 Key 有权使用且配置具备能力的模型。Bearer 或 x-api-key 可用于代理；与管理员令牌独立，不能互换。

首版支持同协议文本、函数/自定义工具及基础 SSE；不进行跨协议转换。图像/音频/文件与图片型内建工具（`file_search`、`code_interpreter`、`computer`）仍拒绝，避免误算费用。Responses 使用 store=false，暂拒绝 previous_response_id、conversation、item_reference、encrypted_content 与后台任务。客户端如依赖这些功能，需要等待账号绑定或适配工作。

### 服务端工具（联网搜索等）

`web_search`、`web_search_preview`、`web_search_20250305`、`google_search`、`deepseek_web_search`、`deepseek_read_url`、`url_context` 这类**由上游执行**的工具声明会**原样透传**给上游，不再按“非 token 特性”整单拒绝：它们不产生本地 token 计量，费用由上游自己的计费口径承担，本地账单仍只按 token 计算。上游若不支持，会返回它自己的 4xx，网关如实映射（不吞掉、不改写）。

响应侧放行并提供方工具块：`server_tool_use`、`web_search_tool_result`、`web_fetch_tool_result`（含加密 `signature`）。

历史回放时按上游能力处理：`claude*` 模型保留这些块（`signature` 用于还原网页）；其他厂商（DeepSeek/Kimi/GLM 等 Anthropic 兼容端点，只接受 text/thinking/tool_use/tool_result）会在转发前剥离服务端工具块，并在内容为空时补一条占位文本，避免上游整单 400 打断会话。剥离只影响本次转发内容，不改动客户端请求记录。


只有明确上游 401/403/429 且尚未提交响应，才自动在授权候选内重选；最多尝试 1–10 次。401/403 冷却上游 Key，429 冷却整个账号并遵守 Retry-After（上限 1 小时）。
5xx、网络异常、无效响应和流中断不盲目重放，并对后续独立请求设置通道短冷却（15 秒）；一旦提交任何响应头/内容就不切换。不能假定已经被上游接受的生成请求可安全重试。

请求上限 32 MiB，非流响应上限 64 MiB，SSE 总读取上限 512 MiB，单行上限 256 MiB、单事件默认同上且最多 4096 行。这些上限是为 agent 场景的大上下文与整块工具参数/内联媒体留出的余量，缓冲按需增长，未触及上限时不预占内存；可用 `MODELHARBOR_SSE_MAX_LINE_BYTES`、`MODELHARBOR_SSE_EVENT_MAX_BYTES`、`MODELHARBOR_SSE_EVENT_MAX_LINES` 覆盖（单行与事件字节最低 1 MiB）。超限返回 `upstream_stream_line_too_large`，与「上游流中断」区分。全程由路由超时限制；上游响应头及每次读取有 60 秒等待限制，下游每次写入有 30 秒限制。

## 日志看什么

测试环境建议保留应用标准输出的JSON日志。`http.request_finished`覆盖HTTP结束状态；`request_id`在管理API、拒绝入口和推理转发贯穿。每次尝试依序查看`gateway.candidate_selected`、`gateway.attempt_started`、`gateway.upstream_started`、`gateway.upstream_headers`、`gateway.relay_finished`、`gateway.attempt_finished`、`gateway.attempt_settled`及`gateway.request_finished`。`gateway.relay_finished.phase`区分transport、headers、正文读取、响应校验、转换、客户端写入和流式阶段；`gateway.transport_*`在DEBUG显示DNS/TCP/TLS/连接复用/写请求耗时；`gateway.stream_finished`列出帧数、累计大小、终止帧、失败阶段和安全错误类。关注`request_id/route_id/route_version/attempt/channel_id/account_id/token_id`及客户端/上游协议，结合HTTP状态、TTFT、上下文/流限制、响应提交、usage、费用、成本预留和冷却判断自动切换是否合理。只有未提交前明确的401/403/429允许切换；5xx、超时、未知结果/流中断和Responses续接都不能盲目重放。

计费后台每页有单独`read_id`，事件顺序为`billing.read_reserved/page_started`、`platform.http_started/http_headers`、`billing.page_failed`或`billing.page_committed`。相同request_id/logical attempt和usage读取行通过哈希`billing_ref`连接；`billing.request_matched`在账单关联和游标事务提交后才打印，含本地请求ID/尝试号与账单引用摘要。按`account_id/model/day/page`筛选，检查`checkpoint_time/checkpoint_id/head/tail/next_page/completed_rounds/pending_count/matched_count/next_at`。回滚不会留下“已匹配”日志。

能力探测用`token_id/visit_id/model/client_protocol/upstream_protocol/feature`串联`model_pool.work_started`、`platform.http_*`及`catalog/probe/continuation_probe_*`。同源门等待用DEBUG的`work_waiting`；重点核对失败类别、HTTP码、预算租约、配置/目录版本和usage。管理同步查`management.sync_*`，认证轮换查`management.refresh_*`；进程启动摘要含代码版本、结束含阶段和错误分类。错误原文、堆栈以外的调用内容及URL不写日志；panic只保留本地栈。

应用不会把认证头、管理员/模型密钥、管理会话凭证、请求正文/工具参数/思考正文、模型输出、上游原始错误正文、完整URL/查询或原始客户端地址写入这些日志。上游关联ID用带前缀的短SHA-256引用跨worker匹配，精确值仍只在经过管理员鉴权的请求详情中。对外排查可发送相关时间窗口的日志事件、请求ID和脱敏请求详情，不要发送认证文件、环境变量或原始数据库。

默认`MODELHARBOR_LOG_LEVEL=INFO`，记录主要业务阶段；测试时可设为`DEBUG`，增加候选排除、同源等待和底层网络阶段。也支持`WARN`/`ERROR`；非法级别会拒绝启动，不把输入原文输出。经过服务中间件的请求都有本平台`x-request-id`，忽略/覆盖调用者提供的同名ID；早期路由或ID生成失败时不保证有ID。浏览器获取静态文件走低噪声DEBUG。`diagnostic_code`补充转换失败类别（例如`upstream_response_conversion_unsupported_reasoning`），不记录思考正文，也不改变原有客户端错误码。

使用仓库`compose.yaml`时，日志驱动默认`json-file`，每份20MiB、最多5份，可通过`MODELHARBOR_LOG_MAX_SIZE`/`MODELHARBOR_LOG_MAX_FILES`调整。日志输出到标准输出/标准错误，不写数据库，也不会自动打包数据库或凭证。实际Compose配置若独立维护，需同步上述环境变量与logging字段。

Docker测试环境需要使用包含本次改动的镜像，在`.env`设置`MODELHARBOR_LOG_LEVEL=DEBUG`后重新创建容器；复现完成后导出近30分钟：

```bash
docker compose up -d
docker compose logs --since 30m --no-color modelharbor > modelharbor-diagnostics.log
```

Windows直接运行时可先设置`$env:MODELHARBOR_LOG_LEVEL='DEBUG'`，再将程序标准输出重定向至日志文件。Windows普通文件不会自动轮转，需要由启动脚本或运维工具管理保留期。排查材料建议包含：复现时间与时区、对应请求ID、相关日志时间窗口、入口协议/公开模型、预期和实际结果；正文与凭证无需提供。

“转发请求”列表由服务端分页，支持分发 Key、状态、精确模型筛选，以及“仅看已切换”。管理 API 还支持 from（包含）/to（不包含）RFC3339 时间范围。页码与每页条数也写在 URL 上（`page`/`pageSize`），换筛选条件时自动回到第 1 页。

`status` 可以给一个值，也可以给逗号分隔的多个值（例如 `status=upstream_error,outcome_unknown`，一次取回“最近失败”，不必每个状态发一次请求）；列表与概览条共用同一组条件。每个值仍走同一份状态白名单，出现未知值返回 400 `invalid_status`；值之间不要带空格（`a, b` 里的 ` b` 不在白名单，同样是 400），空项会被跳过，重复值自动去重。

列表上方是**流量概览条**（`GET /requests/summary`），五张卡依次回答：请求总数、成功率、耗时 P50、候选切换、Token 合计；卡片下方是可直接点的状态、失败原因与模型 Top5 标签，点一下把该值变成筛选条件，再点一下取消。口径写清楚，避免同一个数被两种读法解读：

- 概览与列表共用同一个 WHERE 构造器（`requestWhere`），所以页头的数字永远描述表里的那批行，不会出现“总数 100 但翻页只有 3 条”的错位。
- 成功率 = 成功 ÷（成功 + 失败 + 结果未知）。进行中还没有结论、客户端取消不是服务失败，两者都不进分母；结果未知（`outcome_unknown`、`interrupted`：请求已发出，但没有给调用方任何可用响应，是否已计费同样未知）既不是成功也不该被忽略，计入分母，同时在请求总数卡片的注解里单独列出。取消与进行中仍计入总数并在注解里单列。
- 耗时按已结束请求取最近秩分位（P50 = 第 `ceil(0.5n)` 条，P95 同理），`sampled` 是参与取值的条数；没有样本时显示 — 而不是 0。
- 切换 = 换过上游候选的请求数，占比以总请求数为分母。
- Token 合计只累加上游实报（`source=upstream_reported`）的输入 + 输出，另给出实报条数；未报告的请求不会按 0 计入。
- 状态/原因/模型桶各取 Top5 并附计数，空原因码不占位。

展开请求可看到：

- 请求 ID、分发 Key、公开模型/协议、状态、总耗时和总尝试次数。
- 按序列列出每次尝试的站点 / 账号 / 上游 Key，显示是否发生切换。
- 实际模型、上游请求 ID、HTTP 状态、标准错误码、每次耗时、首响应时间、已发送字节。非流式首响应统计上游响应头；流式统计首个数据事件。
- 普通输入、输出、缓存读/写用量与上游实报来源；缺项明确未知。
- 本次和请求总费用、未知消费保留预留，以及费用来源。
- 当时的候选完整快照、分组/实际倍率、评分、样本数和排除原因。

不记录完整密钥、管理凭证、请求消息/工具参数、模型正文或原始上游错误报文。列表里的 request HTTP 状态是网关逻辑结果；流中途失败时，网络响应可能已经是 200，应以状态和尝试结果判断。

## 管理 API

均要求管理员 Bearer，前缀 /api/v1/admin：

| 方法 | 路径 | 用途 |
|---|---|---|
| GET / POST | /downstream-keys | 列表 / 签发（完整密钥仅 POST 返回） |
| PUT | /downstream-keys/{id} | 更新策略（模型授权 models、来源、倍率、限流、额度、到期） |
| PATCH | /downstream-keys/{id} | enabled 或 revoke=true |
| GET / PUT | /tokens/{id}/gateway | 上游 Key 计费类型、倍率、有效期、并发 |
| POST | /tokens/{id}/inspect-billing | Sub2API 元数据核验，请求 upstreamId |
| GET / PUT | /routes/{id}/gateway | 路由调度、协议和最终价格配置 |
| POST | /routes/{id}/gateway-preview | 按 keyId、protocol、input、output 预演 |
| GET | /requests | page、pageSize（最多 100）、keyId、status（可逗号分隔多值）、model、switched、from、to |
| GET | /requests/summary | 与 /requests 相同的筛选（不含分页，status 同样可逗号分隔多值），返回 total、switched、byStatus、reasons、models、durationMs、usage |
| GET | /requests/{id} | 请求及全部尝试 |
| GET | /model-pools | 模型池分页：page、pageSize（最多 50）、search、reach（ready / unreachable / all）、siteId；返回 total、reachable、unreachable、managedModels、stateCounts、sources、models |
| GET | /status | 进程与存储状态：name、version、database（ready / unavailable）、capabilities、timeZone |

`GET /model-pools` 新增 `stateCounts`：按模型原始状态（`ready` / `pending` / `blocked` / `failed` / `conflict` / `retired`）给出的计数，口径与 `total` 完全一致——同一份结果集，reach 拆分之后、分页之前——所以各状态之和等于 `total`，而不是只数当前这一页（每页最多 50 个）。结果为空时返回 `{}`，不会是 `null`；字段缺省表示旧后端没给，页面只能退回按当前页的模型名单数。归到「可用 / 未验证 / 受阻」三档由前端决定。

`GET /status` 的 `database` 现在是真实探测值：存储句柄存在并且能应答一次 ping 才返回 `ready`，句柄不存在或探测失败返回 `unavailable`。接口本身仍然返回 200，只有这个字段说明存储有没有应答——此前它是写死的 `ready`，数据库已经不可用时页面仍显示「存储就绪」。

下游策略可用 PUT /downstream-keys/{id} 原地修改：密钥、前缀、签发时间、启停/吊销状态与历史请求都保留，无需重新分发。`models` 是模型级授权维度，空数组表示不限模型；非空时只允许名单内的路由名。来源范围由 ID 勾选（`siteIds`/`accountIds`/`tokenIds`）与名字规则（`sourceRules`：`site`/`account`/`token`）共同决定，**同一层级内与跨层级之间都取并集**——勾中的每个节点是一个独立分支，跨站点勾选不会互相排除，名字规则命中的新 Key 也会自动进入授权范围。模型规则、实际倍率窗口、预算、并发与冷却再与这个来源集取交集。

## 部署与未完成验收

schema v3 → v4 只新增网关表，原站点/账号/Key/目录/路由保留；重复启动不重复创建表。迁移前停服务并备份整个 data 目录及旧二进制，不能仅复制正在运行的主 DB。
只支持同一数据目录单进程运行；并发轮转等内存状态未做分布式共享，不承诺多实例部署一致性。

当前Sub2API已有小页精确ID补账；最终时间+ID游标、跨午夜/迟到/一天缓存的持续实测与状态语义仍待验收。New API不列当前任务，全量永久归档不作为当前承诺。Windows桌面、旧卷升级恢复、浏览器及固定客户端均需单独验收。
