# 控制台信息架构（IA）调整建议

更新：2026-12-12。回答一个问题：**现有的功能和页面应如何重新布置。**
本文只给方案，不含代码改动。现状描述全部对应当前仓库（`web/src` 27 个 `pages/*.tsx` 中只有 7 个真正被路由）。

---

## 0. 结论

1. **一级入口 7 → 6**，从"按数据表分"改成"按我要回答的问题分"：总览 / 上游 / 分发 / 流量 / 运行 / 设置。
2. **配置与观察分离**：所有写操作（同步、探测参数、计费确认、下发 Key 授权）集中在前三个入口；所有"现在怎么样"集中在总览与运行。
3. **状态语言只留一套**：`可用 / 未验证 / 受阻`（仓库里已有 `pool-status.ts` 的实现与单测），其余"待重试 / 冷却中 / 预算暂停"降级为**原因码**，不再当状态。
4. **同一矩阵只画一次**：`模型 × Key` 现在在"模型池与路由"和"探测流程 → 模型状态"各有一份，合并成一份，另一个入口只做筛选视角。
5. **补两个缺失页**：运行 → 任务（调度器在跑什么）与 设置（全局策略），现在这两类信息只能翻环境变量或数据库。

---

## 1. 现状盘点（7 个入口）

> 本节记录**迁移前**的形态（7 个平级入口、`/sites` 等旧路径）。迁移后的路由与页面结构见 §10「第三批」：入口已收敛为 6 条，旧路径保留重定向。

| 入口 | 路径 | 页面实际内容 | 它回答的问题 | 问题 |
|---|---|---|---|---|
| 运行概览 | `/` | KPI + 需要关注 + 站点与上游 + 最近调用 + 近 7 天费用 + 配置向导 + 系统状态 | "今天有没有事要我做" | **已解决**（2026-12-12）：原"信息全但都浅，任何一项都要再跳"——首屏已按 §3 收敛为 3 个 KPI + 需要关注 + 站点与上游 + 最近失败 + 近 7 天费用柱，系统状态与接口路径移到全局设置的「接入与系统」；30 秒轮询保留为全站统一节拍（§6） |
| 站点与账号 | `/sites` | 站点列表 → 详情 [账号管理 / 调用 Key 管理] → Key 弹窗 [模型目录与排除 / 自动维护与探测 / 计费与并发] | "上游连得上吗、Key 怎么配" | 三层弹窗；探测参数藏最里面 |
| 模型池与路由 | `/routing` | 可达/不可达 tab + 模型×Key 矩阵 + 路由抽屉 [分发预演 / 通道健康 / 策略与价格 / 自动候选] | "哪些模型能送出去、策略是什么" | 与"探测流程→模型状态"重复一张矩阵 |
| 探测流程 | `/probe-flow` | 分组 探测执行[Key 状态 / 模型状态 / 时间线] + 运行观测[汇总 / 事件流 / 渠道健康 / 预算] | "为什么没在探测 / 探测到哪一步" | 7 个 tab 两套数据源（`/probe-flow/*` 与 `/observability/*`）拼在一页 |
| 分发 Key | `/keys` | 列表 + 编辑器 [基本信息 / 来源 / 模型范围] | "谁能调、能调什么" | 编辑模型范围时需要"可达性"上下文，得回路由页看 |
| 调用日志 | `/logs` | 请求列表 + 详情抽屉 + 账单补全 tab | "这次调用发生了什么" | 账单信息同时出现在"金额数据"与这里 |
| 金额数据 | `/consumption` | 按模型/站点/… 的维度表 | "钱花在哪" | 与账单补全互为入口，两处口径不同 |

补充事实：

- 27 个 `pages/*.tsx` 里只有 7 个被 `App.tsx` 路由，其余 20 个（`Observability`、`ModelPoolMatrix`、`RouteGateway`、`BillingPanel`、`SessionSettings`…）是**嵌在别处的面板**。目录名让"页面"和"面板"混在一起，改结构时先要认清这一点（`web/src/App.tsx`）。
- 观测面板还留着 `?mock=1` 离线夹具（`web/src/observabilityMock.ts`、`web/src/api.ts:188-196`），但后端 `/observability/*` 接口已经上线，属于历史残留。

---

## 2. 六个结构性问题

**S1 按对象分入口，导致同一个问题要跨 4 页**
"这把 Key 为什么不可用"要在：`/sites`（是否启用/有密钥）→ `/routing`（模型是否可达/冷却）→ `/probe-flow`（证据/退避）→ `/logs`（最近是否真的报错）之间来回。四个页面各有一段真相，但没有一处给出完整答案。

**S2 同一张矩阵画了两遍**
`/routing` 用 `/model-pools` 渲染"模型 × Key"矩阵（`web/src/pages/ModelPoolMatrix.tsx`），`/probe-flow?tab=matrix` 用 `/probe-flow/matrix` 渲染几乎同一张表（`web/src/pages/ProbeFlow.tsx` 的 `MatrixTab`）。两者列、图例、排序都不同，用户看到两种"同一件事"。

**S3 观测被塞进"探测流程"**
"运行观测"4 个 tab 全部来自 `/observability/*`（`web/src/pages/Observability.tsx`），和"探测执行"3 个 tab 共享一页，只因为它们都跟探测有关。分组说明里已经承认是"同一套事件流的四个视角"（`web/src/probeFlowText.ts:386-390`），这正说明它应该是独立入口。

**S4 状态语言有三套，而且已经不兼容**
- `pool-status.ts` 定的是 3 值：`可用 / 未验证 / 受阻`（`web/src/pool-status.ts:7-15`）；
- `ProbeFlow` 的矩阵是 8 个 tone：通过/账号受限/模型不可用/网络异常/待重试/待验证/人工触发中/受阻（`web/src/probeFlowText.ts:525-534`），筛选档另有 5 个；
- `Observability` 又是 5 个状态：健康/降级/故障/未知/已暂停（`web/src/probeFlowText.ts:183-190`）。

后果已经出现：`web/tests/pool-status.test.mjs:9` 因为 `protocol_unsupported` 的原因文案里嵌套括号而失败——这不仅是文案 bug，是"三套语言没人统一"的证据。

**S5 配置散落，全局策略没有页面**
探测/调度参数分布在：站点→Key 弹窗的"自动维护与探测"、路由抽屉的"策略与价格"、模型池页；而真正的全局策略（`gate.policy`、`capability.softTtl`、探测/观测保留期、后台任务开关）**没有任何管理接口**，只能改数据库或环境变量（`internal/persistence/gateway.go:708-820`、`internal/config/config.go:23-63`）。

**S6 刷新节律与文案各自为政**
日志 10s、路由/探测/观测/账单 15s、总览/消费/会话 30s（`web/src/pages/Logs.tsx:12`、`Overview.tsx:20`、`ProbeFlow.tsx:77`…）。页面里手写"15 秒自动更新"（`Routing.tsx:73`），换一个入口又是另一个数，用户无法建立"我看到的是几秒前的"这件事。

**S7 术语落后于调度器**
`ProbeFlow` 的档位说明还是旧的 P0–P4："P2 到期复审""P4 首屏预热"（`web/src/pages/ProbeFlow.tsx:368-373`）。后端现在的语义是**通过即永久**、只剩首次/恢复/冷启动/手动四类（`internal/persistence/modelpool.go:1517-1617`、`:2019-2028`，见 `docs/scheduled-tasks.md` §3.1）。同一个概念在三个地方三种说法。

---

## 3. 目标 IA（6 个一级入口）

原则：**每页只回答一个问题**；页内只有一种状态语言；配置页给出结果摘要并深链到证据。

| # | 入口 | 回答的问题 | 首屏（自上而下） | 主要动作 | 深链去向 |
|---|---|---|---|---|---|
| 1 | **总览** `/` | 今天有没有事要我做？ | 3 个 KPI（可达模型 / 近 24 小时成功率 / 近 7 天费用）+ 需要关注（可点）+ 站点与上游 + 最近失败（可切全部）+ 近 7 天费用柱；配置向导只在空库或还缺上游 Key / 分发 Key 时出现 | 一键去处理；进入配置向导（空库时） | 每个红点 → 对应列表并带筛选 |
| 2 | **上游** `/upstream` | 上游连得上吗、Key 还活着吗？ | 站点卡（含余额、快照新鲜度、同步状态）→ 账号 → 上游 Key → 模型目录 | 同步、续期、导入/新建 Key、探测参数、计费确认 | Key → `/runtime?tab=timeline&tokenId=` |
| 3 | **分发** `/routing` | 哪些模型能被哪些 Key 送出去？ | 可达/不可达 tab + **唯一的**模型×Key 矩阵 + 下游 Key 列表 | 路由启停/策略、下游 Key 签发与模型范围 | 单元格 → 证据时间线；Key → 调用日志筛选 |
| 4 | **用量与费用** `/requests`、`/cost` | 这次调用/这笔钱到账了吗？ | 请求日志（10s）+ 详情抽屉（冷却、候选、账单）；金额页用同一份上游账本按模型/站点/账号/Key 分组 | 日志按 密钥/站点/平台类型/状态/协议/账单 多维筛选；金额按窗口与维度查看并回跳请求 | 请求 → `/runtime`；未匹配账单 → 金额页「账单补全」跳到日志页的待入账筛选 |
| 5 | **运行** `/runtime` | 现在有没有问题、哪几把 Key 要紧、问题出在哪一步？ | 总览：一句话结论 + 筛选（状态 / 站点 / 账号 / 名字）与分组（站点 / 账号 / 状态），每把 Key 一行 → 点进去：当前状态卡、线路状态条、从早到晚的故事线（检查与请求拆成带状态的节点），最后落到「现在」 | 筛选与分组；只看有问题的；显示正常请求；上一把 / 下一把；重置该 Key 今日额度；「调试细节」开关 | Key → `/runtime?tokenId=`；站点 → `/runtime?siteId=`；请求 → `/runtime?requestId=` |
| 6 | **设置** `/settings` | 全局策略怎么定？ | 网关准入策略、能力软熔断窗口、保留期、后台任务开关、管理员令牌 | 保存并在页内显示生效值 | 显示"哪些页面受此影响" |

> **与原目标的两处偏离**：第二个 KPI 用「近 24 小时成功率」代替「异常通道」。理由：线路健康在「运行 → 探测与观测」已经有完整的一套（状态条、渠道健康、预算），首页再放一份只会重复；首页更需要回答「今天有没有事」，而成功率加上「需要关注」里的失败与结果未知条目已经回答了它。第三个 KPI 保留「近 7 天费用」而不是「今日花费」：首页的费用柱与金额页同口径（业务日账 7 天窗口），两页对同一个数更容易对账；只看今天时在金额页按日筛选即可。

> 可选：如果不想动"分发 Key"，把它继续留在第 3 个入口内即可（现状已互链）；不建议再单开第 7 个入口，因为下游 Key 的核心就是"模型范围"，离开矩阵它就只是一个表单。

---

## 4. 页面处置表（现有 27 个 `pages/*` 文件）

| 现有文件 | 现状 | 处置 | 理由 |
|---|---|---|---|
| `Overview.tsx` | 路由页 | **已完成**（2026-12-12）：保留，已重构为"问题优先"，首屏见 §3 | 现在 6 个卡片平铺，缺"点一下就处理" |
| `Sites.tsx` `SiteEditor.tsx` `EditConnection.tsx` `EndpointPaths.tsx` `Sub2APIAccountEditor.tsx` `KeyEditor.tsx` `KeyGroupCreator.tsx` `ModelPool.tsx` `TokenModels.tsx` `TokenGateway.tsx` `SessionSettings.tsx` `AccountManagement.tsx` | 站点/账号/Key 的编辑与面板 | 归入 **上游**；`AccountManagement` 与 `TokenGateway` 里的**计费**部分拆到流量 | 三层弹窗压成"列表 → 详情抽屉"，探测参数从第 3 层提到第 2 层 |
| `Routing.tsx` `ModelPoolMatrix.tsx` `ModelPoolDetail.tsx` `ManagedRouteChannels.tsx` `RouteGateway.tsx` `RouteHealth.tsx` `RouteRuntimePreview.tsx` | 路由与矩阵 | 归入 **分发**；矩阵成为唯一实现 | 消除 S2 |
| `DownstreamKeys.tsx` | 路由页 | 归入 **分发**（作为 tab 或第二区块） | 模型范围需要矩阵上下文 |
| `Logs.tsx` `Consumption.tsx` `BillingPanel.tsx` `BillingScopes.tsx` | 三个入口互相跳 | 合并为 **流量** 的两个 tab：请求 / 账单 | 消除"钱在哪个页面看"的分裂 |
| `ProbeFlow.tsx` `Observability.tsx` | 一页 7 tab | 合并为 **运行**：任务 / 时间线 / 事件流 / 渠道健康 / 预算 | 消除 S3；并新增"任务"tab |
| `observabilityMock.ts` + `api.ts` 的 mock 分支 | 离线夹具 | **删除** | 后端接口已上线，留着只会让人以为数据是假的 |
| —（无） | — | 新增 **设置** 页 + `/api/v1/admin/settings/gateway` 与 `/api/v1/admin/scheduler` | 消除 S5 |

### 目录结构调整（配套）

把 `web/src/pages/` 拆成 `features/<domain>/`：`upstream/`、`routing/`、`traffic/`、`runtime/`、`overview/`、`settings/`。现在"pages 里只有 7 个是页面"就是目录失真的直接表现，React 本身不受影响，但改一处就能让人找得到东西。

---

## 5. 统一状态语言（关键一步）

保留 `pool-status.ts` 的三值，把其他两套**降级为原因码**：

| 统一状态 | 含义 | 现在在各页的别名 |
|---|---|---|
| **可用** | 至少一个协议在当前凭据上通过，可参与选路 | 路由页 `ready`；探测页 `ok`/`通过`；观测页 `healthy`/`健康` |
| **未验证** | 没有当前凭据上的有效证据，或证据将失效 | `unverified` / `pending`/`待验证` / `manual`/`人工触发中` / `retry`/`待重试` / `degraded`/`降级` / `unknown`/`未知` |
| **受阻** | 有明确事实阻止参与（冷却、计费、停用、名称冲突） | `blocked`/`受阻` / `failed`/`故障` / `account`/`账号受限` / `model`/`模型不可用` / `transport`/`网络异常` / `paused`/`已暂停` |

规则：

- 状态只有这三个词，颜色只三种（绿 / 灰 / 红）；"待重试""冷却到 14:20""预算已用尽"放进**原因码 + 下一步**，而不是造第四种颜色。
- 每个状态单元格必须带一个"原因码"，复用后端已有的 reason 字符串（`routeState`/`runtimeReason`/`probe next_at`），前端只做中文映射，不再各页自己发明。
- 现有 `pool-status` 测试作为这一层的守门员，先修绿（`protocol_unsupported` 的括号问题），再要求新增状态必须过同一份表。

示例文案：

> **受阻（上游冷却中）** · 到 14:20 自动恢复 · 原因是 429 限流 · [查看证据]

---

## 6. 交互约定（写进组件规范）

1. **每页一个刷新节律**，写在页头：`更新于 14:32:05 · 每 15 秒`。建议：总览 30s、上游 30s、分发 15s、流量列表 10s、流量详情 3s（运行中）/15s（待补账）/停止、运行 15s、设置手动。
2. **一次点击到证据**：任何异常都必须能落到"带筛选的列表"。现有 `probeFlowLink()` 已做了这件事（`web/src/probeFlowText.ts`），把它推广成 `evidenceLink({tokenId, model, reason})`，全站只用它。
3. **抽屉不超过两层**：站点 → Key 是两层，Key 里的"计费"不再弹第二层，直接换 tab。
4. **空状态给下一步**：现在多数 `Empty` 只写"没有数据"，应写明"下一步做什么 + 按钮"（路由页已经做到，推广）。
5. **破坏操作的确认保留**（删除路由/Key），但"放弃未保存"的确认只在真有改动时弹，避免每次切 tab 都打断。
6. **概览的面板同一节拍、错开相位**：概览页所有面板共用同一个节拍（`refreshEvery.overview`，30 秒），各自错开相位发起请求，不让所有请求在同一秒打过来；页头显示的是**最旧**那一份数据的读取时刻（`更新于 14:32:05 · 每 30 秒`），而不是最新的那份——否则某一格读取失败或落后时，页头仍写着"刚刚"，读者会以为整页都是新的。
7. **只读的接入信息放在全局设置**：「系统状态」（版本、存储、业务时区、平台适配）与「接口路径」已从运行概览移到全局设置的「接入与系统」页签（`/settings?tab=about`）。它们回答的是"这个网关是什么、能接什么"，不是"今天有没有事"；首页只保留会变化、需要处理的内容。

---

## 7. 迁移路线（不影响线上行为，可分五次上线）

| 步骤 | 内容 | 影响 | 验收 |
|---|---|---|---|
| 1 | **术语与状态统一**：修 `pool-status` 文案、把 ProbeFlow/Observability 的 tone 映射到 3 值 + 原因码、删 `?mock=1` | 纯前端，无接口变更 | `pool-status` 测试转绿；三页对同一通道显示同一句话 |
| 2 | **矩阵合并**：只保留一个"模型 × Key"组件，另一个入口改为"带筛选复用" | 前端 | 两处单元格数量/颜色一致；分页与搜索行为一致 |
| 3 | **导航重组 + 重定向**：`/sites→/upstream`、`/keys→/routing?tab=keys`、`/probe-flow→/runtime`（保留 `tab` 映射）、`/logs→/requests`、`/consumption→/cost`、`/traffic→/requests`（`tab=cost` 去 `/cost`） | 需要同步文档与 `acceptance/` 脚本里的 URL | 旧链接全部 302；`probeFlowLink()` 生成的深链仍可打开 |
| 4 | **新增运行→任务 与 设置**：依赖后端 `GET /admin/scheduler`、`GET/PUT /admin/settings/gateway` | 后端 + 前端 | 关闭某个 worker 后，任务卡显示"已停用"且不再刷新 |
| 5 | **目录重排**：`pages/` → `features/<domain>/`，只移动不改逻辑 | 纯文件移动 | `tsc --noEmit`、`npm run build` 通过；无 import 循环 |

先做 1、2 的原因：它们不需要动导航，风险最低，而且能立刻消除"同一件事两种说法"的困惑；3 会动书签与文档，放在语义稳定之后；5 只移动文件，单独一次提交，避免和逻辑改动混在一起产生冲突。

---

## 8. 风险与对策

| 风险 | 说明 | 对策 |
|---|---|---|
| 深链失效 | 仓库里已有很多 `?tab=timeline&model=…` 深链（文档、告警、`acceptance/`） | 重定向层同时映射 tab 名；保留半年 |
| 合并矩阵后功能丢失 | 两套矩阵的筛选条件不同（可达性 vs 探测档位） | 合并后保留两个"筛选预设"，而不是两份实现 |
| 状态三值太粗 | 运营需要区分"待重试"和"从未探测" | 用原因码 + 下一步补齐，颜色不变 |
| 设置页需要新接口 | 目前 `gate.policy`/`capability.softTtl` 无管理接口 | 只读优先：先出只读页 + 保存按钮后置 |
| 一次改太多 | 27 个文件的目录重排容易冲突 | 目录调整放到第 5 步，单独一次提交，只移动不改逻辑 |

---

## 9. 一句话版

**把 7 个"按数据表"的入口换成 6 个"按问题"的工作区，把三套状态语言收成一套（可用/未验证/受阻 + 原因码），把重复的模型矩阵和重复的账单入口各合并成一处。** 先做状态与矩阵（无风险），再做导航（有书签成本），最后补"运行→任务"和"设置"两个现在缺失的页面。

---

## 10. 实施进度

### 第一批（2026-12-10，已落地）

| 项 | 内容 | 落点 |
|---|---|---|
| 统一状态层 | 新增 `web/src/status.ts`：`PoolTone`、`poolTones`、`probeCellStatus`、`observabilityStatus`；标签固定「状态（原因）」，原因里禁止嵌套括号 | `web/src/status.ts` |
| 状态复用 | `pool-status.ts` 不再自带配色，改为从统一层导入并再导出，旧调用点零改动 | `web/src/pool-status.ts` |
| 探测页筛选 | 5 档（可用/待验证/待重试/人工触发/受阻）→ **全部 / 可用 / 未验证 / 受阻**；筛选值进 URL（`tone`），旧键 `ok/pending/retry/manual/blocked` 自动映射 | `web/src/pages/ProbeFlow.tsx` |
| 探测页图例 | 两行：第一行三个状态词（带解释），第二行保留 8 个颜色细节，Tooltip 补「统一状态：…」 | 同上 |
| 档位文案 | P0–P4 改成当前调度语义（手动 / 恢复 / 冷启动 / 首次 / 首批），删掉「到期复审」「首屏预热」等与「通过即永久」矛盾的措辞 | 同上 |
| 观测页状态 | 渠道状态标签改走 `observabilityStatus`；`probeFlowText.ts` 不再导出旧的状态文案与配色 | `web/src/pages/Observability.tsx`、`web/src/probeFlowText.ts` |
| 删除离线夹具 | 删 `web/src/observabilityMock.ts`，移除 `api.ts` 的 `?mock=1` 分支与页面横幅 | `web/src/api.ts` |
| 刷新节律 | 新增 `web/src/refresh.ts`（`refreshEvery` + `updatedLabel`），六个页面统一节拍并在页头显示「更新于 HH:mm:ss · 每 N 秒」 | `web/src/refresh.ts` 及 6 个页面 |
| 测试 | 新增 `web/tests/status-vocabulary.test.mjs`（8 例，含"页面不得自建词汇/节拍"的源码守卫）；更新 observability / consumption 两个旧测试 | `web/tests/` |

**验证**：`npx tsc --noEmit` 0 错；`npm test` **161/161**；`npm run build` 通过（仅有既有的 chunk 体积告警）。

### 第二批（2026-12-10，已落地）

| 项 | 内容 | 落点 |
|---|---|---|
| 侧栏分组 | 7 个平级入口 → **6 个分组**（总览 / 上游 / 分发 / 流量 / 运行 / 设置）。**路径全部保持现状**，本轮不动书签与 `acceptance/` 脚本；重定向留到下一步 | `web/src/App.tsx` |
| 全局设置页 | 新页 `/settings`：页签一「准入与熔断」（改 `gate.policy` 与 `capability.softTtl`，保存即生效）、页签二「后台任务」（每个循环的上次/下次/耗时/结果）；页签状态进 `?tab=` | `web/src/pages/Settings.tsx` |
| 后台任务接口 | 新增 `internal/scheduler` 包（`Track`/`Snapshot`，只记录不调度）+ 5 个循环接入 + `GET /api/v1/admin/scheduler` | `internal/scheduler/`、`internal/httpapi/scheduler.go` |
| 全局策略接口 | `GET/PUT /api/v1/admin/settings/gateway`：可写 `gatePolicy`、`capabilitySoftTtl`；保留期与 `workersDisabled` 只读展示 | `internal/httpapi/settings.go` |
| 只读 getter | `Store.ProbeRetentionPolicy()`，让管理端看到的是清理循环真正在用的那份策略 | `internal/persistence/probe_events.go` |
| 测试 | Go：`internal/scheduler` 5 例 + `httpapi` 调度/设置各若干；前端：`web/tests/settings.test.mjs` | 各包 |

**验证**：前端 `npx tsc --noEmit` 0 错、`npm test` **170/170**、`npm run build` 通过。
**Go 侧未在本机编译**：这台机器没有 Go 工具链（`go`、`docker`、WSL 均不可用），改动是按代码审读交付的；合入前请在装有 Go 的环境执行 `go build ./... && go vet ./... && go test ./internal/scheduler/... ./internal/httpapi/...`。

### 第五批（2026-12-12，已落地）

| 项 | 内容 | 落点 |
|---|---|---|
| 菜单改名 | 分组「流量」→「用量与费用」：日志与钱是两种问题，分组名要能同时容纳它们 | `web/src/App.tsx` |
| 页面拆分 | 删除 `Traffic` 汇总页：`/requests` 只放请求日志，`/cost` 只放金额；`/traffic` 只做一次跳转（`tab=cost` → `/cost`，其余 → `/requests`，其它参数原样带走） | `web/src/App.tsx`、`features/traffic/Logs.tsx`、`features/traffic/Consumption.tsx` |
| 日志筛选 | 新增「平台类型」维度（OpenAI / DeepSeek / Kimi / Anthropic / Google / 通义 / 智谱 / xAI / Llama / Mistral / 豆包），与已有的 密钥、站点、账号、状态、模型、协议、方式、账单、原因 叠加；服务端按模型名前缀过滤，列表与概览条共用同一条件 | `web/src/log-view.ts`、`features/traffic/Logs.tsx`、`internal/domain/vendor.go`、`internal/persistence/gateway.go` |

### 第六批（2026-12-12，已落地）

| 项 | 内容 | 落点 |
|---|---|---|
| 缓存页独立成页 | 「用量与费用」下第三页 `/cache`：与请求日志、金额与消费平级。缓存命中率、命中/写入/未命中/输出四方向构成、按本行输入单价折算的净收益，按站点/账号/上游 Key/分发 Key/模型五个维度拆开；与金额页同窗口、同筛选、同账本，只读本地行 | `web/src/features/traffic/CacheAnalytics.tsx`、`web/src/App.tsx`、`web/src/cache.ts` |
| 缓存接口 | `GET /api/v1/admin/cache`：复用金额页的窗口校验与 `consumptionFilter`，返回 `totals` + `days[]` + 五个维度；比例不进后端，命中率由两个整数在页面统一求值 | `internal/domain/cache.go`、`internal/persistence/cache_report.go`、`internal/httpapi/cache.go` |
| 价格核查独立成页 | 与「金额与消费」平级、落在「用量与费用」分组：`/pricing` 从已对账的上游日志还原每个「模型 × 上游」的输入 / 输出 / 缓存单价（与 Sub2API 使用记录页同一算法），标出窗口内被替换的涨价、跨上游价差与本地调度配置价偏差 | `web/src/features/traffic/Pricing.tsx`、`web/src/pricing.ts`、`internal/persistence/pricing.go`、`internal/domain/pricing.go`、`internal/httpapi/pricing.go` |
| 上游日志的计费上下文 | 额外读取图片 Token 份额、长上下文标记、服务档位、计费模式（宽松解析，读不懂留空，不影响金额字段） | `internal/platform/usage.go`、`internal/domain/gateway.go`、`internal/persistence/billing_incremental.go` |
| 菜单守卫 | 侧栏从 8 条入口增加到 10 条（价格核查、缓存与复用各占一条），菜单条数断言同步更新（新增入口必须有名字与路由） | `web/tests/settings.test.mjs`、`web/tests/cache.test.mjs`、`web/tests/pricing.test.mjs` |

**验证**：`go build ./...`、`go vet ./...`、`go test ./...` 全绿；`tsc --noEmit` 0 错、`npm test` 全绿、`npm run build` 通过；`da lint acceptance\cases` 0 错。

口径与接口见 [缓存报表说明](cache-report.md) 与 [价格核查说明](pricing-audit.md)。

### 第四批（2026-12-11，已落地）

| 项 | 内容 | 落点 |
|---|---|---|
| 分发 Key 独立成页 | 与「模型池与路由」平级：`/keys` 是真实页面，侧栏「分发」分组下两条入口；`/routing?tab=keys` 只做一次跳转到 `/keys`，路由页不再嵌 Keys 页签 | `web/src/App.tsx`、`features/routing/Routing.tsx` |
| 探测只留频率 | 探测设置去掉「每日真实探测次数上限」，改为「探测频率（每分钟，站点级）」；保存时写 `probeDailyLimit: 0`（不限），今日探测只报次数不报分母 | `features/upstream/ModelPool.tsx`、`web/src/api.ts` |
| 后端每日额度改为不限 | `ProbeDailyLimit=0` 表示不限（`normalizePoolConfig` 保留旧库 12→48 的抬升）；新 Key 默认 0；旧库里的 48/12 由一次性迁移 `probe_daily_unlimited_v1` 清零（之后操作员的显式数值不再被覆盖）；调度只保留每分钟/每小时与站点 pacing 两道闸；观测预算页对 0 显示「（不限）」 | `internal/persistence/modelpool.go`、`modelpool_limit.go`、`modelpool_first.go`、`features/runtime/Runtime.tsx` |

**验证**：前端 `tsc --noEmit` 0 错、`npm test` 202/202、`npm run build` 通过（新增 `web/tests/probe-frequency.test.mjs` 与导航 7 条断言）；Go 侧本机无工具链，需 CI 复核 `go test ./...`。

### 第三批（2026-12-10，已落地）

| 项 | 内容 | 落点 |
|---|---|---|
| 路由重组 | 一级入口收敛并改名：`/` 运行概览、`/upstream` 站点与账号、`/routing` 模型池与路由、`/keys` 分发 Key、`/traffic` 流量与金额（当时为 `?tab=requests|cost`，第五批拆成 `/requests` 与 `/cost`）、`/runtime` 探测与观测、`/settings` 全局设置 | `web/src/App.tsx` |
| 旧路径重定向 | `/sites`、`/probe-flow`、`/keys`、`/logs`、`/consumption` 全部 `Legacy` 重定向，查询串逐项合并（`?tab=billing` 仍能落到 Logs 的账单页签） | 同上 |
| 矩阵合并 | 删除探测页的第二份「模型 × Key」矩阵（`MatrixTab`/`ModelKeyCards`/`MatrixCellDrawer` 与 `matrixTone` 系列导出），入口改为指向 `/routing`；`?tab=matrix` 旧深链回落到 `overview` | `features/runtime/ProbeFlow.tsx`、`probeFlowText.ts` |
| 页面合并 | 新页 `Traffic`：页签「请求」= 内嵌 `Logs`、「金额」= 内嵌 `Consumption`；`Logs`/`Consumption`/`DownstreamKeys` 增加 `embedded` 开关（只隐藏各自 page-heading，嵌入态的分发 Key 仍保留签发按钮） | `features/traffic/Traffic.tsx` 等 |
| 分发 Key 并入分发页 | `/routing` 顶部两个页签：模型与路由 / 分发 Key；`?tab=keys` 决定，切换写回 URL | `features/routing/Routing.tsx` |
| 目录重排 | `web/src/pages/` → `web/src/features/{overview,upstream,routing,traffic,runtime,settings}/`，共 29 个文件搬迁、51 个文件 import 重写；测试改用 `tests/page-paths.mjs` 按文件名定位 | `web/src/features/` |
| 死样式清理 | 删除矩阵专用 `.probe-matrix*`、`.probe-model-*`、`.probe-key-card*`、`.probe-cell-*`、`.pf-legend` 规则 | `web/src/style.css` |
| 后台任务卡 | 「后台任务」表格每行可展开：做什么、服务于（可点链接）、每次产出、失败后、停掉会怎样；内容与 `docs/scheduled-tasks.md` §10 同一份说明 | `features/settings/task-catalog.ts`、`Settings.tsx` |

**验证**：`npx tsc --noEmit` 0 错；`npm test` **171/171**；`npm run build` 通过。
**Go 侧**仍只能代码审读（本机无 Go 工具链），合入前请执行 §10 第二批列出的构建与测试命令。

### 剩余

§7 的五步已全部落地（1、2 见第一批与第三批，3、4 见第二、三批，5 见第三批）。仍留两项**有意不做**：

1. **嵌入态的下钻层级**：`/traffic` 的「请求」页签里仍嵌着 Logs 自己的页签（请求 / 账单补全），`/routing` 的「分发 Key」也是整页嵌入。把两者彻底拍平成一级页签需要给 `Logs` 增加"只渲染某一段"的开关，收益有限，暂缓。
2. **`?tab=billing` 的语义**：它依赖 `Legacy` 合并查询串后由 Logs 自己的 `tab` 消费；直接访问 `/traffic?tab=billing` 时 Traffic 会回落到「请求」页签，再由 Logs 打开账单页签。行为正确但绕，若后续拍平页签可一并简化。

**Go 侧唯一未验证项**：本机没有 Go 工具链，`internal/scheduler`、`internal/httpapi/settings.go`、5 个循环的接入与 `server.go` 路由都只经过代码审读。合入前请执行：

```
go build ./... && go vet ./... && go test ./internal/scheduler/... ./internal/httpapi/... ./internal/billing/... ./internal/modelpool/... ./internal/managementauth/...
```
