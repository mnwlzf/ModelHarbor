# 分发 Key 授权重构（模型范围 / 来源选择 / 实时预览）

状态：实施中（P1 已落地，P2–P4 施工中）
相关代码：`internal/catalog`、`internal/domain/modelscope.go`、`internal/gateway`、`internal/httpapi`、`web/src`

## 1. 问题

1. 分发 Key 列表只显示名称/状态/限流/额度，看不到来源范围、模型范围、最近使用、创建时间。
2. 签发弹窗用三个独立多选下拉承载站点/账号/上游 Key，选中后回显是一串扁平标签，来源一多就不可用；选项还是 N+1 拉取。
3. 模型授权只有精确名多选，既不能按模式授权（`deepseek-*`），也不能排除，且必须命中已存在的路由。
4. 无法看到"这份政策实际能用哪些模型"，只能保存后去 `/v1/models` 猜。
5. 性能：`/v1/models` 每次为每个渠道读 token settings / model setting / protocol evidence / admission policy，实测 2 路由 4 渠道时平均 12.6ms、冷启 121ms；目录一变大就是几千条 SQL。

## 2. 判断

- "这个 Key 能用哪些模型" **不存**，是 `route.Enabled ∧ key 模型范围 ∧ 渠道未禁用 ∧ 站点/账号/Key 启用 ∧ 有密钥 ∧ 模型 enabled && available ∧ 协议可承载 ∧ 计费有效` 的实时组合。
- 这组输入里，**只有最后一步是每次请求必须重算的**；前面的目录状态只在写操作时变。所以正确做法是"目录快照 + 版本号"，而不是"每次重新查库"，更不是"每次问上游"。
- 上游 `/v1/models` 只在同步/拉目录/探针时调用（`platform.ModelsForSite` → `RefreshTokenModels`），请求路径永不联网；本次改造不改变这一点。

## 3. 设计

```
写操作(路由/渠道/上游Key/模型开关/站点/账号/Key)
        │ Bump()
        ▼
internal/catalog.Holder ──► Facts（Routes + 读穿 token settings / model settings / evidence / admission）
        │ 纯内存
        ├─► /v1/models、/v1beta/models（行为不变，查询量降到 0）
        ├─► 网关 Plan 的静态过滤
        ├─► GET  /api/v1/admin/model-catalog（给前端本地求值）
        └─► POST /api/v1/admin/downstream-keys/preview（草稿政策 → 权威名单）
```

- **版本号主失效，TTL 兜底**：`Bump()` 后下次读重建；30s TTL 只用于"漏 bump"的收敛。相比纯 TTL（metapi 的 30s/1.5s），写后立即生效。
- **Facts 是读穿缓存**：`Routes` 在构建时抓取，其余按需读一次并留到下次构建，避免构建期一次扫全表。
- **前端本地求值**：`model-catalog` 一次拉取（`staleTime` 5 分钟 + 版本比对），之后勾来源、敲模式都在浏览器里算，**零请求**；保存前调一次 `preview` 由服务端裁决，防两端规则漂移。本地求值覆盖目录快照里的全部静态事实：路由/模型规则、来源选择、渠道与 Key 开关、模型启停与可用、计费有效、**草稿的倍率窗口**（倍率未确认按超范围）、**渠道协议**（没有网关能承载的协议即不可用）。本地看不到的只有服务端按证据拦下的路径（发现结论、严格准入、转换 `basic` 失败，统一归到 `protocol_unsupported`）；出现差异时告警逐个列出另一边给出的原因，目录总数不一致单独提示。

## 4. 语义

### 4.1 模型范围

```json
{"mode":"allow","allow":["deepseek-*","re:^qwen-(max|plus)$"],"exclude":["*-preview"]}
```

- `mode`：`all` | `allow`。
- 模式语言：默认 glob（`*` 任意串、`?` 单字符），`re:` 前缀走 RE2 正则。
- **glob 整串匹配、正则按搜索匹配**、**大小写不敏感**、**exclude 优先**。
  - glob/精确名说的是「这个名字本身」，所以 `deepseek` 不会命中 `deepseek-v4-pro`。
  - `re:` 说的是「名字里有一段符合」，与 Go 的 `regexp.MatchString`、grep 一致：`re:gpt-` 命中 `gpt-6-astra`，`re:^gpt-\d+$` 才要求整串。要整串就自己写 `^…$`。
  - 直接粘 `/…/flags` 字面量也可以：外层斜杠会被去掉，`i` 恒开，`m`/`s` 保留，`g`/`y`/`u`/`v`/`d` 对匹配没有意义、直接忽略；其它 flags 字母报错。
  - 因此把通配写进 `re:`（例如 `re:gpt-*`）不会通配：`*` 是量词，只重复前一个字符。编辑器对这类写法一直提示（搜索匹配下它可能碰巧命中，`re:gpt-*` 只是匹配到名字里的 `gp`）。
- `re:` 的语法以服务端 RE2 为准：先行/后行断言、反向引用、原子组这些 RE2 没有的写法一律 400，并在报错里说明改用 exclude 怎么写。前端 `modelmatch.ts` 按同一份清单（`internal/domain/testdata/regexp-syntax.json`，Go 测试逐条复核）提前判错；清单只收 RE2 实测拒绝的写法，漏报由服务端兜底，误报会把能保存的规则挡在门外。preview 返回 4xx 时按「服务端拒绝这份草稿」处理并停止提交，只有网络故障 / 5xx 才提示「校验暂不可用」。
- 编辑器把语法写在控件旁边（「看看支持哪些写法」），并提供「试算」输入框：输入一个模型名即可看到是否可见、命中了哪条允许/排除规则；判定与命中数、本地预览、网关共用 `explainMatch`/`Allows` 这一份实现。
- 上限：允许/排除各 ≤200 条，每条 ≤200 字符；非法正则 → 400，不会放行。
- 兼容：`scope` 为 nil 时按旧 `Models` 精确列表判定（空列表 = 不限），已存政策无需迁移。

### 4.2 来源范围

三级数组语义不变：勾站点只写 `siteIds`（含该站点未来新增账号），勾账号只写 `accountIds`，勾 Key 写 `tokenIds`；三者**取并集**（勾中的每个节点是一棵独立分支，跨分支勾选不会互相排除），名字规则命中也是并集。UI 用树形选择器表达，并提供"展开为显式列表"。

### 4.3 来源被排除的原因

勾中 / 规则命中的来源只是「授权范围内」，不保证现在能被选中。签发页第 2 节把每一层为什么被跳过直接写在树上，不必等保存后用真实请求去试：

| 原因码 | 文案 | 判定 |
|---|---|---|
| `site_disabled` | 站点停用 | 站点 `enabled=false`，它整棵子树都跳过 |
| `account_disabled` | 账号停用 | 账号 `enabled=false` |
| `key_disabled` | Key 停用 | Key `enabled=false`，重新启用后立即恢复 |
| `credential_missing` | 缺密钥 | 上游 Key 没有保存凭证 |
| `token_missing` | 已不存在 | 勾中但树里已经没有这条记录（站点 / 账号 / Key 被删） |
| `rate_unknown` | 倍率未确认 | 设了倍率窗口，但这把 Key 的倍率没有证据（未知不等于在范围内） |
| `rate_below` / `rate_above` | 倍率不符 | 倍率低于下限 / 超过上限，文案带上实际倍率与被违反的边界 |

- **倍率口径与网关同一把尺子**：服务端 `GET /key-sources` 为每把 Key 附上 `windowRate`（`TokenGatewaySettings.WindowRate`：24 小时内的日志倍率 → 人工锁定倍率 → 快照倍率 → 实际倍率）与 `windowRateSource`；`windowRate=null` 表示没有证据。前端只用 `rateLimitState`（日志页同一实现）比较，不自己推倍率。窗口取签发表单第 1 节草稿的上下限，改一个数字就能看到哪些 Key 被排除。
- **展示**：树上 Key 行最多写两条原因（`+N` 收起其余，悬浮给完整说明），站点 / 账号行写「N 个被排除」并说明子树里有几把 Key 用不了；树下方汇总「范围内有 N 个上游 Key 现在不会被使用」，按原因分组列出数量与名字，并写明「改回启用 / 补凭证 / 倍率回到窗口内立即恢复」。筛选从三选一变四选一：全部 / 仅可用 / 仅被排除 / 仅已选，其中「仅可用」与「仅被排除」按同一份判定切开，两边的并集正好是整棵树。
- **明细**：「已授权明细」每行统计被排除的 Key 数与其中因倍率被排除的数量（按 token ID 去重：整站授权与它下面的账号授权落在同一行时不重复计数），单个 Key 的标签直接写原因。
- 服务端只提供事实（开关、凭证、倍率），排除原因在浏览器里按草稿实时现算：签发是未保存的草稿，每敲一个字符都发一次请求既慢又会把「未保存的策略」写进服务端状态。`/key-sources` 读取失败时树仍可用，只是所有 Key 读作「倍率未确认」。

### 4.4 可见性

只看静态条件：Key 启用/未吊销/未过期、路由启用、模型范围允许、渠道未禁用、站点/账号/Key 启用、有密钥、模型 enabled && available、计费 balance 且未过期、倍率区间、协议可承载。**冷却/探测失败不参与可见性**，只作为"健康"提示。

## 5. 接口

| 接口 | 用途 |
|---|---|
| `GET /api/v1/admin/model-catalog` | 目录（模型 × 来源 × 静态事实）+ `version`，供前端本地求值 |
| `POST /api/v1/admin/downstream-keys/preview` | 草稿政策 → `visible` / `hidden`（原因码）/ `warnings` |
| `GET /api/v1/admin/key-sources` | 扁平来源树 + 每 Key 模型计数 + 每 Key 的 `windowRate` / `windowRateSource`（倍率窗口判定依据），替代 N+1 |
| `GET /api/v1/admin/downstream-keys` | 增 `version` / `lastUsedAt` / `visibleModelCount` / `modelsSummary` / `sourcesSummary` |
| `POST` / `PUT /admin/downstream-keys` | 接受 `scope`；PUT 带 `version`，冲突 409 |

原因码：`key_disabled` `key_expired` `route_disabled` `model_disallowed` `no_enabled_source` `model_disabled` `model_unavailable` `billing_invalid` `rate_out_of_range` `protocol_unsupported`。

## 6. 实施顺序

| 阶段 | 内容 | 状态 |
|---|---|---|
| P1 | `internal/catalog` + 网关切流 + 记忆化 | 进行中 |
| P2 | `ModelScope` + 校验 + 预览/目录/来源接口 + 列表字段 + 版本冲突 | 进行中 |
| P3 | 列表页重构、详情 Tab、编辑入口 | 进行中 |
| P4 | 树形来源选择器、模式编辑器、本地实时预览 | 进行中 |

### 6.1 P4 补充：大量站点 / 账号 / 上游 Key 下的签发页（2026-12-09）

来源三级都可能上千，签发抽屉按「虚拟滚动 + 纯数据树 + 聚合明细」重做，规则部分改用 antd 卡片：

- **树**：`Tree` 开 `virtual`（行高固定 28px），节点只存纯数据，标题在 `titleRender` 里现算，勾选变化不再重建整棵树；默认展开程度随规模自适应（≤120 个 Key 且 ≤60 个父节点时全展开，否则只到站点级）。
- **定位**：搜索 + 「全部 / 仅可用 / 仅被排除 / 仅已选」四选一筛选（「仅被排除」见 4.3）；「仅已选」下折叠的父级直接显示「已选 n/m」。
- **批量**：「全选站点」（跟着站点走）、「全选筛出的 Key」（钉成显式清单）、「展开为显式列表」、「清空」。
- **明细**：「已授权明细」按站点聚合成一行（整站 / 账号 / Key），超过 6 项折叠；每行可单独移除。
- **规则**：站点名 / 账号名 / Key 名各一张卡片，每条规则显示语法类型、当前命中对象与命中数、语法错误原因，可逐条删除；输入按逗号 / 顿号 / 分号 / 换行分隔，**不再按空格切**（名字里可能有空格，后端只 trim 两端）。
- **判定性能**：三个 ID 列表转成 `Set` 并按 selection 对象用 WeakMap 缓存，`selectionMatches` / `sourceCoverage` / `filterSourceTree` / 本地模型预览共用，避免热路径里线性扫数组。

实测（Edge 无头 + 模拟 60 站点 / 587 账号 / 8154 个上游 Key，`web` 生产构建）：抽屉约 0.9s 就绪；树内 DOM 恒为 13 行；「展开全部」（约 8800 行）主线程耗时约 0.1s；规则、筛选、批量勾选、提交前 preview 均按预期工作，控制台无报错。前端 `typecheck` / `test`（115 项）/ `build` 全绿。

未覆盖：以上是 DOM 层面的几何与耗时断言，**没有人工逐像素视觉验收**，也没有在真实 Sub2API 数据上跑过；窄屏与超长名称的省略效果需浏览器验收时确认。

## 7. 验收

- `/v1/models`、`/v1beta/models` 输出与改造前逐字节一致（护栏测试）。
- `/v1/models` 命中快照后 p95 < 2ms（改造前 12.6ms / 冷启 121ms）。
- 预览与保存后的 `/v1/models` 名单一致；禁用 Key/模型/来源后立即从目录与预览中消失。
- 前端：打开抽屉 ≤ 2 请求，输入模式 0 请求；`npm run typecheck`、`npm test`、`npm run build` 全绿。
- Go：`go build ./...`、`go vet ./...`、`go test ./...` 全绿，关键包跑 `-race`。

### 7.1 实测结果（2026-12-08）

| 项 | 结果 |
|---|---|
| `go build ./...` / `go vet ./...` | 通过 |
| `go test -count=1 ./...` | 全绿（gateway 114s、persistence 73s、httpapi 39s） |
| `gofmt` | 改动文件全部已格式化 |
| 前端 `typecheck` / `test` / `build` | 0 error / 100 pass / 构建成功 |
| `/v1/models` 行为对拍 | 新旧二进制对同一 Key 返回 `DeepSeek-V4.1-Flash, Deepseek-V4-Pro`，顺序一致 |
| `/v1/models` 延迟（15 次） | 旧二进制（2 路由）avg 6.92ms / min 4.74ms；新二进制（22 路由）avg 2.77ms / min 0.87ms |
| `BenchmarkVisibleModels` | 直读 Store 437µs/op，快照记忆化命中 1.7µs/op（≈258×） |
| 模型范围实测 | `{"mode":"allow","allow":["*pro*"],"exclude":["*-flash"]}` → `/v1/models` 只剩 `Deepseek-V4-Pro` |
| 版本冲突实测 | `PUT` 带旧 `version` → `409 {"code":"version_conflict"}`，中文提示与前端文案一致 |

## 7.2 未覆盖（已知边界）

- `go test -race` 在本机不可用（Go 无 cgo），并发安全目前靠代码审查 + 锁边界；有 cgo 的 CI 上应补跑。
- 严格准入（`admission.strict`）下每个 (channel, client, upstream) 仍有一次 `StrictProtocolReady` 查询；要归零需要给 `catalog.Facts` 增加该事实的读穿缓存。
- 路由集合：listing 用 `Store.Routes`（实时），`model-catalog`/`hidden` 用快照路由；刚建/刚删路由的极短窗口内两侧可能差一条。
- 多实例部署下各进程的 `Holder` 独立，跨实例失效延迟为 TTL（30s）；需要时再引入 `catalog_epoch` 表。


## 8. 不做的事

- 不把上游 `/v1/models` 拉进请求路径，也不改同步/探针频率。
- 不改 `/v1/models` 的对外语义与字段。
- 不在本次引入多实例目录一致性（单进程内 `Holder` 足够；多实例需加 `catalog_epoch` 表，留待后续）。
