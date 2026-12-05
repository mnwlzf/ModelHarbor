# ModelHarbor 验收规范（do-anything）

更新日期：2026-12-05（北京时间）。本文定义 ModelHarbor 的**执行层验收**怎么做、用什么判定、证据怎么留。任务是否完成仍以[开发任务清单](development-checklist.md)为准；本文只规定验收方法与门槛，不改变任何任务状态。

## 1. 定位

验收执行器统一为 [do-anything](https://github.com/LnYo-Cly/do-anything)（命令 `da`，Rust 单二进制，MIT）。用例是 YAML，`da` 负责发 HTTP、跑命令、只读查库、驱动无头 Chrome，并给出**退出码 + 机器可读证据**。

它解决我们过去反复出现的问题：验收靠人工点击和终端粘贴，结论无法复跑、证据无法留存，交给别人（包括 AI 助手）时无法在没人看屏幕的情况下判断“到底过没过”。

边界，必须写进每份验收报告：

- `da` **不启动、不重启、不停止被测服务**，只对已运行的服务发请求。启停由脚本封装。
- `da` 不替代真实上游的长期观察。POOL-LIVE-01、POOL-UI-01、LOG-34、SYNC-05 这类需要真实 Sub2API 流量、真实客户端或长时间稳定的项目，`da` 只能固化**已授权的固定样本**，不能把“模拟用例全绿”写成“真实上游已验收”。
- `browser.*` 需要本机已安装 Chrome/Chromium，工具**从不下载浏览器**；CI 里没有浏览器时这些用例必须显式跳过并记录，不得算通过。

## 2. 版本与安装

- 固定版本 **v0.2.3**（2026-12-05 发布）。升级必须单独提交，说明触发原因（安全修复/新步骤/缺陷），不得与业务改动混在一起。
- Windows：`da-v0.2.3-x86_64-pc-windows-msvc.zip`（ARM64 用 `aarch64-pc-windows-msvc`），解压后校验仓库发布的 `SHA256SUMS`，把 `da.exe` 放到 `bin/`（与 `modelharbor.exe` 同级，已在 `.gitignore` 覆盖范围内，不入库）。
- Linux/macOS：`install.sh`（会校验 `SHA256SUMS`）。
- 校验命令（Windows，PowerShell）：

```powershell
# 解压目录内执行
$want = (Select-String -Path SHA256SUMS -Pattern 'x86_64-pc-windows-msvc').Line.Split(' ')[0]
$got  = (Get-FileHash .\da.exe -Algorithm SHA256).Hash.ToLower()
if ($got -ne $want) { throw 'da.exe 校验失败' }
& .\da.exe --version   # 输出应包含 0.2.3
```

## 3. 目录、命令与证据

```
acceptance/
  cases/
    api/      # 管理 API 与网关转发
    web/      # 浏览器关键路径
    db/       # 只读复核落库结果
  vars/       # 变量模板：只放名字与示例，不放任何真实密钥
```

- 用例入库；**证据不入库**。证据写到 `acceptance/evidence/<yyyyMMdd-HHmmss>/` 或 `.tmp/acceptance-<date>/`，随报告引用，不提交。
- 标准命令序列：

```powershell
# 1) 提交前门槛：用例必须合法，退出码 0
#    用例只用 --var 注入 ${adminToken}；门槛不读真实令牌，给占位值即可
.\bin\da.exe lint acceptance\cases --var adminToken=unused

# 2) 实例上跑（只读用例可打正在使用的 18080；破坏性用例必须换成 18082 隔离实例）
.\bin\da.exe run acceptance\cases --layer api --layer db `
  --var adminToken=(Get-Content .\data\admin.token -Raw).Trim() `
  --record acceptance\evidence\20261205-2315

# 3) 生成离线报告
.\bin\da.exe report acceptance\evidence\20261205-2315 -o acceptance\evidence\20261205-2315\report.html
```

- 判定只看退出码：`0` 通过、`1` 断言失败、`2` 用法错误、`3` 用例非法、`4` 环境错误（服务没起来/端口不对）、`5` 超时。**只有 0 算验收通过**；`4` 必须修环境后重跑，不能改断言绕过。
- 失败必须附证据：`da` 会为每个失败用例落 bundle（`case.yaml`、`report.json`、`meta.json`）。报告里贴仓库相对路径，不贴终端截图。
- 需要整轮机器可读结果时加 `--output json`（整轮一个 JSON 对象）。

## 4. 用例规范

分类字段固定，便于按层执行：

| 字段 | 取值 |
| --- | --- |
| `project` | `modelharbor` |
| `suite` | `smoke` / `pool` / `route` / `gateway` / `billing` / `web` / `ops` |
| `layer` | `api` / `db` / `web` / `cli` |
| `tags` | `live`（需真实上游、消耗余额）/ `destructive`（改数据）/ `restart`（需启停服务）/ `slow` |

规则：

1. **先证前因，再断言结果。** 例如“路由可用”：先断言 `/model-pools` 里该模型 `holderSources ≥ 1`、`readySources ≥ 1`，再断言 `/routes` 里存在该入口且 `enabled=true`，最后才打 `/v1/chat/completions`。只断言最后一次 200 说明不了任何链路条件。
2. **断言语义字段，不断言像素。** 接口与数据库断言 `holderSources`、`holds`、`retired`、`disabled`、`version`、`valid_until`、`actual_cost` 这类字段。页面只断言关键可见文本与交互结果（例如模型卡分母显示 `0 / 1`、详情里出现“不含此模型”分组），不断言整段 HTML。
3. **`db.query` 只做只读复核**（单条 SELECT）。用它核对“接口声称写进去的东西”：`route_channels.retired`、`model_pool_probes.valid_until`、`billing_pending.matched_at`、金额十进制字符串是否等于接口返回。写操作只走管理 API。
4. **服务生命周期在用例之外。** 需要重启的验收（例如“重启后路由是否失效”）由一个外部脚本完成“停 → 起 → 等 `/healthz` → 跑用例”；用例只断言重启前后 `route id`/`version`/通道集合/`valid_until` 是否一致、在途请求是否被标为结果未知。
5. **变量与密钥。** 地址、令牌、Key 一律走 `--var` 或 `${env:NAME}`；`${env:…}` 的取值会在输出与 bundle 中脱敏，但**任何真实上游 Key 都不得写进用例仓库**。`vars/` 只放变量名和示例值。
6. **数据隔离。** `destructive`/`restart` 用例只跑在独立实例：`MODELHARBOR_DATA_DIR=.tmp\acceptance-<date>`、`MODELHARBOR_ADDRESS=127.0.0.1:18082`、独立 `MODELHARBOR_ADMIN_TOKEN`。禁止对正在使用的 18080 实例做破坏性验收。
7. **并行与观察者。** 默认串行；只有彼此不共享数据的用例才用 `--jobs N`。需要“接口调完、日志里真有一行”这类跨层证据时用 `observe: log.file`，把日志增量作为一步的 `observed.<name>` 再断言。
8. **“不存在违反项”用 `exists: false` 表达。** `da` 的 JSONPath 过滤器无匹配时报 `<missing>`，`equals: []` 会失败；因此“没有任何模型满足坏条件”写成 `path: "$.body.models[?(@.readySources > @.holderSources)]"` + `exists: false`。断言器只有 `equals`/`not_equals`/`contains`/`exists` 四种，没有比较或循环，跨元素的数值比较要么写成 SQL，要么写成过滤器存在性。
9. **变量必须在 `vars:` 或 `--var` 里声明。** 只由 `--var` 注入的令牌（如 `adminToken`）在 `da lint` 时也要给一个占位值，否则 lint 报“undefined variable”并以 3 退出；这不是用例错误。

## 5. 必须覆盖的验收矩阵

矩阵中的“对应任务”只说明这些用例服务哪些清单项，不代表该项因此完成。

| 验收面 | layer | 断言要点 | 对应任务 |
| --- | --- | --- | --- |
| 管理面鉴权与 CRUD | api | 未带令牌 401、版本冲突拒绝、软删除后不再出现 | SEC-04、KEY-01 |
| 模型池分母口径 | api | `holderSources` 只含“目录仍列出且未被排除”的 Key；`readySources ≤ holderSources`；被排除/下架/未收录的 Key 不计数 | POOL-08、POOL-UI-01 |
| 自动入口生成/撤销/复活 | api + db | 探测通过后 `/model-pools` 出现 `routeId`；证据过期后 `route_channels.retired=1` 且 `/routes` 隐藏；重新通过后同一 ID 复活 | ROUTE-08、POOL-06 |
| 重启前后一致性 | api + db + cli | `route id`/`version`/通道/`valid_until` 不变；在途请求标为结果未知且不自动重发 | KEY-06 |
| 上游状态时效 | api | 快照过期时协议状态为 `upstream_status_expired`；同步后消失；`autoSync` 关闭时不自动刷新 | SYNC-05、UP-05 |
| 网关转发与错误分类 | api | 401/429/5xx 分类、重试边界、流式完成事件、客户端取消释放并发 | PROXY-01～05 |
| 下游 Key 授权与动态筛选 | api | 未授权拒绝；站点/账号/Key、倍率、预算、并发、冷却取交集 | KEY-02/03、PROXY-06 |
| 金额与日志精确关联 | api + db | `actual_cost` 十进制精确、`billing_pending` 匹配时间、缺失不补 0 | LOG-17、LOG-28 |
| 前端关键路径 | web | 登录、模型池卡片与详情、调度抽屉草稿提示、窄屏单列、加载/空/错误态 | UI-06、POOL-UI-01 |
| 交付与运行 | cli | `/healthz` 200、二进制冷启动、数据目录权限、旧库升级 | OPS-04、DEPLOY-ARM-ACCEPT-02 |

## 6. 与现有验收的关系

- `go test ./...`、前端 `npm test`/`tsc`、`go vet` 仍是最低门槛，逐提交跑；`da` 用例是“真实进程 + 真实浏览器 + 只读数据库”的补充，两者不互相替代，任一失败即不通过。
- 已有 `docs/reports/*` 的人工实测结论继续有效；新报告附 `da` 的 JSON 结果与 HTML 报告路径，不再以终端粘贴作为唯一证据。
- 没跑就不得勾选；`da lint` 通过不等于验收通过；用例全绿但数据来自模拟上游时，结论必须写明“模拟”。
- 验收报告统一写进 `docs/reports/`，标题带日期，正文给出：固定版本（`modelharbor` 二进制 + `da` 版本）、实例地址与数据目录、运行命令、退出码、失败 bundle 相对路径、未覆盖项。

## 7. 落地步骤

- [x] ACC-01 安装并固定 `da` v0.2.3，Windows 校验 `SHA256SUMS`；`scripts/acceptance/install-da.ps1` 负责下载、校验、落到 `bin/`（`-Proxy` 支持受限网络，已实测 `05277d98…` 校验一致、`da --version` 为 `da 0.2.3`）。
- [x] ACC-02 建立 `acceptance/cases` 骨架与证据目录约定，首批 api/db 用例通过（`health`、`admin-auth`、`model-pools`、`db/schema`，4 例 7 步，退出码 0）；`da lint acceptance\cases --var adminToken=unused` 为 0 错误，纳入提交前检查。`web` 层用例尚未建立。
- [ ] ACC-03 把 POOL-UI-01、UI-06、KEY-06 的检查项写成可执行用例，替换纯人工点击清单。
- [ ] ACC-04 CI：`da lint` + 无浏览器、无真实上游的 `api`/`db` 子集；`live`、`slow`、`restart` 标签仅手动触发。

ACC-02 已落地后，新写的实测报告按本文第 6 节格式记录版本、命令与证据路径；`web` 层与 CI 仍未接入，浏览器点击验收继续由人工执行。
