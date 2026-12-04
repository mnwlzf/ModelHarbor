# ModelHarbor 代码审查报告（缺陷与性能）

- 审查日期：2026-12-04
- 审查基线：`f21c342`（含未提交的分发 Key 删除改动一并纳入审查）
- 审查方式：四个分片并行只读审查（持久化 / 网关与协议 / 接口与安全 / 前端与部署）+ 主审交叉复核
- 静态检查：`go vet ./internal/...` 无告警；`npm --prefix web run typecheck` 通过
- 说明：本报告只列**可定位、可解释**的真实缺陷与性能问题，不包含风格、命名、注释类意见。标注【已复核】表示主审逐行确认；标注【待复核】表示需进一步验证才能定性。

## 级别定义

| 级别 | 含义 |
|---|---|
| P0 | 数据损坏、安全漏洞、资金错误，需立即处理 |
| P1 | 功能错误或确定性性能退化，规模上去必然暴露 |
| P2 | 边界缺陷、错误语义失真、可维护性隐患 |
| P3 | 纵深防御、资源生命周期、一致性改进 |

## 结论摘要

1. **没有发现可直接利用的 P0 漏洞**：管理员令牌常量时间比较、全链路严格 JSON 解析、逐接口响应上限、凭证 AES-GCM + AAD 绑定、上游响应白名单校验、SQL 全参数化、无 `os/exec`、无路径穿越——这些最容易被做错的地方都做对了。
2. **真正的风险是「规模」而不是「正确性」**：SQLite 单连接 + 全局引擎锁 + 每请求数十到数百次查询，把网关吞吐压到几十 RPS 量级；这四项必须成组重构，单独优化任一项收效有限。
3. **两类资金/资源类隐患必须优先**：明确被上游拒绝（400/404/422）的请求仍占用预算额度且永不释放；换绑管理凭证后旧 `upstream_id` 残留，可能导致用新账号凭证误删/误改上游 Key。
4. **前端的主要问题同样是请求放大**：站点详情与签发 Key 页面按站点/账号逐条扇出请求，且与当前标签页无关；首屏 1.39 MiB 未压缩、无缓存头。

---

# 一、P1（优先修复）

## 1.1 网关全局锁内执行数据库 I/O，叠加单连接池 → 吞吐被锁死【已复核】

- 位置：`internal/gateway/engine.go:425-441`（`Admit`）、`internal/persistence/store.go:42`（`SetMaxOpenConns(1)`）
- 现象：`Admit` 持有 `Engine.mu`（同一把锁保护 inflight 计数、轮转状态、候选选择）期间执行 `RecentAccepted`（查询）与 `BeginProxyRequest`（写事务，内含预算 `SUM` 聚合）。SQLite 仅 1 条连接，所有读也被串行化。
- 影响：不同下游 Key、不同路由的请求互相队头阻塞；一次 5 秒的 `busy_timeout` 等待期间整个网关 0 吞吐；P99 与上游无关地被本机数据库决定。
- 建议：inflight 改为原子计数/分片锁（纯内存，微秒级）；RPM 用进程内令牌桶，DB 仅做持久化审计；预算校验改为单行计数表（见 1.4）；读路径改用只读连接池（WAL 下 `MaxOpenConns>1`），写仍单写者。

## 1.2 每请求查询放大：`Plan` 每候选 7~8 次查询，且每请求调用两次【已复核】

- 位置：`internal/gateway/engine.go:133/194/214/250/271/292`；调用点 `internal/gateway/handler.go:207`、`:315`
- 现象：每个候选依次查询 `TokenGatewaySettings`、`ModelSetting`、`ChannelHistory`、`Cooldown`×3、`AccountConcurrencyLimit`、`SiteOptions`；准入前调用一次 `Plan`（结果几乎被丢弃），进入重试循环后每个 attempt 再调用一次。
- 影响：C=5 的候选集，单请求约 80 次 Plan 查询；重试时线性翻倍；与 1.1 叠加即为吞吐天花板。
- 建议：删除 `handler.go:207` 的预演；按 `token_id IN (...)`、`scope IN (...)` 批量装载配置与冷却；进程内加 1~3 秒 TTL 的只读快照缓存（路由/定价/限额变更时按版本号失效）。

## 1.3 路由配置每次请求、每次重试全量重读，且 `loadRoutes` 本身是 2N+1 条 SQL【已复核】

- 位置：`internal/persistence/routes.go:92-119`；调用点 `internal/gateway/handler.go:182`、`:278`、`:540`
- 现象：先查全部路由，再对每条路由各查一次 channels 与一次 settings；请求只需要 1 条路由却加载全部；failover 每次再全量读一次。
- 影响：10 条路由 + 3 次重试 ≈ 84 条 SQL，全部串行在唯一连接上；失败风暴时恰好是最需要吞吐的时刻。
- 建议：新增 `RouteByName(ctx, model)`（route+channels 一次 JOIN、settings 一次）；`loadRoutes` 改为 3 条批量查询一次组装；重试时只校验配置版本号（`routes.version` 已存在）而非重读。

## 1.4 预算永久泄漏：明确被拒绝的请求仍记为「成本未知」并占用额度【已复核】

- 位置：`internal/gateway/handler.go:415-436`；预算聚合 `internal/persistence/gateway.go:310`
- 现象：只有 `result.Retry`（401/403/429）才把成本显式置 0；上游 400/404/422（`relay.go` 已归类为 `upstream_request_rejected`，可确定未产生 token）走 `CostMicro == nil` 分支 → `unknown=true` → 预留不释放。而预算校验是 `SUM(reserved_micro+settled_micro) WHERE key_id=?`，无状态与时间过滤，历史行永久参与。
- 影响：每次失败永久吃掉一份预算，长期运行后 Key 被 `key_limit_or_budget_exceeded` 静默锁死，只能人工改预算。
- 建议：按 `result.Code` 分类释放——`upstream_request_rejected` / `upstream_auth_rejected` / `upstream_rate_limited` / `upstream_invalid_*` 一律置 0 并释放预留；仅 `outcome_unknown` / `stream_interrupted` 保留。预算累计改为增量计数列，不再对历史求和。

## 1.5 换绑管理凭证后未清理 `upstream_id`，可能误删/误改上游 Key【已复核】

- 位置：`internal/persistence/management.go:157-180`（换凭证只清 snapshot 与会话）、`internal/persistence/store.go:302`（只在密钥匹配时更新 `upstream_id`）、消费方 `internal/httpapi/tokenwrite.go:61-69`
- 现象：把账号管理凭证换成另一个上游账号后，旧 Key 的 `account_tokens.upstream_id` 仍指向旧账号的 Key ID；身份校验依赖的 snapshot 已被清空，新身份被直接接受。此后对该 Key 执行改名/删除，会用**新账号凭证**操作同号的上游 Key。
- 影响：误删/误改上游真实资源（不可恢复），计费任务与台账跨账号错配。
- 建议：换绑凭证的同一事务内 `UPDATE account_tokens SET upstream_id=0 WHERE account_id=?`，并清理该账号的 `billing_*` 状态；`pushTokenChange/pushTokenDelete` 增加「upstream_id 必须由当前 snapshot 命中」的二次校验。

## 1.6 级联删除不完整：计费表与 `account:`/`channel:` 冷却残留，rowid 复用后被新账号继承【已复核】

- 位置：`internal/persistence/deletion.go:109-121`
- 现象：只清 `billing_options/billing_tasks/billing_reads` 与 `gateway_cooldowns` 的 `token:` 作用域；`billing_pending`、`billing_ledger`、`billing_matches`、`billing_gates` 以及 `gateway_cooldowns` 的 `account:N` / `channel:M` 全部残留。所有表主键为 `INTEGER PRIMARY KEY`（无 `AUTOINCREMENT`），删除最大 id 后新插入会复用该 id。
- 影响：新账号可能一创建就命中旧的 `billing_gates(paused=1)` → 计费同步永久静默不跑；旧账号的 pending 计数显示到新账号；`channel:` 冷却残留会短暂阻断新渠道。
- 建议：级联内补齐 `billing_pending/ledger/matches/gates` 与 `account:`/`channel:` 冷却清理；主键加 `AUTOINCREMENT` 或改为显式 ID 序列，从根上杜绝 id 复用继承。

## 1.7 刷新令牌轮换丢失 + 凭证变更绕过账号锁【已复核】

- 位置：`internal/managementauth/manager.go:178-192`、`:276`；`internal/httpapi/billing.go:99`、`internal/httpapi/management.go:243`
- 现象：`refresh()` 先调上游 `/auth/refresh`（上游立即作废旧 refresh token），随后才做 `RefreshSessionCAS`。若此时 DB 中凭证被并发修改，CAS 失败 → 上游已发出的新 token 被丢弃、DB 仍存已作废的旧 token；后台 `RefreshDue` 用 `_ =` 吞掉错误，既不写 `reauth_required` 也不进退避。而 `PUT /accounts/{id}/credential` 与带 `accessToken` 的 `PUT /accounts/{id}` 直接写库，**不取**账号级会话锁。
- 影响：凭证轮换与后台续期并发时，账号会在 access token 过期后静默失效，UI 长期显示「退避中」而非「需重新认证」。
- 建议：把「轮换已发生但落库失败」定义为独立错误并强制写入 `AccessState=rejected`、`LastRefreshError=reauth_required`；所有写凭证的入口统一走 `Manager.WithAccountLock`；`RefreshDue` 至少记录失败原因。

## 1.8 每个上游 attempt 新建 Transport 并立即关闭空闲连接 → 完全禁用连接复用【已复核】

- 位置：`internal/gateway/handler.go:400-402`、`internal/platform/site_options.go:139-158`
- 现象：`SiteClient` 每次 `Transport.Clone()` 出新连接池，Relay 返回后立刻 `CloseIdleConnections()`。
- 影响：每个请求都重新做 TCP + TLS 握手（跨地域 50~200ms 直接叠加到 TTFT），`MaxIdleConnsPerHost` 形同虚设，上游侧连接数暴增易触发限流。
- 建议：按 `siteID`（或 siteID+proxyURL）缓存 `*http.Client`，仅在站点配置变更时重建；删除 per-attempt 的 `CloseIdleConnections`。

## 1.9 前端请求放大：签发 Key 页串行扇出、站点详情逐账号拉取且与标签无关【已复核】

- 位置：`web/src/pages/DownstreamKeys.tsx:12`、`web/src/pages/RouteEditor.tsx:10`；`web/src/pages/Sites.tsx:56-60`
- 现象：① `key-options` 用三层 `for...of` + `await` 串行请求（1+S+A 次），10 站点 × 5 账号 ≈ 61 次串行往返；任何站点/账号/Key 变更都会触发重跑。② 站点详情即使停留在「账号管理」标签也会为每个账号拉一次 tokens，且 queryKey 里拼了 `enabled`，开关任一账号会重新扇出全部账号。
- 影响：进入页面后数秒空态；后端被 N+1 打点；规模增长后线性恶化。
- 建议：后端新增聚合端点（如 `GET /key-options` 一次返回三元组、`GET /sites/{id}/tokens` 一次返回该站点全部 Key）；标签页计数直接用已有的 `keyCount` 求和；`enabled` 条件加上 `segment === 'keys'`。

## 1.10 迁移遇到一行坏 JSON 直接导致服务无法启动【待复核】

- 位置：`internal/persistence/billing_incremental.go:78-84`、`internal/persistence/billing_correlation.go:45/63`
- 现象：对整张 `billing_ledger` 执行无 `WHERE` 的 `UPDATE ... json_object(json_extract(...))`，任一行 `record` 非合法 JSON 即抛 `malformed JSON`，事务回滚、`schema_migrations` 未写 → 每次启动重试并失败。
- 影响：升级后服务完全起不来，只能人工修库。
- 建议：先用 `json_valid()` 过滤/隔离坏行再做重写；`json.Unmarshal` 失败改为跳过并计数，保证迁移必定能推进。

---

# 二、P2（重要缺陷）

| # | 问题 | 位置 | 影响 | 建议 |
|---|---|---|---|---|
| 2.1 | `ChannelHistory` 每候选取 100 行完整 attempt JSON（内嵌整份决策快照）并全部反序列化【已复核】 | `internal/gateway/engine.go:214`、`internal/persistence/gateway.go:671` | 单请求 MB 级 JSON 解析，GC 压力与历史量正相关 | 新增轻量统计表或只取 `status/ttft_ms` 三列；不要反序列化 `Decision` |
| 2.2 | `/v1/models` 对每条路由跑 4 次 `Plan` | `internal/gateway/handler.go:540-566` | 50 路由 × 5 候选 ≈ 8000 次查询/次请求，可打满 DB | 用一条 SQL 判定可见性，或按版本号缓存结果 |
| 2.3 | 请求体被完整解析 6~10 次（`jsonsafe` 本身是双遍） | `handler.go:85/110/174`、`protocol/validate.go:13`、`convert.go:613` | 大 body（8MB）放大 10 倍分配，GC 抖动 | 一次校验后复用解析树；`ConvertRequest` 增加 `validated` 参数 |
| 2.4 | SSE 单行 1 MiB 上限截断流 | `internal/gateway/relay.go:257`、`converted_stream.go:30` | 大 delta/长工具参数被截断，且归因为「上游中断」 | 改用无单行上限的分行器，或提高上限并单独识别 `ErrTooLong` |
| 2.5 | 每个 SSE 事件被重复 JSON 解析 3 遍、无缓冲写 | `relay.go:279/302`、`converted_stream.go:58` | 流式 CPU 与 token 数线性相关 | 复用已解析 map；仅当包含 `usage` 才解析；用 `bytes.Buffer` 批量写 |
| 2.6 | 错误码映射失真：上游 4xx/429 一律变 502；容量不足变 503 `no_eligible_upstream` | `handler.go:464-466`、`:229-231`、`:343` | 客户端无法区分「请求有问题」与「网关坏了」，重试策略被误导 | 保留上游 4xx 语义；并发满返回 429 + `Retry-After` |
| 2.7 | `hasStateReference`/`textCostOnly` 把工具 Schema 的**字段定义**当成实际使用【待复核】 | `handler.go:571-603`、`:485-538` | 合法工具调用被 400 拒绝 | 遍历时跳过 `properties/parameters/$defs` 子树 |
| 2.8 | `proxy_requests`/`proxy_attempts` 无保留策略，billing worker 每 10s 全表扫描 | `internal/billing/worker.go:32`、`internal/persistence/billing.go:49` | 越用越慢，且抢占唯一连接 | 加 `billing_seeded` 标记列 + 部分索引；引入 30 天分批清理 |
| 2.9 | 连接级 PRAGMA 只打在首条连接上【待复核】 | `internal/persistence/store.go:42-46` | 连接被驱动丢弃后 `foreign_keys` 静默失效，级联与 RESTRICT 保护形同虚设 | 改用 DSN `?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)...`，启动自检 |
| 2.10 | 所有写事务为 DEFERRED，外部并发写者会触发不受 `busy_timeout` 保护的 `SQLITE_BUSY_SNAPSHOT` | 全包 `BeginTx(ctx,nil)` | 偶发 500，难复现 | DSN 加 `_txlock=immediate`，或加实例文件锁 |
| 2.11 | 单行 `sites.options` 坏 JSON 让整个站点列表 500 | `store.go:285`（对比 `:357` 的静默降级） | 一行坏数据导致 UI 主页面不可用，连删除入口都打不开 | 与 `accountCosts` 一致降级为默认值 + 标记 |
| 2.12 | `pruneRouteSettings` 吞掉 JSON 错误，残留已删 channel 配置 | `internal/persistence/deletion.go:151` | 后续保存该路由网关设置持续 `ErrRouteConflict`，配置被锁死 | 解析失败时重置为默认配置或让事务回滚 |
| 2.13 | `EnableTokensByUpstream` 逐条 UPDATE、不开事务 | `store.go:596-607` | 批量 100 个 Key = 100 次 fsync；部分成功无法判断 | 包事务 + 分批 `IN (...)` 一次完成 |
| 2.14 | 关键查询缺索引（`proxy_requests.status`、`billing_tasks.next_at`、`route_channels.token_id`） | `gateway.go:469`、`billing.go:151`、`store.go:624` | 启动恢复、计费调度、删除 Key 全表扫 | 统一 `migrateIndexes()` 幂等补索引 |
| 2.15 | `inspectBilling` 把内部错误原文回显给前端 | `internal/httpapi/gateway.go:428` | 泄露 vault/SQLite 细节；需重新认证却报 502 | 复用 `tokenWriteError` 映射，固定文案 |
| 2.16 | 批量按分组建 Key：持账号锁串行写、无整体超时、失败后重试可能重复创建【已复核】 | `internal/httpapi/keygroups.go:170-209` | 最坏持锁 ~400s，阻塞该账号后台续期/同步；重试重复消耗上游配额 | 加 60s handler 超时、限制批量、失败提示「可能已创建，请先同步」、错误改为固定码 |
| 2.17 | 前端 `api()` 无超时/无中止，丢弃 `error.code`，冲突检测靠中文字符串匹配 | `web/src/api.ts:40-44`、`RouteGateway.tsx:27` | 反代挂起即永久 loading；服务端文案一改冲突保护失效 | 抛带 `status/code` 的错误；`AbortSignal.timeout` 并透传 signal |
| 2.18 | 主协议被 `protocols[0]` 静默改写，UI 无「主协议」概念 | `web/src/pages/RouteGateway.tsx:26` | 一次勾选即可改变实际转发协议，可能触发转换失败或上游 4xx | 显式 `primaryProtocol` 单选并校验属于 `protocols` |
| 2.19 | 时间/价格有效期是自由文本，前端零校验，与后端 RFC3339 + ≤31 天规则不一致 | `RouteGateway.tsx:41`、`DownstreamKeys.tsx:65` | 提交后 400 且不指明字段/候选，100 候选时无法定位 | 换 `DatePicker`，加与后端一致 validator，后端返回字段级错误 |
| 2.20 | 站点自动检测竞态：旧响应覆盖新 URL 的平台类型 | `web/src/pages/SiteEditor.tsx:24-46` | 平台类型存错 → 后续凭证/同步/会话全部走错适配器 | 照搬 `Sub2APIAccountEditor.tsx` 的 `revision` ref 守卫 |
| 2.21 | 全表共享一个 mutation 的 `isPending`，点一行整页转圈 | `Sites.tsx:134/140/148`、`DownstreamKeys.tsx:30` 等 | 交互反馈错误，其他行被无谓禁用 | 用 `mutation.variables` 或按行维护 pending 集合 |
| 2.22 | 大列表无分页 + 多路轮询叠加 | `BillingPanel.tsx:18/27`、`DownstreamKeys.tsx:27`、`SessionSettings.tsx:9` | 每 15s 全表重渲染；后台标签仍在请求 | 加分页/虚拟滚动；轮询加 `document.hidden` 与标签页判断 |
| 2.23 | 前端产物 antd 单 chunk 1.19 MiB，无路由懒加载；首屏 1.39 MiB | `web/vite.config.ts:5`、`App.tsx:7-10` | 首屏可交互时间与带宽成本高 | `React.lazy` 拆页；antd 按需/图标单独拆 chunk |
| 2.24 | 静态资源无 `Cache-Control`/`ETag`、无 gzip/br | `internal/httpapi/server.go:704-713` | 每次刷新重下 1.39 MiB 未压缩 JS | hashed 资源 `immutable` 长缓存；构建期预压缩 |
| 2.25 | 缓存失效清单漏项（`routes`、`token-models`、`route-health`、`billing-sync`） | `Sites.tsx:63`、`RouteGateway.tsx:27` | 目前靠 staleTime=0 与重挂载自愈；调高 staleTime 后变持续陈旧 | 集中 query key 常量 + 统一失效函数 |
| 2.26 | 管理员令牌未规范化：仅空白值跳过校验、尾随换行可用 → 永久 401 且无诊断【已复核】 | `internal/config/config.go:29`、`cmd/modelharbor/main.go:70` | 控制台彻底无法登录，日志无线索 | `TrimSpace` 后再校验，并与请求侧字符集一致；非法直接 fail-fast 报字段名 |
| 2.27 | 站点探测跟随重定向（`CheckRedirect=nil`），与全局不跟随策略不一致【已复核】 | `internal/platform/detect.go:33` | 被探测方可把请求 302 到内网地址（管理端盲 SSRF） | 仅允许同 host 的 http→https 单跳；必要时拒绝私网/环回解析结果 |

---

# 三、P3（改进项）

1. **只增不减的内存与表**：`Engine` 的 inflight/rotation map、`managementauth.locks`、`endpointRotation`、`gateway_cooldowns` 均无淘汰路径；`idleBody.Read` 每次读都新建 timer（32MB 响应数千次分配）。建议归零即删、定期清理过期冷却、改用读超时替代 per-read timer。
2. **panic 恢复语义**：`server.go:128-133` 无条件写 500 JSON；若响应已开始输出会拼出「半截流 + JSON」，且吞掉 `http.ErrAbortHandler`；`Logger` 为 nil 时二次 panic。
3. **后台 goroutine 未纳入生命周期**：`tokenwrite.go:87-94` 的 `refreshAccountAsync` 无 WaitGroup/关闭信号，进程退出时可能写库报 `database is closed`；失败被 `_ =` 吞掉。
4. **错误码一致性**：`billing-resume`/`billing-options` 对不存在账号返回 500（应 404）；同步设置阈值在 httpapi 与 persistence 两处不一致（5–1440 vs 1–10080）。
5. **先写上游后写本地，失败文案相反**：`tokenwrite.go` 中改名/删除在上游成功、本地失败时提示「上游操作未完成，本地未变更」，实际相反；删除路径还存在 `TokenRouted` 预检查与事务内复查的 TOCTOU。
6. **`Server.Auth`/`Gateway` 惰性初始化构成数据竞争【待复核】**：未注入时并发请求可能各自创建 Manager（同账号出现两把锁）。建议构造期注入或 `sync.Once`。
7. **`_ =` 吞错**：`gateway.go:100/109` 的 `json.Marshal` 失败会把空 policy 落库，签发出一把永久无法鉴权的死 Key。
8. **`/api/v1/admin/status` 硬编码 `database: "ready"`**：与 `/healthz` 的真实 Ping 结果可能矛盾。
9. **缺少 CSP**：管理员令牌存 `sessionStorage`，一旦出现 XSS 可直接外带；建议加 `default-src 'self'` 等策略与 `Permissions-Policy`。
10. **可访问性**：表格内 `Switch` 无 `aria-label`、日志筛选只靠 placeholder、路由选中态无 `aria-current`。
11. **CI 与镜像**：`ci.yml` 对 push+PR 双跑且无 lint/独立 typecheck 门禁、无 `timeout-minutes`；PR 也跑 QEMU arm64 构建且 `cache-to` 缺失；Dockerfile 基础镜像用可变标签（`golang:1.27-alpine` 与 `go.mod` 的 1.24 不一致）、无 BuildKit 缓存挂载；compose 无日志轮转与资源限制。

---

# 四、性能专项（按收益排序）

| 热点 | 现状 | 量化 | 修复收益 |
|---|---|---|---|
| 请求路径 SQL 数量 | 单请求约 `16×C + 2×(2R+1)` 次查询 | C=5、R=10 ≈ 120 条 SQL | 批量化 + 快照缓存后降到个位数 |
| SQLite 连接 | `MaxOpenConns(1)`，读写共用 | 吞吐上限 ≈ 单查询延迟的倒数 | 读连接池化（WAL）后并发读 |
| 引擎锁粒度 | 全局互斥覆盖 DB I/O | 并发下线性排队 | 拆锁后并发度与 CPU 成正比 |
| 连接复用 | 每 attempt 新建 Transport | 每请求多 1 次 TCP+TLS（50~200ms） | 复用后 TTFT 明显下降 |
| 历史反序列化 | 每候选 100 行完整 JSON | 单请求 MB 级解析 | 轻量统计表后降到 KB 级 |
| 前端请求 | 站点详情/签发页 1+S+A 扇出 | 10 站点×5 账号 ≈ 61 次 | 聚合端点后 1~2 次 |
| 首屏体积 | 1.39 MiB 未压缩、无缓存头 | 每次刷新全量重下 | 懒加载 + 预压缩 + immutable 缓存 |

建议把「每请求 SQL 条数」「每请求分配字节数」「TTFT」三项固化为基准测试指标（`go test -bench` + 计数型假上游），防止后续回退。

---

# 五、已核对、确认无问题的方向

- 管理员鉴权：仅接受 `Authorization: Bearer`，常量时间比较哈希，`/api/v1/admin/` 整棵子树受保护，`/api/` 其余一律 404。
- 会话 CAS：`lifecycleCAS` 在同一事务内常量时间比对 access+refresh；`RefreshSessionCAS` 校验身份绑定。
- 注入面：全参数化 SQL；`requireColumns`/`deleteCascade` 的字符串拼接全部来自常量；无 `os/exec`；qqbot 目标 ID 强校验、`auto_escape=true`、不跟随重定向。
- 路径穿越：SPA 用 `path.Clean` + `fs.Sub(embed)`，无用户可控文件系统路径。
- 出站策略：除 2.27 外，所有客户端 `ErrUseLastResponse` 且 `Proxy=nil`（不继承系统代理）；自定义头黑名单覆盖鉴权/逐跳/`x-forwarded-*`。
- 敏感信息：`RefreshToken`、`ManagementKey.Secret`、`apiKey` 均 `json:"-"`；快照落库前清空密钥；日志零凭据；`admin.token` 0600。
- 前端：无 `dangerouslySetInnerHTML`/`innerHTML`/`eval`；无定时器泄漏；40+ 处接口路径与后端 63 条路由逐一比对无错配；`tsc` 零错误。

---

# 六、建议修复路线

**第 1 批（资金与数据安全，建议立即）**
1.4 预算释放规则 → 1.5 换绑清理 `upstream_id` → 1.6 级联补齐 → 1.7 续期状态机与账号锁 → 2.26 管理员令牌规范化

**第 2 批（性能架构，一次成组改）**
1.1 拆锁 + 读连接池 → 1.2/1.3 批量化与快照缓存 → 1.4 的预算计数表 → 2.1 轻量统计 → 1.8 连接复用

**第 3 批（体验与交付）**
1.9 前端聚合端点 → 2.23/2.24 体积与缓存 → 2.17 超时与错误码 → 2.18/2.19/2.20 语义正确性 → 2.21/2.22 交互与轮询

**第 4 批（清理与加固）**
P3 全量 + 2.25（必须在调高 `staleTime` 之前完成）

---

# 附录：本次审查的边界

- 未执行真实上游联调、未做压力测试、未做浏览器视觉与交互验收、未在 Docker/arm64 环境复跑。
- 未覆盖 `scripts/qa` 的运行时行为、历史数据实际分布，以及线上实例（129.225.176.162）的运行态指标。
- 报告中 P1/P2 的量化数字为静态推算（按 C=5、R=10、单查询 0.2ms 假设），实际值需基准测试确认。
