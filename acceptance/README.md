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

现有 6 个用例：`api/health`、`api/admin-auth`、`api/model-pools`、`db/schema`、`web/login`、`web/model-pool-cards`。

## 准备

```powershell
# 安装固定版本的 da（bin/ 已忽略，不入库）
.\scripts\acceptance\install-da.ps1            # 受限网络加 -Proxy http://127.0.0.1:10809

# 浏览器用例需要 Chrome/Chromium/Edge；本机没有 Chrome 时 da 会自动用 Edge，
# 也可用 DA_CHROME 指向任意 Chromium 内核浏览器的绝对路径。
```

## 运行

`da` 不启停被测服务：先确保实例在跑，再把地址和令牌作为变量传入。

```powershell
# 1) 用例必须合法（令牌只由 --var 注入，门槛用占位值）
.\bin\da.exe lint acceptance\cases --var adminToken=unused

# 2) api / db：只读，可对正在使用的 18080 执行
$token = (Get-Content .\data\admin.token -Raw).Trim()
.\bin\da.exe run acceptance\cases --layer api --layer db `
  --var adminToken=$token `
  --record acceptance\evidence\$(Get-Date -Format yyyyMMdd-HHmmss)

# 3) web：先起 18082 数据副本（复用真实模型池数据，不碰 18080）
.\scripts\acceptance\start-isolated.ps1
.\bin\da.exe run acceptance\cases --layer web --var adminToken=$token
.\scripts\acceptance\start-isolated.ps1 -Stop

# 4) 全部三层一起跑
.\bin\da.exe run acceptance\cases --var adminToken=$token
```

`web` 层每个用例都会新起一个浏览器并自己登录，`localStorage` 不跨用例复用；`live`/`destructive`/`restart` 标签只允许在隔离实例上运行。隔离实例用的是 `data/` 的副本（含 `master.key`，缺了它凭证无法解密、实例起不来）。

重建 `bin\modelharbor.exe` 前先 `-Stop`：隔离实例就是从这个路径启动的，Windows 会锁住文件导致 `go build` 报 “being used by another process”。改了前端还要先 `npm run build`，二进制通过 `go:embed` 内嵌 `web/dist`，不重建就会继续发旧包。
