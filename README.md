# ModelHarbor（重写）

把多家 AI 厂商（经 Sub2API 等中转站）的模型能力聚合成一个入口，用本站签发的 Key 分发给
下游，并对"谁能用、能不能用、花了多少钱"负责。

本仓库是**重写实现**。需求以 [`docs/`](docs/README.md) 为唯一事实源；参考实现只读，
见 [`AGENTS.md`](AGENTS.md)。

---

## 当前进度（M0：主链路已打通）

已实现并带测试：

- 启动与安全：配置校验、`master.key`（AES-GCM，与库分离）、管理员令牌、SQLite WAL、JSON 日志；
- 接入：站点 / 账号 / 上游 Key、目录刷新（OpenAI 兼容 `/v1/models`）、凭据加密存储；
- 模型池：目录 → pending 探测 → 主动探测挑战 → 证据（passed/failed/retry、协议支持 30 天）；
- 路由：探测通过后自动生成路由/渠道；人工只调优先级、启停、策略与价格；
- 分发 Key：签发/更新/启停/吊销/轮换/查看；模型范围、来源范围、倍率窗口、限额、预算；
- 转发：`/v1/chat/completions`、`/v1/messages`、`/v1/responses`、`/v1beta/*`（同协议原生），
  非流式与 SSE 流式；规划原因码、预占/结算、故障转移、冷却、全冷却兜底、请求日志；
- 观测：`/healthz`、管理面状态/设置/请求日志；请求候选快照与尝试链可查。

尚未实现（见 [`docs/plan-mainline.md`](docs/plan-mainline.md) §7、[`docs/11`](docs/11-验收准则与追踪矩阵.md) GAP-21~26）：
跨协议字段转换、上游账单对账、管理快照/会话续期、React 管理台、Responses 续接。

---

## 快速开始

要求：Go 1.24+（本机可放在 `%LOCALAPPDATA%\ModelHarbor\toolchains\go`，`scripts/go.ps1`
会自动回退）；Node.js 仅后续前端构建需要。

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

端到端验收（真实装配 + mock 上游 + 真实 SQLite/主密钥）：

```powershell
.\scripts\e2e.ps1       # in-process 真实装配 + mock 上游（快）
.\scripts\smoke.ps1     # 进程级：mockupstream.exe + harbormaster.exe 走真实 HTTP
.\scripts\verify.ps1    # build + vet + test + 规格守卫
```

---

## 目录结构

```
cmd/harbormaster/       进程入口（配置/装配/优雅退出）
cmd/mockupstream/       本地上游替身（手工演示）
internal/app/           唯一装配路径（进程与 e2e 共用）
internal/config/        环境变量与校验
internal/secure/        主密钥、AES-GCM、令牌/哈希
internal/domain/        共享类型与准入规则（模型/来源/KeyPolicy）
internal/persistence/   SQLite schema/迁移/CRUD
internal/catalog/       目录快照（版本 + 30s TTL）
internal/upstreamsync/  目录刷新与自动排探
internal/platform/      上游适配器（Sub2API/OpenAI 兼容）
internal/modelpool/     探测 worker、证据、路由自动维护
internal/routing/       候选规划、原因码、策略
internal/gateway/       转发主链路、SSE、故障转移、冷却、请求落库
internal/protocol/      四协议解析/校验/错误信封/模型名回写
internal/billing/       整数微单位预占/结算
internal/httpapi/       管理 API（core/upstreamapi/keyapi/routeapi/requestapi）
internal/mockupstream/  上游测试替身
internal/e2e/           主链路端到端测试
docs/                   规格、计划、决策记录
scripts/                go/build/e2e/verify
```

---

## 约定（摘要）

- 规格在 `docs/`；行为变更先改需求编号，再改代码，并让 `node scripts/check-spec.mjs --code internal` 通过。
- 未知不等于 0：金额/单价/倍率取不到 → `null`，展示 `—`。
- 两套账：本地整数微单位与上游美元账单互不换算。
- 金额不走浮点；证据制（没有探测/真实流量证据不能承载请求）；路由只由探测生成；
  不可知结果不重放；日志脱敏。
- 偏离参考实现的取舍写在 [`docs/decisions/`](docs/decisions/README.md)。

## 部署边界

当前仅适合受控本机/内网试用：没有 TLS、登录限速与公开部署加固；同一数据目录只允许单进程。
