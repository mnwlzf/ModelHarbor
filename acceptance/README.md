# 验收用例

执行器与判定规则见[验收规范](../docs/acceptance.md)：用例是 YAML，`da` 给退出码和失败 bundle，**只有退出码 0 算通过**。

```
acceptance/
  cases/api/   管理 API 与网关转发
  cases/db/    只读复核落库结果（sqlite:data/modelharbor.db）
  cases/web/   浏览器关键路径（需要本机 Chrome/Chromium，尚未建立）
  vars/        变量模板，不放真实密钥
  evidence/    运行证据，已 git-ignore，不入库
```

## 准备

```powershell
# 安装固定版本的 da（bin/ 已忽略，不入库）
.\scripts\acceptance\install-da.ps1            # 受限网络加 -Proxy http://127.0.0.1:10809
```

## 运行

`da` 不启停被测服务：先确保实例在跑，再把地址和令牌作为变量传入。

```powershell
# 1) 用例必须合法（令牌只由 --var 注入，门槛用占位值）
.\bin\da.exe lint acceptance\cases --var adminToken=unused

# 2) 只读用例可对正在使用的实例执行
$token = (Get-Content .\data\admin.token -Raw).Trim()
.\bin\da.exe run acceptance\cases --layer api --layer db `
  --var adminToken=$token `
  --record acceptance\evidence\$(Get-Date -Format yyyyMMdd-HHmmss)
```

`web` 层用例需要浏览器，且必须显式传入 `--layer web`；`live`/`destructive`/`restart` 标签只允许在隔离实例（`MODELHARBOR_ADDRESS=127.0.0.1:18082`、独立 `MODELHARBOR_DATA_DIR`）上运行。
