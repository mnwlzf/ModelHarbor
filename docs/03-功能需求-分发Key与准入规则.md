# 功能需求 · 分发 Key 与准入规则

| 项 | 内容 |
|---|---|
| 文档编号 | MH-SPEC-03 |
| 版本 | 1.3 |
| 状态 | 基线（规则层已实现） |
| 上位文档 | [MH-SPEC-01](01-需求规格说明书-总体.md) |
| 关联分册 | [MH-SPEC-04 模型池](04-功能需求-模型池与主动探测.md)、[MH-SPEC-05 调度](05-功能需求-路由调度与请求转发.md)、[MH-SPEC-10 数据与接口](10-数据与接口规格.md) |
| 需求编号 | FR-DK-001 ~ FR-DK-036 |
| 关键设计文档 | `docs/downstream-key-scope-redesign.md` |

---

## 1. 目的与范围

### 1.1 目的

定义"本站签发给下游的每一把 Key 受什么约束"：谁能用（来源）、能用哪些模型（模型范围）、
在什么倍率下能用（倍率窗口）、能用多少（限额/并发/预算）、什么时候失效（到期/吊销），
以及"这个 Key 现在能看到哪些模型"如何被判定、如何被预览。

### 1.2 本文件要澄清的一个常见误解

原始需求写法容易让人以为：**规则匹配通过 → 直接进入候选 → 可调用**。实现上是两步：

```
规则匹配（本文件）          →  授权范围（authorization）：这把 Key"被允许"碰哪些来源与模型
静态准入 + 证据（MH-SPEC-04/05） →  可用（eligibility）：这些组合"此刻真的能用"
```

- 本文件决定**上限**：不在授权范围内的东西，任何调度策略都不可能选中它。
- MH-SPEC-05 决定**实际选中**：即使全部授权通过，仍可能因为停用、无凭证、计费未知、
  无证据、冷却中、并发满、预算不足而被排除，并给出原因码。
- 因此"签发时预览显示可用 N 个模型"与"请求一定能成功"不是同一件事：预览只看静态条件，
  **冷却与探测失败不参与可见性**（FR-DK-031）。

### 1.3 范围

- 在范围内：签发、查看、更新、启停、吊销、轮换、删除；模型/来源/倍率/限额/预算约束；
  可见性判定、目录快照、预览接口、列表字段。
- 不在范围内：Key 的计费结算（MH-SPEC-07）、候选排序（MH-SPEC-05）、
  多实例目录一致性（§10）。

---

## 2. 角色与场景

| 场景 | 说明 |
|---|---|
| 给一个子项目签发入口 | 只允许 `deepseek-*`，只允许 A 站点，倍率 ≤ 1.0，RPM 60，月预算 500 |
| 收紧已有 Key | 改 `scope`/`siteIds`，秘密与历史请求保留，无需重新分发 |
| 上游新增 Key 后自动放行 | 用来源**名称规则**（`siteRules.token = ["prod-*"]`）而不是固定 ID |
| 误签发需要作废 | `PATCH revoke=true`，不可恢复；或 `rotate` 换密钥继续用同一策略 |
| 排查"为什么这个 Key 看不到某模型" | 用 `preview` + 原因码，而不是发真实请求去试 |

---

## 3. 数据模型：`KeyPolicy`

`downstream_keys.policy` 存的就是本结构的 JSON（`internal/domain/gateway.go:7`）。

| 字段 | 类型 | 含义 | 约束 |
|---|---|---|---|
| `id` | int64 | 主键 | 创建时忽略 |
| `name` | string | 名称 | 非空，≤200 字符 |
| `prefix` | string | 密钥前缀（展示用） | 创建时忽略 |
| `enabled` | bool | 是否启用 | — |
| `revoked` | bool | 是否吊销 | 吊销**不可恢复** |
| `expiresAt` | string | 到期时刻（RFC3339，UTC 存储） | 输入按业务时区墙钟解析，且必须晚于当前时刻 |
| `siteIds` / `accountIds` / `tokenIds` | int64[] | 来源授权（三级 ID） | 每级 ≤1000；必须存在、不重复；父级已覆盖的子级会被**规范化裁剪** |
| `sourceRules` | `{site[],account[],token[]}` | 来源名称规则 | 每层 ≤100，每条 ≤200 字符，可编译 |
| `models` | string[] | 旧版精确模型名单 | 空=不限；≤1000；每个必须是**已存在的路由名**（禁用路由也接受） |
| `scope` | `{mode,allow[],exclude[]}` | 模型范围（推荐） | `mode` ∈ `all`/`allow`；allow/exclude 各 ≤200 条、每条 ≤200 字符 |
| `minRate` / `maxRate` | number? | 有效倍率窗口（闭区间） | 非负；同时存在时 `min ≤ max` |
| `maxRpm` | int | 每分钟请求上限 | 0=无限制；≤100000 |
| `maxInflight` | int | 并发上限 | 0=无限制；≤1000 |
| `budgetMicro` | int64? | 终身预算（微单位） | 非负 |
| `maxRequestMicro` | int64? | 单请求费用上限（微单位） | 非负 |
| `strategy` | string | 该 Key 的调度策略覆盖 | 空=跟随路由；非空须为合法策略 |
| `followModelPool` / `routeIds` | bool / int64[] | **已弃用** | 入口强制清空，不参与授权 |
| `version` | int | 乐观锁版本 | PUT 需回传；不传=last-write-wins |

> `followModelPool` 与 `routeIds` 是历史字段：`createDownstreamKey`/`updateDownstreamKey`
> 都会把它们重置（`internal/httpapi/gateway.go:365-366`、`:420-421`）。Key 的授权维度是
> **模型名**，不是路由身份（`internal/domain/modelpool.go:199`）。

---

## 4. 功能需求

### 4.1 生命周期

#### FR-DK-001 签发 · P0 · ✅
- **描述**：`POST /api/v1/admin/downstream-keys`，请求体即 `KeyPolicy`。返回 201：
  `{"key": <策略含 id/prefix/version>, "secret": "sk-…"}`。
- **规则**：**完整密钥只在这一次响应里返回**；服务端只保存哈希（`downstream_keys.key_hash UNIQUE`）
  与加密副本。响应带 `Cache-Control: no-store`。
- **异常**：`invalid_key_policy`（名称/限额/倍率/金额/到期任一非法）、`invalid_scope`、
  `invalid_scope_models`、`invalid_models`。
- **来源**：`internal/httpapi/gateway.go:349-391`、`internal/persistence/gateway.go:44`。

#### FR-DK-002 列表与字段 · P1 · ✅
- **描述**：`GET /downstream-keys` 返回策略列表，并附带
  `version`、`lastUsedAt`、`visibleModelCount`、`modelsSummary`、`sourcesSummary`。
- **规则**：列表**不返回任何密钥**（明文、密文、哈希都不返回）。
- **来源**：`docs/downstream-key-scope-redesign.md` §5。

#### FR-DK-003 更新（乐观锁） · P0 · ✅
- **描述**：`PUT /downstream-keys/{id}` 替换策略，密钥、前缀、签发时间、启停/吊销状态与历史请求**全部保留**。
- **规则**：
  - 请求里回传的 `version` 与库中不一致 → **409 `version_conflict`**（"这个 Key 已被别人修改，请刷新后重试"）；
  - 不带 `version` 时沿用历史 last-write-wins（兼容旧客户端）；
  - `id`/`prefix`/`revoked`/`createdAt` 被强制忽略，防止旧表单覆盖生命周期字段。
- **来源**：`internal/httpapi/gateway.go:402-453`、`persistence.ErrKeyVersionConflict`。

#### FR-DK-004 启停与吊销 · P0 · ✅
- **描述**：`PATCH /downstream-keys/{id}`，请求体 `{enabled?:bool, revoke?:bool}`。
- **规则**：两者都缺 → 400 `invalid_state`；已吊销的 Key **不能恢复**（409 `key_state_conflict`）；
  操作后立即 `bumpCatalog()`。
- **来源**：`internal/httpapi/gateway.go:454-480`。

#### FR-DK-005 轮换密钥 · P1 · ✅
- **描述**：`POST /downstream-keys/{id}/rotate` 重新生成密钥，旧密钥**立即失效**。
- **规则**：策略、历史、预算余额不变；返回新 `secret`（仅此一次）。
- **来源**：`internal/httpapi/gateway.go:138-155`。

#### FR-DK-006 明文查看的限制 · P1 · ✅
- **描述**：`GET /downstream-keys/{id}/secret` 供管理员核对，返回明文。
- **异常**：签发时未保存副本 → 409 `secret_unavailable`（提示"轮换后重新分发"）。
- **来源**：`internal/httpapi/gateway.go:120-134`。

#### FR-DK-007 删除 · P1 · ✅
- **描述**：`DELETE /downstream-keys/{id}`；不存在的 id → 404 `key_not_found`。
- **规则**：删除后其历史请求仍保留（`proxy_requests.key_id` 允许显示名称）。
- **来源**：`internal/httpapi/gateway.go:481-500`。

#### FR-DK-008 到期 · P1 · ✅
- **描述**：`expiresAt` 支持"操作员墙钟"输入（如 `2027-01-01 00:00:00`，按业务时区），
  服务端归一化为绝对时刻存储。
- **规则**：必须晚于当前时刻，否则 `invalid_expiry`；到期后请求被拒（原因 `key_expired`）。
- **来源**：`internal/httpapi/gateway.go:166-178`、`internal/httpapi/timeparse.go`。

#### FR-DK-009 策略覆盖 · P2 · ✅
- **描述**：`strategy` 可覆盖该 Key 使用的调度策略；空值跟随路由。
- **规则**：必须是合法策略名（`priority`/`round_robin`/`cost_first`/`stable_first`/`balanced`/`fair_share`，
  见 MH-SPEC-05 §4），否则 `invalid_key_policy`。
- **来源**：`internal/gateway/engine.go:125`、`gateway.StrategyValid`。

#### FR-DK-010 变更即时生效 · P0 · ✅
- **描述**：任何写操作（签发/更新/启停/轮换/删除）都调用 `bumpCatalog()` 使模型目录快照失效；
  下一次读取重建，无需等待轮询。
- **规则**：快照另有 30 秒 TTL 兜底（漏 bump 的收敛）；多实例下各进程独立（§10）。
- **来源**：`internal/catalog`、`docs/downstream-key-scope-redesign.md` §3。

### 4.2 模型范围（本文件的核心）

#### FR-DK-011 两种模式 · P0 · ✅
- **结构**：`{"mode":"allow","allow":["deepseek-*","re:^qwen-(max|plus)$"],"exclude":["*-preview"]}`。
- **语义**：
  - `mode="all"`：除 `exclude` 外全部允许（此时 `allow` 是死规则，保存时被清空）；
  - `mode="allow"`：必须命中某条 `allow` 且不命中任何 `exclude`；
  - **`exclude` 优先于 `allow`**；
  - `mode` 缺失/未知 → 拒绝保存（安全侧默认拒绝）。
- **来源**：`internal/domain/modelscope.go:40`、`web/src/modelmatch.ts:220-231`。

#### FR-DK-012 规则语法 · P0 · ✅
| 写法 | 语义 | 示例 |
|---|---|---|
| 精确名 | 整串相等（大小写不敏感） | `deepseek-v4-pro` 不命中 `deepseek-v4-pro-0711` |
| glob | `*` 任意长度、`?` 单字符，**整串匹配** | `deepseek-*` 命中 `deepseek-v4-pro` |
| `re:` 正则 | Go **RE2**，**按搜索匹配**（不是整串） | `re:gpt-` 命中 `gpt-6-astra`；要整串写 `re:^…$` |
| `/…/flags` 字面量 | 外层斜杠被去掉；`i` 恒开；`m`/`s` 保留；`g/y/u/v/d` 忽略；其它 flags 报错 | `/^v1\/models$/i` |

- **边界**：
  - `re:` 后必须非空，否则"缺少表达式"；
  - RE2 不支持的写法（`(?!`、`(?<=`、`\1` 反向引用、原子组、子例程等）一律拒绝，
    并提示"改用排除规则"；
  - 非法规则**不抛错、不匹配任何模型**（运行期安全）；
  - 空规则不允许；allow/exclude 各 ≤200 条、每条 ≤200 字符。
- **来源**：`internal/domain/modelscope.go`、`web/src/modelmatch.ts:33-158`、
  语法清单 `internal/domain/testdata/regexp-syntax.json`。

#### FR-DK-013 与旧版 `models` 的兼容 · P0 · ✅
- **规则**：`scope` 存在 → `scope` 说了算；`scope` 为 nil → 回落到 `models` 精确名单
  （空名单=不限）。两者**不会同时存**（保存 `scope` 时把 `models` 置为 `[]`）。
- **理由**：已签发的老 Key 无需迁移即可继续工作。
- **来源**：`internal/domain/modelpool.go:204-217`、`internal/httpapi/gateway.go:327-347`。

#### FR-DK-014 模型名合法性 · P1 · ✅
- **规则**：`models` 精确名单里的每个名字必须匹配 `^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,199}$`，
  且必须属于**已存在的路由**（路由停用也接受，允许"先授权后上线"）。
- **异常**：`invalid_models`（附拒绝的名字，超长截断到 64 字符）。
- **来源**：`internal/domain/models.go`、`internal/httpapi/gateway.go:182-233`。

#### FR-DK-015 规则可以暂时零命中 · P2 · ✅
- **规则**：`scope` 的规则**不要求**匹配现有路由——运营可以先把 `deepseek-*` 写好，
  等模型被发现后自动生效；预览把零命中作为**告警**而不是拒绝保存。
- **来源**：`internal/httpapi/gateway.go:324-326` 注释、preview 的 `warnings`。

#### FR-DK-016 前端与服务端判定必须同构 · P0 · ✅
- **描述**：浏览器内的实时预览（`web/src/modelmatch.ts`）与服务端判定（`internal/domain`）
  逐条对齐：glob 整串、正则搜索、大小写不敏感、exclude 优先、`all` 忽略 allow、
  未知 mode 拒绝、上限一致、RE2 不支持语法提前判错。
- **理由**：两处只要有一点差别，运营看到的预览就会与网关实际放行不一致。
- **来源**：`web/src/modelmatch.ts:1-13` 文件头声明。

### 4.3 来源范围

#### FR-DK-017 三级 ID 授权 · P0 · ✅
- **规则**：勾站点写 `siteIds`（含该站点**未来新增**的账号与 Key）；勾账号写 `accountIds`；
  勾 Key 写 `tokenIds`。三者之间是**并集**（不是交集）：每个被勾中的节点是一棵独立分支。
- **反例（旧实现缺陷）**："A 站点" + "B 站点某账号" 若按交集会一个都匹配不上；
  现在两者都成立。
- **来源**：`internal/domain/source_scope.go:112-135`。

#### FR-DK-018 名称规则授权 · P0 · ✅
- **结构**：`sourceRules: {site: [...], account: [...], token: [...]}`，语法与模型规则**完全相同**
  （精确/glob/`re:`、大小写不敏感）。
- **语义**：名称规则只在**同一层级**内与 ID 取并集；任意一层命中即授权。
  空名不匹配（"这条规则说的是某个名字，不是'任何没名字的东西'"）。
- **上限**：每层 ≤100 条（每条会在每次规划时对每个候选求值，无限增长是 DoS 杠杆）。
- **来源**：`internal/domain/source_scope.go:18-94`。

#### FR-DK-019 规范化裁剪 · P1 · ✅
- **规则**：保存时删除被父级覆盖的子级 ID（勾了站点就不必再列它的账号/Key），
  避免存下"站点新增 Key 后就过时"的快照；裁剪**不改变**授权集合。
- **来源**：`internal/httpapi/gateway.go:236-317`（`keyScopeProblem`）。

#### FR-DK-020 ID 合法性 · P1 · ✅
- **规则**：三级 ID 都必须存在、不重复、每级 ≤1000；否则 `invalid_scope`
  （"权限范围包含不存在或重复的记录"）。
- **来源**：同上。

#### FR-DK-021 "授权"与"可用"分离 · P0 · ✅
- **规则**：`AllowsSource` 只回答"是否在授权范围内"；具体请求能否用它，由路由层再判
  （启停、凭证、计费证据、冷却、预算、并发、协议与模型证据）。
- **来源**：`internal/domain/source_scope.go:125-127` 注释。

#### FR-DK-022 规则与目录的匹配时机 · P0 · ✅
- **描述**：规则**不落库成候选清单**，而是在每次规划/预览时对**当前目录**求值。
  因此：
  - 定时任务采集到新模型/新 Key 后，下次规划即自动纳入（无需重算规则、无需人工确认）；
  - 但这些新组合**仍必须经过探测**才能被真实请求使用（MH-SPEC-04）。
- **来源**：`internal/catalog`（读穿事实）、`docs/downstream-key-scope-redesign.md` §2。

### 4.4 倍率、限额与预算

#### FR-DK-023 倍率窗口 · P0 · ✅
- **字段**：`minRate` / `maxRate`（闭区间，可只设一边）。
- **判定**：使用**有效倍率**，取值顺序见 MH-SPEC-01 §4.2
  （24h 内日志倍率 → 人工锁定 → 快照 → 实际有效倍率）。
- **规则**：
  - 设了窗口，但这把 Key 的倍率**没有证据** → 视为超范围（`effective_rate_unknown` /
    `rate_unknown`），**未知不等于在范围内**；
  - 低于下限 → `effective_rate_below_minimum`；超过上限 → `effective_rate_above_maximum`；
  - **基础倍率不参与**判定（分组倍率与实际有效倍率是两回事）。
- **来源**：`internal/gateway/engine.go:371-375`、`docs/gateway-usage.md` §倍率。
- **重写 M4（2026-12-15）**：`domain.TokenGatewaySettings.WindowRate(now)` 按
  `24h 内 logRate → manualRate → snapshotRate → effectiveRate` 实现；`GetTokenSettings` 从 `token_log_rates`
  最近一条填充 `logRate/logRateAt/logRateMatchedAt`（24 小时信任窗，缺时间/不可解析视为不新鲜）；
  规划器与 `catalog` 可见性共用同一方法；基础倍率 `groupRate` 只做展示/锚点，不参与窗口判定。
  证据见 `internal/domain/ratewindow.go`、`internal/routing/planner.go`、`internal/catalog/visibility.go`、`docs/plan-m4.md` §8。

#### FR-DK-024 RPM 与并发 · P1 · ✅
- **字段**：`maxRpm`（≤100000）、`maxInflight`（≤1000），**0 = 无限制**。
- **规则**：与上游 Key 并发、账号并发共同作用；超限的候选以 `upstream_concurrency_full` 排除。
- **来源**：`internal/gateway/capacity.go`、`engine.go:525-526`。

#### FR-DK-025 预算与单请求上限 · P1 · ✅
- **字段**：`budgetMicro`（终身预算）、`maxRequestMicro`（单请求上限），单位微单位。
- **规则**：
  - 预算核对"已结算 + 所有预留"；单请求的所有尝试都累计预留；
  - `maxRequestMicro` 超出 → `request_cost_limit`；
  - 有预算但价格未知（无法预占）→ `budget_requires_known_price`；
  - 剩余额度不足 → `budget_exceeded`。
- **来源**：`internal/gateway/engine.go:404-416`、`docs/gateway-usage.md` §消费上限。

#### FR-DK-026 价格的必要性 · P1 · ✅
- **规则**：没有有效价格的候选不能参加"成本优先"，也不能执行有额度保证的请求；
  未知价格留空，明确免费才填 0。
- **来源**：`docs/gateway-usage.md` §倍率、价格和额度。

#### FR-DK-027 微单位口径 · P0 · ✅
- **规则**：所有金额字段为**整数微单位**（`*Micro`），是"操作员统一配置的记账单位"，
  不是美元；上游美元账单另存（MH-SPEC-07）。
- **来源**：`internal/domain/gateway.go:5-6`。

#### FR-DK-028 限额校验 · P1 · ✅
- **规则**：`maxRpm`、`maxInflight`、`minRate`、`maxRate`、`budgetMicro`、`maxRequestMicro`
  任一为负、超上限、或 `minRate > maxRate` → 400 `invalid_key_policy`。
- **提示语**：`请配置名称、非负限流（0 表示无限制）和有效的来源/倍率/金额范围`。
- **来源**：`internal/httpapi/gateway.go:157-165`。

#### FR-DK-029 额度与上游余额的关系 · P1 · ✅
- **规则**：本地额度是**本地保护**，不代表上游余额充足；系统不自动读取上游价格、不换汇，
  也不保证上游实际余额可支付。上游余额不足会以 `account_unavailable` / 上游 402 体现。
- **来源**：`docs/gateway-usage.md` §倍率、价格和额度。

#### FR-DK-030 结算与未结算 · P2 · ◐
- **规则**：请求结束时结算实际费用；无 usage、网络结果不明、流中断或进程重启**不当作零消费**，
  未知费用保留预留。当前**没有人工对账释放界面**。
- **来源**：`docs/gateway-usage.md` §倍率、价格和额度尾段。

### 4.5 可见性与预览

#### FR-DK-031 可见性只算静态条件 · P0 · ✅
- **参与判定**：Key 启用/未吊销/未过期、路由启用、模型范围允许、渠道未禁用、
  站点/账号/Key 启用、有密钥、模型 `enabled && available`、计费 `balance` 且未过期、
  倍率区间、协议可承载。
- **不参与**：冷却、探测失败（只作为"健康"提示）。
- **理由**：可见性回答"按配置能不能用"，不是"现在健不健康"；否则列表会随每次 429 抖动。
- **来源**：`docs/downstream-key-scope-redesign.md` §4.4。

#### FR-DK-032 排除原因码 · P0 · ✅
- **来源侧（签发页树）**：
  | 码 | 文案 | 判定 |
  |---|---|---|
  | `site_disabled` | 站点停用 | `site.enabled=false`，整棵子树跳过 |
  | `account_disabled` | 账号停用 | `account.enabled=false` |
  | `key_disabled` | Key 停用 | `token.enabled=false`，重新启用立即恢复 |
  | `credential_missing` | 缺密钥 | 上游 Key 无凭证 |
  | `token_missing` | 已不存在 | 勾中但记录已删除 |
  | `rate_unknown` | 倍率未确认 | 设了窗口但无倍率证据 |
  | `rate_below` / `rate_above` | 倍率不符 | 文案带实际倍率与被违反的边界 |
- **模型侧（preview）**：`key_disabled`、`key_expired`、`route_disabled`、`model_disallowed`、
  `no_enabled_source`、`model_disabled`、`model_unavailable`、`billing_invalid`、
  `rate_out_of_range`、`protocol_unsupported`。
- **来源**：`docs/downstream-key-scope-redesign.md` §4.3、§5。

#### FR-DK-033 预览接口 · P0 · ✅
- **端点**：`POST /api/v1/admin/downstream-keys/preview`，输入**草稿策略**（未保存），
  返回 `visible` / `hidden`（含原因码）/ `warnings`。
- **规则**：
  - 由**服务端**裁决，防止前后端规则漂移；
  - 返回 4xx → 视为"服务端拒绝这份草稿"，**停止提交**；只有网络故障/5xx 才提示"校验暂不可用"；
  - 编辑器打开即预览默认或已保存的授权配置；模型规则、来源选择/规则、倍率变化后，
    防抖调用同一只读接口。不用目录摘要推算可见性；只显示当前草稿的响应，旧请求取消或忽略。
    名称、到期、启停、额度、限流等不影响授权预览，签发/保存前仍用完整草稿重新校验。
    见 [DEC-020](decisions/DEC-020-分发Key双栏实时预览.md)。
- **来源**：`internal/httpapi/catalog.go:271`、`docs/downstream-key-scope-redesign.md` §3。

#### FR-DK-034 目录快照接口 · P1 · ✅
- **端点**：`GET /api/v1/admin/model-catalog` → `{models[], version}`。
- **规则**：目录用于展示模型名称、路由启停与来源计数、辅助勾选精确规则；不作为授权预览的裁决依据。
  写操作 bump 后下次读取重建；30s TTL 兜底。策略变动只重新请求预览，不逐项重拉目录。
- **来源**：`internal/httpapi/catalog.go`、`docs/downstream-key-scope-redesign.md` §3、§7.2。

#### FR-DK-035 来源树接口 · P1 · ✅
- **端点**：`GET /api/v1/admin/key-sources` → 扁平来源树 + 每 Key 模型计数 +
  每 Key 的 `windowRate` / `windowRateSource`（倍率窗口判定依据），替代 N+1 拉取。
- **规则**：读取失败时树仍可用，只是所有 Key 读作"倍率未确认"。
- **来源**：`internal/httpapi/keysources.go`。

#### FR-DK-036 目录快照的一致性边界 · P2 · ◐
- **已知边界**：
  - 路由集合：listing 用 `Store.Routes`（实时），`model-catalog`/`hidden` 用快照路由，
    刚建/刚删路由的极短窗口内两侧可能差一条；
  - 严格准入（`admission.strict`）下每个 `(channel, client, upstream)` 仍有一次
    `StrictProtocolReady` 查询（未纳入快照缓存）；
  - 多实例下各进程 `Holder` 独立，跨实例失效延迟 = TTL（30s）。
- **来源**：`docs/downstream-key-scope-redesign.md` §7.2。

---

## 5. 业务规则汇总

| 规则 | 内容 |
|---|---|
| R1 | 完整密钥只在签发/轮换响应中出现一次；服务端存哈希 + 密文 |
| R2 | 吊销不可恢复；启停可来回切 |
| R3 | `exclude` 优先于 `allow`；`all` 模式忽略 `allow`；未知 mode 拒绝 |
| R4 | glob 整串匹配、`re:` 搜索匹配、大小写不敏感 |
| R5 | 来源三级 ID 与名称规则**都取并集**；父级覆盖子级时保存会裁剪 |
| R6 | 倍率窗口用有效倍率；无证据 = 不在范围 |
| R7 | 0 表示无限（RPM/并发）；负值与超上限一律 400 |
| R8 | 可见性不含冷却/探测失败 |
| R9 | 每次写操作 bump 目录快照；TTL 30s 兜底 |
| R10 | 前端预览与服务端判定必须同构，最终以服务端 preview 为准 |

---

## 6. 界面与交互要求

签发和编辑共用宽抽屉。桌面左侧填写分组配置，右侧同步显示可见和被排除模型的数量与列表，
支持按模型名搜索、查看排除原因与规则告警；两栏独立滚动。窄屏纵向排列，可从底栏直接跳到预览。
底栏固定提供签发/保存，预览区区分加载、被拒绝、暂不可用与零可见模型。
预览基于静态授权，不代表此时请求一定能成功；草稿预览不会写入策略，也不访问上游。
以下为配置分组与辅助交互要求（`docs/downstream-key-scope-redesign.md` §6.1）：

1. **基本信息**：名称、到期、RPM/并发（0=无限）、预算与单请求上限、策略覆盖。
2. **来源**：树形选择器（站点→账号→Key），带三种辅助：
   - 虚拟滚动（固定行高 28px，节点只存纯数据，默认展开程度随规模自适应）；
   - 搜索 + 四选一筛选（全部 / 仅可用 / 仅被排除 / 仅已选），"仅可用"与"仅被排除"互补；
   - 批量：全选站点、全选筛出的 Key、展开为显式列表、清空；
   - 明细：按站点聚合，每行可单独移除；每行统计被排除 Key 数与其中因倍率被排除的数量
     （按 token ID 去重）。
3. **模型与限制**：模型模式编辑器（`all`/`allow` + 允许/排除），提供
   - 语法说明与"看看支持哪些写法"；
   - **试算**输入框：输入模型名即显示是否可见、命中哪条允许/排除规则；
   - 每条规则显示语法类型（精确名/通配/正则）、命中对象与命中数、错误原因，可逐条删除；
   - 输入按逗号/顿号/分号/换行分隔，**不按空格切**（名字里可能有空格）。

页面级要求：
- 列表展示来源范围、模型范围、最近使用、创建时间、到期状态、可见模型数；不展示完整密钥。
- 列表表格按 MH-SPEC-08 FR-UI-014 的 7 列布局呈现（名称与范围 / Key 掩码前缀 / 并发上限 /
  用量限制 / 创建时间 / 启用开关 / 操作）；掩码前缀只来自列表的 `prefix` 字段，查看与复制密钥
  仍按需调用 `GET /downstream-keys/{id}/secret`，列表本身不返回任何密钥。
- 签发与编辑保存前对完整草稿调用一次 preview；preview 4xx 时停止提交并展示服务端原因。
- 保存时带 `version`；409 时提示"已被别人修改，请刷新后重试"，不静默覆盖。

交互与格式补充（2026-12-18）：新签发或轮换的分发 Key 使用 `sk-` + 64 位小写十六进制字符；结果弹窗不因点击遮罩关闭，支持聚焦选中与复制。列表使用带计数的状态分段，含“已过期”独立筛选；创建时间悬浮补充最近使用与到期信息，轮换和吊销收纳到“更多”，删除保留名称确认。

性能实测（Edge 无头、60 站点/587 账号/8154 Key、生产构建）：抽屉约 0.9s 就绪，
树内 DOM 恒为 13 行，"展开全部"（约 8800 行）约 0.1s；控制台无报错。

---

## 7. 接口要求

| 方法 | 路径 | 说明 |
|---|---|---|
| GET/POST | `/api/v1/admin/downstream-keys` | 列表 / 签发（返回 secret 一次） |
| PUT | `/downstream-keys/{id}` | 更新策略（`version` 冲突 409） |
| PATCH | `/downstream-keys/{id}` | `{enabled}` 或 `{revoke:true}` |
| DELETE | `/downstream-keys/{id}` | 删除 |
| GET | `/downstream-keys/{id}/secret` | 明文（`secret_unavailable` 时 409） |
| POST | `/downstream-keys/{id}/rotate` | 轮换密钥 |
| POST | `/downstream-keys/preview` | 草稿 → visible/hidden/warnings |
| GET | `/model-catalog` | 目录快照 + version |
| GET | `/key-sources` | 来源树 + 每 Key 倍率 |

错误码：`invalid_key_policy`、`invalid_scope`、`invalid_scope_models`、`invalid_models`、
`invalid_expiry`、`invalid_state`、`key_not_found`、`key_state_conflict`、`version_conflict`、
`secret_unavailable`。详见 MH-SPEC-10 §5。

---

## 8. 数据要求

| 表 | 关键列 | 说明 |
|---|---|---|
| `downstream_keys` | `id,key_hash,policy` | `key_hash` 唯一；`policy` 为 `KeyPolicy` JSON（含 `version`） |
| `proxy_requests` | `key_id,key_name` | 请求保存签发时策略快照（`keySnapshot`），历史不被后续改策略改写 |
| `catalog`（内存） | `Facts` + `version` | 非持久化事实缓存 |

**快照不可变性**：`proxy_requests.data` 里保存 `keySnapshot`（`RateBounds` 也冻结），
因此事后修改 Key 策略**不能**改变历史请求当时的判定依据（`internal/domain/gateway.go:147-174`）。

---

## 9. 验收要点

1. 签发后完整密钥只出现一次；再查列表无密钥；`/secret` 可按策略返回或报 `secret_unavailable`。
2. `{"mode":"allow","allow":["*pro*"],"exclude":["*-flash"]}` → 可见列表只剩 `Deepseek-V4-Pro`
   （`docs/downstream-key-scope-redesign.md` §7.1 实测）。
3. 非法正则（`(?!`）→ 400，提示改用 exclude；前端在输入时即报错。
4. 只勾站点 A → 站点 A 下**新增**的账号与 Key 自动在范围内（名称规则同理）。
5. 设 `maxRate=1.0`，某 Key 倍率未知 → 该 Key 被排除且原因为 `rate_unknown`；
   倍率 1.2 → `effective_rate_above_maximum`。
6. `PUT` 带旧 `version` → 409 `version_conflict`；不带 version → 保存成功。
7. 吊销后 `PATCH enabled=true` → 409 `key_state_conflict`。
8. 预览与保存后的 `/v1/models` 名单一致；禁用 Key/模型/来源后立即从目录与预览中消失。
9. `/v1/models` 命中快照后 p95 < 2 ms（改造前 12.6 ms / 冷启 121 ms）。
10. 修改策略后，历史请求详情中的 `keySnapshot` 与 `rateBounds` 不变。

---

## 10. 差距与待确认

| 项 | 现状 | 说明 |
|---|---|---|
| 来源名称规则与 ID 的"交集"语义 | ✅ 已统一为并集 | 旧文档中"三级取交集"的说法已废弃 |
| 路由绑定（`routeIds`/`followModelPool`） | ✅ 已弃用 | 保留解码兼容，不参与授权 |
| 多实例目录一致性 | ✗ | 需 `catalog_epoch` 表；当前仅单进程 |
| 严格准入的目录缓存 | ◐ | 每 `(channel,client,upstream)` 仍查一次 |
| 人工对账释放预留 | ✗ | 未知费用保留预留，无界面释放 |
| 按 Key 的消费趋势 | ✗ | 报表维度有，趋势未做 |

---

## 11. 变更记录

| 版本 | 日期 | 变更 |
|---|---|---|
| 1.0 | 2026-12-14 | 首版：策略模型、模型/来源/倍率/限额规则、可见性与预览、边界 |
| 1.1 | 2026-12-17 | §6 页面级要求补列表表格布局与密钥展示边界（掩码前缀 + 按需查看/复制），对齐 MH-SPEC-08 FR-UI-014 |
| 1.2 | 2026-12-18 | 补分发 Key `sk-` + 64 位小写十六进制标准格式、过期独立筛选及签发/轮换的单次展示交互；同步 MH-SPEC-08 FR-UI-014 |
| 1.3 | 2026-12-18 | 列表分段筛选、创建时间列和操作布局同步 FR-UI-014。 |
| 1.4 | 2026-12-18 | FR-DK-033/034 明确服务端防抖预览与目录摘要的职责，签发/编辑改为双栏并保留完整草稿提交校验。 |
