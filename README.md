# ModelHarbor

基于 Go + React + Ant Design 的跨站点模型网关重写项目，当前交付首阶段开发预览。

## 已实现

- Go HTTP 服务、健康检查、管理员令牌鉴权、优雅退出。
- SQLite 初始化迁移、WAL、事务持久化；独立主密钥与 AES-GCM 上游凭证加密，错误密钥/丢失密钥拒绝启动。
- Sub2API / New API 站点下可管理多个账号，每个账号支持多个上游 Key；按具体 Key 读取标准 `/v1/models` 模型目录。One API 仅预留能力描述。
- 对外模型路由明确绑定具体账号 Key，支持多候选配置、顺位与轮询策略保存、逐层启停解释和配置预演。
- 独立分页采集内核：明确终止条件、循环游标防护、页数保护、事务检查点、跨任务幂等去重、失败续采与完整性状态。
- React 管理台：登录、总览、站点、路由工作台、日志采集任务列表。
- 独立 QQ/NapCat 发信渠道：默认关闭，支持账号/好友/群发现与可复用的群聊、私聊纯文本发送接口，不绑定业务通知。见 [NapCat 接入说明](docs/qqbot-napcat.md)。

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
docker compose up -d --build
docker compose exec modelharbor cat /data/admin.token
```

Compose 默认只开放本机端口。运行镜像的用户为非 root；数据保存在命名卷。首次运行如出现卷权限错误，请核对卷挂载归属 UID 10001，勿以扩大目录权限代替修复。

## 配置与数据

| 环境变量 | 默认值 | 用途 |
|---|---|---|
| `MODELHARBOR_ADDRESS` | `127.0.0.1:18080` | 监听地址 |
| `MODELHARBOR_DATA_DIR` | `./data` | 独立数据目录 |
| `MODELHARBOR_ADMIN_TOKEN` | 首次随机生成并写入 `admin.token` | 管理员令牌，显式设置至少 24 字符 |
| `MODELHARBOR_NAPCAT_URL` | 空（关闭） | NapCat OneBot v11 正向 HTTP 地址 |
| `MODELHARBOR_NAPCAT_TOKEN` | 空 | NapCat HTTP 访问令牌，与管理员令牌独立 |

必须同时保留数据库与 `master.key`，丢失主密钥无法恢复上游凭证。当前预览版请停止服务后备份整个数据目录，不能仅在运行时复制主数据库文件而遗漏 WAL。使用独立临时目录进行测试，不连接旧 Metapi 的数据库。

站点地址由管理员明确配置；当前模型读取允许局域网/本机 HTTP(S) 上游，禁止 URL 内凭证、查询参数、片段和自动重定向。尚未完成公开部署的网络访问策略与管理员防暴力认证，因此此版本仅供受控本机开发试用。

## 当前限制

- 尚未实现下游 Key 签发、三协议代理、实时健康与重试、模型持久化目录、管理会话刷新、真实上游调用日志适配器或历史回填入口。账号管理凭证当前仅加密保存，不会自动登录或同步 Key。

### 站点、账号与上游 Key

先添加站点（名称、平台、根地址），点击“管理账号与 Key”添加该站点下的账号，再进入账号的“管理 Key”保存多个调用密钥。不同 Key 可有不同模型权限；路由通道必须选择完整的“站点 / 账号 / Key”。管理凭证归账号所有，不能作为调用 Key 混用。

停用站点会屏蔽其所有账号的路由候选；停用账号只屏蔽该账号下的 Key；单独停用 Key 不影响兄弟 Key。上级启停不改写下级开关。

旧预览数据库会升级到 schema v2：每个旧站点生成“默认账号 / 默认 Key”，原站点凭证重新加密到 Key，原路由保留。升级前请停机备份整个数据目录；升级后旧二进制不能读取 v2 数据，需用原备份回退。
- 路由预演只解释配置资格，不能表示上游当前真实健康。轮询仅已保存配置，运行时轮转将在代理阶段实现。
- 日志采集内核的模拟来源测试不代表已验证 Sub2API/New API 的实际日志 API；真实适配前必须核实分页排序、时间窗口与日志管理权限。
- Windows 当前产物为 Go 可执行服务与浏览器后台，桌面 WebView 壳/安装包尚未交付。Docker 模板需在有 Docker 环境验证后才能声称部署验收完成。

## 验证

```powershell
.\scripts\go.ps1 test ./...
.\scripts\go.ps1 vet ./...
cd web
npm run build
```

开发进度请查看并持续维护 [开发任务清单](docs/development-checklist.md)（含可勾选完成状态、下一步优先级与验收条件）。详细范围见 [开发计划书](docs/metapi-go-react-rewrite-plan.md)，当前阶段记录见 [实施记录](docs/implementation-progress.md)。
