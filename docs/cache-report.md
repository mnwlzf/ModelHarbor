# 缓存与复用（上游账单的缓存成效报表）

「缓存与复用」页回答一个问题：**这段时间的提示侧 token 有多少是缓存命中，缓存本身花了多少钱，相比按输入价付费省了多少。**

它和「金额与消费」读同一份上游账本（`billing_pending` 的已对账行），窗口与筛选也完全一致，所以两页可以逐行对照：钱页看"花了多少"，本页看"其中缓存起了多大作用"。打开页面只查本地数据库，不发起任何上游请求。

## 为什么会有这一页

金额页已经给出缓存读/写的 token 与费用，但它们是"账单的一部分"，不是"缓存的效果"。要判断缓存策略值不值，需要把三件事放在一起看：

1. **命中率**：提示侧有多少 token 直接命中；
2. **方向构成**：命中 / 写入 / 未命中各占多少、各自单价是多少；
3. **净收益**：命中省下的钱减去写入溢价，按站点 / 账号 / Key 拆开看谁在赚、谁在亏。

## 数据来源

| 来源 | 用途 |
|---|---|
| `billing_pending` | 已对账账单行的 token 四段（输入/输出/缓存读/缓存写）与费用五段（输入/输出/缓存读/缓存写/标准费用） |
| `proxy_requests` / `proxy_attempts` | 关联下游请求、分发 Key、账号与上游 Key |
| `sites` / `accounts` / `account_tokens` / `downstream_keys` | 展示名称；软删除后仍可显示历史行 |
| `billing_tasks` / `billing_gates` | 与金额页同一份补账新鲜度与暂停原因 |

金额仍是十进制字符串，在 `internal/persistence` 里用 `math/big.Rat` 精确相加，中途不经过 float。

## 口径

命中率的公式与 Sub2API 渠道监控（`channel_monitor_v2`）一致：

```
命中率 = 缓存读 token ÷ (未命中输入 token + 缓存写 token + 缓存读 token)
```

- **分母是提示侧三段 token**。输出 token 不可能来自缓存，计入分母只会稀释命中率，所以永远不进分母。
- 三段 token 互斥，相加就是 `prompt`；页面直接显示 `prompt`，不让人自己凑。
- **分母为 0 时是未知，不是 0%**：一条字段没报的账单、一个没有业务流量的站点，都显示 `—`。
- 写入率 / 未命中率用同一个分母；读写比 = 缓存读 ÷ 缓存写，没有写入时是 `—`。

### 净收益怎么算

缓存的价值必须抵消"写入比普通输入更贵"这件事。页面按**每条账单自己的**输入单价折算，不套本地价目表、不做跨模型平均：

```
输入单价        = input_cost ÷ input_tokens           （同一条账单）
命中省下        = 缓存读 × 输入单价 − cache_read_cost
写入溢价        = cache_creation_cost − 缓存写 × 输入单价
净收益          = 命中省下 − 写入溢价
```

三条硬规则：

1. **只用本行价格。** 不同模型、不同分组的价目混在一张表里时，按组内的混合单价折算会得出一个谁都没有付过的数。逐行折算后精确相加，才是账单真值。
2. **缺一项就不算。** 没有输入 token（100% 命中）、或上游没报输入单价 / 两段缓存费用时，这一行不参与收益计算；卡片写出参与条数（`savingsRows`）与未计入条数。
3. **负收益保留负号。** 写入多、命中少时净收益为负，表示缓存反而更贵；页面显示 `-$0.42`，不会截成 0。金额是**标准费用（倍率前）**口径，与金额页的四段费用同源。

### 计数字段

| 字段 | 含义 |
|---|---|
| `matched` | 已对账且拿到上游金额的账单行数（一次上游尝试算一行），与金额页 `matched` 同义 |
| `unpriced` | 已对账但上游没给金额的行；token 仍计入，金额保持未知 |
| `pending` / `unknown` / `notApplicable` | 待补账 / 无法对账 / 明确不计费；三者都不贡献 token 与金额 |
| `unreported` | 已对账但没有完整报出提示侧三段 token 的行；已知 token 仍计入，页面单独披露 |
| `savingsRows` | 参与净收益折算的行数 |

`matched` 是拿到金额的已结清行；`unpriced` 是已结清但没有金额的行，token 照算、金额未知，因此覆盖度把它算作未覆盖。`pending` 与 `unknown` 既没有 token 也没有金额，只用来算覆盖度。

## 时间窗口与筛选

- 日账按**业务时区的自然日**划分（默认 `Asia/Shanghai`，见 [business-timezone.md](business-timezone.md)），与金额页、上游 usage 查询同一个口径；存储仍是 UTC 时刻。
- 默认近 7 天；最长 31 天，且不早于今日前 30 天。
- 筛选：`siteId` / `accountId` / `tokenId` / `keyId` / `model`，与金额页同名同义。换站点会清掉账号与上游 Key，换账号会清掉上游 Key（保留越权筛选只会查出空结果）。

## API

### `GET /api/v1/admin/cache`

| 参数 | 说明 |
|---|---|
| `start` / `end` | `YYYY-MM-DD`（业务时区），默认今日；`start ≤ end`、不晚于今日、跨度 ≤ 31 天 |
| `siteId` / `accountId` / `tokenId` / `keyId` | 正整数，按归属过滤 |
| `model` | 上游模型名精确匹配 |

返回 `CacheReport`：

- `window`、`freshness`、`generatedAt`：与金额页同构；`freshness` 用于提示补账延迟与暂停；
- `totals`：整段窗口的缓存统计；
- `days[]`：窗口内每一天一行（没有已对账账单的日期保留空行，`state` 为 `empty`/`partial`/`today`/`settled`），供趋势图；
- `sites[]` / `accounts[]` / `tokens[]` / `keys[]` / `models[]`：五个维度，每行都带 `kind`、名称、父子名称与四个 id，可按行继续筛选。

每个统计对象（`totals`、`days[]`、各维度行）带同一组字段：

| 字段 | 说明 |
|---|---|
| `input` / `cacheRead` / `cacheCreation` / `output` | 四段 token |
| `prompt` | `input + cacheRead + cacheCreation`（命中率分母） |
| `inputCostUsd` / `outputCostUsd` / `cacheReadCostUsd` / `cacheCreationCostUsd` | 四段费用，可空 |
| `cacheCostUsd` | 缓存读 + 缓存写，任一段缺失时按已有段求和 |
| `listedCostUsd` | 标准费用（倍率前） |
| `grossSavedUsd` / `writePremiumUsd` / `netSavedUsd` | 命中省下 / 写入溢价 / 净收益；不可折算时为 `null` |
| `savingsRows` | 参与折算的行数 |

**后端不返回百分比**：命中率是 `cacheRead / prompt` 两个整数的比，由 `web/src/cache.ts` 统一求值，避免"百分比"和它依据的计数各算一遍。取整方式为向下截断（`99.96%` 显示 `99.9%`，不会把一条未命中的窗口画成 100%）。

错误：`invalid_range`（日期非法/越界）、`invalid_filter`（ID 非正整数）——与金额页同一套码与文案。

## 页面

- 「用量与费用」分组下的独立入口 `/cache`，与「请求日志」「金额与消费」平级。
- 五张统计卡：缓存命中率、提示侧 token、缓存净收益、缓存花费、数据覆盖；每张卡都写明分子/分母、口径与未知的处理方式。
- 页头「对照金额」把当前窗口原样带到金额页（`/cost?costStart=…&costEnd=…`），两页看的是同一段账。
- 「缓存方向构成」：命中 / 写入 / 未命中三段比例条 + 四方向明细（含混合单价、相对输入单价的倍数、费用、占提示侧比例），输出单列且注明"不计入"。
- 「每日缓存趋势」：柱高是提示侧 token，自下而上为命中 / 写入 / 未命中（同一比例尺），顶部数字是当日命中率；没有已对账账单的日期画斜纹而不是 0 高度，点某天把窗口切到当天。
- 「维度拆分」：站点 / 账号 / 上游 Key / 分发 Key / 模型五个页签，每行给命中率、读写比、缓存费用、净收益、账单状态与"筛选"按钮。
- 所有筛选写在 URL 上并加 `cache` 前缀（`cachePreset`、`cacheStart`、`cacheEnd`、`cacheSiteId`、`cacheAccountId`、`cacheTokenId`、`cacheKeyId`、`cacheModel`、`cacheDim`），刷新与分享都不丢现场，也不会和金额页、请求页的同名参数互相覆盖。
- 页头按统一节律显示「更新于 HH:mm:ss · 每 30 秒」（`web/src/refresh.ts`）。

## 边界（有意不做）

1. **不导入缓存写入的 TTL 档位。** Sub2API 的 usage_logs 另有 `cache_creation_5m/30m/1h/12h_tokens` 分档，ModelHarbor 目前只导入四段 token 与五段费用，因此本页只能给「缓存写」一个方向。需要分档时先补采集、补列、补页面，不用估算替代。
2. **不把探测调用算进来。** 探测多为首次请求、几乎没有可复用前缀，混入会把命中率压成噪声；探测费用仍在金额页的探测口径里单独列出。
3. **不用本地价格表推算。** 页面只做"同一行账单内部"的折算（该行输入单价），不引入任何未在上游账单里出现过的价格；金额不写回、不冲抵额度与预占。
4. **不做本地观测与上游账单的对账差。** 本页口径是上游账单；下游 usage 与账单的差异属于请求详情与金额页的职责。

## 验证

- `internal/persistence/cache_report_test.go`：逐行单价折算（两个不同输入单价的模型合在一个窗口，净收益按各自单价相加）、未知字段不读成 0（无提示侧字段的行计入 `unreported`、收益为 `null`）、已对账无金额的行保留 token、维度分组与筛选、窗口校验。
- `internal/httpapi/cache_test.go`：未认证 401、非法窗口/ID 400、正常返回结构与名称、凭据不泄漏、读取不触发上游调用。
- `web/tests/cache.test.mjs`：命中率分母只含提示侧、分母为 0 是 `—` 而不是 0%、百分比向下截断、四方向互斥且合计等于提示侧 + 输出、单价与相对倍数、负收益负号位置、费用占比缺失保持未知、页面只读本地接口、筛选命名空间与业务日滚动。
- `acceptance/cases/api/cache.yaml`：接口形状与非法窗口 → `invalid_range`。
