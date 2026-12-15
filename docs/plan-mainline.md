# 主链路实施计划（M0 · 垂直切片）

| 项 | 内容 |
|---|---|
| 目标 | 先把"接入 → 目录 → 探测 → 路由 → 分发 Key → 转发 → 证据/请求日志"一条链路打通 |
| 上位文档 | `docs/README.md`、MH-SPEC-01 §3.3、MH-SPEC-02~06、MH-SPEC-09、MH-SPEC-10 |
| 决策记录 | [DEC-004 技术栈与部署形态](decisions/DEC-004-技术栈与部署形态.md) |
| 状态 | M0 完成；M1 前端基线已交付（T7，证据见 [plan-frontend.md](plan-frontend.md)）；M2 Wave A 计费对账与报表已交付（T9，证据见 [plan-m2.md](plan-m2.md)）；M3 Wave B 跨协议转换与六策略已交付（T10，证据见 [plan-m3.md](plan-m3.md)） |

> 本文是**实施计划与进度**，不是需求。需求以 `docs/01~12` 为准；两者冲突时以分册为准，
> 并按 `AGENTS.md` §9 登记差异。

---

## 1. M0 范围（必须闭环）

一次真实（本地 mock 上游）的端到端调用必须能跑通：

```
创建站点/账号/上游 Key → 刷新目录（GET /v1/models）→ 自动排入探测
  → 探测通过（挑战请求）→ 自动生成路由/渠道/证据
  → 签发分发 Key（模型/来源/限额）
  → POST /v1/chat/completions（非流式 + 流式）
  → 候选规划（原因码）→ 预算预占 → 上游转发 → SSE 中继
  → 结算/请求日志/尝试记录 → /v1/models 可见性
```

同时提供管理 API：站点、账号、上游 Key、目录、分发 Key、路由设置、请求日志、状态/健康。

### 1.1 明确不在 M0（后续里程碑）

| 项 | 原因 | 去向 |
|---|---|---|
| React 管理台十页面 | 不阻塞链路验证；先以管理 API 验收 | M1（已交付基线，见 [plan-frontend.md](plan-frontend.md)） |
| Sub2API 管理快照（余额/分组/倍率/Key 列表） | 需要真实控制面契约；先走调用面目录 | M1（GAP-M0-01；未开始，见 GAP-22） |
| 上游账单对账 + 三类报表 | 独立账单域，不影响转发 | M2 Wave A **已交付**，见 [plan-m2.md](plan-m2.md)（GAP-M0-02 关闭；剩余差异 GAP-32~38） |
| 跨协议字段转换（chat↔messages↔responses↔gemini） | 先只做同协议原生转发；转换按证据与许可后续加 | M2 Wave B **已交付**（M3，[plan-m3.md](plan-m3.md)、DEC-008；GAP-23 关闭，剩余边界 GAP-39~45） |
| 能力矩阵 11 维 / coding 档 / 续接 | 先保证基础对话证据 | M2（GAP-M0-04；未开始） |
| 首探队列 / 多模态 / 多实例 / 桌面壳 | 规格已标 ◐/✗ | 后续 |
| `token_log_rates` 与真实倍率证据 | M0 用人工锁定倍率 `manualRate`；无证据时按"未知"排除 | M2 Wave A 已写实测倍率；漂移门未实现（GAP-M0-05 → GAP-35） |

> 不在 M0 的能力必须在页面上/接口上**明确拒绝或标未验证**，不能静默当成可用。

---

## 2. 代码结构（按功能域）

```
cmd/harbormaster/            启动、优雅退出（A）
internal/config/             环境变量与校验（A）
internal/secure/             AES-GCM、随机令牌、哈希（A）
internal/bizclock/           业务时区切日（A）
internal/observability/      JSON 日志与脱敏（A）
internal/domain/             共享类型、模型/来源规则、KeyPolicy、错误码（Lead）
internal/persistence/        SQLite schema/迁移/CRUD（Lead）
internal/catalog/            内存目录快照 + Bump/TTL（C）
internal/requestauth/        分发 Key 鉴权、准入、可见模型（C）
internal/platform/           上游适配（sub2api/OpenAI 兼容）+ mock（B）
internal/upstreamsync/       目录刷新与自动排探（B）
internal/modelpool/          探测 worker、证据、路由自动维护（D）
internal/routing/            候选规划、过滤、原因码、策略排序（D）
internal/protocol/           请求校验、错误信封、SSE 渲染、模型名回写（E）
internal/billing/            预占/结算/整数价格算术（E）
internal/gateway/            转发主链路、故障转移、冷却、请求落库（E）
internal/httpapi/            管理面 + 网关面路由与处理器（A/B/C/D/E 分文件）
web/                         React 管理台（M1）
```

**文件所有权**：每个子智能体只改自己名下的文件；跨包契约由 Lead 在 `internal/domain` 与
`internal/persistence` 中先落定。集成、`go build`、`go test`、e2e 由 Lead 负责。

---

## 3. 包间契约（冻结）

### 3.1 时间 / 金额 / 空值

- 时间：`time.Time`，存库统一 UTC RFC3339Nano；API 输出 RFC3339（带偏移）；业务日按
  `bizclock`。
- 金额：本地额度 `int64` 微单位（`*Micro`）；可为未知 → 指针 `nil`；**禁止 float 承载金额**。
- 倍率：`float64`（不是金额），可为未知 → `*float64`。
- JSON 中未知值输出 `null`，展示层显示 `—`；真实 0 才输出 0。

### 3.2 持久层稳定接口（`internal/persistence`）

按实体分组，方法命名固定（详见源码）。关键不变量：

- 写操作后调用 `Store.BumpCatalog(ctx)`；`catalog` 快照以此为主失效，30s TTL 兜底。
- 分发 Key 只存 `key_hash`（SHA-256 十六进制）；密文副本单独列，`/secret` 才解密。
- 预算口径：`settled_micro` 非空按结算值累计；`settled_micro IS NULL` 的预留全部计入。
- 探测状态：`pending/passed/failed/retry`；协议证据：`supported/unsupported`。
- 删除路由写 `route_tombstones`，维护任务不得重建（FR-POOL-004）。

### 3.3 网关规划契约（`internal/routing`）

```go
type PlanInput struct {
    Key domain.KeyPolicy
    Model, ClientProtocol string
    InputTokens, OutputTokens int64
    KeyID int64
}
type Plan struct {
    Route domain.Route
    Candidates []domain.Candidate // 全部带 Reason，eligible 者可执行
    Degraded bool
    RouteVersion int
}
func (p *Planner) Plan(ctx context.Context, in PlanInput) (Plan, error)
```

- 第一个 `Reason == "eligible"` 的候选即首选；同一次请求内已尝试的链路不重复（`already_attempted`）。
- 硬过滤顺序与原因码沿用 MH-SPEC-05 §4.3；M0 实现其中可判定的子集，未实现的能力
  **不得**伪造为 eligible。
- 原生优先：M0 只考虑 `clientProtocol == upstreamProtocol` 的候选；需要转换时返回
  `protocol_conversion_unsupported`，不静默改协议。

### 3.4 协议契约（`internal/protocol`）

- 入口：`chat`、`messages`、`responses`、`gemini`。
- M0：同协议原生转发（请求体透传，仅回写公开模型名）；跨协议明确拒绝。
- 错误信封：每个协议一种（MH-SPEC-06 FR-PROTO-025）；流内错误事件同样只有一种。
- 上游错误原文不返回给客户端、不写日志；只保留 `errorCode` 与分类。

---

## 4. 任务拆分、依赖与验收

| 任务 | 负责人 | 依赖 | 交付 | 验收 |
|---|---|---|---|---|
| T0 规格/决策/骨架/domain/persistence | Lead | — | `go.mod`、`domain`、`persistence`、`scripts/go.ps1` | `go build ./internal/domain ./internal/persistence` |
| T1 启动与基础设施 | A | T0 | config/secure/bizclock/observability/main/httpapi 核心/管理鉴权/status/health | `go test ./internal/config ./internal/secure`；进程启动 + `/healthz` 200 |
| T2 上游接入与目录 | B | T0 | platform 适配、mock 上游、站点/账号/Key 管理 API、`/v1/models` 目录刷新 | 管理 API 建站/建号/建 Key → 目录入库；mock 上游契约测试 |
| T3 目录快照、分发 Key、准入 | C | T0,T1(helpers) | catalog、requestauth、Key 生命周期/预览、`/v1/models` 可见性 | 签发只返回一次 secret；scope/source 规则测试；可见性不含冷却 |
| T4 探测与自动路由 | D | T0,T2(adapter 接口) | 探测 worker、证据、路由/渠道自动维护、模型池/路由 API | 目录 → 探测 → 路由；404 协议记 unsupported；单模型失败不摘整 Key |
| T5 规划、转发、计费闭环 | E | T0,T3,T4,T6 | routing 规划器、gateway 处理器、budget、请求/尝试落库、冷却/故障转移 | 非流式/流式 mock 调用成功；401/403/429 换候选；5xx 不重放；金额整数 |
| T6 协议入口与错误形状 | E | T0 | 四入口同协议转发、校验、错误信封、SSE 限制、模型名回写 | 四协议入口 2xx/4xx 形状；count_tokens 404；SSE 事件形状 |
| T7 控制台（React） | F（M1） | T1~T5 | 登录 + 7 个 M0 API 页面 + 3 个 M2 显式占位页；细则见 [plan-frontend.md](plan-frontend.md) | `cd web && npm run check`、`cd web && npm run build`、`.\scripts\web-smoke.ps1` |
| T8 e2e 与文档回写 | Lead | T1~T6 | mock 上游 e2e 脚本、`check-spec --code`、11 追踪矩阵/差距 | e2e 全绿；`node scripts/check-spec.mjs --code internal` 通过 |

### 4.1 M0 验收命令

```powershell
.\scripts\go.ps1 build ./...
.\scripts\go.ps1 test ./...
.\scripts\go.ps1 vet ./...
node scripts/check-spec.mjs --code internal
.\scripts\e2e.ps1          # 启动 mock 上游 + 隔离实例，跑完整链路
```

---

## 5. M0 完成定义（DoD）

- [ ] 上述 e2e 命令可复现，输出包含：目录数量、探测通过数、路由数、签发、非流式/流式响应、
      请求详情（候选原因码、usage、费用）、`/v1/models` 可见列表。
- [ ] 不变量抽查：未知金额为 `null`；金额无浮点；5xx 不重放；可见性不含冷却；
      分发 Key 明文只出现一次；日志不含凭证/正文。
- [ ] `docs/11` 增加"重写实现进度"表，M0 已实现/未实现可对照；新增差异写 DEC。
- [ ] `check-spec.mjs --code internal` 不新增错误；新增需求编号若产生，先登记分册。

---

## 6. 进度看板

| 任务 | 状态 | 证据 |
|---|---|---|
| T0 | ✅ 完成 | `docs/decisions/DEC-004`、`internal/domain`、`internal/persistence`（schema + 迁移 + CRUD） |
| T1 | ✅ 完成 | `internal/config`、`internal/secure`、`internal/observability`、`internal/httpapi/core.go`、`cmd/harbormaster`、`scripts/build.ps1` |
| T2 | ✅ 完成 | `internal/platform`（Sub2API/OpenAI 兼容）、`internal/upstreamsync`、`internal/httpapi/upstreamapi`、`internal/mockupstream` |
| T3 | ✅ 完成 | `internal/catalog`、`internal/requestauth`、`internal/httpapi/keyapi` |
| T4 | ✅ 完成 | `internal/modelpool`（worker/探针/维护）、`internal/routing`（规划器）、`internal/httpapi/routeapi` |
| T5 | ✅ 完成 | `internal/gateway`（鉴权/预占/故障转移/SSE/落库）、`internal/e2e` |
| T6 | ✅ 完成 | `internal/protocol`、`internal/billing`、`internal/httpapi/requestapi` |
| T7 | ✅ 完成（M1 前端基线） | `web/` 管理台（React 19 + TS + Vite；7 个 M0 API 页面 + 3 个 M2 显式占位页）；证据见 [plan-frontend.md](plan-frontend.md) |
| T8 | ✅ 完成 | `scripts/e2e.ps1`、`scripts/verify.ps1`、`docs/11` 重写进度表 |
| T9 | ✅ 完成（M2 Wave A） | 账单对账采集、金额/价格/缓存三类报表与 11 个管理端点、管理台三页、探测决策读取；证据见 [plan-m2.md](plan-m2.md) §6、`internal/e2e/billing_test.go`、`docs/11` §3.15 |
| T10 | ✅ 完成（M3 Wave B） | 12 方向成对协议桥（请求/非流式/SSE 流式）、转换链按需探测与证据、规划器转换准入与六策略补齐、网关转换执行与诊断码、管理台展示；证据见 [plan-m3.md](plan-m3.md) §11、`internal/e2e/conversion_test.go`、`docs/11` §3.16 |

### 6.1 M0 验收证据（可复现）

```powershell
.\scripts\verify.ps1
# go build ./... / go vet ./... / go test ./... 全绿；
# check-spec --code internal：305 条需求、源码引用 154+ 条、0 错误

.\scripts\e2e.ps1
# ok modelharbor/internal/e2e：站点→账号→上游 Key→目录→探测→自动路由→签发→
# 非流式 chat / 流式 chat / messages / count_tokens 404→请求日志→预算口径→流量证据

.\scripts\smoke.ps1
# 进程级：启动 bin\mockupstream.exe 与 bin\harbormaster.exe，经真实 HTTP 走同一链路；
# 输出 catalog / routes / models / chatModel / requests / settled，末尾 smoke: OK
```

覆盖到的主链路事实：

- 目录刷新后自动排 pending 探测；探测通过才生成路由与渠道（L3 证据制）。
- 分发 Key 只在签发/轮换响应出现明文；库中只有哈希 + AES-GCM 密文。
- 转发只在 `401/403/429` 且未提交响应时换候选；5xx/超时/断流不重放（单测覆盖）。
- 金额全程 `int64` 微单位；未知费用保留预留，不写 0。
- 请求日志含候选原因码、尝试链、usage、settled；`/v1/models` 只返回静态资格。

### 6.2 M1 前端基线验收证据

```powershell
cd web
npm run check
# typecheck；i18n:check / ui:check / theme:check / lint:web / npm test 全部通过

cd web
npm run build
# typecheck + Vite build 通过；chunk 边界插件通过

.\scripts\web-smoke.ps1
# 内嵌管理台浏览器走查：真实登录、种子站点/Key/模型/请求、zh + en 页面、
# 全局搜索、暗色；17 个页面状态走查，15 张截图保存于 .tmp\web-smoke

node scripts/check-spec.mjs --code web/src
# 413 条需求全部覆盖；web 源码引用 56 条
```

完整结果、页面→API 映射与已知缺口见 [plan-frontend.md](plan-frontend.md) §2–§6。

## 7. M0 计划内差异登记

| 编号 | 差异 | 影响需求 | 处置 |
|---|---|---|---|
| GAP-M0-01 | 管理快照（余额/分组/倍率）未接入，目录只来自调用面 `/v1/models` | FR-UP-013~020 | M1 补；M0 计费准入需显式配置 `billingMode=balance` + 有效期 |
| GAP-M0-02 | 上游账单对账与金额/价格/缓存报表未实现 | FR-BILL-001~034 | **已关闭**（M2 Wave A，见 [plan-m2.md](plan-m2.md)）；剩余差异见 GAP-32~38 |
| GAP-M0-03 | 跨协议转换未实现（仅同协议原生） | FR-PROTO-013~020 | **已关闭**（M3 Wave B，[plan-m3.md](plan-m3.md)）：12 方向成对桥 + 转换链证据 + 规划/网关准入；剩余边界 GAP-39~45 |
| GAP-M0-04 | 能力矩阵只验基础对话；coding/thinking/continuation 未验 | FR-POOL-009/023~028 | 未开始（GAP-04）；M3 只补转换链 `basic` 探测 |
| GAP-M0-05 | 倍率只有人工锁定值 `manualRate`，无日志/快照倍率 | FR-DK-023 | M2 Wave A 匹配成功已写 `token_log_rates` 实测倍率；漂移门未实现（GAP-35） |
| GAP-M0-06 | 首探队列（24h 过期、每对一次）未单独建表；用 `discovery` 档替代 | FR-POOL-020 | M1 |
| GAP-M0-07 | Responses 续接未实现 | FR-RT-041~046 | M2 |
| GAP-M0-08 | M0 仅管理 API；M1 已交付 React 管理台基线（7 个 M0 API 页面 + 3 个 M2 显式占位页） | FR-UI-001~025 | 已关闭 M1 前端基线，证据见 [plan-frontend.md](plan-frontend.md)；M2 报表占位见 GAP-M0-02 |
| GAP-M0-09 | 策略只完整实现 priority/round_robin；fair_share 等同轮询，cost_first 未知价不剔除，stable_first/balanced 退化为稳定顺序 | FR-RT-011/014 | **已关闭**（M3 Wave B，GAP-21）：六策略完整实现见 [plan-m3.md](plan-m3.md) §4.3；`fair_share` 仍不按 Token/消费均摊（规格如此） |
| GAP-M0-10 | 探测决策已落库但无读取接口，`/probe-flow/timeline` 的 decisions 为空数组 | FR-POOL-022/034 | **已关闭**（M2 Wave A：`ListProbeDecisions` + `routeapi.Deps.Decisions`，见 GAP-26） |
| GAP-M0-11 | 首探队列已有 1 秒节拍与 bootstrap 免发现额度；仍未建独立队列表、24h 过期与"每对只尝试一次" | FR-POOL-020 | M1 |
| GAP-M0-12 | 上游会话校验 `POST /sites/{id}/accounts/verify` 返回 501 `not_implemented`；`/connect`、`/session*`、`/credential` 未挂载 | FR-UP-009/021~025 | M1 |
| GAP-M0-13 | 目录刷新不自动触发（建 Key 后需显式 `POST /tokens/{id}/models` 或 sync），避免创建请求被上游阻塞 | FR-UP-019 | M1 |
| GAP-M0-14 | 请求列表的 model/switched 过滤在内存完成（M0 数据量小）；`/requests/summary` 无 timeline | FR-RT-032 / MH-SPEC-10 §3.4 | M1 |
| GAP-M0-15 | 新增错误码 `invalid_request`、`upstream_request_rejected`、`request_too_large`、`not_implemented`、`key_expired` 已补登记到 MH-SPEC-10 §5；`unsupported_endpoint` 原表已有 | FR-PROTO-006/025 | 已登记 |
| GAP-M0-16 | 多协议渠道的 `protocol` 单字段只在一个协议时填写，`protocols[]` 才是可承载集合；规划器以 `protocols[]` 为准 | FR-PROTO-033 / FR-POOL-024 | 已实现 |
