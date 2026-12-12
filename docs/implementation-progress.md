# 实施记录

任务完成状态统一维护在 [开发任务清单](development-checklist.md)，本文件保留实施与验证历史。

## 2026-12-12 · 运行概览首屏收敛；系统状态与接口路径归位到全局设置

- **起因**：运行概览首屏平铺 6 张卡，任何一项都要再跳一次；「系统状态」卡片和页面底部的接口路径回答的是「这个网关是什么、能接什么」，与首页要回答的「今天有没有事」无关，却占着首屏。三处后端口径同时不够用：请求列表的 `status` 一次只能给一个值，「最近失败」要按状态发多次请求；模型池的三档计数只能数当前页；`/status` 的 `database` 写死 `ready`，存储已经不可用时页面仍显示「存储就绪」。
- **概览首屏**（UI-12）：3 个 KPI（可达模型 / 近 24 小时成功率 / 近 7 天费用）+ 需要关注 + 站点与上游 + 最近调用（默认「最近失败」，可切「全部调用」）+ 近 7 天费用柱，配置向导只在还缺站点 / 上游 Key / 分发 Key 时出现；面板渐进渲染（已加载的面板先出结论，全部加载完成且无一读取失败时才说「一切正常」）；24 小时统计改读 `GET /requests/summary` 的全量精确值，不再从最近 50 条样本里数；告警按严重程度分级（严重 / 注意 / 说明）并深链到带筛选的列表；可访问性（KPI 与告警都带文字状态，费用柱有读屏标签）。所有面板同一 30 秒节拍、错开相位，页头显示最旧一份数据的读取时刻。与原 IA 目标的两处偏离：用「近 24 小时成功率」代替「异常通道」——线路健康在「运行 → 探测与观测」已有，首页更需要回答「今天有没有事」；保留「近 7 天费用」而不是「今日花费」——与金额页同口径更容易对账（[控制台 IA](console-ia.md) §3 已同步）。
- **接入与系统**（UI-13）：全局设置新增第三个页签 `?tab=about`「接入与系统」，自上而下是系统状态（读 `GET /status`，只在页签可见时请求、不轮询：版本、存储、业务时区、平台适配）、探测默认行为说明（搬自概览页，数字按当前后端默认值校正：各项额度默认 0 即不限）、接口路径（复用 `features/upstream/EndpointPaths`）。概览页的「系统状态」卡片与底部 `<EndpointPaths />` 移除；设置页不轮询与 `destroyOnHidden` 的约定不变，该页签的页头「更新于」与刷新按钮走 `refreshEvery.settings`。
- **后端**（PROXY-10 / POOL-10 / OPS-15）：`GET /requests` 与 `/requests/summary` 的 `status` 支持逗号分隔多值，每个值仍走同一份白名单，未知值 400 `invalid_status`，值之间不能带空格，空项跳过、重复去重，列表与概览条共用同一 WHERE 构造器；`GET /model-pools` 新增 `stateCounts`，按模型原始状态的全量计数，口径与 `total` 一致（reach 拆分之后、分页之前），空结果返回 `{}`；`GET /status` 的 `database` 改为真实探测值（`ready` / `unavailable`），接口仍返回 200。口径见[网关使用说明](gateway-usage.md)。
- **验证**：`.\scripts\go.ps1 test ./...` 与 `.\scripts\go.ps1 vet ./...` 全绿；`web` 的 `npm test`：设置页 16/16（新增 3 例：页签可达、`/status` 只在可见时读取且不轮询、系统状态与接口路径渲染），全量 263/264（`tests/log-view.test.mjs` 的 `rateBasis` 一条因固定日期已过期而失败，与本轮无关）；`npx tsc --noEmit` 0 错（设置页与概览页均无类型错误）；`npm run build` 成功；另用 esbuild + `react-dom/server` 把 `?tab=about` 真实渲染一遍（`ready` / `unavailable` 两种存储状态），确认版本、存储、业务时区、平台适配、探测说明与接口路径都在，且 antd 无弃用告警。
- **未做**：真实浏览器视觉验收（只有 SSR 渲染、源码断言与单测；`acceptance/` 里的 `web/login`、`web/narrow` 已改成点击「可达模型」，尚未在隔离实例上跑过）；`log-view.test.mjs` 的 `rateBasis` 过期用例未修（与本轮无关）。
- **提交**：本轮改动未提交，提交信息确定后补填。
## 2026-12-12 · 缓存与复用（缓存成效报表）

- **口径（参考 Sub2API 缓存计算方案）**：命中率 = `cache_read_tokens ÷ (input_tokens + cache_read_tokens + cache_creation_tokens)`，与 Sub2API 渠道监控的 cache rate 同一条公式；输出不进分母。三段 token 互斥，`prompt` 由后端一次算出，页面不再自行求和。净收益按**每条账单自己的**输入单价（`input_cost ÷ input_tokens`）折算：命中省下 = 缓存读 × 输入单价 − 缓存读费用，写入溢价 = 缓存写费用 − 缓存写 × 输入单价，净收益 = 命中省下 − 写入溢价，标准费用（倍率前）口径；缺输入单价或任一段缓存费用的行不参与并单独计数。金额继续用 `big.Rat` 精确相加，负收益保留负号。
- **后端**：`internal/domain/cache.go` 新增 `CacheReport`/`CacheStats`/`CacheDay`/`CacheGroup`（`CacheStats` 被日与维度行内嵌，字段同形）；`internal/persistence/cache_report.go` 复用 `consumptionSelect` 与 `ConsumptionFilter`（同窗口、同筛选、同业务日切分），只读 `billing_pending` 已对账行，新增 `unpriced`（已对账无金额，token 仍计）与 `unreported`（未完整报出提示侧三段）两个计数，维度 5 个（站点/账号/上游 Key/分发 Key/模型）+ 逐日趋势；`GET /api/v1/admin/cache` 与金额页共用 `consumptionFilter`，400 码与文案完全一致。
- **前端**：新页 `/cache`「缓存与复用」放在「用量与费用」分组（与请求日志、金额与消费平级）。五张统计卡（命中率、提示侧 token、净收益、缓存花费、数据覆盖）+ 方向构成（命中/写入/未命中/输出四方向、混合单价、相对输入单价倍数、占比条）+ 每日叠加趋势 + 五维拆分表；筛选写在 URL 的 `cache` 命名空间下。命中率取整向下截断（99.96% 不显示成 100%），分母为 0 显示 `—` 而不是 0%。
- **边界**：探测调用不进本页（首次请求会压低命中率，其费用仍在金额页单列）；上游账本的缓存写 TTL 档位（5m/30m/1h/12h）尚未导入，页面只给「缓存写」一个方向并在口径里写明；不引入本地价目表或估算。
- **顺带修复**：`web/src/log-view.ts` 的 `rateBasis`/`comparedRate` 现在接受可选的 `now`。`log-view.test.mjs` 一直按 `rateBasis(settings, now)` 调用，但函数没这个参数、内部直接取 `Date.now()`，于是「24 小时内的日志倍率优先」这条断言会随系统时间在 2026-12-12 10:00Z 之后自己变红（与本次改动无关的既有时间炸弹）。参数化后测试用固定时刻复现新鲜/过期两条分支，页面调用点不传即用当前时间，语义不变。
- **验证**：`go build ./...`、`go vet ./...`、`go test ./...` 全绿（含新增 `cache_report_test.go` 的逐行单价、未知不读 0、筛选与窗口校验，`httpapi/cache_test.go` 的 401/400/结构/凭据不泄漏/不触上游）；`web` 的 `tsc --noEmit` 0 错、`npm test` 全绿、`npm run build` 通过；`da lint acceptance\cases` 0 错（新增 `api/cache.yaml`）。另在隔离副本（真实账本快照，`MODELHARBOR_DISABLE_WORKERS=1`）上跑通了 `api/cache.yaml` 与一条临时浏览器用例：页面命中率显示 16.2%（256 命中 / 1571 提示侧，向下截断）、方向条与每日叠加柱有色、按账号/按模型页签显示真实名称、口径与边界可见。
- **文档**：新增 `docs/cache-report.md`；README 管理台与功能清单、`docs/console-ia.md` 第六批、`acceptance/README.md` 同步。

## 2026-12-12 · 金额与消费页重做：结论先行 + 两栏排布 + 构成合并成一列

- **起因**：用户要求重做「金额与消费」页并优化排版与展示效果。原页面是一条通栏长列表：一大段口径 Alert、一排没有字段名的筛选、五张同规格统计卡、Descriptions 形态的费用构成、一行纯文字的补账状态，再往下才是柱图与两张十二列宽表。金额没有主次，筛选不知道每格填什么，维度表和明细表都得横向滚。
- **结构**：改成「口径提示 → 查询范围 → 结论 → 趋势与构成 → 补账与集中度 → 维度 → 明细 → 口径全文」。查询范围是带字段名的筛选卡（自定义时多出起止日期），生效条件在下方列成可关闭标签；统计卡第一条「实际消费」为主卡（占两列、38px 数值、业务/探测比例条、与上期增减），后四条为旁证；左栏放每日柱图（柱内按业务/探测堆叠、缺口斜纹、卡片顶部给本期合计/日均/最高单日，窗口 >14 天只留日期与状态点）与费用构成（四段比例条 + 四个数值格 + 两个等式脚注）；右栏放补账与采集（状态标签 + 六个读数 + 暂停原因）与新增的「花费 Top 5 · 模型」（点击即按模型筛选）；维度表把四段构成从四列收成一格并补一行合计；明细表从十二列收成十列，金额右对齐。
- **样式**：新增 `web/src/cost.css`（`cost-` 前缀，与 `ov-` / `rt-` 同一套语言：12px 圆角、`#e7ebef` 描边、深青 `#176a61` 与琥珀 `#e0913a` 两个金额色），由 `main.tsx` 引入；`style.css` 删掉只被旧页使用的 `.consumption-freshness` / `.consumption-share` / `.consumption-notes`，柱图基础样式（`.consumption-chart`、`.consumption-day*`）保留给运行概览复用。
- **口径不变**：URL 上的 `cost*` 前缀、31 天可用窗口、上一等长周期、探测并入合计、未知不按 0、按分发 Key 过滤时探测不参与、账单到请求日志的深链全部照旧；新增的日均、最高单日、Top 5 与维度合计行只做展示，不参与任何合计。
- **验证**：`tsc --noEmit`、`npm test` 257/257、`npm run build` 通过；把页面挂到临时夹具入口，用 Chrome DevTools Protocol 在 1600 / 1300 / 1000 / 430 四个宽度读真实布局：无横向溢出、无被裁文字、统计卡在 6/3/2 列之间正确切换、柱高与合计成比例、30 天窗口改为只留日期与状态点并在卡内横滚、两张表在窄屏只在容器内横滚、空数据与 Tab 切换 / 点击 Top 5 均无异常或控制台报错。**未做**：真实上游数据下的肉眼视觉验收（本轮只有 headless 渲染与几何、样式断言）。

## 2026-12-12 · 来源被排除的原因：停用 / 缺密钥 / 倍率不符写在签发树上

- **起因**：签发下游 Key 的第 2 节「来源（站点 / 账号 / 上游 Key）」只把站点 / 账号 / Key 的开关和缺密钥画成「停用」，而倍率窗口对来源的影响完全看不见：设了上下限之后，倍率未确认或超范围的 Key 在请求时被静默跳过，运营只看到「保存后没有候选」。用户要求这块把「为什么被排除」直接写出来，例如倍率不符合、Key / 账号 / 站点被禁用。
- **后端**：`persistence.Store.TokenGatewaySettingsAll` 一次读完所有上游 Key 的计费设置（复用 `decodeTokenSettings`，与单 Key 读取共用「无设置行 = 不限并发」的语义）；`GET /key-sources` 为每把 Key 附上 `windowRate`（`TokenGatewaySettings.WindowRate`：24 小时内日志倍率 → 人工锁定倍率 → 快照倍率 → 实际倍率）与 `windowRateSource`，`null` 表示没有证据。判定口径与网关规划器同一份，签发页不会和服务端算出不同的倍率；读取失败不拖垮来源树，所有 Key 退化为「倍率未确认」。
- **前端**：`source-tree.ts` 新增 `availabilityOf` / `blockedSources` / `subtreeBlocks` / `summarizeBlocks`，把「站点停用 / 账号停用 / Key 停用 / 缺密钥 / 已不存在 / 倍率未确认 / 倍率低于下限 / 倍率超过上限」算成固定原因码（倍率比较复用日志页的 `rateLimitState`，`model-preview.rateWithin` 也改为同一实现）。`SourceTreePicker` 在 Key 行写原因标签、站点 / 账号行写「N 个被排除」，树下方汇总「范围内有 N 个上游 Key 现在不会被使用」并按原因分组列出数量与名字，筛选从三选一扩为「全部 / 仅可用 / 仅被排除 / 仅已选」；签发抽屉把第 1 节草稿的倍率上下限传给来源树，详情抽屉用 Key 自己保存的上下限，两边都能看到同一套原因。`grantGroups` 在「已授权明细」里统计被排除数量（按 token ID 去重）并在单个 Key 标签上写原因。
- **验证**：`go test ./...` 全绿（新增 `TestKeySourcesCarriesTheRateWindowBasis`：人工确认倍率读到 1.5 / `effective`，无证据读作 `null` 而不是省略字段）；`go vet ./...` 干净、改动的 Go 文件 `gofmt -l` 干净（仓库里 4 个既有未格式化文件未动）；`web` 的 `tsc --noEmit`、`npm test` 257/257、`npm run build` 通过；新增 6 项回归覆盖窗口内 / 超上限 / 未确认 / 边界值 / 上层停用 / 缺密钥 / 已删除 / 子树计数 / 只按授权范围告警 / 可用与被排除两半互补 / 明细去重；另用 esbuild + `react-dom/server` 把来源树真实渲染一遍，13 项断言（含「倍率不符」「倍率未确认」「账号停用」「缺密钥」「N 个被排除」「全部来源里」与「未设窗口时不出现倍率原因」）全部通过。
- **影响**：`GET /key-sources` 每个 Key 多两个字段（只增不改，旧读端忽略即可）并且多一次「全表读计费设置」的查询（无设置行的 Key 也返回默认值）；[downstream-key-scope-redesign.md](downstream-key-scope-redesign.md) 4.2 / 4.3 / 5 / 6.1 已同步，4.2 里「三级取交集」的旧说法一并改成并集。**未做**：真实浏览器视觉验收与真实 Sub2API 数据下的观感确认。

## 2026-12-12 · 模型范围规则：正则按搜索匹配、支持 `/…/` 字面量与行内标志

- **起因**：运营写 `re:gpt-*` 得到「命中 0 个」，随后整份规则把所有模型都判成「不在授权范围」，并且无法从界面上知道 `re:` 到底认哪种正则。根因是 `re:` 被编译成 `^(?:…)$`——与任何正则工具的行为都不同；`/^gpt-/i` 这种从正则站点粘来的写法还会被当成语法错误拒绝。
- **实现**：`domain.compilePattern` 里 glob/精确名仍然整串锚定，`re:` 改为按原样编译（`regexp.MatchString` 搜索，要整串须自己写 `^…$`）；新增 `splitRegexLiteral` / `regexpFlags` 拆掉 `/…/flags` 外壳（`i` 恒开、`m`/`s` 保留、`g`/`y`/`u`/`v`/`d` 忽略、其它 flags 字母报错）。`web/src/modelmatch.ts` 同构实现，并把 PCRE 常见的行内标志 `(?i)`/`(?im)` 挪进构造参数（浏览器不认、RE2 认）。来源名字规则共用同一编译器，语义随之一致。
- **前端**：`ModelScopeEditor` 增加「看看支持哪些写法」语法表与「试算」输入框（`explainMatch`，与命中数、本地预览、网关共用一份判定）；命中 0 个的规则不再只标红，直接给可执行提示（`zeroHitHint`，专门点出 `re:gpt-*` 里的 `-*` 是量词而不是通配）；`SourceRulesEditor` 文案同步。
- **验证**：`go test ./...` 全绿（domain / httpapi 复跑）；`go vet`、`gofmt -l` 干净；`web` 的 `tsc --noEmit`、`npm test` 250/250、`npm run build` 通过；新增回归覆盖搜索语义、字面量与 flags、行内标志、试算与 0 命中提示。
- **影响**：已存但没写 `^…$` 的 `re:` 规则会从「整串」变成「搜索」，比原来放宽——本地预览与保存前的服务端校验都按新语义重算，编辑那份 Key 时能直接看到变化；[downstream-key-scope-redesign.md](downstream-key-scope-redesign.md) 4.1 已同步。

## 2026-12-09 · 上游账单按 Token 类拆分计价

- **口径**：Sub2API usage 行除 `actual_cost` / `total_cost` 外还给出 `input_cost`、`output_cost`、`cache_read_cost`、`cache_creation_cost` 与 `rate_multiplier`。四段之和等于 `total_cost`（标准费用），`total_cost × rate_multiplier` 等于 `actual_cost`（实际计费）。本地记账/预算/预占本轮不参与这套计算，仍是独立账目。
- **实现**：`domain.Sub2APIUsageRecord` / `UpstreamBilling` 增加四段成本、倍率与 `costCheck`；`platform.FetchSub2APIUsage` 逐项解析（`7.68e-7` 这类指数写法按精确值读入）；`domain.DeriveBillingCost` 在 total 缺失时按四段求和、actual 缺失时按 total×倍率派生（`rate_derived`），并校验两条恒等式，容忍上游 1e-9 级十进制舍入，不一致标 `components_mismatch` / `rate_mismatch`，只报告不改数；分段不全不派生。`persistence` 的缓存、精确匹配、请求级汇总与 `consumption` 聚合（totals/day/维度/记录）都带这组字段，分段在任一行缺失时保持未知，不补 0。
- **前端**：调用日志尝试卡片与请求详情新增「费用构成」（输入+输出+缓存读+缓存写 = 标准费用，×倍率 = 实际费用，橙色标签解释不一致）；金额数据页新增「费用构成 · USD」卡片、明细与维度表的分段列与倍率列；`rate_derived` 与 `quota_derived` 分别标注。缺失一律显示 `—`。
- **验证**：`go test ./...` 全绿；用真实账号分页拉取 20 条上游日志行跑生产解析器与恒等式，20/20 `ok`（如 `0.0000240142+0.0000720425=0.0000960566`，`×0.22=0.0000211325`）；`web` 的 `tsc --noEmit`、`npm run build` 通过，`npm test` 114/115（`pool-status.test.mjs` 一条断言与本次改动无关，属既有失败）。
- **未做**：历史已 matched 的账单行没有四段数据（旧缓存未保存），用户确认暂不回填，页面按未知显示、`costCheck` 为 `incomplete`；本地估算 `cost_micro` 与上游 USD 的换算/冲抵仍未接入。
- **上线**：备份 `.tmp/restart-backup-20261209-175608`（停进程后复制的 db/wal/shm、master.key、admin.token，逐个校验哈希一致；含旧临时二进制与上一版 `bin/modelharbor.exe`），重编译 `bin/modelharbor.exe` 后以 `127.0.0.1:18080` 重启（PID 135584）。`/healthz` 200，`/`、`/consumption`、`/logs` 200，`/requests` 与 `/consumption` 已返回 `inputCostUsd` 等新字段（历史行为 null），`/billing-sync` 采集心跳正常，日志无报错。

## 2026-12-08 · 模型级 Key 授权与 5xx 容量安全重试

- **审计证据**：只读查询 live DB，最近 200 个请求（2026-12-07 22:55–23:53 CST）为 169 成功 / 28 `upstream_error` / 2 `outcome_unknown` / 1 `rejected`；28 个错误正好是 21 个 429 + 7 个 502，且 199 个请求只有 1 次尝试。唯一活跃下游 Key 65 的 policy 为 `siteIds=[3] accountIds=[4] tokenIds=[10]`；route 3/4 各有 token 8/10/14 三个 channel，但 token 8/14 被 Key scope 排除。临时 key 71–74 同样单 token 锁 account5/token14 且已删除。结论：429/502 全部单次失败不是重试代码缺失，而是单候选 scope 让已有 `maxAttempts=3` 无法生效。
- **KEY-10 模型级授权**：`domain.KeyPolicy` 增加 `Models []string`（JSON `models`，空数组=不限）；`RouteAllowed` 改为按 route name 精确匹配；`/v1/models`、请求选路、Responses 续接统一执行。`httpapi` 新增 `PUT /downstream-keys/{id}`，create/update 共用 `keyPolicyLimitProblem`、`normalizeKeyModels`、`keyModels`、`keyScopeProblem`；`persistence.UpdateDownstreamKeyPolicy` 只改可变策略，保留 secret/key_hash/prefix/createdAt/enabled/revoked/deleted_at 与历史。`continuation.go` 补选 `r.name`，避免 models 非空时误拒续接。
- **PROXY-09 容量 5xx**：新增 `classifyCapacity`，只匹配 `channel busy`/`channels are busy`/`no available channel`/`overloaded`/`over capacity`/`capacity exceeded`/`queue full`；502/503 命中时 `upstream_capacity_limited`、`Retry=true`、`NoCost=true`，按 channel 冷却（上游 Retry-After 优先，否则 5s），重试下一候选；普通 502/503 保持不重放；最终 503 带 `Retry-After`，429 优先透传上游值。裸 `busy`、`rate limit`、`temporarily unavailable`/`try again later` 不做容量判定，避免把已执行错误重放或错记 0 成本。
- **前端**：`KeyPolicy.models` 类型、签发抽屉“允许的模型”多选（候选=启用 route name）、详情“模型范围”与空值兜底；`key-policy.test.mjs` 保留 routeIds/followModelPool 禁令并新增 models 正向断言。
- **验证**：`go test -count=1 ./...` 全绿；`go vet ./...` 通过；`web` 的 `tsc --noEmit`、`npm test` 73/73、`npm run build` 通过；`git diff --check` 无空白错误。
- **快照 E2E**：在 18083 启动 live DB 的 `-snapshot` 副本（`MODELHARBOR_DISABLE_WORKERS=1`，未触 live）。迁移前 Key 65 对 route 4 的候选只有 token 20 eligible；token 19 报 `upstream_key_not_allowed`、token 38 报 `account_not_allowed`。`PUT /downstream-keys/65` 写入 `models=[deepseek-v4-pro,deepseek-v4.1-flash]`、清空 `accountIds/tokenIds` 后，token 19/20/38 全部 eligible，secret 不变；`/v1/models` 返回两个授权模型，收窄到单模型后只返回一个。
- **未做**：live Key 65 迁移（需重启加载新二进制后执行同一条 PUT）；容量 5xx 的有界等待队列；真实 DSH/Codex/Claude Code E2E 与原生 Messages/Responses 上游证据。工作区改动未提交。

## 2026-12-06 · 第七轮复审修复（验收脚本与文档）

- `scripts/acceptance/start-isolated.ps1`：`MODELHARBOR_ADMIN_TOKEN` 纳入环境快照与 `finally` 还原。此前只还原 `ADDRESS`/`DATA_DIR`/`DISABLE_WORKERS`，独立运行（不经 `run.ps1`）时会把调用方 shell 里的令牌永久换成一次性令牌，`-Stop` 之后那个值就失效了。
- 同脚本的健康检查改为“子进程还活着才继续等”：每轮先看 `$proc.HasExited`，退出即失败（`Refresh()` 后读退出码，读不到就只报“已退出”）并附 stderr 尾部；启动前用 `Get-NetTCPConnection` 探测端口占用，被占就报持有者 pid 并中止，不再出现“别的进程答 200、脚本宣布就绪”。
- 同脚本的清理收进 `try/finally`：任何失败路径（子进程刚起来就退出、启动异常、Ctrl+C）都会杀掉子进程并删 pidfile，不再只在 20s 超时那一支清理；`-Stop` 与清理前用可执行文件路径校验 pidfile 里的 pid，pid 被系统复用给别的进程时只告警、不误杀。
- `scripts/acceptance/run.ps1`：令牌来源按模式分叉。隔离模式读 `start-isolated.ps1` 写好的 `.tmp\acceptance-data\admin.token`，不再强依赖并读取线上 `data\admin.token`（新克隆或本机没有线上实例时，也不会在 lint 之前就抛“令牌不存在”）；`-SkipIsolated` 保持原语义（环境变量优先，否则读 `data\admin.token`）。令牌仍在实例起来之后、`try` 内设置，`finally` 还原调用方原值。
- 两个脚本新增 `-DryRun`：只打印解析出的端口、数据目录、二进制、令牌来源、子进程环境变量与将要执行的命令，不建目录、不删数据、不起进程；`run.ps1 -DryRun` 还会串起 `start-isolated.ps1 -DryRun`，并跳过 `install-da.ps1` 与 lint，可在没有实例、没有 `da`、没有二进制时自检。
- 文档同步：`acceptance/README.md` 与 `docs/acceptance.md` 的手工拆步命令改为 web/隔离层读 `.tmp\acceptance-data\admin.token`（此前照旧读 `data\admin.token`，独立跑 `da` 会 401）；规则 6 的副本清单去掉 `admin.token`，并写明四个环境变量在 `finally` 还原、`/healthz` 轮询会因进程退出立即失败。
- 上一节「D 组 账单与脚本」中“`run.ps1` 的 `${env:MODELHARBOR_ADMIN_TOKEN}` 自动拿到隔离实例的令牌”依赖的是 start-isolated 覆盖环境变量这一副作用；本轮改为显式读文件后，该说法不再成立。
- 验证：`[System.Management.Automation.Language.Parser]::ParseFile` 对两个脚本 0 错误；在 `.tmp` 沙箱里用替身“二进制”跑了 5 个场景（子进程提前退出、端口被占、正常就绪、`-Stop` 遇到非本程序的 pid、20s 超时）——失败路径都清掉了 pidfile 与子进程，四个环境变量均还原。未启动真实 ModelHarbor 实例，未触达真实上游。

## 2026-12-06 · 第六轮复审 P0 / P1 / P2 收口

- **P0-1 403 冻结整站（上一轮引入的回归）**：`PoolWorkFailedStatus` 与 `firstPoolWorkFailed` 的模型级分支改为 `modelLevelFailure(code) || ClassifyProbeFailure(httpStatus, code) == FailureModel`。此前 403 只按错误码判定（`upstream_auth_rejected` 不在模型级名单里），会穿透到站点传输分支：关掉整站 15–60 分钟的 `model_pool_gates` 并清空 `manual_until`。
- **A 组 探测调度**：`ReservePoolWork` 的 gate 改为 `MAX(next_at, excluded.next_at)`（manual/恢复档不再把站点退避拉回 30 秒）；stale 旧 worker 在首检侧也不再推进共享队列行；`ReserveFirstPoolWork` 补齐 `backoff_until`、`probeSafetyLimit`、`revision/manual` 计数、`refundOriginRead` 与小时计数 `max(visits, origin_reads)`；`ModelPoolOverview` 只有"持有该模型且协议已勾选"的来源参与模型级状态聚合（未勾选协议不再把待探测模型标成受阻）；凭证轮换后 `fail_count` 与重试间隔重新起算；`PoolStatus` 对已移除端点报 `probe_required` 而不是 `probe_failed`。
- **B 组 ProbeFlow**：矩阵从逐格 `PoolProtocolReady`（每格 3 条 SQL）改为批量装载 + 内存判定，事件查询补 `site_id`；单元格先判上游状态再判计费，过期冷却不再标绿，`retry` 单独成 `probe_retry`，凭证轮换/端点失效/协议未选的旧 `failed` 归 `probe_required`；总览 `queueLen`/`overdue` 按协议勾选与模型排除过滤，停放的 `failed`/退避中 `retry` 只在 `next_at<=now` 时计入；前端补 `!cfg.autoProbe` 禁用、`billing_required` 等中文、时间线原因列、受阻入口按真实受阻项生成。
- **C 组 网关与协议**：软能力判断移入写入事务（`SaveRequestCapabilityObservation` 增 `refutesPassed`），live `passed` 下无关 400/422 被抑制、415 仍落 failed，消除 TOCTOU；`validate.go` 改为"先收集 part 全部键再按允许集合校验"，`{"text":"","inlineData":…}` 不再绕过，`systemInstruction` 纳入校验；`textCostOnly` 的 `web_search_options: null` 与 `["TEXT"]` 模态放行；非流式 Gemini `SAFETY` 无 `content` 不再判 502；`PassbackRequired` 补 `gpt-4o`/`gpt-4.1`/`chatgpt-`/`codex-`/`openai/`/`publishers/anthropic/`，占位符改用每条消息的 `msgChanged`；流式字节预算改 `budget+1`（含转换流）；`billing_required` 对客户端映射 502；`hasStateReference` 补 `file.file_id` 与 `cachedContent` 两种拼写。
- **D 组 账单与脚本**：`rescheduleAccountBillingWindows` 以 `snapshot.SyncedAt` 为锚并 `min(until, key.ExpiresAt)`，无快照/空快照/未来时间不动任何窗口；`autoSync` 或 `intervalMinutes` 变化都重算，`billingWindow(…, true)` 加 24h 上限；`BillingConfirmWindow` 读不到策略回退 1 小时；`ApplyBillingInspection` 增 `BillingInspectionGuard`（凭证+快照指纹）做写前 CAS，冲突返 409 `billing_inspection_stale`；`syncConfirmGates` 改为带 refs 的引用计数并在归零时释放；`BillingSyncAccounts` 恢复"暂停原因优先、未暂停取仍在生效的冷却错误"；`syncSite` 对停用站点 409、非 sub2api 400；停用站点/账号下允许只改本地 Key 名称；隔离验收实例改为每次生成一次性随机 `admin.token`，不再复制线上令牌，`/healthz` 超时清理孤儿进程。
- 验证：`go build ./...` 通过；`go test ./internal/... -count=1` 16/16 包 ok；`web` 的 `tsc --noEmit` 与 `npm test` 49/49 通过。全程未触达真实上游。
- 说明：本轮审计里有两处断言经核验不成立并已说明——`checkAttemptEligible` 并不存在 `AutomaticRecovery` 分支（恢复探测走 pool worker，规划期已把"过期冷却+recovery pending"判为不可选），以及"`retry` 未校验 endpoint 过期"无法由公开路径产生（站点配置变更会把探针行整体重置并 bump `catalog_version`）。隔离脚本改用一次性令牌后，`run.ps1` 的 `${env:MODELHARBOR_ADMIN_TOKEN}` 自动拿到隔离实例的令牌。

## 2026-12-06 · 第五轮复审 P0 / P1 收口

- **P0-1 探测风暴（新回归）**：`CommitPoolProbe` 的 `retry` 只在行内**仍持有当前凭证未过期证据**时才保留旧 `credential`/`endpoint`/`valid_until`；`reserveDueProbe` 的"凭证不符即重探"改为仅在 `valid_until` 仍有效时跳过 `next_at`。此前一次 503 会让新模型带着空凭证留在 15 秒重探队列里，烧穿每日探测上限并打光源站 30/hr 配额。
- **P1-1 失败分级**：`relay` 补 `402 → billing_required`；`PoolWorkFailedStatus` 接收真实 `httpStatus` 调 `ClassifyProbeFailure`，403 归模型级、401/402 归账号级，402 不再写全站 `model_pool_gates`。
- **P1-2 调度饥饿与限速**：目录读取被 `first_pending`/限流挡住时不再直接返回，恢复与复检档仍能轮到；`admitProbe` 对复检档同样施加源站门控与每分钟速率（恢复档仍豁免）；`reserveDueProbe` 把 `failed` 组合排到健康组合之后。
- **P1-3 证据跨配置**：`saveProtocolEvidence` 的 `valid_until`/`credential`/`endpoint` 继承补 `config` 相等条件，`retainedPassedEvidence` 同样要求配置一致——改端点后新目标上的瞬态失败不再继承旧端点的 `passed`。
- **P1-4 首检通道与重置**：`ReserveFirstPoolWork` 补 `normalizePoolConfig`、账号退避检查、`model_pool_origin_reads` 记账与按 `ProbeRatePerMinute` 的每分钟预算；失败按真实状态分级（账号级只停账号，不锁站点首检门）；`PoolWorkFailed` 在租约被并发抢占时仍落账号/源站安全响应；`ResetTokenProbes` 清 `protocol_evidence` 的 `fail_count`/`tested_at`/`status`、删 `protocol_probe_turns`/`states`、保留站点级 gate、并立即 `reconcileModelPools`。
- **P1-5 写放大**：决策行新增 5 分钟心跳去重（未变化不写库、也不算三次计数查询）；`model_pool_probe_events` 补 `(started_at)` 与 `(token_id, model, id DESC)` 索引；`PruneProbeHistory` 改为 1000 行分批并 clamp 保留小时数防 int64 溢出。
- **P1-6/P1-7 探测流程**：矩阵不再丢同账号第 2 把及之后的 Key，并按凭证/端点/计费/上游状态/冷却判定，禁用或失效组合不再显示绿色；总览修正待办队列、同源每分钟速率、UTC 发现计数与 `blockedBy` 覆写；前端补探测状态字典（不再把 `pending/passed` 交给路由状态字典）、显示 `errorCode` 中文、Tab 按需轮询、按真实受阻项生成"为什么不可用"。
- **P1-8 扫描白名单**：`textCostOnly`/`hasStateReference` 补 `messages[].audio`、`web_fetch_tool_result` 二层嵌套、`document`/`video`/`input_video`、Gemini 的 `cached_content`/`inline_data`/`file_data`/`systemInstruction.parts`/`responseModalities`/`functionResponse.parts`，顶层媒体键改 null 感知；`validate.go` 禁 `functionResponse.parts` 并收紧 `thoughtSignature` 同级未知键。
- **P1-9 网关与流式**：软能力投毒改为"该链已有 live passed 时抑制无关 400/422，415 仍落 failed"；流式字节预算改用 `io.LimitedReader`（CRLF 计真实字节，预算耗尽即失败）；`PassbackRequired` 覆盖 Bedrock/Vertex Claude 且不再误剥 OpenAI Responses 原生模型的 `web_search_call`；转换流 `FINISH_REASON_UNSPECIFIED` 不再置终止、零文本 `content_filter` 正常收尾；`cache_creation` 两个 TTL 桶在网关与转换层统一读取。
- **P1-10 计费匹配**：`billingStillMatches` 改为 anchor(`Rate`) vs `GroupRate` + price(`UserRate`) vs `EffectiveRate` 两路同源比较，折扣新增/取消/变化与基准变化都判失效、折扣不变正常续期，缺证据不再空通过；`SetManagementSettings` 切换 `autoSync` 时重算该账号所有 Key 的 `ValidUntil`；`inspectTokenBilling` 按 Key 到期封顶且策略读取失败按 1 小时兜底。
- **P1-11 同步/分组/账单/脚本**：`confirmAccountBilling` 只把 balance+有效倍率计为 confirmed，新增 `billingFailed`，跳过 `UpstreamID==0`，并按账号串行 sync+confirm；`keygroups` 不再把已建分组重复放进 `Skipped`；`BillingSyncAccounts` 只由暂停 gate 写入原因；`run.ps1` 改用 `${env:MODELHARBOR_ADMIN_TOKEN}` 且 `-SkipIsolated` 对任意层组合生效；`start-isolated.ps1` 的环境变量改为子进程范围并在 `finally` 恢复。
- **P1-12 三态与前端**：`ModelPoolOverview` 区分 `blocked`（`pool_disabled` 等决策类）与 `pending`（真缺证据），`PoolStatus` 把 `failed` 报成 `probe_failed`；`ModelPoolStatus` 新增 `active` 供前端禁用"重新探测"；`Sites` 的 `upstreamEditable` 补 `upstreamId>0` 与账号启用判断。
- 验证：`go build ./...` 通过；`go test ./internal/... -count=1` 全绿；`web` 的 `tsc --noEmit` 与 `npm test` 通过。全程未触达真实上游。
- 已知残留：`da` 生成的证据包 `report.json` 仍会写入请求头里的管理员令牌（外部执行器侧脱敏缺口，本次只消除了命令行参数泄漏）；`acceptance/evidence/` 不入库。

## 2026-12-06 · 第四轮复审 P0 / P1 / P2 收口

- **P0（4 项）**：`MODELHARBOR_DISABLE_WORKERS` 关闭全部后台协程，隔离实例改用 `modelharbor -snapshot`（`VACUUM INTO`）替代热 WAL 文件拷贝，避免验收副本轮换线上 Refresh Token 与真实探测；`SeedBillingPending` 对已删账号写 `detached/account_deleted` 终态（原来 `continue` 会让这些行永久占据 `ORDER BY rowid LIMIT 500` 窗口饿死全站对账），`COALESCE` 补 `, 0`；`CreateAccountWithIdentity` 把唯一性校验、建账号、写 `account_sessions` 收进同一账号锁+事务，`/auth/me` 401 直接 400；`textCostOnly(raw, policy)` 让有 `BudgetMicro`/`MaxRequestMicro` 的 Key 即便开了 `MODELHARBOR_ALLOW_PAID_SERVER_TOOLS` 也不能调用未计量的付费服务端工具。
- **P1-A**：`ApplyBillingInspection` 单事务合并、人工计费返 `ErrBillingManual` 不再被覆盖；禁用 Key 不再打上游、缺 `EffectiveRate` 不算"已确认"、有效期按 `account_management.settings.intervalMinutes` 而非目录刷新间隔；站点不存在返 404、`syncAll` 过滤 new-api/禁用站点与账号、`ErrUnsupported`/`ErrDisabled` 不再写 `sync_failed`；默认探测回填按 `ProbeGroupExcluded` 过滤画图分组，站点 opt-out 落显式 `enabled=false` 行；`ResetTokenProbes` 事务化并 bump `lease_visit`/`catalog_version`、清 `protocol_evidence`、`PoolOrigin` 归一化 gate、429/5xx 清 `manual_until`；前端补二次确认、禁用态与缓存失效。
- **P1-B**：401 与 403 分级（403 → 模型级，不再整账号停 15 分钟）；`probe_feature_not_observed`/`protocol_conversion_unsupported` 移出瞬态名单；多端点证据不再被兄弟端点的瞬态失败清零；`PoolStatus` 不再隐藏旧端点行（改报 `probe_required`）；改站点配置顺带清 `backoff_until`/`model_pool_gates`/`account_backoffs`。
- **P1-C6/C7**：预算复检不再依赖 `amount > old`；`ErrBudget`/超单次上限改为跳过候选找更便宜的并映射 429；auto-managed 通道复检必须过池门控、首轮 `store:true` 补 `continuation`、软能力新鲜失败进复检；SSE 事件上限改用 `len(token)==0`；`FINISH_REASON_UNSPECIFIED` 容忍、`content_filter` 双向映射（含 SAFETY）；参数覆盖不再给 chat 注入 `top_k`、Gemini 清冲突 snake_case 且不写空 `generationConfig`；校验放行 Responses `web_search_call` 与 Messages `*_tool_result_error`、软能力检测覆盖全部服务端工具、400 投毒收窄到真正的 body 拒绝。
- **P1-C8/C9**：续期重写 metadata/`expires_at` 并加凭证 CAS；会话迁移覆盖纯快照账号并加 `json_type='integer'`；`billingStillMatches` 纳入 `PeakEnabled` 与 `UserRate`、续期要求 balance 模式；消费页快照名回退、`" / "` 残留、分组 `SiteID`、负数金额、`billable()`、31 天窗口自洽、`status` 打头索引；keyadmin 区分 401/403，keygroups 重试不再重跑失败分组；前端补原因码、受阻文案、7 个对账码、`coverage()` 向下取整、筛选清 `tokenId`、`optionFilterProp`、日期边界与跨零点滚动、已删站点兜底项。
- **P2**：`request_deadline_exceeded` → 504；`requestToolResults` 在 assistant `function_call` 处停止；`candidateProtocol` 保留原生失败码；`SetRouteGatewaySettings` 拒绝重复活通道与来自 payload 的已退池通道；`holderSources` 分母排除禁用 Key；能力探测冷却按 `fail_count` 指数增长（新增 `protocol_evidence.fail_count` 列）；`tokenWriteError` 映射 `ErrKeyGone`、创建 Key 的 404 不再报"Key 已消失"；前端补 `budget_exceeded`/`request_deadline_exceeded` 等中文、单请求上限 0 的警示、`style.css` 标签网格收窄、本地托管 Key 的额度/到期编辑禁用、概览页过时文案。
- 验证：`go build ./...` 通过，`go test ./internal/... -count=1` 16/16 包 ok（gateway 102s、persistence 75s、httpapi 23s），`web` 的 `tsc --noEmit` 与 `npm test` 45/45 通过；全程未触达真实上游。
- 说明：本机无外网且 `testify v1.10.0` 的 zip 不在模块缓存，测试用 `.tmp/local.mod`（已 gitignore，指向缓存内的 v1.11.1）运行，`go.mod`/`go.sum` 未改；有网环境直接 `go test ./...` 即可。P2-2/P2-5/P2-7 复核后确认已修复或不成立，未重复改。


## 2026-12-06 · 验收用例扩到 12 个并加一键入口

- 按“只关注验收测试”的要求继续补用例，不碰运行实例与业务代码。新增 4 个只读 api 用例：`api/status`（`database=ready`、`capabilities`）、`api/gateway-auth`（`/v1/chat/completions`、`/v1/messages` 无 Key 与假 Key 都是 401 `invalid_api_key`，请求在鉴权处被拒、不触上游）、`api/consumption`（金额页接口形状 + 结束日早于开始日返回 `invalid_range`）、`api/routes-keys`（`/routes`、`/downstream-keys` 返回数组而非对象）。
- 新增 2 个浏览器用例：`web/empty-state`（搜索不存在的模型 → “没有匹配的模型”，与“尚无上游模型目录”区分）、`web/narrow`（390px 视口 → antd 侧栏 `ant-layout-sider-collapsed` → 经概览向导行进入模型池 → 分母说明仍正确）。横向重叠等布局细节 `browser.*` 读不到，仍归人工视觉验收。
- `web/narrow` 踩到一个限制：同一个用例里第二次 `browser.open` 不能改 `width`/`height`，`da` 直接报错说视口只在首次 `browser.open` 设定。改成首次打开就设 390×844，后续靠页面内导航（概览页“查看自动模型池”向导行）进入模型池。
- 新增 `scripts/acceptance/run.ps1` 一键入口：`da lint` → `start-isolated.ps1` → `da run`（`base`/`dbPath` 指向 18082 副本）→ `da report` → 停实例，退出码原样传出；`-Layer api,db -SkipIsolated` 可只跑只读层。实测 12 例 59 步全绿、退出码 0，报告 1.2 MB、4 张内嵌截图。
- 仍缺：ACC-03c（调度抽屉草稿冲突提示、加载/错误态，需要真实自动入口）、ACC-04（CI 接入 lint 与无上游子集）。

## 2026-12-05 · 验收规范接入 do-anything

- 用户要求先把 [do-anything](https://github.com/LnYo-Cly/do-anything) 纳入项目验收规范。新增[验收规范](acceptance.md)：执行器 `da`、固定 v0.2.3、Windows 校验 `SHA256SUMS`、`acceptance/cases` 与不入库的证据目录、退出码 0～5 的判定（只有 0 通过）、`project/suite/layer/tags` 分层、`http.request`/`cli.run`/`db.query`/`browser.*`/`observe: log.file` 的用途边界、只读复核落库、重启类验收由外部脚本启停、`--var`/`${env:…}` 脱敏与 18082 隔离实例要求。
- 规范同时写明工具边界：`da` 从不启停被测服务；`browser.*` 需要本机已装 Chrome/Chromium 且从不下载浏览器；模拟用例通过不等于真实上游验收，POOL-LIVE-01、POOL-UI-01、UI-06、LOG-34、SYNC-05 等仍按原状态保留。
- 清单新增 2026-12-05 小节与 ACC-01～04（安装固定版本、用例骨架与 smoke、把 POOL-UI-01/UI-06/KEY-06 写成可执行用例、CI 接 lint 与无上游子集），全部为 `[ ]`；README 与清单“当前阶段”已链接该规范。
- 该轮**未安装 `da`、未写用例、未接 CI、未改任何验收结论**（随后 ACC-01/ACC-02 已落地，见下条）。规范中的版本、资产名与校验和取自该仓库 2026-12-05 的 v0.2.3 发布（`SHA256SUMS` 随发布提供），实际安装时以发布页为准。

## 2026-12-05 · 浏览器验收 ACC-03a（web 层）

- 本机没有 Chrome，`da` 按 `DA_CHROME` → 常见安装位置 → `PATH` 的顺序找到了 Edge（`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`），`browser.*` 可用；为保证验收跑的是当前代码，先用 HEAD 重建了 `web/dist` 与二进制，再由新增的 `scripts/acceptance/start-isolated.ps1` 把 `data/` 副本起在 `127.0.0.1:18082`（不碰正在使用的 18080）。
- 隔离实例必须复制 `master.key`：只复制 `modelharbor.db*` 与 `admin.token` 时启动会停在 `initialize_services`（凭证无法解密），日志只有 `process.stage_failed`，不点名原因。脚本已把三个文件一起复制，并在起来后轮询 `/healthz` 才返回。
- 新增两个 web 用例：`acceptance/cases/web/login.yaml`（登录卡片 → 输入令牌 → 运行概览 → 面包屑 → 退出回登录页，9 步）、`acceptance/cases/web/model-pool-cards.yaml`（进入“模型池与路由”，断言卡片分母说明“（仅统计目录含此模型的 Key）”、`Key 可用` 文本、详情工具栏“1 把 Key 含此模型 · 另有 1 把不含，不计入可用统计”、不含此模型的排除卡片文案，14 步）。
- 定位器经验（已回写规范第 4 节第 10 条）：antd `Input.Password` 的无障碍名不是标签“管理员令牌”，改用 `css: input[type='password']`；按钮用整段可见文本 `text: 进入控制台` 命中，`role: button` + `name` 反而匹配不到；页面标题与菜单项同名“模型池与路由”，须用 `role: heading`；`.model-pool-ready-note` 有 8 个，必须 `nth: 0`；`text` 是整段相等匹配而非包含，`不计入可用 Key 统计` 这种句子要用 `css` 等待再 `browser.read` 断言；弹窗底部“关闭”按钮点不到，收尾改用 `browser.press: Escape`。
- 验证：`da run acceptance\cases` 三层一起跑 → 6 例 30 步全通过、退出码 0，`--record` + `da report` 报告 772 KB（含 2 张内嵌截图）；反证把分母说明改成“（全部 Key）”后用例立即变红（`$.text equals "（全部 Key）" (actual "（仅统计目录含此模型的 Key）")`）。
- 未做：调度抽屉的草稿冲突提示、窄屏单列、加载/空/错误态（ACC-03b），以及 CI 接入（ACC-04）。这两条浏览器用例不替代 POOL-UI-01/UI-06 的人工验收结论。

## 2026-12-05 · do-anything 落地 ACC-01 / ACC-02

- 用户提供本机代理 `127.0.0.1:10809` 后完成安装：`scripts/acceptance/install-da.ps1` 下载 `da-v0.2.3-x86_64-pc-windows-msvc.zip`，按发布 `SHA256SUMS` 校验 `05277d981d9be85c5e4162352c5dd0da23993d029ed8f0982b349f75206eb62e` 后落到 `bin/da.exe`（`bin/` 已忽略），`da --version` 为 `da 0.2.3`；脚本幂等（已安装同版本直接返回），`-Force -Proxy` 重装路径也验证通过。
- 新增 `acceptance/` 用例骨架与说明：`cases/api/health.yaml`（`/healthz` 200）、`cases/api/admin-auth.yaml`（无令牌 401、有效令牌 200 且分页默认 `page=1&pageSize=20`、`models`/`sources` 存在）、`cases/api/model-pools.yaml`（`pageSize=50` 生效、`pageSize=51` 返回 `invalid_page`、`readySources > holderSources` 的模型必须不存在）、`cases/db/schema.yaml`（路由/通道/探测/目录表齐全、托管路由不存在没有通道行的记录）、`vars/local.example.yaml`（只放变量名与示例值）。
- 用例写成时的三点实测结论已回写规范第 4 节：`da` 对 JSONPath 过滤器无匹配报 `<missing>`，所以“不存在违反项”要用 `exists: false` 而不是 `equals: []`；断言器只有 `equals`/`not_equals`/`contains`/`exists`；只由 `--var` 注入的 `adminToken` 在 `da lint` 时也要给占位值（`--var adminToken=unused`），否则 lint 以 3 退出。
- 验证：`da lint acceptance\cases --var adminToken=unused` → 0 错误；对运行中的 `127.0.0.1:18080` 只读执行 `--layer api --layer db` → 4 例 7 步全通过、退出码 0；`--record` + `da report` 生成 384 KB 离线报告；把令牌换成错值时同一用例 5 条断言全红（证明断言不是空转）。本轮未测 `web` 层（需本机 Chrome），未接 CI，未改任何既有验收结论。

## 2026-12-05 · 模型池「Key 可用」分母口径

- 用户指出“N / M Key可用”的 M 把不含该模型的Key也算进去了：目录里没有这个模型、已被上游下架或已被手动排除的Key不该纳入，M 应当是“有这个模型的Key的数量”。
- 根因：`PoolModelOverview` 的每模型来源来自 `token_models` 中该模型名的**所有**历史行，`readySources` 的分母直接取来源条数。手动排除只改 `enabled/manual_disabled`、保留 `available=1`，下架只改 `available=0`，两种历史行都会留在列表里，于是出现“0/2”这种把不含此模型的Key算进分母的数字。
- 后端 `internal/persistence/modelpool_overview.go`：`PoolSourceModel` 新增 `holds`（= `available && enabled`，即最新目录仍列出且未被人工排除），`PoolModelSummary` 新增 `holderSources`；`readySources` 只在 `holds` 成立时累加，保证 `readySources ≤ holderSources`。不含此模型的来源仍返回，用于解释原因，但不再参与计数。
- 前端 `web/src/pages/ModelPoolCard.tsx`：分母改用 `holderSources`，进度条按同一分母；卡片说明改为“仅统计目录含此模型的 Key”。详情弹窗先排含此模型的Key并保留完整探测信息，再把不含的Key单列为虚线卡片，只写“已手动排除该模型 / 上游目录不包含该模型，不计入可用 Key 统计”，仍可跳到对应上游Key。
- 验证：`go test ./internal/persistence`（新增 `TestOverviewCountsOnlyKeysThatCarryTheModel`：目录下架后不再计入、手动排除后不再计入、只有别的模型的第三把Key不会成为来源、`holds` 与目录状态一致）；`npm run typecheck`、前端 18 项测试（新增卡片分母口径断言）、Vite 生产构建通过。重启 `127.0.0.1:18080` 后实测该实例 8 个模型由“0/2”变为“0/1”，被手动排除的Key已从分母移出，但仍以“不含此模型”出现在详情里。

## 2026-12-04 · Sub2API 金额数据页

- 用户指出上游日志级消费记录已可准确取得、最多延迟约 5 分钟，要求参考 metapi 的消费页与 sub2api 的 usage 管理视图，为 Sub2API 实例补一个金额数据页。新增 `GET /api/v1/admin/consumption`、`GET /api/v1/admin/consumption/records` 与前端「金额数据」页（导航第 6 项，`/consumption`）。
- 聚合直接读 `billing_pending` 与请求/尝试/名称表，不新增上游调用：页面只查本地账目，回归断言 `billing_reads` 计数保持 0。金额用 `math/big.Rat` 精确相加后输出十进制字符串，避免浮点误差。
- 口径与 metapi/sub2api 对齐并可解释：实际消费（`actual_cost`）、标准费用（`total_cost`）、已对账条数、去重下游请求、待补账、无法对账、无需对账、额度换算条数。**没有金额就是 `null`，接口与页面都不补 0**；显式拒绝按定义不计金额、也不计入已对账。日账按 UTC 划分，最长 31 天，默认今日。
- 新鲜度只读本地状态：`billing_pending.matched_at` 最大值、`billing_tasks` 心跳与下次查询、最早待补账时间、`billing_gates` 暂停账号数；目标延迟展示为 ≤ 5 分钟，并明确分页节流与上游限流可能使其延长。
- 迁移：`billing_pending.matched_at`（新列，匹配写入）+ `(day,status)` 索引，旧行由 `billing.matchedAt` 回填一次，以 `schema_migrations` 的 `consumption_matched_at_v1` 为守卫，重复启动不再改写。
- 前端为单文件稠密页面：四个统计卡、补账状态条、每日柱状图（缺口画斜纹、点击切到当天）、五维拆分表（可按行继续筛选）、分页账单明细、30 秒自动刷新；金额格式化抽到 `web/src/consumption.ts` 便于测试，万分之一以下显示为 `<$0.000001` 而不是 `$0.00`。默认窗口取近 7 天（UTC 今日在东八区清晨通常为空），日志页签改为 URL 可寻址，`/logs?tab=billing` 可直接落到账单补全。
- 模型与分发 Key 的筛选选项改由报表本身提供：管理端 Key 列表已过滤软删除项，若用它做下拉，已删除但仍产生过消费的 Key 就无法筛选；`pausedAccounts` 同样排除已删除账号遗留的暂停门。开发库副本实测这两处都会命中（9 个 Key 中有多个已删除）。
- 验证：`go test ./internal/persistence ./internal/httpapi`（新增 8 个用例：精确求和、待补账不补 0、显式拒绝、维度过滤、分页排序、新鲜度、窗口校验、回填幂等）、`go vet ./...`、前端 17 项测试、TypeScript 与 Vite 生产构建通过。另用开发库副本（40 条账单、22 条已对账、合计 `0.0005322539` USD、18 条已删除账号的隔离行）跑通聚合与明细输出，确认删除账号仍保留历史金额、名称缺失有兜底。
- 已备份 `data` 与旧二进制至 `.tmp/pre-consumption-20261204-194719`（停机后复制并校验哈希），以相同数据目录、`127.0.0.1:18080` 启动新版本 PID 7356：`/healthz` 正常、路由数量前后一致、`/consumption` 返回 200 且指向新资源 `index-Owy82A4c.js`、30 天窗口实测 `0.0005322539` USD / 22 条已对账 / 18 条无法对账 / 目标 300 秒。空库冷启动另做过一次冒烟（18082，独立数据目录）：无令牌 401、越界范围 400、金额为 `null`、SPA 路由与静态资源正常。
- 未做：按 Key 的"最近使用"时间、人工对账确认与 USD/本地额度差额结算、小时级粒度、CSV 导出。本轮未发起真实上游请求、未提交推送；口径细节见[金额数据说明](consumption-report.md)。

## 2026-12-04 · 合并远程自动模型池与首次异步探测

- `main`从`a578518`快进到远程`12477b9 feat(路由): 自动模型池维护与异步首次探测`；本地第1、2组代码已重新合入，保留换绑/账单代次隔离、共享账号锁、编号不复用、思考工具闭环、业务证据、半开恢复与快照过滤。
- 解决六个文件的交叉修改，采用远程的自动路由管理、动态分发Key、导入Key默认启用和独立首次探测队列；保留本地Sub2API限定范围、数据隔离和历史审计规则。自动空池保留ID/开关，已删除路由名称墓碑不复活。
- 首次队列接入上游状态时效及业务冷却检查；普通同源预算迁移只计catalog/probe，不混入独立first_catalog/first_probe。两队列共享租约和证据，first队列保持远程定义的独立访问门与一次性上限，高级验证/恢复仍走常规预算。
- 远程更新已经纳入当前HEAD；合并本地成果后尚未新增提交或推送，原始本地修改暂存备份保留。未重启运行实例、未发真实付费请求；合并后的最终检查见本节后续结果。
- 合并后验证：Go全量测试（`go test -p 1 -timeout 180s ./...`）、`go vet ./...`、Windows独立二进制构建、前端10项测试及TypeScript/Vite生产构建均通过。前端保留既有大包提示；未执行race或真实上游/浏览器验收。计划书、清单及路由说明已对齐自动路由专用管理、新导入Key默认启用、首次队列独立预算和空池保留规则。

## 2026-12-04 · 第1、2组：数据隔离与路由/协议闭环

- 以`a578518`为开发基线，完成SAFE-01～03、DATA-10、PROTO-19/22、ROUTE-08、SYNC-09。具体操作规则和保留边界见[专项说明](account-isolation-routing-closure.md)。本轮不含New API接入。
- Store级共享账号锁覆盖管理凭证/续期/同步/写操作/删除，站点删除与新账号创建互斥；换绑时递增管理代次，清旧Key编号/快照/Refresh Token与计费确认，旧补账终止、历史已匹配费用按代次保留。账单旧页与迟到请求复核代次，上游写操作锁内重查Key编号并精确核验密钥。
- 续期访问前持久化不确定标记，数据库落库失败、网络不明或中断后不复用可能已消费的Refresh Token；原Access可继续尝试，需显式验证并补录新Refresh/取消托管/换绑恢复。删除清短期关联与各层冷却、保留请求/费用/人工审计；编号高水位避免删除后复用，迟到错误不重建已删资源冷却，同源预算保持。
- 明文思考工具生成/回传分两次受预算访问，三种客户端协议链完成模拟验证；固定测试思考上下文加密限8KiB/30分钟、命中清理。业务被动证据仅记录观察到的功能，工具ID哈希按下游Key/上游来源隔离，不存正文；初始发现/权限仍须原有探测和授权。
- 仅显式开启自动维护/真实探测时执行到期半开恢复，租约/同源/每日预算保护，失败退避，成功比较原冷却值解除；上游状态/余额/Key累计配额/到期/分组按快照有效期参与路由、预演、模型列表与探测。模型卡片/能力详情/换绑/账单页面补充可见状态与影响提示。
- 新增隔离回归：换绑旧任务和迟到请求、同外部ID跨代次对账、删除事务回滚/历史保留、删除后重启不复用编号、Key写前身份校验、续期落库失败恢复、共享锁取消、跨Key工具闭环、快照边界、半开并发新故障、三协议思考工具28次受限访问。真实上游、固定客户端和浏览器点击仍待第3组；本轮未重启实例或提交推送。
- 验证：Go全量测试（`go test -p 1 -timeout 180s ./...`）、vet、前端TypeScript/Vite生产构建与Windows独立验证二进制构建通过。一次并行全量测试在Windows SQLite同步落盘时达到90秒限制，串行复跑通过；测试仍保持FULL同步。前端保留既有Ant Design大包提示。未运行race（本机无可用CGO编译器），未将真实平台/浏览器验收勾选。

## 2026-12-04 · 当前范围收敛为Sub2API

- 用户明确New API不属于目前开发计划。当前只交付Sub2API余额上游；New API与One API保留扩展位置，不计当前任务、迭代、工期或G0～G4验收。已有类型和兼容代码保留，历史记录不改写为当前交付承诺。
- 总计划更新至v1.5；UP-02/04、LOG-09、SYNC-06标为移出范围而非完成，One API的UP-08同步标为范围外。原双平台周数/人日仅作历史参考，未按平台数量机械缩减工期。
- 剩余顺序：凭证/删除隔离→思考工具及能力/健康维护→最新Sub2API和固定客户端实测→Key报表/费用对账→性能/浏览器→安全恢复→Windows桌面与发布。新增SAFE-01～03、PERF-01、PROTO-22只是登记缺口，未宣称已经修复。
- 修正过时清单：定时目录维护与站点/账号级联删除已有实现，剩余为持续验收/完整关联清理。仅改文档，检查范围一致性、链接及差异；不改业务代码、不请求真实上游、不重启实例，尚未提交推送。

## 2026-12-04 · 全链路安全诊断日志

- 在HTTP中间件生成可信请求ID并统计路由、状态、字节和耗时；转发、管理端、进程及后台任务使用同一结构化JSON语义。拒绝、追踪、候选、attempt、费用结算事件可顺序串联。
- 转发增加上游连接阶段、headers、响应读取/校验/转换、TTFT、SSE首帧/帧数/终态/中断，DEBUG可看DNS/TCP/TLS和连接复用耗时。不会记录url、ip、请求/响应正文、请求头或原错误字符串。
- 账单每次budgeted page分配read_id，业务请求与远端账单用哈希billing_ref关联；匹配明细在事务提交后输出且批量内存有界。会话续期、管理同步、模型目录及按能力探测均记录开始/结束与阶段、安全失败类别和用量。
- 新增脱敏、HTTP/推理ID一致、账单事务回滚、stream flush、平台HTTP错误正文隔离和有界事件缓冲测试。具体排查方式见[gateway-usage.md](gateway-usage.md)。真实运行实例和真实上游未执行。
- 最终Go全量测试、vet、Windows二进制构建及差异检查通过。前端源码没有变化，未重建前端；未运行race或修改线上配置，源码和文档按用户要求一并提交推送。启动流程新增run_id和构建版本摘要，排查时可区分不同实例与重启。

## 2026-12-04 · 明文思考与原生 Responses 续接

- 在原生优先和细分能力证据之上，补齐Chat明文reasoning_content、Messages无签名thinking、Responses summary的普通响应/历史/流式转换；签名、加密载体、Gemini thought和厂商控制参数保持明确拒绝，不伪造签名或混入答案。
- 新增显式开启的原生Responses POST会话续接。平台response ID按下游Key隔离，绑定原路由/通道/Key/模型及凭据端点快照；父ID同样映射。来源变化、权限撤销、上下文累计超限均拒绝；状态请求最多一次上游尝试，失败不跨来源重放。
- 状态映射只保留必要ID和估算；ready 1小时、pending 5分钟，每Key1000条/全局10000条，容量压力不驱逐活跃会话。流式终态有效才ready；中断和无效终态清理pending，已知usage不因映射失败丢失。
- Key管理增加可见/流式思考与原生续接探测开关，默认关闭；续接用随机码分两次预算验证记忆，短期数据30分钟、完成删除；仍共用同源间隔、小时/每日额度。模型池详情展示能力，调度页面增加续接开关及上下文预算，预演增加思考需求。
- schema升级至14，高级证据版本2，旧高级结果失效但基础目录/证据保留；新增Key隔离、原生固定、工具ID、断流/无效终态、超限、不重放、过期/容量/重启及随机记忆探测的隔离测试。说明见[协议续接说明](protocol-stateful-routing.md)。
- 本轮没有更新运行实例或真实付费模型验证；真实flash与固定版本客户端验收、被动能力积累、思考与工具组合专项验证仍未完成。WebSocket/background/conversation/files等不在本轮受限契约内。
- 最终验证：`go test ./...`、`go vet ./...`、前端TypeScript/Vite生产构建与Windows可执行文件构建均通过；最终产物包含本轮前端资源。Vite仍提示Ant Design分包大于500kB。没有执行race或浏览器点击验收；本轮未替换运行实例，源码及文档按用户要求一并提交推送。

## 2026-12-04 · 自动路由专用管理修订

- 按用户最终要求取消手工路由：路由与渠道仅由逐 Key、模型、协议的有效探测结果生成。移除人工路由页与创建界面，管理 POST 创建明确拒绝。
- 自动路由支持完整渠道集合内的优先级、顺序、停用调整，保留策略、价格、健康与解除冷却功能；允许版本化删除并保留墓碑，后续维护不会复活。
- 旧人工路由启动时停用并禁止继续维护；有合格同名自动池时接管历史 ID，撤下旧手工渠道并重建合格自动渠道，保持停用等待管理员核对。
- 分发 Key 不绑定路由；新发现模型默认启用但未探测不准入；RPM 与并发 0 表示无限制。具体行为以 [自动模型池](automatic-model-pools.md) 与 [路由维护](routing-lifecycle.md) 为准，下方旧实施记录不代表当前产品入口。

## 2026-12-04 · 原生优先与细分能力验证首轮

- 用户确认参考Metapi/Agent2API的协议方案后，完成原始体与选路需求分离、字段转换预检、原生/兼容分级选路及有限协议协商头保留；原有权限、倍率、费用预占、冷却和不确定结果不重放规则保持。
- 新增按Key/模型/客户端与上游协议/功能保存的能力证据及端点快照。自动来源不把基础短文本通过当成流式/工具通过；高级请求缺少证据在发送前排除。
- 新增主动选择的编程验证和额外客户端转换链，各功能逐次预算/同源排队；工具调用与回传分开访问、固定内容、30分钟临时存储、命中清理。页面保留上游Key管理职责和模型卡片弹窗，展示细分能力；预演支持流式和工具需求。
- 新表通过命名迁移`protocol_evidence_v1`创建，schema升至13以阻止旧版本误开新库；12升级和重复启动保留原基础证据，不生成高级能力、不改变配置开关与每日预占。本轮没有启用用户付费验证、修改运行数据或重启现有实例。详情及剩余边界见[协议能力路由](protocol-capability-routing.md)。
- 已完成本地模拟的原生/两条转换链工具闭环、分级策略、端点变更、陈旧任务、限频与临时数据清理回归；全量Go回归与前端生产构建验证。思考PROTO-13、Responses续接、被动学习和真实客户端/浏览器验收继续保留未完成。

## 2026-12-04 · 卡片详情弹窗

- 用户进一步明确卡片点击后要弹窗展示，已将原位展开替换为Modal：卡片网格保持，弹窗按Key分组展示来源、逐协议探测、有效期、HTTP/耗时、用量与错误；上游配置深链接保持，进入调度时先关闭详情弹窗。
- 保留卡片摘要、搜索分页与自动刷新，使用组件库关闭/Esc/遮罩关闭与键盘焦点行为；只改展示，不启用或变更探测/路由配置。本轮构建与本机更新证据完成后追加。
- TypeScript/Vite及Windows嵌入构建通过；备份至`.tmp/pre-pool-modal-20261204-122140`后更新本机PID3732。本机/LAN健康、首页和新弹窗前端资源检查通过，逐Key配置与探测协议一致；未宣称浏览器实际弹窗点击或窄屏视觉验收，未提交推送。

## 2026-12-04 · 可展开模型卡片

- 按用户“列表视觉不友好、改卡片并点击展开”的反馈，将自动模型池主列表和来源明细改为卡片布局；摘要保留模型/入口、状态、有效Key数、协议、站点、策略和最近探测。单张原位展开，多Key来源独立分组，逐协议展示时间/有效期、HTTP/耗时和用量/错误。
- 保留职责边界：卡片里的“管理此Key”深链接到上游站点对应Key探测标签，模型池内只提供观察及调度入口；人工路由继续为可选标签。搜索、分页、自动刷新与空状态保留，展开状态由模型名维护，搜索/翻页时复位。
- 使用原生button实现点击、Enter/Space展开和可见焦点；大屏多列、窄屏单列。未新增上游调用或数据迁移，用户已配置开关保持。本轮验证和本机更新结果在完成后追加。
- TypeScript/Vite生产构建及Windows嵌入构建通过，既有vendor体积提示保留；本轮纯展示改动不增加业务测试。完整停机备份到`.tmp/pre-pool-cards-20261204-121004`后更新本机PID4764，本机/LAN健康及首页200，实际31个模型、4把Key，逐项核对各Key设置保留；新资源含卡片网格/展开/收起及来源详情。没有宣称浏览器画面/点击或窄屏实际验收通过，未提交推送。

## 2026-12-04 · 页面职责与信息密度修订

- 用户要求Key探测归上游站点的Key管理，模型池职责明确且信息密度更高。移除模型池的Key配置抽屉、来源配置大表和流程介绍，改为四项紧凑统计与主模型表；来源展开为逐Key/协议紧凑数据行，展示探测/有效期、HTTP/耗时、用量与排除原因。
- 上游Key管理分为“模型目录与排除 / 自动维护与探测 / 计费与并发”，列表提供直接探测入口；模型池只通过带站点ID/Key ID的链接定位对应Key探测标签。上游探测草稿换标签或关闭前提示，防止无意丢失。
- 聚合接口补充来源站点/账号ID与路由版本/调度策略，不涉及数据库结构或上游配置变更。本轮未主动启用探测；验证/本机更新记录在完成后补充。
- 验证完成：受影响的持久化/管理API包测试通过，全项目vet、TypeScript/Vite和Windows构建通过；新增断言验证站点/账号深链接身份和路由版本/策略同快照一致。浏览器连接此前阻止检查，未新增视觉通过声明。
- 已在完整备份后更新本机最终实例PID19160，备份`.tmp/pre-pool-ui-v3-20261204-115755`；本机/LAN健康、首页200、新前端资源标签与聚合API通过。实际31个模型、4把来源Key；用户期间已启用1把Key自动维护/探测，重启前后逐项比较4把Key配置/协议一致，不重置或代启用。最终调度抽屉拆为分发预演、通道健康、策略与价格，不再重复展示预演。远端和Git推送未操作。

## 2026-12-04 · 自动模型池主工作台

- 用户要求自动模型池有独立主页面，人工路由只作为选项。路由导航改为“模型池与路由”，默认自动模型池，人工路由独立标签；首页向导同步改为连接来源、发现探测、下游授权。
- 新增只读聚合接口`GET /api/v1/admin/model-pools`，本地同一快照分页模型、跨Key来源和协议证据，包含尚未开启维护的已存目录；缺探测、停用、人工排除、过期计费及同名冲突均可解释。按需加载当前页证据，不发上游查询，不暴露凭证。
- 页面增加统计、流程、模型搜索/分页与来源展开、直接配置Key自动维护与目录排除、自动入口调度/价格/健康/下游预演。默认关闭保持原值，用户没有启用真实探测前不产生费用。
- 新增隔离测试覆盖管理鉴权/非法页码/分页与搜索、旧目录无路由仍可见、双Key聚合和计费/排除/停用状态。验证与本机更新结果在执行完成后追加。
- 验证：Go全量测试与vet通过；HTTP管理聚合接口、持久化边界测试、TypeScript与Vite生产构建通过。Vite保留已有Ant Design vendor体积提示。浏览器窗口在人工桌面环境下未开放给自动验收，因此不标记UI-06/POOL-UI-01已视觉验收。
- 用户已明确希望直接查看页面，已备份后重启本机PID 19420，备份为`.tmp/pre-modelpool-ui-20261204-113130`。本机和LAN `192.168.201.189:18080`的health均ok，首页200；新聚合接口实际返回31个模型、4个上游Key，4把Key的自动维护与付费探测仍全部关闭，原本0条路由保持0。Edge已启动，但Computer Use无法验证当前URL是否允许而停止，所以没有宣称浏览器画面通过。

## 2026-12-04 · 按模型自动重建通道池

- 开发前已同步远端至 `7c5e1c7`，保留原未提交诊断日志；新增 schema 12、逐 Key 模型池设置与逐模型/协议探测记录，后台默认关闭，只有显式开启才发起请求。
- 目录发现 → 候选探测 → 同名模型聚合多 Key → 下游固定或动态跟随授权闭环，路由、预演与 `/v1/models` 采用相同授权。原来源、倍率、预算、计费与健康筛选不变。
- 处理人工禁用保护、上游下架重现、目录失败保留、换密钥/探测过期、同名人工路由冲突、后台旧结果拒绝与入口停用保护。原路由不会被自动转换，冲突需显式处理。
- 新增 Key 模型页自动池配置与结果，路由页来源/协议标记，下游 Key 动态授权；说明和边界见[自动模型池](automatic-model-pools.md)。
- 已通过 Go 全量测试、vet、TypeScript 检查、前端生产构建与 Windows 构建（`bin/modelharbor-modelpool.exe`）；隔离回归覆盖四协议探测、多 Key 聚合、自动新模型授权与实际转发以及异常边界。浏览器连接返回不可用，未执行页面点击/窄屏验收；未执行竞态检测或真实上游探测。本轮未替换运行实例或提交推送，Vite保留已有Ant Design vendor体积提示。

## 2026-12-04 · 测试环境结构化诊断日志

- 原代码已有数据库请求审计，但标准输出仅覆盖启动/少数错误；补齐推理入口校验/准入、候选决策、逐次尝试/切换、响应转换/流失败、安全冷却、持久化异常与最终结算事件。入口生成request_id，校验拒绝也可通过响应头关联，数据库列表仍只保存准入请求。
- 账单日志覆盖读取开始/失败/提交、双键检查点、本轮头尾、下一页/完成轮数、待匹配与已匹配数量及下次计划时间。访问门Debug事件不改变限流；同源仅写不可逆短摘要，不输出地址/管理凭证/原始账单正文。
- 路由创建/版本冲突/启停/归档、调度设置保存与冷却解除输出独立管理事件，使用ID而非账号名/凭证。协议转换额外诊断码只用固定分类，不输出模型思考或任意错误正文，也不改变客户端既有错误码。
- 新增MODELHARBOR_LOG_LEVEL（默认INFO，支持DEBUG/WARN/ERROR），Compose透传并配置json-file默认20MiB×5轮转；Windows标准输出文件保留期由启动者管理。日志导出与排查材料见[gateway-usage.md](gateway-usage.md)。
- 新增模拟上游日志测试验证切换/拒绝ID/转换分类/账单游标，以及密钥/管理凭证/请求正文/思考正文/上游关联ID不出现在标准日志。本轮不发真实付费调用，不更新运行实例；提交与部署由后续操作完成。
- 验证：Go全量测试、vet和Windows构建通过，新增panic堆栈日志后httpapi回归通过；非法日志级别启动返回1且不回显用户输入值。Windows诊断二进制生成至`bin/modelharbor-diagnostics.exe`，未替换运行实例。Compose日志轮转配置已写入，未在本机实际运行Docker验收。

## 2026-12-04 · 路由健康管理

- 新增路由健康本地查询与页面：按协议展示近期样本、平滑成功率、首响应和负载；分层列出账号、Key、候选冷却。修复多层冷却恢复时间被短冷却覆盖的问题，后续短故障不能缩短已有较长冷却。
- 人工解除按路由版本与观察到的scope/until/reason进行事务校验，避免旧页面清除新故障；写审计失败回滚，并发只成功一次。只清所选范围，不改变其他冷却、手动开关、权限、费用或账单采集门；账号/Key跨路由共享影响在页面明确提示。
- 健康页面15秒读取本地状态，显示最近20条解除审计；解除后清除旧预演结果。未增加主动生成探测，无额外付费模型请求，主动半开恢复仍未完成。
- Go全量测试、vet、TypeScript/Vite及Windows构建通过。新增回归覆盖多层最晚时间、自然到期、共享范围、CAS/版本/归档拒绝、审计失败原子回滚及其他门禁保持。Vite既有vendor体积提示保留；浏览器点击验收未完成。
- 08:54停机完整备份至`.tmp/pre-routing-lifecycle-20261204-085447`后更新本地PID17788，本机/LAN健康、最新页面资源与4条路由健康查询通过，配置版本保持1/1/12/11；无认证健康查询401、空解除请求400。未解除真实冷却、未新增模型调用，ds保持停用、现有下游Key全部仍为吊销状态。远端服务器未更新，本轮代码随路由功能提交纳入Git管理。

## 2026-12-04 · 轮内翻页修正与路由页面扩展

- 用户明确5分钟为轮间隔；修正逐页5分钟延迟为轮内至少60秒加抖动续扫，继续保留账号12次/小时、同源30次/小时和防护退避。严格时间+ID命中才完成；越过旧位置不停，末页找不到旧点则保留并提示checkpoint_missing，30分钟后重试。
- pending归零与活动过期不终止已冻结头部的未完成轮。优先续扫、重复页续页、总数减少重建本轮及事务检查点保持；取消命中后周期性多读一页。
- 账单补全页面新增账号展开的模型/日期范围分页：头部/尾部/旧检查点的时间+ID、待取页、完成轮数与异常。路由工作台增加直接候选开关、页面内按分发Key/协议的实际预演和模拟候选排除，显示实际策略/版本/预计费用与选择。
- 01:22原测试11次上游尝试的账单已全部精确回填，合计0.0002663967 USD；与本次新调度后的多页验收区分。详见[增量采集窗口说明](billing-window-scan.md)与[实测报告](routing-live-test-20261204.md)。
- Go全量测试、vet、TypeScript/Vite生产构建和Windows构建通过。01:35再次完整停机备份至`.tmp/pre-routing-lifecycle-20261204-013520`后更新本地PID18412，本机/LAN健康、最新前端资源、新增范围分页和模拟排除接口通过。临时预演Key20已吊销，生成请求数未增加。
- 01:39真实状态确认：flash日期范围待取第5页、20条/页、本轮头部787845仍冻结、未提交首个检查点，pending为0仍续扫；pro已完成5轮并等待新一轮。未清除小时预算/防护门；初始367条历史需多页与跨预算窗口，不宣称长稳/全量完成。浏览器视觉点击尚未验收。

## 2026-12-04 · 本地更新与 ds 路由实测

- 按用户要求停机完整备份后更新本地实例，schema11迁移、原4条路由、本机及LAN健康检查通过。备份位于`.tmp/pre-routing-lifecycle-20261204-010724`，远端服务器未操作。
- 使用已有账号2/ds Key6重新核验余额型与0.08倍率，短暂启用Key/模型，签发限时限定来源的测试Key。13种路由维护/版本/权限/六策略保护场景通过。
- 13条请求中11次真实上游尝试：9次完成，flash的Messages普通/Responses流式各1次因reasoning_content转换限制失败，另2条被15秒通道冷却挡下。没有重放失败请求；补充pro的Gemini普通及Responses流式工具均通过。不把本轮写成全通过。
- 测试Key16～20已吊销、临时路由归档、Key/模型开关和原路由调度配置恢复，版本单调递增；保留计费核验与真实日志。详细证据与账单采集结果见[本地更新与实测报告](routing-live-test-20261204.md)。

## 2026-12-04 · 核心路由维护与版本一致性

- 参考 Metapi 的分层路由与候选维护行为，补齐精确模型路由的编辑/启停/归档删除、六策略持久化、候选增删/排序/停用。工作台增加搜索、编辑差异、保存失败草稿保留和关闭确认；冲突后可加载最新版本。
- 路由本体与调度/协议/价格共享乐观版本，事务内检查，避免两个页面相互覆盖。候选以 Key+模型确定身份；调整顺序保留协议/价格，更换身份不继承旧价格。移除保留退休身份；删除路由保留历史、授权与名称，避免误授权。
- 入场时以同一数据库快照固定模型、配置版本、候选/顺序、策略、协议/价格和尝试上限。每次切换动态复核停用/删除、凭证、容量与冷却，只能撤下原候选，新增候选不进入旧请求。日志详情展示配置版本与历史候选快照。
- schema 10→11，旧候选默认启用、原ID/顺序与协议/价格保留；旧程序拒绝读取新库，回退需配套恢复完整旧备份。自动回归涵盖迁移幂等、并发保存仅一方成功、非法变更整体回滚、六策略过滤和请求中途变更/撤销。
- 路由组/模式/别名、独立历史回放、主动恢复探测、人工重置冷却与高级粘性仍未交付；不把ROUTE-10整体勾选。本轮测试使用隔离数据库与本地模拟上游，无真实付费调用，不修改现有本地/服务器运行数据。浏览器接口返回“Local browser access is unavailable for this chat”，未完成视觉/点击验收。
- 详细行为与API见[路由维护与配置版本](routing-lifecycle.md)。验证：`./scripts/go.ps1 test ./...`、`./scripts/go.ps1 vet ./...`、Windows目标 `go build`、`npm.cmd run build` 均通过，`git diff --check` 无空白错误；前端仍有既有 Ant Design vendor chunk 体积提示。浏览器工具当前不可用，未做视觉/点击验收。无真实上游付费调用、无本地/服务器更新。

## 2026-12-03 · 托管续期与首次缺省配置

- 对照本地 Metapi 独立刷新调度：无 Refresh Token 时保持仅 Access Token 模式并提示手动补录；有 Refresh Token 但无到期时间时首次视为待刷新，成功后补齐。
- 续期窗口提前120秒，进程内每分钟检查，独立于消费/分组自动同步开关；失败持久化5分钟至6小时指数退避，预刷新失败不自动停用仍可用Access Token。
- schema10增加安全生命周期记录；账号界面展示最近尝试/成功、Access状态、失败次数、下次重试；提供验证身份后补录、显式关闭托管、手动重试入口。
- 所有状态写入对当前双凭证做CAS，不允许旧刷新失败状态覆盖手动轮换后的新会话；提示与日志不含凭证原文。

## 2026-12-03 · Metapi 站点添加弹窗移植

- 按本地 Metapi 添加模式的字段顺序与分组，用 Ant Design Modal/Form/List/Card 实现主站点/平台检测、API 地址池、请求头、浏览器 UA、JSON 采样参数覆盖、站点代理与全局权重。
- schema v6 保存高级站点选项；模型目录和网关使用启用端点轮询，管理请求保持主站点；代理/安全头覆盖均实际用于请求，参数覆盖限安全采样字段，智能均衡应用站点权重。
- 测试覆盖配置回读、旧 PUT 保留配置、危险字段拒绝、端点轮询/全停用拒绝、HTTP 代理、参数副本隔离、公开检测标记，以及网关实际转发路径/头/覆盖参数。全量 Go 测试、vet、前端生产构建通过。
- 本地服务已停机备份后更新，健康检查、管理员站点接口和新版静态资源返回正常。尚未完成浏览器视觉验收；不将 HTTP 冒烟等同于点击验收。
- 与 Metapi 的差异与安全限制见 [站点编辑说明](site-editor.md)。

## 2026-12-03 · 上游管理同步首轮切片

- 对照本地 Metapi 与 Sub2API 实际路由，明确 Harbor 账号对应 Sub2API 用户，不是 `/admin/accounts` OAuth 资源池；只读同步与本地可编辑设置分开。
- schema v5 新增管理快照/同步设置；Sub2API 读取用户余额与权限、消费汇总、分组基础/个人/高峰倍率，以及完整分页 Key 参数；密钥仅进入加密 Key 存储，快照/响应不含密钥。
- 手动与进程内自动同步共用每账号互斥；自动同步默认关闭。失败保留上次有效快照，导入新 Key 默认停用，既有模型禁用和本地开关不被覆盖。
- 账号界面增加同步/只读参数/备注/周期/管理凭证轮换；站点与账号可编辑名称，已有账号的站点禁止直接更改根地址。
- 模拟测试覆盖权限、分页完整性、身份绑定、敏感字段脱敏、迁移、失败原子性与凭证轮换；全量 Go 测试、vet 和前端生产构建通过。未使用真实上游凭证联调，不包含 New API 管理同步、历史消费回填、上游参数写回或完整 Sub2API 管理员配置。
- 完整范围与未实现项见 [管理同步说明](management-sync.md)。

## 2026-12-03 · 核心方案计费范围修订

用户确认当前仅开发余额消耗型上游账号，Sub2API/New API 订阅型只预留独立扩展线。本次同步修订核心方案、总计划和任务清单，删除当前临期额度/订阅成本摊销/周期重置的交付要求；预留计费类型与适配边界，并要求未来实现时对未支持类型明确拒绝。仅修改文档，未实现计费类型字段、拒绝路径或订阅能力，未更改运行服务。

## 2026-12-03 · 第一阶段开发预览

当前从空目录建立模块化 Go 服务与 React/Ant Design 工作台，先完成可验证的基础切片。没有修改 `D:\code\metapi` 或 `D:\code\Agent2API` 的代码与运行数据。

### 本阶段范围

- 配置、随机管理员令牌、健康检查、SQLite 初始化迁移与持久化。
- 上游凭证 AES-GCM 加密及站点绑定；主密钥缺失或无法解密时拒绝启动。
- 站点添加/启停/模型目录读取；多候选路由保存与资格预演。
- 分页采集独立内核与 SQLite 实现，真实上游适配待核实接口后接入。
- 登录、总览、站点管理、路由工作台和日志任务状态页。
- Windows 本机构建脚本、Docker/Compose 模板和跨平台 CI。

### 层级模型校正（2026-12-03）

- 根据用户反馈，数据关系调整为站点 → 多账号 → 每个账号多调用 Key。站点不再存 Key；账号管理凭证与调用 Key 使用独立加密上下文。
- 每条路由通道按 `token_id` 绑定一个具体调用 Key，在预演中说明站点、账号、Key 的启停状态和排除原因。
- 数据库从早期预览 schema v1 原子升级：旧站点凭证迁移成“默认账号 → 默认 Key”，旧路由通道迁移到该 Key。升级失败会回滚；正式更新前备份数据。
- 管理界面增加站点内账号列表与账号内 Key 列表；各账号与各 Key 都有独立开关，停用上级只影响有效状态，不改写下级的手动开关。
- 后续日志同步必须以站点/账号为采集隔离边界，上游日志 ID 在账号内去重。按 Key 查询的日志也要归入账号范围，避免同一调用跨 Key 回补时重复统计。
- 本次新增测试覆盖多账号多 Key、按 Key 路由、各层停用隔离、旧版数据库含路由迁移、错误主密钥下迁移回滚、账号范围内的日志幂等与跨账号隔离；Go 测试、静态检查和前端构建通过。
- 已停机备份本地数据和旧二进制到 `.tmp/pre-schema2-20261203-1515`，并更新局域网实例。实际迁移结果为 1 个站点、1 个默认账号、1 个默认 Key；本地尚未创建路由。局域网健康检查与首页返回正常。先前 PowerShell 数组包装把空路由结果误计为 1 条，已改用原始 JSON 复核；路由迁移通过独立数据库样例验证。

### Key 模型排除策略（2026-12-03）

- 先获取远程更新并快进合并至 `54f2c17`，在站点 → 账号 → Key 层级上增加 Key 级持久化模型目录与独立启停策略（schema v3）。
- 模型管理不再只是临时弹出标签：可查看本地目录、搜索筛选、单项/批量启停，以及尚未刷新目录前提前录入禁用名单。停用上级时仍允许维护本地策略。
- 目录刷新与真实调用探测分离。默认新发现模型禁用，可按次选择自动启用新记录；刷新不会覆盖已有人工开关，上游移除再恢复也保留禁用选择。
- 新增探测候选查询入口，仅允许站点、账号、Key 已启用且模型本身启用并被上游列出时进入候选。尚未实现实际探测执行器，不把目录读取称为已验证可用。
- 路由界面从所选 Key 的启用目录中选模型，后端校验人工禁用策略，已有路由预演会解释模型禁用原因。
- 本轮 `go test ./...`、`go vet ./...`、前端 TypeScript 检查与生产构建通过；新增用例验证刷新/移除后恢复仍保留开关、跨 Key 隔离、批量失败原子回滚、v2 迁移、探测不访问上游与权限校验。Vite 仍有既有 Ant Design 包体积提示；未做真实上游模型调用或浏览器视觉验收。

### 下一阶段

1. 在已建立的站点/账号/Key 分层上，接入管理会话验证和刷新，核实 Sub2API 与 New API 日志权限、固定时间窗口和排序契约。
2. 将真实上游日志采集接入分页内核，增加任务调度、范围回填、按范围互斥与重试；不能直接用不稳定页码伪装成可靠游标。
3. 基于已持久化目录与禁用策略接入真实模型探测，继续路由编辑/版本化、下游 Key 与 Chat Completions 全链路。
4. 按客户端契约逐步接入 Messages / Responses；验证 Windows WebView 壳。

### 验证记录

- `npm install` 完成，依赖审计 0 个已知漏洞；`npm run build` 的 TypeScript 检查与 Vite 生产构建通过。当前 Ant Design vendor 包仍触发体积提示，后续按页面懒加载继续优化。
- `go test ./...`、`go vet ./...` 通过；已生成 `bin/modelharbor.exe`，前端静态资源嵌入同一二进制。
- 隔离实例 `127.0.0.1:18081`、`.tmp/live-smoke` 已完成健康检查、管理员 API、创建站点、路由创建/预演和首页 HTTP 200 冒烟验证。
- 分页测试覆盖 15 页完整扫描、跨任务重复回补、429 模拟中断与数据库重开续采、循环游标、页数保护、无效分页和写入失败后的事务回滚；仅当完整遍历后标记完成。
- 浏览器自动化因当前环境无法校验浏览器 URL 被阻止，因此尚未完成视觉截图与实际浏览器操作验收。HTTP 页面返回正常不能替代视觉验收。
- Docker 在本机不可用，模板尚未运行验收；桌面壳尚未开发。上游模型与采集行为在本阶段使用本地模拟来源验证，未使用用户真实凭证访问站点。

### 核心转发与分发首轮实现（2026-12-03）

- schema v4 增加下游 Key、逐上游 Key 计费设置、路由协议/价格配置、逐请求与逐尝试审计、持久化冷却。
- 下游 Key 采用独立随机凭证和不可逆摘要，创建时仅回显一次。授权为路由必选 + 站点/账号/上游 Key 进一步交集；支持有效期、RPM、单进程并发、倍率边界、单请求及终身预算；撤销阻止新请求和后续切换。
- 调度执行优先级分层；实现成本优先、稳定优先、优先、分层轮询、均衡、公平分摊。每次决策记录完整候选资格与排除原因。稳定优先目前是有冷启动先验的近期成功率/样本数排序，不包含完整置信区间与半开恢复，不能宣称完成 V2.1 全方案。
- Sub2API 实际类型在 backend/internal/domain/constants.go 中为标准余额 standard 与订阅 subscription，类型存于 Key 的 Group DTO。核验端点先读取 /api/v1/keys/{id} 并精确匹配返回完整 Key，再读取该组 subscription_type；/v1/sub2api/billing 仅补充倍率，不能决定计费类型。New API 暂由管理员在短有效期内显式确认。
- Chat Completions、Messages、Responses 使用同协议路径代理，同一公开模型映射各候选上游模型；初步 SSE 透传与上游 usage 解析。没有自动跨协议转换。Responses 强制 stateless 并拒绝跨请求引用/文件/后台任务，首版拒绝当前无法安全估价的多模态和非函数工具。
- 重试仅在明确上游 401/403/429 且尚未提交响应时；网络结果不明、5xx、无效响应及任何已开始的响应不会盲目重放。429 冷却同账号，鉴权拒绝冷却单 Key。请求中的每个可能消费的尝试都累计预算预留；未知结果不释放预留，启动恢复标记 interrupted 并保留额度。
- Agent2API 风格的请求详情展示逐次切换身份、上游请求 ID、协议/模型、HTTP 状态与错误码、总耗时/首响应时间、字节、usage 来源、成本/预留和当时的完整资格快照。列表分页服务端实现并测试 123 条跨 13 页无重复/遗漏。
- 自动化测试：鉴权拒绝跨账号切换且日志无密钥、同账号 429 不重试兄弟 Key、订阅与授权/倍率交集、协议流和用量、失败后不盲重试、并发预算预占、重启保留未知消费、API 分页、Sub2API 元数据核验和禁止重定向。
- 本地 go test ./... 和 go vet ./... 通过；React/TypeScript 生产构建通过；Windows 可执行文件构建通过。Ant Design 仍有约 1.13 MB 的 vendor chunk 警告。
- 限制：本地模拟上游验证，不是用户真实平台或客户端联调；真实平台自动刷新、New API 账单单位/余额、Tokenizer 精确估算、账号级跨设备共享并发、半开健康探测、运行页面视觉验收仍待后续任务。

- 本地实例已停机备份到 .tmp/pre-schema4-20261203-170307（含整个数据目录与原二进制），替换新版本并恢复 0.0.0.0:18080。原有 1 个站点保留；首页返回 200，本机及 192.168.201.189 的健康检查、新增 Key/请求列表管理 API 返回正常。未向用户真实上游发起生成请求，也未创建示例 Key/路由污染实际配置。
- 新增使用说明 docs/gateway-usage.md，说明逐 Key 计费核验、配置顺序、策略实际行为、额度与日志口径、API、当前协议拒绝边界。

- 推送前同步发现远程 ea8d5a6 的扁平化站点页面更新，已合并保留其站点/账号选择和直接 Key 管理，把新增计费配置集成到选中 Key 的右侧标签页，并重新生产构建。
- 补充后续请求的通道短冷却：5xx、结果未知、流意外中断时冷却 15 秒，但不重放当前请求。模拟测试验证第一条 503 不切换、下一条独立请求可避开故障通道。

### 低频账单补全与四协议适配（2026-12-03）

- 用户确认采用低频批量采集、按请求 ID 精确关联；随后确认既要三种已有协议完善，也要跨协议自动转换和 Gemini 原生入口。
- schema v5 新增 pending/tasks/gates/reads/ledger/matches/options；所有网络访问先持久化扣减查询预算，单页解析、账单关联与页检查点原子提交。
- 账单采集器默认每页 200，后台可选 500/1000；账号 12 次/小时、同源 30 次/小时，账号至少间隔 5 分钟、同源至少 60 秒，0–20 秒抖动。首次约 90 秒后，迟到数据按原日期重扫；跨午夜可查两天。后台 10 秒 tick 只检查本地任务。
- 401/403/防护暂停，429 遵守 Retry-After 至少冷却 15 分钟，网络/5xx 指数退避。没有管理凭证仅本地暂停；不会拿调用 Key 或其他账号轮换查询。
- 上游账单实际美元、原价、缓存读/写与原响应 usage 分开；金额字符串保留精度，已匹配各次尝试才汇总到请求。尚不自动改变本地预算，避免把不同币种/单位混算。
- 新增账单页、访问数与暂停原因、最早可查询时间、管理凭证加密保存、分页大小和恢复排队；所有刷新只读取本地状态。
- 四种协议通过独立 protocol 模块转换文本、多轮、函数工具及 SSE；旧路由默认关闭 allowConversion，开启后优先同协议。Messages/Responses/Gemini 的内容块与函数参数增量映射保留工具身份；无法准确转换的字段/推理/签名/多候选等明确拒绝。Gemini 原生 generateContent / streamGenerateContent 支持下游鉴权。
- 测试覆盖 13 页跨预算继续、重启持久化、同源限制、防护暂停、长 Retry-After、零费用、精细金额、改页大小、管理凭证不回显；32 个协议普通/流式组合及所有源/目标函数工具链路通过。
- 更新前停机备份数据与旧二进制到 .tmp/pre-schema5-20261203-183600，随后更新并恢复局域网实例。原 12 条真实测试请求自动入队，缺账号管理凭证时暂停，不发未授权管理请求。
- ds 的 deepseek-v4-pro 实测 Gemini 普通/流式入口转 Chat，以及 Messages/Responses 普通/流式函数调用转 Chat，共 6 次全部成功，日志准确显示两侧协议及上游 ID；临时下游 Key 已吊销，路由原配置已恢复。
- 限制：真实账单内容回填尚待用户保存 Sub2API 账号管理 Access Token；New API 日志、全量历史归档、真实 Gemini 原生上游、固定版本 Claude Code/Codex 全功能及浏览器视觉验收仍未完成。上游价格换算与本地预算差额结算仍独立待开发。

- 最终构建已恢复本地/局域网访问：主页 HTTP 200、健康检查正常，18 条已有请求在队列中，缺管理凭证保持暂停；本小时账号/同源日志读取均为 0，临时测试下游 Key 均已吊销。Go 全量测试、vet、前端生产构建和 Windows 二进制构建通过；Ant Design 既有大包提示仍在。

### Sub2API 账单关联 ID 修正（2026-12-03）

- 核对用户提供的脱敏分析样本与本地 Sub2API 源码：普通对话 usage_logs.request_id 使用 client: + 响应 X-Client-Request-ID，原 X-Request-ID 不等同于账单 ID。
- 分别保存两个响应 ID，在普通、SSE、跨协议和失败尝试共用的响应入口采集；拒绝重复/非法头，不信任客户端自带 ID。界面同时显示诊断 ID、客户端关联 ID、账单关联 ID。
- schema v6 撤销历史错误匹配，缺少正确头的记录转为 unmatchable，禁止时间/用量近似自动填费；有正确头的记录重新分页扫描。原账单证据、本地预算、访问预算、暂停/冷却均保留。
- 回归覆盖 32 个协议组合关联头、正确 ID 与诊断 ID 并存、缺失和歧义头不轮询，以及迁移纠错、补建任务、重复启动不重置限流。
- 历史 18 次真实请求未保存此头，不能精确回填；新请求完成真实日志回填仍需账号管理凭证。用户原始 JSON 含账号/Key 信息，仅作只读核对，未纳入仓库。
- 验证与部署：Go 全量测试、vet、React/TypeScript 生产构建和 Windows 二进制构建通过；Ant Design 既有大包提示仍在。旧程序及完整停机数据备份至 .tmp/pre-schema6-20261203-1930，更新后 PID 18004，本机与 192.168.201.189 的 healthz 均正常、首页 HTTP 200。
- 实例核验：历史 18 次尝试全部为 unmatchable、残留错误账单 ID 为 0、pending 为 0、本小时账号/同源读取均为 0；原缺管理凭证的暂停状态保留。未新增真实模型调用，未声称已完成真实上游日志回填。

### 异常流程测试（2026-12-03）

- 基线 e981d2a：现有实例 110 项鉴权/越权/参数/协议/限流/吊销用例通过；配置快照一致，临时 Key 全部吊销，无新真实推理调用。
- 隔离数据库和模拟上游新增 19 项探针，8 通过、11 失败，归并为重复鉴权、重复 JSON、同协议结构、无效 choices、账单分页元数据 5 类缺陷，进入 QA-01～QA-05。
- 关键 6 包各重复 3 次，489 个测试及子测试通过记录；既有全量回归和 vet 通过；race 因 CGO_DISABLED 未能执行，不能记通过。
- 新增 docs/negative-flow-test-report.md、scripts/qa/live-negative.ps1 和 scripts/qa/adversarial。隔离探针以非零退出暴露已知问题，不放宽断言；业务代码和运行实例未改动。
- 真实正向链路仍受 ds 计费确认过期、账号缺管理凭证限制；多站点真实切换、固定客户端、破坏恢复及长稳负载未宣称完成。

## 修复实施与真实 ds 端到端验收（2026-12-03）

QA-01～QA-05 已在本地源码完成修复并通过隔离验证：
- 重复/冲突 Authorization、x-api-key、x-goog-api-key 和 Gemini 查询 key 全部拒绝；管理员入口同样不接受重复 Authorization 或 API Key 头。
- 新增结构感知 JSON 安全解码，在下游请求、管理设置、管理登录会话、账单/usage/模型/认证响应等入口拒绝重复字段与大小写字段别名；不破坏工具参数内 JSON Schema 的大小写属性。
- 同协议与跨协议共用协议结构及函数工具关联验证；保持合法 Responses `input:"..."`、工具调用内容和 Gemini function response 合法链路。
- Chat 上游 choices 必须非空、结构有效且每项有可用 assistant 内容/拒绝说明/推理内容/合法工具调用；空/null/畸形响应作为 unknown，不采信其 usage=0、不释放预算且不重放。
- Sub2API usage 分页 total/page/page_size 改为必需非空字段，拒绝重复字段；如果存在 pages 必须与 total/page_size 一致。非法页发生受控退避，不写账单、不推进页、不重置查询预算。
- 验收：19 项隔离探针全通过；110 项受控实例异常用例全通过且原配置一致、临时 Key 清理；全量 Go 回归、vet 通过。账单错误页额外测试确认 ledger=0、页码不变、已消耗读取预算仍保留。重复核心包回归各 3 次通过。
- 已构建部署修复版本，备份 `.tmp/pre-qa-fixes-20261203-205402`，本机/局域网健康状态正常。
- 用户确认使用当前 ds 数据实测。新账号 2 / Key 6 通过真实 Sub2API Key ID=299 的分组/余额计费核验，倍率 0.08，管理同步成功，发现两个真实模型。
- 临时独立路由和下游 Key 覆盖 Chat、Messages、Responses、Gemini 普通/SSE 与普通 Chat/Responses 函数调用共 10 次；全部 HTTP 200 / succeeded，实际选中 accountId=2/tokenId=6，分别保存 X-Request-ID 与 X-Client-Request-ID。另加 Chat 工具结果续接请求 1 次成功。
- 真实费用分页扫描遵守账号 5 分钟间隔。首轮 pro 5 条按精确 client: ID 匹配，随后 flash 旧 200 条页读取失败退避；已改小页。测试额外的工具结果续接需等 pro 重扫，期间不清空已有保护门。
- 所有临时下游 Key 已吊销；新 ds Key 及两个模型开关、原路由、测试前站点配置已恢复；新增两条 qa-ds 测试路由保留审计引用，引用的 ds Key 已恢复停用，不能执行。真实模型调用为 11 次，费用由 Sub2API 账单日志确认，测试确实产生少量上游消费。
- 2026-12-03 21:13 起按用户反馈将默认分页从 200 下调到 20，选项收敛为 20/50/100，接口拒绝旧 200/500/1000。启动只迁移旧分页配置与扫描几何，不清除 billing_reads、冷却、失败状态/预算、账单 ledger 和匹配；重新从第一页重扫，避免 offsets 错位。
- 小分页部署后 account2 仍显示 2 次/小时读取、matched5/pending6，并保留原退避状态；本机/LAN health 均 ok。完整真实余额费用仍待小分页冷却重试。
- 真实小页测试发现 flash 当天有181条，单纯升序从最早记录扫会放大补账时延。新增 recent latest-page 标记，先在同一预算槽读取最新一页（仍20条），若未匹配则续用原升序检查点，完整扫完后下一轮再查最新页。不会通过扩大页数或提升频率缩短时延。
- 最新页不会改变升序 page/total/highest_id/scan_count，状态与结果原子提交；并发旧页携带过期 recent 标记会回滚，不重复计费。新增测试覆盖 desc:1 后按原 asc:2 继续、重启不绕过5分钟间隔。全量回归/vet通过并再次停机备份后部署。
- 历史实现按Sub2API created_at DESC、id DESC建立双键游标，重复页续读、每12轮额外读取、缺失旧点近似推进。此停止条件已被2026-12-04的[billing-window-scan.md](billing-window-scan.md)严格双键命中规则替代；此处仅保留版本历史。
- 临时账单最长24小时；记录仅含精确关联ID/模型、Token缓存用量和费用，不存完整上游行；首次缓存时间固定、重复页不延长；每账号2000条/2MiB、全局10000条/8MiB。匹配后删除临时记录，账单结果与防重关联保留。
- 新请求激活UTC日期范围24小时；跨午夜两日入队；有 pending 或活动扫描范围才访问上游。每5分钟仅为调度周期，仍遵守每账号12次/小时及站点30次/小时限制。
- 新增测试覆盖20条插入导致整页重叠、旧边界停止、重启续扫、同时间按ID次序、删除旧边界近似推进、缓存TTL/容量/重复不续期、费用回填后清理、事务失败全回滚、缓存账户/模型隔离和跨午夜。
- 验证完成：Go全量测试、vet、TypeScript/Vite生产构建和Windows构建通过；相关包在最后修改后再次通过。22:25备份`.tmp/pre-incremental-billing-20261203-222547`后更新实例PID8988，本机/LAN health均ok；22:26实例110/110异常复测通过，配置不变、临时Key14/15全部吊销。
- 迁移前后逐条比较：ds 11/11 matched、11/11精确client ID、11/11费用与四项Token字段完整，合计0.0002658572 USD（实际缓存读写均0，正缓存数值由模拟测试覆盖）；11条读取历史与所有限流门/冷却/暂停/失败计数一致。临时缓存178→167，删除11条已匹配副本而正式账单及唯一关系保留。
- 迁移不为已完成历史任务创建新的活动期，因此当前11条已对账的真实请求不额外消耗上游请求。后续新请求激活24小时增量采集；增量全批次/一天过期目前以隔离自动化验证，尚未经过线上24小时持续观察。

### 合并远端 Key 管理功能与本地账单修复（2026-12-03）

- 获取并快进合入远端 `f01698b`（按分组创建并直连管理上游调用 Key），保留本地尚未提交的异常校验、小页分页、增量游标与一天临时账单缓存实现。
- `store.go` 的初始化冲突同时保留 Key 时间戳/上游ID迁移和账单三项迁移；自动合并的管理路由、鉴权/JSON解码及前端API字段经核对，两侧功能均保留。
- 远端新增账号删除测试的准备数据由已停用的500条分页调整为合法50条，保留拒删有Key账号、路由不变、删除空账号及清理附属记录等断言。
- 合并后 Go 全量测试、vet、TypeScript/Vite生产构建和Windows二进制构建通过。源码与任务清单一并提交；本次合并未重启实例，当前运行版本仍为上一节部署版本。

### GitHub Actions 与 Ubuntu 24.04 ARM64 Docker（2026-12-03）

- 新增`.github/workflows/docker-arm64.yml`：PR校验、双架构镜像构建、QEMU ARM64容器首页/health/non-root/重启凭证持久化检查，发布GHCR，main可选SSH部署。部署默认关闭，需仓库变量和服务器Secrets。
- Dockerfile使用BUILDPLATFORM构建前后端、TARGETOS/TARGETARCH交叉编译；Compose支持镜像/绑定地址/端口配置，保留原本地build及数据卷，增加20秒优雅停止时间；dockerignore排除令牌/数据库/主密钥。
- 服务器先下载并验证ARM64镜像，再停止旧服务并备份整个`/data`及旧配置，固定SHA版本至`.env`，备份失败恢复旧容器，失败时输出诊断。保留备份和旧镜像供人工恢复，数据库迁移后回退必须配套数据备份。
- 验证：Actionlint、5个多行Bash脚本语法检查、Go全量测试及Linux ARM64交叉编译通过，产物ELF machine=183。本机无Docker，GitHub真实镜像构建、容器运行及服务器部署仍待配置后验收，未进行线上SSH操作。

## 2026-12-04：当前交付基线与计划同步

- 盘点基线为`e737415`：逐项核对HTTP管理路由、Sub2API管理/续期/模型目录、四协议转换、账单worker及迁移、Key管理、路由页面与Docker工作流；本轮仅修改计划书、任务清单和本记录，不修改业务代码、不发起真实推理或上游Key写操作。
- 计划书更新为v1.2，增加当前交付矩阵、范围修订、推荐下一阶段和G0～G4缺口；清单更新过时未勾选项，对原本捆绑多个能力的任务保留未完成并标明已实现部分，拆出模型目录、Key管理、历史快照、日志紧凑列表、容器部署等已交付子项。
- 明确后续日志口径：按UTC日期/时间+唯一ID低频增量，允许近似覆盖，默认20条、每页预算不绕过；临时账单一天/必要字段/命中清理。任意日期永久归档改列后续LOG-13/24；费用仍按精确ID，正式请求及关联日志未统一清理，不能以缓存TTL冒充总存储上限。
- 复核GitHub API：`e737415`的[checks](https://github.com/mnwlzf/ModelHarbor/actions/runs/47147373095)中Windows/Linux均success；[Docker流水线](https://github.com/mnwlzf/ModelHarbor/actions/runs/47147373070)源码验证和多架构构建/ARM64容器检查success，自动SSH deploy job为skipped。
- 服务器实际交付补记：此前按用户授权直接拉取上述GHCR ARM64镜像，于Ubuntu24.04 ARM64在`/app/modelharbor`全新部署，`/app/modelharbor/data`绑定到容器`/data`。部署时站点/账号/Key/路由/请求/账单关联均0；UID10001、健康状态healthy、restart=unless-stopped，容器重启后数据文件仍在，外部首页与health均200。没有迁移Windows数据，也没有做整机重启、旧卷升级或数据恢复演练。
- 已补录而不夸大：ds11条真实请求及11笔精确费用回填、受限4协议入口转Chat，不能替代最终时间游标持续验收、原生Anthropic/Gemini上游、New API或固定版本客户端全功能。
- 下一批推荐：New API身份/管理/日志闭环；路由本体编辑/候选维护与版本；固定客户端矩阵；新时间游标持续验收与采集状态语义；USD/本地预占对账及Key统计；安全/备份恢复/负载；Windows桌面与发布。订阅执行、One API在线接入、分布式、多租户和QQ通知不自动新增范围。
- 验证方式：对照源码和既有测试、核对上述已成功流水线、文档本地链接/任务编号唯一性/差异检查。文档变更不重复启动服务或消耗上游调用；本轮不以已上线宣称G0～G4通过。
