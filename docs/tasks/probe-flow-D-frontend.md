# 任务 D：探测流程前端（三 Tab + 中文映射 + 反向入口 + 状态机说明）

> **先读 [`docs/probe-flow-contract.md`](../probe-flow-contract.md)**，§5 是后端响应结构、§6 是中文映射、§7 是前端契约。

## 目标

新增「探测流程」页面，让用户能回答三个问题：

1. 现在每个 Key 在干什么、为什么没在干（总览）
2. 某个模型在某个账号上是什么状态（矩阵）
3. 某个模型过去发生了什么（时间线）

## 写域（不得越界）

```
web/src/pages/ProbeFlow.tsx        ← 新建
web/src/api.ts                     ← 类型与请求
web/src/App.tsx                    ← 菜单 + 路由
web/src/pages/ModelPool.tsx        ← 反向入口链接
web/src/pages/ModelPoolCard.tsx    ← 反向入口链接
web/src/pages/Routing.tsx          ← 反向入口链接
web/tests/*.mjs                    ← 断言
```

**不得修改** `internal/**`。

## 要做的事

### 1. 菜单与路由（契约 §7）

- 侧栏 `nav` 数组新增 `{key:'/probe-flow', icon:<RadarChartOutlined/>, label:'探测流程'}`，位置在「模型池与路由」**之后**（并列一级项，不是子页面）
- `App.tsx` 挂 `<PageRoute path="/probe-flow" element={<ProbeFlow/>}/>`

### 2. 页面三 Tab（状态放 query，可深链接）

```
/probe-flow?tab=overview
/probe-flow?tab=matrix&siteId=3
/probe-flow?tab=timeline&tokenId=7&model=gpt-5.6&status=failed&from=...
```

**总览**（`GET /probe-flow/overview`）：

每 Key 一张卡片 / 一行，展示：

- 档位（`bootstrap/revalidation/discovery/recovery/manual` → 中文）
- 队列：`3 due / 1 overdue`（overdue 用红色）
- 今日用量：`发现 4/12 · 复审 12`
- 速率：`1/2 次每分钟`
- 当前阻塞：`blockedByText`（中文，空则显示「无」）
- 下次动作：倒计时（`nextActionAt`）
- 近 1 小时：绿 `okLastHour` / 黄 `accountFailedLastHour` / 红 `modelFailedLastHour`

**模型 × 账号矩阵**（`GET /probe-flow/matrix`）：

- 行=模型，列=账号（多 Key 的账号合并显示，hover 看 tokenId）
- 格子颜色：绿=通过、黄=账号受限、红=模型不可用、灰=待验证、蓝=人工触发中
- 点格跳 `?tab=timeline&tokenId=X&model=Y`
- 顶部可按站点筛选

**时间线**（`GET /probe-flow/timeline`）：

- 筛选器：站点 / 账号 / Key / 模型 / 状态 / 时间段（全部写进 query）
- 事件与决策混合展示（`kind` 区分），事件可展开看 `detail`
- 「导出 CSV」按钮 → `GET /probe-flow/export` 同参数，用 Blob 下载
- 空状态显示「该筛选条件下暂无记录」+ 提示可能原因

### 3. 中文映射（契约 §6）

在 `api.ts`（或独立 `probeFlowText.ts`）实现常量映射，**禁止任何英文 key 裸露在界面上**。后端返回的 `reasonText` 等字段优先使用，缺失时前端兜底映射。

### 4. 状态机说明抽屉

页面右上角「状态机说明」按钮 → Drawer，内容：四档优先级（P0…P4）、失败三分类及其影响范围、为什么"没跑"的常见原因。纯文字 + 箭头，不引第三方图表库。

### 5. 反向入口（这是让页面被用起来的关键）

| 位置 | 文案 | 目标 |
|---|---|---|
| `ModelPoolCard` 每个模型行 | 「探测记录」 | `/probe-flow?tab=timeline&tokenId={token.id}&model={model}` |
| `ModelPoolCard` 不可用状态旁 | 「为什么不可用」 | 同上 + `&status=failed` |
| `Routing` 候选为空的行 | 「查看探测」 | `/probe-flow?tab=timeline&model={name}` |
| `ModelPool` 顶部 | 「查看探测流程」 | `/probe-flow?tab=overview&tokenId={token.id}` |

### 6. 测试（`web/tests/*.mjs`）

新增断言：

- 中文映射表覆盖契约 §6 全部 key，且不含英文 key
- Tab 深链接参数解析正确（`tab`/`tokenId`/`model`）
- 矩阵格子颜色类名符合四种状态

## 验收

```bash
npm --prefix web run typecheck
npm --prefix web run build
node --test web/tests/*.mjs      # 现有 31 条必须继续通过
```

后端未就绪时用 mock 数据开发，但切到真实接口后字段不得报错（严格按契约 §5 取字段，不要自造字段名）。

## 约束

- 不改 Go 代码
- 提交信息：`feat(前端): 组D 探测流程页面`
