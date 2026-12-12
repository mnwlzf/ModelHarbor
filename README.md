# ModelHarbor

基于 Go + React + Ant Design 的跨站点模型网关重写项目，当前交付首阶段开发预览。

当前开发与交付仅针对Sub2API余额消耗型上游，多站点/多账号/多Key；New API、One API及订阅执行只预留，不计当前开发、排期和验收。已有New API类型/标准兼容代码保留，不代表完整适配。

## 已实现

- Go HTTP 服务、健康检查、管理员令牌鉴权、优雅退出。
- Chat / Messages / Responses / Gemini 同协议及可显式开启的文本/函数工具跨协议转发；请求按模型和来源/倍率限制动态筛选上游 Key，分发 Key 支持模型级授权（`models` 为空表示不限），RPM/并发可设 0 表示无限制，并提供价格预占和故障尝试日志。
- 协议自动发现：每个模型首次接触时按 chat / messages / responses 各探测一次；通过的协议永久有效、不再周期复审，端点不存在（404/405）记为“上游未提供”并在 30 天后重试。真实请求命中不存在的协议时自动换协议继续，不冷却渠道。
- SQLite 初始化迁移、WAL、事务持久化；独立主密钥与 AES-GCM 上游凭证加密，错误密钥/丢失密钥拒绝启动。
- 当前交付Sub2API站点下的多账号/多Key管理和按Key模型目录；既有New API类型与标准入口保留兼容，不纳入当前完整适配或验收，One API仅预留。
- 对外模型路由仅根据各 Key 的逐模型有效探测结果自动生成；可调整已有渠道的顺位/停用、调度策略和价格，查看/解除渠道冷却，启停或删除路由，不提供人工创建路由或添加渠道。
- 独立分页采集内核：明确终止条件、循环游标防护、页数保护、事务检查点、跨任务幂等去重、失败续采与完整性状态。
- React 管理台（侧栏六个工作区）：总览、上游（站点/账号/多 Key）、分发（模型池与路由、分发 Key）、流量（调用日志与金额）、运行（探测与观测）、全局设置（准入策略、能力熔断、后台任务）。
- 独立 QQ/NapCat 发信渠道：默认关闭，支持账号/好友/群发现与可复用的群聊、私聊纯文本发送接口，不绑定业务通知。见 [NapCat 接入说明](docs/qqbot-napcat.md)。
- 金额视图（「流量 → 金额」）：按模型/站点/账号/上游 Key/分发 Key 汇总上游日志级实际消费与标准费用，展示对账覆盖度、补账新鲜度与逐条账单明细；只读本地账目、不估算、不补 0、不冲抵本地额度。见 [金额数据说明](docs/consumption-report.md)。
- 价格核查（「用量与费用 → 价格核查」）：从已对账的上游日志还原每个「模型 × 上游」的输入 / 输出 / 缓存单价（算法与 Sub2API 使用记录页一致），标出窗口内被替换的涨价、跨上游价差、与本地调度配置价的偏差，并给出每日走势与逐条明细；只读本地账目、不估算、不补 0。见 [价格核查说明](docs/pricing-audit.md)。
- 缓存视图（「用量与费用 → 缓存与复用」）：同一份上游账本的缓存口径——命中率（缓存读 ÷ 提示侧三段 token）、命中/写入/未命中/输出四方向构成与混合单价、按每条账单自身输入单价折算的净收益，按站点/账号/上游 Key/分发 Key/模型拆开；与金额页同窗口同筛选，只读本地账目、不补 0、TTL 档位未导入时明确写出边界。见 [缓存报表说明](docs/cache-report.md)。

## 接口路径与接入方式

网关只注册带 `/v1` 的路径，默认地址 `http://127.0.0.1:18080`。

| 方法 | 路径 | 用途 |
|---|---|---|
| POST | `/v1/chat/completions` | OpenAI Chat Completions |
| POST | `/v1/messages` | Anthropic Messages（Claude Code / Anthropic SDK） |
| POST | `/v1/responses` | OpenAI Responses（默认 `store=false`；会话续接需在路由显式开启） |
| POST | `/v1beta/models/{model}:generateContent` | Gemini；流式用 `:streamGenerateContent?alt=sse` |
| GET | `/v1/models`、`/v1beta/models` | 当前下游 Key 可见的模型 |

鉴权用 `Authorization: Bearer sk-…`；`/v1/messages` 同时接受 `x-api-key` + `anthropic-version`，Gemini 接受 `x-goog-api-key`。只有协议协商头（`anthropic-version`、`anthropic-beta`、`openai-beta`）会转发，调用方的其它凭证与 Cookie 不会转发。

**base URL 要和客户端自己拼的后半段对齐**：

| 客户端 | base URL | 它实际请求的路径 |
|---|---|---|
| OpenAI SDK / OpenAI 兼容客户端 | `http://host:18080/v1` | `/v1/chat/completions` |
| Anthropic SDK / Claude Code | `http://host:18080` | `/v1/messages` |
| Gemini SDK | `http://host:18080` | `/v1beta/models/...` |
| 自行请求 Responses 的客户端（如 sub2api 的 DeepSeek adaptive 档案） | `http://host:18080/v1` | `/v1/responses` |

不带 `/v1` 的路径（`/responses`、`/messages`）没有注册，会得到 Go 的纯文本 `404 page not found`——这不是模型或 Key 的问题，把客户端的 Responses 地址补成 `/v1` 即可。

`/v1/messages/count_tokens` 暂未实现（返回 404 `unsupported_endpoint`）：Anthropic 客户端会退回本地估算，不影响对话，但 `/context` 与自动压缩阈值可能不准。

## 运行（Windows）

需要 Node.js 22.12+、Go 1.24+。项目专用 Go 工具链也可放在 `%LOCALAPPDATA%\ModelHarbor\toolchains\go`，无需修改 PATH。

```powershell
.\scripts\build.ps1
.\bin\modelharbor.exe
```

打开 <http://127.0.0.1:18080>，从 `data/admin.token` 读取管理员令牌。应用日志不打印令牌原文。后台默认仅监听本机。

前后端开发：一个终端运行 `.\scripts\go.ps1 run ./cmd/modelharbor`，另一个终端在 `web` 下运行 `npm ci`、`npm run dev`，访问 <http://127.0.0.1:15173>。前端开发服务代理管理接口到 Go 服务。

## Docker

```sh
# 本机开发时可从源码构建
docker compose up -d --build
# 服务器部署已发布镜像时
docker compose pull
docker compose up -d
docker compose exec modelharbor cat /data/admin.token
```

Compose 默认使用 `ghcr.io/mnwlzf/modelharbor:latest`，只开放本机端口，运行镜像的用户为非 root，数据保存在命名卷。ARM64 部署自动拉取与 Ubuntu 24.04 主机匹配的镜像架构。首次运行如出现卷权限错误，请核对卷挂载归属 UID 10001，勿以扩大目录权限代替修复。

### GitHub Actions 部署到 Ubuntu 24.04 ARM64

`.github/workflows/docker-arm64.yml` 在 PR 上运行 Go 测试、vet 和前端构建，并通过 QEMU 启动 ARM64 容器验证首页、健康接口、非 root 用户及重启后凭证保留；向 `main` 推送时构建并发布 `linux/amd64` 与 `linux/arm64` 镜像到 GHCR。只有显式启用仓库变量 `DEPLOY_ENABLED=true` 后，`main` 推送才通过 SSH 部署到目标主机，并验证其系统版本、ARM64 架构和容器健康状态。版本标签只发布镜像，不自动部署。

配置 GitHub 仓库：

- 仓库 Secrets：`DEPLOY_HOST`（主机名/IP）、`DEPLOY_USER`（SSH 部署用户）、`DEPLOY_SSH_KEY`（私钥 PEM）、`DEPLOY_KNOWN_HOSTS`（预先核验的 SSH host-key 行）。不要在 Action 中使用未经核验的 `ssh-keyscan` 建立信任。
- 仓库 Variables：`DEPLOY_ENABLED=true`、`DEPLOY_DIR=/opt/modelharbor`。可选 `MODELHARBOR_BIND_ADDRESS` 和 `MODELHARBOR_HOST_PORT` 在服务器 Compose `.env` 中设置；默认仅 `127.0.0.1:18080`。
- Ubuntu 主机安装并启用 Docker Engine 与 Compose v2；部署用户可运行 Docker，且能写入 `DEPLOY_DIR`（例如由管理员预先创建 `/opt/modelharbor` 并授予部署用户）。GHCR 包若为私有，先在服务器以只读 `read:packages` 凭证执行一次 `docker login ghcr.io`；公开包不需要服务器登录。
- 在 GitHub Actions 的 `production-arm64` Environment 配置所需审批规则后，部署作业会受该 Environment 保护。Action 先拉取并验证镜像，再停止旧容器并备份完整数据目录、旧 Compose 和镜像信息到 `DEPLOY_DIR/backups/`，随后重建容器并检查健康状态。备份失败会重新启动原容器；启动失败输出日志并标记工作流失败。

`DEPLOY_KNOWN_HOSTS` 应由管理员在可信网络中核验主机指纹后保存。当前工作流使用 SSH 默认端口 22；服务器若使用其他 SSH 端口，需要相应修改工作流中的 SSH 连接参数和 known_hosts 主机格式（`[主机名]:端口`）。

在服务器的 `DEPLOY_DIR/.env` 中设置 `MODELHARBOR_BIND_ADDRESS=0.0.0.0` 可开放服务器网络访问，设置 `MODELHARBOR_HOST_PORT=18080` 可指定宿主端口；保持默认 `127.0.0.1` 时可通过现有反向代理或 SSH 隧道访问。工作流只更新 `.env` 中的 `MODELHARBOR_IMAGE`，保留这些本机配置。

部署完成后，在服务器执行 `cd /opt/modelharbor && docker compose ps` 查看健康状态；应用数据库、`master.key` 和管理员令牌均留在 Compose 的 `modelharbor-data` 命名卷中，不进入镜像。部署按 SHA 标签固定版本并写入服务器 `.env`，旧镜像和备份不会自动删除。若需回退，先停止服务，结合备份恢复旧配置与整个数据卷，再启动备份 `image.txt` 对应版本；数据库升级后不能只切回旧镜像。`DEPLOY_DIR` 和 Compose 项目名应保持固定，否则会选择不同命名卷。

## 配置与数据

| 环境变量 | 默认值 | 用途 |
|---|---|---|
| `MODELHARBOR_ADDRESS` | `127.0.0.1:18080` | 监听地址 |
| `MODELHARBOR_DATA_DIR` | `./data` | 独立数据目录 |
| `MODELHARBOR_ADMIN_TOKEN` | 首次随机生成并写入 `admin.token` | 管理员令牌，显式设置至少 24 字符 |
| `MODELHARBOR_NAPCAT_URL` | 空（关闭） | NapCat OneBot v11 正向 HTTP 地址 |
| `MODELHARBOR_NAPCAT_TOKEN` | 空 | NapCat HTTP 访问令牌，与管理员令牌独立 |
| `MODELHARBOR_BUSINESS_ZONE` | `Asia/Shanghai` | 业务时区（IANA 名）：日账切日、预算重置、页面渲染与时间输入都按它算；时刻仍存 UTC。填 `UTC` 可复现旧行为，非法值启动即失败（[docs/business-timezone.md](docs/business-timezone.md)） |

必须同时保留数据库与 `master.key`，丢失主密钥无法恢复上游凭证。当前预览版请停止服务后备份整个数据目录，不能仅在运行时复制主数据库文件而遗漏 WAL。使用独立临时目录进行测试，不连接旧 Metapi 的数据库。

站点地址由管理员明确配置；当前模型读取允许局域网/本机 HTTP(S) 上游，禁止 URL 内凭证、查询参数、片段和自动重定向。尚未完成公开部署的网络访问策略与管理员防暴力认证，因此此版本仅供受控本机开发试用。

核心网关配置与日志说明见 [使用说明](docs/gateway-usage.md)，最新能力见 [账单补全、协议转换与 Gemini 接入](docs/billing-protocol-update.md)。所有会向上游发请求的逻辑与后台定时任务（含触发方式、端点、超时、预算、失败处理与风险）见 [上游请求与定时任务总账](docs/upstream-request-inventory.md)。

## 当前限制

- 当前支持无状态同协议及有限跨协议文本/函数工具转发；不支持 Responses 跨账号续接/后台任务、文件媒体、图像/音频及付费内建工具；无可靠模型 Tokenizer 时用有上限的请求尺寸估计预占。上游价格需人工配置为统一记账单位的最终单价，不能替代账单。代理日志已有尝试明细；Sub2API 已接入低频分页按 ID 补账（需账号管理凭证），新游标长期实测和固定客户端验收仍待完成；New API补账移出当前计划，全量历史归档为后续扩展。

### 站点、账号与上游 Key

先添加站点（名称、平台、根地址），从站点列表进入详情后按“账号管理 / 调用 Key 管理”分类操作。Key 的管理弹窗提供“模型目录”和“计费与并发”标签页。账号“同步与设置”支持 Sub2API 用户信息、消费汇总、分组及 Key 参数同步，也可保存管理凭证与定时同步设置。详细边界见 [上游管理同步](docs/management-sync.md)。不同 Key 可有不同模型权限；管理凭证不能作为调用 Key 混用。

停用站点会屏蔽其所有账号的路由候选；停用账号只屏蔽该账号下的 Key；单独停用 Key 不影响兄弟 Key。上级启停不改写下级开关。

添加/编辑站点使用参照 Metapi 的大弹窗：API 地址池、自定义请求头、浏览器 UA、参数覆盖、代理和全局权重，详见 [站点编辑说明](docs/site-editor.md)。

Sub2API 添加账号使用参照 Metapi 的 Session 窗口，先验证管理 Access Token，可选加密托管 Refresh Token 和毫秒到期时间，随后同步初始化；说明见 [Sub2API 账号接入](docs/sub2api-account-connection.md)。

数据库迁移经 v1–v10 逐步增加 Key 模型策略、网关账单、管理快照、站点高级配置、Session 续期及账单核对表。升级前请停机备份整个数据目录；较新 schema 不兼容旧二进制，回退需使用备份。

### Key 模型目录与提前禁用

从站点详情的“调用 Key 管理”打开“模型管理”中的“模型目录”。打开时只读取本地目录，不会立即访问上游。可先填写已下架模型的完整 ID 保存为禁用名单，再点击“刷新上游目录”。目录读取按凭证类型依次尝试 OpenAI 兼容 `/v1/models`、Anthropic 原生 `/v1/models` 和 Gemini `/v1beta/models`，不是逐模型调用探测。

- 每个 Key 独立保存模型开关，支持搜索、状态筛选、单项和批量启停。
- 新发现模型默认全部启用；停用的 `enableNew` 开关已移除，不再有“新模型待启用”状态。启用只表示允许探测，并不代表可参与实际请求。
- 手动禁用状态不会被刷新覆盖：上游仍列出、移除后又恢复，都不会自动重新启用。上游不再列出的模型保留历史策略，但不进入探测候选。
- `GET /tokens/{id}/models` 查询本地目录；`POST` 同路径刷新；`PATCH` 同路径通过 `{ "models": ["old-model"], "enabled": false }` 批量维护策略。手动禁用不会被刷新覆盖；历史非手动禁用模型会在刷新后恢复默认启用。
- `GET /tokens/{id}/probe-targets` 只提供已启用且仍被上游列出的探测目标。自动路由的运行时准入必须有对应 Key、模型、协议的有效成功探测证据；发现模型或配置候选不能替代探测，单模型失败不会停用整个 Key。
- 路由和渠道只能由自动维护生成，目录启用不等于已验证可用。已有渠道模型被手动禁用、下架或探测资格失效后，不再参与请求。
- 仅可调整自动生成渠道的优先级、顺序、开关及调度设置，不能改模型名、增加或替换渠道；路由删除后保留历史与归档记录，不被后续维护自动复活。
- 基础路由预演解释目录与启停资格；“调度、协议与价格”抽屉提供按下游 Key 的运行时资格/价格预演，和真实请求共用算法。
- Sub2API已有有限真实费用对账，通用采集模拟测试不能替代最新游标的持续实测；New API不在当前适配验收任务中。
- Windows 当前产物为 Go 可执行服务与浏览器后台，桌面 WebView 壳/安装包尚未交付。Docker 模板需在有 Docker 环境验证后才能声称部署验收完成。

## 验证

```powershell
.\scripts\go.ps1 test ./...
.\scripts\go.ps1 vet ./...
cd web
npm run build
```

开发进度请查看并持续维护 [开发任务清单](docs/development-checklist.md)（含可勾选完成状态、下一步优先级与验收条件）。详细范围见 [开发计划书](docs/metapi-go-react-rewrite-plan.md)，当前阶段记录见 [实施记录](docs/implementation-progress.md)。执行层验收以 [do-anything](https://github.com/LnYo-Cly/do-anything) 为准，判定、证据与用例规则见 [验收规范](docs/acceptance.md)。
