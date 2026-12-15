# 前端实施计划（M1 · React 管理台基线）

| 项 | 内容 |
|---|---|
| 目标 | 交付内嵌于 Go 二进制的 React 管理台基线：登录、应用壳、7 个 M0 API 页面、3 个 M2 显式占位页、主题、i18n、全局搜索与旧地址跳转 |
| 上位文档 | [docs/README.md](README.md)、[MH-SPEC-08](08-功能需求-管理台与可观测.md)、[MH-SPEC-13](13-前端规范-组件库与国际化.md)、[MH-SPEC-14](14-主题与配色方案.md)、[MH-SPEC-15](15-商业化界面与交互规范.md) |
| 决策记录 | [DEC-003 多前端组件库](decisions/DEC-003-多前端组件库选型.md)、[DEC-004 技术栈与部署形态](decisions/DEC-004-技术栈与部署形态.md) |
| 状态 | ✅ 已交付（M1 前端基线；`/cost` `/pricing` `/cache` 三个 M2 占位页已在 M2 Wave A 替换为真实页面，见 [plan-m2.md](plan-m2.md)） |

> 本文是**实施计划与进度**，不是需求。需求以 `docs/08`、`docs/13`、`docs/14`、`docs/15` 等分册为准；
> 两者冲突时以分册为准，并按 `AGENTS.md` §9 登记差异。

---

## 1. 范围

### 1.1 M1 交付内容

M1 前端基线已落在 `web/`，由 Go 二进制内嵌提供。原则是：**能用 M0 API 支撑的页面先做完整；
M2 报表页面明确占位，不伪造数据**。

- **应用壳与入口**：React 19 + TypeScript + Vite；antd 5 全站壳（侧栏、顶栏、面包屑、
  语言切换、暗色切换、注销）；管理员令牌登录；业务时区渲染；首次使用清单（6 步、可折叠）；
  全局搜索（`/`）；旧地址 `replace` 跳转并保留查询串；`web/embed.go` 内嵌构建产物并做 SPA 回退。
- **7 个由 M0 API 支撑的功能页**：运行概览 `/`、站点与账号 `/upstream`、
  模型池与路由 `/routing`、分发 Key `/keys`、请求日志 `/requests`、
  探测与观测 `/runtime`、全局设置 `/settings`。
- **3 个显式 M2 占位页**：金额与消费 `/cost`、价格核查 `/pricing`、缓存与复用 `/cache`。
  路由已注册、导航可达，但页面明确说明后端 M2 报表端点未提供，**不显示金额、单价或缓存数字，
  不伪造 0**。
- **组件库边界**：页面级二选一，`app/ui-kit.ts` 已登记 12 个路由（含登录与 404）；
  运行概览使用 HeroUI 作为代表页，其余页面及全站壳使用 antd。
  构建期边界插件禁止同一 chunk 同时包含 antd 与 `@heroui/react`。
- **主题**：`theme-core` 纯函数派生 30 个语义 token；8 套预设；亮/暗两套；本地导入/导出；
  `theme:check` 对 8 套 × 亮暗执行 112 项对比度检查。
- **国际化**：`zh-CN`、`en-US`、`pseudo` 三语言；11 个命名空间；服务端错误按 `code` 本地化；
  语言选择存本地并同步 URL `?lang=`；业务时区与语言分离。
- **筛选与交互**：筛选条件写 URL；错误按层级呈现；破坏性操作有二次确认；
  异步操作有 loading；空/错/加载/未配置状态有对应呈现。

### 1.2 明确不在本里程碑 / 不伪造

| 项 | 原因 | 当前页面行为 |
|---|---|---|
| 金额/价格/缓存报表（`/consumption`、`/pricing`、`/cache`） | 后端 M2 报表端点未提供 | `/cost` `/pricing` `/cache` 为显式不可用占位页 |
| 上游账单对账、补账状态、口径抽屉 | 后端 M2 | 概览显示"计费不可用"提示，不显示金额，也不写 0 |
| 观测 `observability/*`、`qqbot`、`/probe-flow/export`、`GET /accounts/{id}` | M0 后端未提供 | 页面不调用这些接口；不展示伪造的观测、通知或导出数据 |
| Playwright 像素基线（FR-FE-012 / FR-PAL-009） | 尚未建立 | 仅浏览器 smoke 截图与页面检查，不做像素 diff |
| ICU MessageFormat / 复数语法（FR-I18N-004） | 采用 i18next 原生插值 | 资源与 `i18n:check` 通过，但语法能力未切换 |
| 删除后撤销（FR-UX-006）、全局事件中心（FR-UX-016）、审计日志界面（FR-SU-005） | 未交付 | 破坏性操作有确认；不显示不存在的入口 |
| 人工调节渠道优先级/启停等后端缺口 | M0 未提供接口 | 页面以说明文本呈现，不伪造操作 |
| 首探队列独立表、管理快照/会话续期等 | M0 未交付 | 页面按 API 实际能力展示；缺口见 `docs/plan-mainline.md` §7 |

> 不在 M0/M1 的能力必须在页面上明确拒绝或标未验证，不能静默当成可用。

---

## 2. 页面 → API 映射

所有请求均走本站 `/api/v1/admin`，管理令牌由 `Authorization: Bearer` 携带，浏览器不直连上游。

| 路由 / 页面 | 入口 | 主要 M0 管理 API | 状态 / 说明 |
|---|---|---|---|
| `/login` 登录 | `features/auth/LoginPage.tsx` | `GET /status`（用输入令牌校验） | ✅；令牌存 `sessionStorage`，退出清缓存 |
| `/` 运行概览（HeroUI） | `features/overview/OverviewPage.tsx` | `GET /status`、`/key-sources`、`/model-pools`、`/routes`、`/downstream-keys`、`/requests`（仅取 `total`）、`/requests/summary`、`/scheduler` | ✅；首次使用清单；计费不可用提示 |
| `/upstream` 站点与账号 | `features/upstream/UpstreamPage.tsx` | `/sites`、`/sites/detect`、`/sites/{id}`、`/sites/{id}/accounts`、`/accounts/{id}`、`/accounts/{id}/tokens`、`/tokens/{id}`、`/tokens/{id}/secret`、`/tokens/{id}/models`、`/tokens/{id}/gateway`、`/sync`、`/sites/{id}/sync`、`/sync-jobs` | ✅；账号会话验证/管理同步显示 M1 提示 |
| `/routing` 模型池与路由 | `features/routing/RoutingPage.tsx` | `/model-pools`、`/routes`、`/routes/{id}`（启停/删除）、`/routes/{id}/gateway`、`/routes/{id}/preview`、`/routes/{id}/gateway-preview`、`/routes/{id}/health`、`/routes/{id}/cooldown-reset`、`/key-sources`、`/sites` | ✅；渠道优先级/启停无 M0 接口，页面说明 |
| `/keys` 分发 Key | `features/keys/KeysPage.tsx` | `/downstream-keys`、`/downstream-keys/{id}`、`/downstream-keys/{id}/secret`、`/downstream-keys/{id}/rotate`、`/downstream-keys/preview`、`/key-sources`、`/model-catalog` | ✅；签发/轮换明文只出现一次 |
| `/requests` 请求日志 | `features/requests/RequestsPage.tsx` | `/requests`、`/requests/summary`、`/requests/{id}`、`/downstream-keys`（筛选用） | ✅；M0 `status` 仅单值，summary 无 P50/timeline |
| `/runtime` 探测与观测 | `features/runtime/RuntimePage.tsx` | `/probe-flow/overview`、`/probe-flow/matrix`、`/probe-flow/timeline`、`/tokens/{id}/model-pool`、`/tokens/{id}/probe-reset`、`/key-sources` | ✅；决策读取接口缺失（GAP-M0-10），页面不伪造决策行 |
| `/settings` 全局设置 | `features/settings/SettingsPage.tsx` | `GET/PUT /settings/gateway`、`GET /scheduler`；版本/时区来自 `GET /status` | ✅；危险区因无端点只显示说明 |
| `/cost` 金额与消费 | `features/unavailable/UnavailablePage.tsx` | 无 | ◐ 显式占位；后端 M2 未提供 `/consumption` |
| `/pricing` 价格核查 | `features/unavailable/UnavailablePage.tsx` | 无 | ◐ 显式占位；后端 M2 未提供 `/pricing` |
| `/cache` 缓存与复用 | `features/unavailable/UnavailablePage.tsx` | 无 | ◐ 显式占位；后端 M2 未提供 `/cache` |
| 全局搜索（壳） | `app/GlobalSearch.tsx` | `/sites`、`/downstream-keys`、`/model-catalog`、`/requests/{id}` | ✅；`/` 打开、`Esc` 关闭，按实体的名称/ID 分组 |
| 旧地址 | `app/App.tsx` | 无（客户端跳转） | ✅；`/sites`→`/upstream`、`/logs`→`/requests`、`/consumption`→`/cost`、`/probe-flow`→`/runtime`、`/traffic?tab=cost`→`/cost`、`/traffic`→`/requests` |

静态入口 `/` 由 `web/embed.go` 提供：已存在的静态文件直接返回，无扩展名的客户端路由回退到
`index.html`；缺失的带扩展名资源和未注册的 `/v1`、`/v1beta` 仍返回 404；未匹配的 `/api/*`
仍返回 JSON `not_found`（MH-SPEC-10 §1.1）。

---

## 3. 文件地图

```
web/
  embed.go                  //go:embed all:dist 与 SPA 回退处理器
  index.html               Vite 入口
  package.json             React 19 / antd / HeroUI / i18next / router / query / dayjs 依赖与脚本
  vite.config.ts           React + Tailwind + FR-FE-013 chunk 边界插件
  src/main.tsx             挂载前应用主题、初始化 i18n
  src/app/                 路由、壳、认证、运行时上下文、主题、全局搜索、ui-kit 登记表
  src/api/                 HTTP 传输、端点封装、类型
  src/features/auth/       登录页
  src/features/overview/   运行概览（HeroUI 代表页）
  src/features/upstream/   站点/账号/上游 Key/同步
  src/features/routing/    模型池/路由/通道/预演
  src/features/keys/       分发 Key
  src/features/requests/   请求日志与详情
  src/features/runtime/    探测与观测
  src/features/settings/   全局设置/外观/后台任务/危险区
  src/features/unavailable/ M2 报表占位页（/cost /pricing /cache）
  src/features/not-found/  404
  src/i18n/                i18next 初始化、语言检测、伪本地化
  src/locales/<lang>/      11 个命名空间：common、upstream、routing、keys、traffic、runtime、
                           overview、settings、status、errors、unavailable
  src/theme/               theme-core 纯函数、8 套预设 JSON、token 推导
  src/lib/                 格式化、状态字典、错误映射、Query Client
  src/styles.css           唯一全局 CSS 入口（Tailwind/语义变量/字体）
  scripts/                 i18n-check、ui-check、theme-check、theme-snapshot、web-check
  tests/                   format.test.ts、theme.test.ts（20 项）
scripts/web-smoke.ps1      浏览器 smoke 总入口（构建 + 种子数据 + 真实 UI 走查）
scripts/browser-smoke.mjs  通过本机 Edge/Chrome DevTools 驱动界面（无浏览器自动化依赖）
```

- `app/ui-kit.ts`：应用壳登记为 antd；路由登记 12 条，其中 `/` 为 HeroUI，其余为 antd。
- 页面文件共 10 个：Login、Overview、Upstream、Routing、Keys、Requests、Runtime、Settings、
  Unavailable、NotFound；`ui:check` 据此校验每个路由已登记且同页不混用两套组件库。
- 路由级代码分割：`App.tsx` 用 `lazy()` 按页加载；未访问页面的组件库不进入首屏 bundle。

---

## 4. 前端标准落地

- **组件库与边界（FR-FE-001/003/006/013）**：antd 5 数据页 + HeroUI v3.2.9 代表页；
  全站导航壳登记为 antd 例外；页面内不混用两套库；不引入第三套 UI 库；
  `vite.config.ts` 的 `uiChunkBoundary` 在构建期检查 chunk 不包含两套库。
- **样式与文案红线（FR-FE-002/004/007/008/009/011）**：`web-check.mjs` 扫描内联 `style`、
  色值字面量、Tailwind 任意值类、原生 `alert/confirm`、组件库内部类选择器和源码 CJK 文案；
  文案来自 `locales/*`；图标统一用 `@ant-design/icons`；表格/表单/反馈使用组件库等价组件。
- **i18n（FR-I18N-001~012）**：`zh-CN` 为源语言，`en-US` 完整映射，`pseudo` 自动生成；
  错误码以 MH-SPEC-10 §5 为源，`i18n-check.mjs` 校验语言包 key 对齐、错误码覆盖与未使用 key；
  语言切换写 `localStorage` 与 `?lang=`；`<html lang>` 同步；业务时区来自 `/status`。
  尚未采用 ICU MessageFormat（FR-I18N-004），翻译工作流（FR-I18N-011）尚未交付。
- **主题（FR-PAL-001~013）**：`theme-core.ts` 无 React/DOM 依赖；8 套预设放
  `src/theme/presets/<id>.json`；亮/暗由纯函数推导；`app/theme.tsx` 在首屏挂载前注入
  `--mh-*` 与 HeroUI 变量；antd 用 `ConfigProvider`。预设导入仅存本浏览器；
  对比度自动校正而非拒绝（FR-PAL-007 部分），视觉回归未建立（FR-PAL-009）。
- **交互与单用户（FR-UX/FR-SU）**：统一壳、页面五态与反馈层级、破坏性确认、URL 筛选、
  首次使用清单（6 步：站点→账号→上游 Key+同步→探测/路由→Key→调用，可折叠）、
  全局搜索、危险区说明、无多租户词条（`lint:web` 扫描）均已落地；
  撤销、全局事件中心、撤销后的删除恢复、审计日志界面等未交付项登记在 §6。
- **M0 能力边界的页面呈现**：`/scheduler` 任务为静态清单（`available=false` 时显示
  "无执行数据"）；`/requests/summary` 无 P50/timeline，页面只展示平均值；
  `/probe-flow/timeline` 无决策读取接口，页面解释不显示决策行；
  `/settings` 危险区无对应端点，页面不提供伪造按钮。

---

## 5. 验证命令与结果

以下命令均在本工作树（M1 前端基线）执行：

```powershell
cd web
npm run check
# typecheck：通过
# i18n:check: OK (2 languages, 11 namespaces, 145 error codes, 1063 literal references, 0 unused keys)
# ui:check: OK (12 routes, 10 page files, 1 HeroUI route(s))
# theme:check: 8/8 valid presets, 112 contrast checks: PASS
# lint:web: OK (70 TS files, 1 CSS file(s))
# npm test: 20/20 通过
```

> 首次使用清单为 6 步（站点→账号→上游 Key+同步→探测/路由→Key→调用）且可折叠。

```powershell
cd web
npm run build
# 通过（typecheck + Vite build）；构建产物 4963+ modules；
# Vite generateBundle 插件 mh-ui-chunk-boundary 强制 chunk 边界：
# 没有 chunk 同时包含 antd 与 @heroui/react；运行概览 chunk 不含 antd UI 模块。
```

```powershell
.\scripts\web-smoke.ps1
# 通过：真实登录；种子站点/上游 Key/模型/请求；zh + en 页面走查；
# 全局搜索；暗色模式；无外部请求；无 4xx 管理 API；无控制台错误；
# 无原始 i18n key；英文页面无 CJK 残留；
# 17 个页面状态走查，15 张截图（7 张 zh 页面 + 1 张暗色概览 + 7 张 en 页面）
# 保存在 .tmp/web-smoke。
```

- 浏览器 smoke 使用的管理令牌、站点与请求均为隔离临时实例，不触碰在用数据。
- `node scripts/check-spec.mjs --code web/src`：413 条需求全部覆盖，web 源码引用 56 条，通过。
- `.\scripts\go.ps1 test ./... -count=1`：通过；`go vet ./...`：通过。

---

## 6. 已知缺口

| 缺口 | 影响需求 | 现状 |
|---|---|---|
| `/cost`、`/pricing`、`/cache` 为显式占位 | FR-UI-016/017/018、FR-BILL | 后端 M2 报表端点未提供；页面不展示金额/单价/缓存数字，不伪造 0；概览明确提示计费不可用 |
| 无 Playwright 视觉基线 | FR-FE-012、FR-PAL-009 | 只有浏览器 smoke 截图与页面检查，无像素 diff 基线（GAP-29） |
| i18n 未采用 ICU MessageFormat / 复数语法 | FR-I18N-004 | 使用 i18next 原生 `{{name}}` 插值；英文复数与复杂插值受限（GAP-30） |
| 翻译工作流未交付 | FR-I18N-011 | 无导出待翻译清单、回填与校对流程 |
| 主题预设导入为部分实现 | FR-PAL-007 | 校验 schema/格式与本地保存；对比度不足时自动校正而非拒绝；导入校验的技术细节为英文（FR-FE-004 / FR-I18N-003 部分） |
| 删除后无撤销、无全局事件中心 | FR-UX-006、FR-UX-016 | 破坏性确认与"不可逆"提示已有；撤销和事件聚合视图未交付（GAP-31） |
| 无审计日志界面 | FR-SU-005 | 后端与界面均未交付 |
| 批量操作/未保存保护仅部分页面 | FR-UX-010、FR-UX-011 | URL 筛选、版本冲突与部分确认已实现；不是所有列表页都有批量栏，未保存离开保护不完整 |
| 表格列显隐配置、复杂区块的就地"口径"入口不完整 | FR-UX-013、FR-UX-023 | 列数超过 8 时的列显示配置与本地记忆未交付；并非每个复杂区块都有就地口径入口 |
| 页面级检查通过但无像素级视觉回归 | FR-FE-012 | `ui:check`、`theme:check`、`i18n:check` 为页面与规则级检查 |
| M0 后端能力缺口已按页面标注 | — | 调度器静态（`available=false`）；请求 summary 无 P50/timeline；探测决策不可读（GAP-M0-10）；无 `observability/*`、`qqbot`、`/probe-flow/export`、`GET /accounts/{id}` |

> 未交付项均已用页面提示或状态标记表达；不把"缺后端"包装成"已实现"，也不把未知值写成 0。
