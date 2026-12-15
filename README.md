# ModelHarbor（重写版）

多上游模型网关：把 Sub2API 这类中转站的模型能力聚合起来，用本站签发的 Key 分发给下游，
并对"谁能用、能不能用、花了多少钱"负责。

本仓库是**重写实现**。需求以 [`docs/`](docs/README.md) 为唯一事实源；参考实现只读，
见 [`AGENTS.md`](AGENTS.md)。

---

## 当前进度（M0 主链路 + M1 前端基线 + M2 Wave A 计费对账与报表）

已实现并带测试：

- 启动与安全：配置校验、`master.key`（AES-GCM，与库分离）、管理员令牌、SQLite WAL、JSON 日志；
- 接入：站点 / 账号 / 上游 Key、目录刷新（OpenAI 兼容 `/v1/models`）、凭据加密存储；
- 模型池：目录 → pending 探测 → 主动探测挑战 → 证据（passed/failed/retry、协议支持 30 天）；
- 路由：探测通过后自动生成路由/渠道；人工只调优先级、启停、策略与价格；
- 分发 Key：签发/更新/启停/吊销/轮换/查看；模型范围、来源范围、倍率窗口、限额、预算；
- 转发：`/v1/chat/completions`、`/v1/messages`、`/v1/responses`、`/v1beta/*`（同协议原生），
  非流式与 SSE 流式；规划原因码、预占/结算、故障转移、冷却、全冷却兜底、请求日志；
- 观测：`/healthz`、管理面状态/设置/请求日志；请求候选快照与尝试链可查；探测决策进入时间线；
- 上游账单对账（M2 Wave A）：转发/探测记录 `X-Client-Request-ID`，按 Sub2API `GET /api/v1/usage`
  分页扫描（预算、检查点、退避、暂停/恢复、页大小）并按精确 ID 匹配；金额/价格/缓存三类报表
  （`/consumption`、`/pricing`、`/cache`、`/billing-sync` 等 11 个管理端点）全部只读本地库；
  未知保持 `null`、金额十进制精确求和；
- 管理台：内嵌 React 19 + TypeScript + Vite；登录/应用壳/业务时区、10 个功能页
  （概览、上游、路由、Key、请求、探测、设置，以及 `/cost` `/pricing` `/cache` 三页）、
  8 套主题、zh-CN/en-US/pseudo、URL 筛选、全局搜索与旧地址跳转；`web/embed.go` 单二进制内嵌。

M2 Wave A 的范围、接口契约、实现与简化项、差距登记见
[`docs/plan-m2.md`](docs/plan-m2.md) 与 [`docs/11`](docs/11-验收准则与追踪矩阵.md) §3.15、GAP-32~38。

尚未实现（见 [`docs/plan-mainline.md`](docs/plan-mainline.md) §7、[`docs/11`](docs/11-验收准则与追踪矩阵.md) GAP-21~38）：
跨协议字段转换（M2 Wave B）、管理快照/会话续期/写回、调度策略补齐、Responses 续接、
前端视觉回归基线与 ICU 复数等。

> **数据访问层现状**：M0 持久层是 SQLite + `schema_migrations` + 手写 SQL，暂时偏离
> [DEC-002](docs/decisions/DEC-002-数据访问层选型.md) 的 ent + 迁移工具方案；
> 理由与范围见 [DEC-006](docs/decisions/DEC-006-M0数据访问层-手写SQL暂代ent.md)，
> 差距登记见 GAP-28。ent 迁移是 M1 目标。

## 规格在哪

**唯一事实源是 [`docs/`](docs/README.md)**，17 份编号分册（01–17）+ 索引 + 提案 + 决策记录：

| 想知道 | 先读 |
|---|---|
| 产品定位、角色、六条要点 | [docs/01](docs/01-需求规格说明书-总体.md) |
| 上游接入与同步 | [docs/02](docs/02-功能需求-上游接入与同步.md) |
| 分发 Key 与准入规则 | [docs/03](docs/03-功能需求-分发Key与准入规则.md) |
| 探测与模型池 | [docs/04](docs/04-功能需求-模型池与主动探测.md) |
| 调度与转发 | [docs/05](docs/05-功能需求-路由调度与请求转发.md) |
| 协议兼容 | [docs/06](docs/06-功能需求-协议兼容与转换.md) |
| 计费与报表 | [docs/07](docs/07-功能需求-计费对账与报表.md) |
| 控制台 | [docs/08](docs/08-功能需求-管理台与可观测.md) |
| 非功能（安全/性能/部署） | [docs/09](docs/09-非功能需求.md) |
| 表结构与 API | [docs/10](docs/10-数据与接口规格.md) |
| 验收与追踪 | [docs/11](docs/11-验收准则与追踪矩阵.md) |
| 术语 | [docs/12](docs/12-术语表.md) |
| 前端组件库与 i18n | [docs/13](docs/13-前端规范-组件库与国际化.md) |
| 主题与配色 | [docs/14](docs/14-主题与配色方案.md) |
| 界面与交互（单用户） | [docs/15](docs/15-商业化界面与交互规范.md) |
| 选型与数据访问 | [docs/16](docs/16-技术选型与依赖规范.md) |
| 提交信息与工程规范 | [docs/17](docs/17-工程规范-版本控制与提交信息.md) |

开工前请先读 [`AGENTS.md`](AGENTS.md)（给人和 AI 的强制约定）。

## 快速开始

要求：Go 1.24+（本机可放在 `%LOCALAPPDATA%\ModelHarbor\toolchains\go`，`scripts/go.ps1`
会自动回退）；Node.js 24+ 用于规格守卫与前端构建（前端脚本通过 Node 类型剥离直接运行
TypeScript，CI 使用 Node 24；`scripts/build.ps1` 会先构建 `web/`）。

```powershell
.\scripts\build.ps1
.\bin\harbormaster.exe
# 数据目录默认 ./data；管理员令牌见 data/admin.token 或 MODELHARBOR_ADMIN_TOKEN
```

默认监听 `http://127.0.0.1:18080`：

| 面 | 路径 | 鉴权 |
|---|---|---|
| 健康 | `/healthz` | 无 |
| 管理 API | `/api/v1/admin/*` | `Authorization: Bearer <admin token>` |
| 调用 API | `/v1/*`、`/v1beta/*` | 本站签发的 `sk-…` |

手工演示可以先启动 mock 上游：

```powershell
.\scripts\go.ps1 run ./cmd/mockupstream -addr 127.0.0.1:19090 -models deepseek-v4-pro,qwen-max
# 然后在管理 API 里创建站点（baseUrl=http://127.0.0.1:19090）、账号（credential=sk-upstream）、
# 上游 Key、配置 billingMode=balance、刷新目录、probe-reset，再签发分发 Key。
```

## 校验

```powershell
.\scripts\verify.ps1   # web check/build + go build + vet + test + check-spec --code internal/web/src
.\scripts\e2e.ps1      # in-process 真实装配 + mock 上游（快）
.\scripts\smoke.ps1    # 进程级：mockupstream.exe + harbormaster.exe 走真实 HTTP
.\scripts\web-smoke.ps1 # 内嵌管理台浏览器走查（真实登录、页面、搜索、暗色）

cd web
npm run check          # typecheck + i18n/ui/theme/lint:web + 35 项单测
npm run build          # typecheck + Vite build（含 antd/HeroUI chunk 边界检查）
cd ..

node scripts/check-spec.mjs --code web/src
node scripts/check-spec.mjs --strict          # 规格与编号一致性
node scripts/check-commit-msg.mjs --range HEAD # 校验提交信息
node scripts/setup-git-hooks.mjs              # 启用中文 Conventional Commits 门禁
```

> `go build` / `go test` 通过 `web/embed.go` 内嵌 `web/dist`；从干净检出直接运行 Go 命令前，
> 先执行 `.\scripts\build.ps1`（或 `cd web; npm run build`）。`verify.ps1`、`e2e.ps1`、`smoke.ps1`
> 会在缺少 `web/dist` 时自动触发构建。
>
> 浏览器 smoke 的页面走查报告与截图保存在 `.tmp/web-smoke`（M2 Wave A 后 26 张截图，含
> `/cost`、`/pricing`、`/cache` 的 zh/en 与抽屉/页签状态）；详情见
> [`docs/plan-frontend.md`](docs/plan-frontend.md) §5 与 [`docs/plan-m2.md`](docs/plan-m2.md) §9。

> `scripts/check-no-raw-sql.mjs` 对 M0 的手写 SQL 持久层会失败，这是 GAP-28 的已知差异，
> 不纳入 CI；M1 迁移 ent 后恢复通过。

## 目录结构

```
cmd/harbormaster/       进程入口（配置/装配/优雅退出）
cmd/mockupstream/       本地上游替身（手工演示）
internal/app/           唯一装配路径（进程与 e2e 共用）
internal/config/        环境变量与校验
internal/secure/        主密钥、AES-GCM、令牌/哈希
internal/bizclock/      业务时区切日（唯一出口）
internal/domain/        共享类型与准入规则（模型/来源/KeyPolicy）
internal/persistence/   SQLite schema/迁移/CRUD（M0 手写 SQL，见 DEC-006）
internal/catalog/       目录快照（版本 + 30s TTL）
internal/upstreamsync/  目录刷新与自动排探
internal/platform/      上游适配器（Sub2API/OpenAI 兼容）
internal/modelpool/     探测 worker、证据、路由自动维护
internal/routing/       候选规划、原因码、策略
internal/gateway/       转发主链路、SSE、故障转移、冷却、请求落库
internal/protocol/      四协议解析/校验/错误信封/模型名回写
internal/billing/       本地额度预占/结算 + 上游账单对账 worker（M2）
internal/httpapi/       管理 API（core/upstreamapi/keyapi/routeapi/requestapi/billingapi）
internal/mockupstream/  上游测试替身（四协议 + usage 端点 + X-Client-Request-ID）
internal/e2e/           主链路端到端测试
web/                    React 管理台（M1 基线 + M2 三页；Vite 构建产物由 Go embed 提供）
docs/                   规格、计划、决策记录
scripts/                go/build/e2e/smoke/verify、web-smoke 与规格守卫
```

## 决策记录

见 [`docs/decisions/`](docs/decisions/README.md)：

- DEC-001 协议内核：原生直通 + 成对桥接
- DEC-002 数据访问层选型（ent，M0 暂缓，见 DEC-006）
- DEC-003 多前端组件库（antd + HeroUI 页面级二选一）
- DEC-004 技术栈与部署形态（Go 单二进制 + SQLite）
- DEC-005 M0 主链路范围
- DEC-006 M0 数据访问层手写 SQL（临时偏离 DEC-002）
- DEC-007 M2 Wave A 范围：先交付本地账单闭环与三页基线，转换/代次/完整度延后

## 约定（摘要，完整见 AGENTS.md §3）

- 规格在 `docs/`；行为变更先改需求编号，再改代码，并让 `node scripts/check-spec.mjs --code internal` 通过。
- 未知不等于 0：金额/单价/倍率取不到 → `null`，展示 `—`。
- 两套账：本地整数微单位与上游美元账单互不换算。
- 金额不走浮点；证据制；路由只由探测生成；不可知结果不重放；日志脱敏。

## 部署边界

当前仅适合受控本机/内网试用：没有 TLS、登录限速与公开部署加固；同一数据目录只允许单进程。
