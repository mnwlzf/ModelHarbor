# ModelHarbor（重写版）

多上游模型网关：把 Sub2API 这类中转站的模型能力聚合起来，用本站签发的 Key 分发给下游，
并对"谁能用、能不能用、花了多少钱"负责。

本仓库是**重写实现**。需求以 [`docs/`](docs/README.md) 为唯一事实源；参考实现只读，
见 [`AGENTS.md`](AGENTS.md)。

---

## 当前进度（M0 主链路 + M1 前端基线 + M2 Wave A 计费对账与报表 + M3 Wave B 跨协议转换与六策略 + M4 Wave C 管理面闭环）

已实现并带测试：

- 启动与安全：配置校验、`master.key`（AES-GCM，与库分离）、管理员令牌、SQLite WAL、JSON 日志；
- 接入：站点 / 账号 / 上游 Key、目录刷新（OpenAI 兼容 `/v1/models`）、凭据加密存储；
- 模型池：目录 → pending 探测 → 主动探测挑战 → 证据（passed/failed/retry、协议支持 30 天）；
- 探测调度（DEC-014）：**首探独立队列**（独立表/循环/预算/租约/参数，首探给出结论后证据行交回主动探测）
  与**按 (Key, 模型) 粒度的流量延迟**；参数在「全局设置 → 探测策略」页签（`/settings?tab=probe`）可调，
  保存后下一轮读取即生效；
- 路由：探测通过后自动生成路由/渠道；人工只调优先级、启停、策略与价格；
- 分发 Key：签发/更新/启停/吊销/轮换/查看；模型范围、来源范围、倍率窗口、限额、预算；
- 转发：`/v1/chat/completions`、`/v1/messages`、`/v1/responses`、`/v1beta/*`（同协议原生 + 跨协议转换），
  非流式与 SSE 流式；规划原因码、预占/结算、故障转移、冷却、全冷却兜底、请求日志；
- 跨协议转换（M3 Wave B，DEC-008）：chat/messages/responses/gemini 之间 12 个方向的成对桥（请求、
  非流式响应、SSE 流式）；白名单解码、不可表达即拒绝、原生路径字节不变；转换准入 =
  `allowConversion` + 上游协议原生证据 + 转换链证据 + 请求体可转换，原生候选永远优先；
  转换链证据来自**按需定向探测**（仅当路由开启 `allowConversion` 且上游原生已证、客户端协议无原生支持）
  与真实成功流量；转换失败不重放；请求详情记录 `clientProtocol → upstreamProtocol / converted / diagnosticCode`；
- 调度策略（M3 Wave B）：六种策略完整实现（`priority`/`round_robin`/`fair_share`/`cost_first`/
  `stable_first`/`balanced`）；成功率取 `proxy_attempts` 最近 50 条平滑值（冷启动 19/20），
  `cost_first` 缺价/低成功率以 `cost_requires_known_price`/`cost_reliability_below_floor` 排除；
  预演与真实请求同算法且**不占轮询位置**；
- 观测：`/healthz`、管理面状态/设置/请求日志；请求候选快照与尝试链可查；探测决策进入时间线；
- 上游账单对账（M2 Wave A）：转发/探测记录 `X-Client-Request-ID`，按 Sub2API `GET /api/v1/usage`
  分页扫描（预算、检查点、退避、暂停/恢复、页大小）并按精确 ID 匹配；金额/价格/缓存三类报表
  （`/consumption`、`/pricing`、`/cache`、`/billing-sync` 等 11 个管理端点）全部只读本地库；
  未知保持 `null`、金额十进制精确求和；
- 管理台：内嵌 React 19 + TypeScript + Vite；登录/应用壳/业务时区、10 个功能页
  （概览、上游、路由、Key、请求、探测、设置，以及 `/cost` `/pricing` `/cache` 三页）、
  8 套主题、zh-CN/en-US/pseudo、URL 筛选、全局搜索与旧地址跳转；`web/embed.go` 单二进制内嵌；
- 管理面闭环（M4 Wave C，DEC-009）：
  - **管理快照同步**：Sub2API 5 类 GET + 完整分页 + 原子提交（失败保留旧快照）；间隔 5–1440 分钟、
    0–299 秒确定性抖动、60 秒扫描、同账号串行；快照有效期 = 2×间隔 clamp [15m,24h]，过期/上游 Key 停用/
    到期/配额/余额/分组不可用按 `upstream_status_*` 原因码退出选路；
  - **Key 导入与计费**：按完整密钥匹配本地 Key，新 Key 加密导入、默认启用；人工配置不覆盖；
    快照倍率/分组倍率/计费窗口写入；同步后自动核验（`billingConfirmed/billingFailed`）；
    `inspect-billing` 现场核验；倍率窗口按 `24h 日志 → 人工 → 快照 → 实际` 取值；
  - **会话托管与续期**：`verify`/`connect`/`session`/`credential` 端点；Refresh Token 加密托管、
    到期前 120 秒续期、401 重试一次、CAS、失败退避（5 分钟起、上限 6 小时）、未知结果要求重新认证；
  - **上游 Key 写回**：按分组批量创建、改名/配额/到期/启停/删除（写前校验完整调用密钥身份）；
    改分组/IP/滚动窗口仍不支持；
  - **管理代次**：换绑（无法验证的凭证替换）清空快照/上游编号/Refresh/计费确认并 `management_epoch+1`，
    旧代次未匹配账目 `detached`、已匹配保留；尝试记录 `managementEpoch`；
  - **管理台**：账号"同步与设置"（会话接入/验证、凭证整套更新、同步间隔/备注、快照摘要、会话状态与续期）、
    Key 计费抽屉（上游状态/配额/倍率/现场核验）、按分组创建、同步任务与请求代次展示。

M2 Wave A 的范围、接口契约、实现与简化项、差距登记见
[`docs/plan-m2.md`](docs/plan-m2.md) 与 [`docs/11`](docs/11-验收准则与追踪矩阵.md) §3.15、GAP-32~38。
M3 Wave B 的范围、转换/规划/网关契约、实现与偏差见
[`docs/plan-m3.md`](docs/plan-m3.md) 与 [`docs/11`](docs/11-验收准则与追踪矩阵.md) §3.16、GAP-39~45。
M4 Wave C 的范围、契约、实现与偏差见
[`docs/plan-m4.md`](docs/plan-m4.md) 与 [`docs/11`](docs/11-验收准则与追踪矩阵.md) §3.17、GAP-46~55。

尚未实现（见 [`docs/plan-mainline.md`](docs/plan-mainline.md) §7、[`docs/11`](docs/11-验收准则与追踪矩阵.md) GAP-46~55）：
ent 迁移（GAP-28）、11 维能力矩阵（GAP-04）、账号级并发/RPM 限流（GAP-48）、
倍率漂移门（GAP-35）、人工释放预留（GAP-13）、Responses 续接（FR-RT-041~046）、
真实上游/固定客户端验收（GAP-18/55）、前端视觉回归基线与 ICU 复数等。
跨协议转换不承载服务端工具/结构化输出、转换链证据仅 `basic` 等边界见 GAP-39~45；
管理面剩余边界（Key 改分组/IP/滚动窗口、New API 管理同步、自动核验成本、快照 usage 不并入本地账等）见 GAP-46~55。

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

要求：Go 1.25+（本机可放在 `%LOCALAPPDATA%\ModelHarbor\toolchains\go`，`scripts/go.ps1`
会自动回退）；Node.js 24+ 用于规格守卫与前端构建（前端脚本通过 Node 类型剥离直接运行
TypeScript，CI 使用 Node 24；`scripts/build.ps1` 会先构建 `web/`）。

使用「盈亏分析」时，可在「设置 → 盈亏分析」填写下游 Sub2API PostgreSQL 只读连接，并录入归属分组、整组排除和组内用户排除。下游账号只需读取 `usage_logs`、`groups`。连接未设置时仍可查看可用的本地成本；连接串只保存在服务端，默认验证 PostgreSQL TLS 证书与主机名。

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
# 手工接入（两种）：
#  A) 手工贴密钥：创建站点（baseUrl=http://127.0.0.1:19090）→ 账号（credential=sk-upstream）→
#     上游 Key → 配置 billingMode=balance → 刷新目录 → probe-reset → 签发分发 Key；
#  B) 管理面闭环：启动 mock 时加 `-mgmt-token mgmt-access -mgmt-refresh mgmt-refresh` 启用管理端点；
#     POST /sites/{id}/accounts/connect（accessToken=mgmt-access, refreshToken=mgmt-refresh）
#     → 自动快照导入 Key 与计费核验 → 探测/路由 → 转发；
#     随后可 inspect-billing、写回 Key、按分组创建、会话续期。
```

## 校验

```powershell
.\scripts\verify.ps1   # web check/build + go build + vet + test + check-spec --code internal/web/src
.\scripts\e2e.ps1      # in-process 真实装配 + mock 上游（快）
.\scripts\smoke.ps1    # 进程级：mockupstream.exe + harbormaster.exe 走真实 HTTP
.\scripts\web-smoke.ps1 # 内嵌管理台浏览器走查（真实登录、页面、搜索、暗色）

cd web
npm run check          # typecheck + i18n/ui/theme/lint:web + 69 项单测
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
> `/cost`、`/pricing`、`/cache` 的 zh/en 与抽屉/页签状态；M3 增加 `/runtime` 的转换探测断言）；
> M4 新增管理面板未加入浏览器逐项走查（由 `web/tests/management.test.ts`、构建门禁与 API e2e 覆盖，见 GAP-56）；
> 详情见 [`docs/plan-frontend.md`](docs/plan-frontend.md) §5、[`docs/plan-m2.md`](docs/plan-m2.md) §9、
> [`docs/plan-m3.md`](docs/plan-m3.md) §11 与 [`docs/plan-m4.md`](docs/plan-m4.md) §13。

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
internal/upstreamsync/  目录刷新与自动排探 + 管理快照同步/计费核验（M4）
internal/managementauth/ 管理会话托管与续期（M4）
internal/platform/      上游适配器（Sub2API/OpenAI 兼容）+ 管理面适配（M4）
internal/modelpool/     探测 worker、证据、转换链探测排期、路由自动维护
internal/routing/       候选规划（原生优先/转换准入）、原因码、六策略、统计
internal/gateway/       转发主链路、SSE、跨协议转换中继、故障转移、冷却、请求落库
internal/protocol/      四协议解析/校验/错误信封/模型名回写 + 成对协议桥（请求/响应/SSE）
internal/billing/       本地额度预占/结算 + 上游账单对账 worker（M2）
internal/httpapi/       管理 API（core/upstreamapi/keyapi/routeapi/requestapi/billingapi）
internal/mockupstream/  上游测试替身（四协议 + usage 端点 + 管理面端点 + X-Client-Request-ID）
internal/e2e/           主链路端到端测试（含账单对账、跨协议转换与管理面闭环）
web/                    React 管理台（M1 基线 + M2 三页 + M3 转换/探测展示 + M4 管理面交互；Vite 构建产物由 Go embed 提供）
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
- DEC-008 M3 Wave B 范围：开启成对协议桥与六策略补齐，管理快照/ent/能力矩阵延后
- DEC-009 M4 Wave C 范围：管理快照/会话续期/Key 写回/计费核验/代次隔离落地，字段对齐与安全边界说明

## 约定（摘要，完整见 AGENTS.md §3）

- 规格在 `docs/`；行为变更先改需求编号，再改代码，并让 `node scripts/check-spec.mjs --code internal` 通过。
- 未知不等于 0：金额/单价/倍率取不到 → `null`，展示 `—`。
- 两套账：本地整数微单位与上游美元账单互不换算。
- 金额不走浮点；证据制；路由只由探测生成；不可知结果不重放；日志脱敏。

## 部署边界

当前仅适合受控本机/内网试用：没有 TLS、登录限速与公开部署加固；同一数据目录只允许单进程。

## 镜像（ARM 服务器）

仓库内置多架构镜像构建：`Dockerfile`（前端 Node 构建 → Go 交叉编译 → Alpine 运行时，纯 Go
无需 QEMU 编译）与 `.github/workflows/docker.yml`（**推 `main` 自动构建并推送**，`v*` 标签同样触发，
另有 `workflow_dispatch` 手动触发；默认 `linux/arm64,linux/amd64`，推送到 GHCR）。

推 `main` 后约 3–5 分钟可在 Actions 看到「构建镜像」运行；产出的标签为 `latest`、分支名与
`sha-<短SHA>`，部署端直接 `docker pull ghcr.io/mnwlzf/modelharbor:latest` 即可看效果。

触发构建（需要 `actions:write` 的令牌，或已登录的 `gh`）：

```powershell
$env:GITHUB_TOKEN = '<token>'
.\scripts\trigger-image-build.ps1                      # main 分支，arm64 + amd64，推送
.\scripts\trigger-image-build.ps1 -Tag v0.1.0          # 指定镜像标签
.\scripts\trigger-image-build.ps1 -Platforms linux/arm64 -NoPush   # 只构建验证
```

在 ARM 服务器上运行：

```bash
docker run -d --name modelharbor \
  -p 18080:18080 \
  -e MODELHARBOR_ADMIN_TOKEN='<至少 24 位>' \
  -e MODELHARBOR_BUSINESS_ZONE='Asia/Shanghai' \
  -v modelharbor-data:/data \
  ghcr.io/<owner>/modelharbor:<tag>
```

镜像内已默认 `MODELHARBOR_ADDRESS=0.0.0.0:18080`、`MODELHARBOR_DATA_DIR=/data`（数据卷），
健康检查走 `/healthz`；管理员令牌必须在运行时提供。
