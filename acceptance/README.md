# 验收用例

执行器与判定规则见[验收规范](../docs/acceptance.md)：用例是 YAML，`da` 给退出码和失败 bundle，**只有退出码 0 算通过**。

```
acceptance/
  cases/api/   管理 API 与网关转发（只读，可打 18080）
  cases/db/    只读复核落库结果（sqlite:data/modelharbor.db）
  cases/web/   浏览器关键路径（打 18082 数据副本）
  vars/        变量模板，不放真实密钥
  evidence/    运行证据，已 git-ignore，不入库
```

现有 13 个用例、66 步：

| 用例 | 层 | 断言要点 |
| --- | --- | --- |
| `api/health` | api | `/healthz` 200 |
| `api/status` | api | `name=ModelHarbor`、`database=ready`、`capabilities` 存在 |
| `api/admin-auth` | api | 无令牌 401；有效令牌 200 且分页默认值正确 |
| `api/gateway-auth` | api | 三个网关入口无 Key / 假 Key 都是 401，不触上游 |
| `api/model-pools` | api | 分页上限、非法分页、`readySources ≤ holderSources` |
| `api/consumption` | api | 金额页接口形状；结束日早于开始日 → `invalid_range` |
| `api/cache` | api | 缓存页接口形状；结束日早于开始日 → `invalid_range` |
| `api/routes-keys` | api | `/routes`、`/downstream-keys` 返回数组 |
| `db/schema` | db | 四张表齐全；托管路由必有通道行 |
| `web/login` | web | 登录 → 运行概览 → 退出回登录页 |
| `web/model-pool-cards` | web | 可达 / 不可达页签、可用 Key 口径、详情“含/不含”分组、不可达原因 |
| `web/empty-state` | web | 搜索无结果 → “没有匹配的模型” |
| `web/narrow` | web | 390px 下侧栏折叠、模型池仍可读 |

## 准备

```powershell
# 安装固定版本的 da（bin/ 已忽略，不入库）
.\scripts\acceptance\install-da.ps1            # 受限网络加 -Proxy http://127.0.0.1:10809

# 浏览器用例需要 Chrome/Chromium/Edge；本机没有 Chrome 时 da 会自动用 Edge，
# 也可用 DA_CHROME 指向任意 Chromium 内核浏览器的绝对路径。
```

## 运行

一条命令跑完整轮（lint → 起 18082 副本 → 用例 → 报告 → 停实例，退出码即判定）：

```powershell
.\scripts\acceptance\run.ps1                  # 全部 13 个用例
.\scripts\acceptance\run.ps1 -Layer api,db    # 只跑只读接口/数据库用例（可加 -SkipIsolated）
```

`da` 本身不启停被测服务：需要手工拆步时先确保实例在跑，再把地址和令牌作为变量传入。令牌一律走 `${env:MODELHARBOR_ADMIN_TOKEN}`，不进命令行（`da` 会在输出与 bundle 里脱敏）。

```powershell
# 1) 用例必须合法（令牌只由 --var 注入，门槛用占位值）
.\bin\da.exe lint acceptance\cases --var adminToken=unused

# 2) api / db：只读，可对正在使用的 18080 执行，令牌来自线上数据目录
$env:MODELHARBOR_ADMIN_TOKEN = (Get-Content .\data\admin.token -Raw).Trim()
.\bin\da.exe run acceptance\cases --layer api --layer db `
  --var adminToken=${env:MODELHARBOR_ADMIN_TOKEN} `
  --record acceptance\evidence\$(Get-Date -Format yyyyMMdd-HHmmss)

# 3) web：先起 18082 数据副本（复用真实模型池数据，不碰 18080）
#    副本的令牌是每次启动新生成的一次性随机值，只写在 .tmp\acceptance-data\admin.token；
#    这里读 data\admin.token 会全部 401。start-isolated.ps1 返回时会把
#    MODELHARBOR_ADMIN_TOKEN 还原成调用方原来的值，不会替你把副本令牌留在环境里。
.\scripts\acceptance\start-isolated.ps1
$env:MODELHARBOR_ADMIN_TOKEN = (Get-Content .\.tmp\acceptance-data\admin.token -Raw).Trim()
.\bin\da.exe run acceptance\cases --layer web `
  --var adminToken=${env:MODELHARBOR_ADMIN_TOKEN}
.\scripts\acceptance\start-isolated.ps1 -Stop

# 4) 全部三层一起跑：用 run.ps1，令牌由它按模式选文件
.\scripts\acceptance\run.ps1
```

想先看脚本会做什么而不动任何东西（不建目录、不删数据、不起进程、不下载 `da`）：

```powershell
.\scripts\acceptance\run.ps1 -DryRun
.\scripts\acceptance\start-isolated.ps1 -DryRun
```

`web` 层每个用例都会新起一个浏览器并自己登录，`localStorage` 不跨用例复用；`live`/`destructive`/`restart` 标签只允许在隔离实例上运行。隔离实例用的是 `data/` 的副本（`modelharbor.db` 快照 + `master.key`，缺了它凭证无法解密、实例起不来）；`admin.token` 不在副本清单里——每次启动重新生成，随 `.tmp\acceptance-data` 一起删除。

重建 `bin\modelharbor.exe` 前先 `-Stop`：隔离实例就是从这个路径启动的，Windows 会锁住文件导致 `go build` 报 “being used by another process”。改了前端还要先 `npm run build`，二进制通过 `go:embed` 内嵌 `web/dist`，不重建就会继续发旧包。
