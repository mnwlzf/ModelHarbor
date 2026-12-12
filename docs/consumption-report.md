# 金额数据（上游账单报表）

「金额数据」页回答一个问题：**这段时间上游实际收了我们多少钱，账目是否已经补齐。**

它只读本地已对账的账目，不发起任何上游请求；美元账单与本地记账单位的额度/预占是两套账，互不冲抵。

## 数据来源

| 来源 | 用途 |
|---|---|
| `billing_pending` | 每条上游日志行的对账状态与金额（`billing` JSON 列，`domain.UpstreamBilling`） |
| `proxy_requests` / `proxy_attempts` | 关联下游请求、分发 Key、账号与上游 Key |
| `sites` / `accounts` / `account_tokens` / `downstream_keys` | 展示名称；软删除后仍可显示历史行 |
| `billing_tasks` / `billing_gates` | 采集心跳、下次查询时间与暂停状态（已删除账号留下的门不计入暂停数） |

金额字段为上游 `actual_cost`（实际计费）与 `total_cost`（标准费用），以及构成标准费用的四段 `input_cost` / `output_cost` / `cache_read_cost` / `cache_creation_cost` 和该行 `rate_multiplier`，由 `internal/platform/usage.go` 以十进制字符串读入，中途不经过 float。

## 口径

| 概念 | 含义 |
|---|---|
| 实际消费 `actualUsd` | 已对账**业务**账单的 `actual_cost` 之和；未取到金额时保持未知 |
| 标准费用 `listedUsd` | 同上账单的 `total_cost` 之和，仅作对照 |
| 探测消耗 `probe` | 模型池探测被上游扣掉的费用与 token；`calls` 为探测次数，`unpriced` 为命中账本以外、只有 token 没有金额的条数 |
| 合计 `combinedActualUsd` / `combinedListedUsd` | 业务 + 探测，**页头「实际消费」用的就是它**；恒等式：`combined = actualUsd + probe.actualUsd` |
| 分段费用 `inputCostUsd` 等 | 四段上游计价之和，与标准费用同源；任一行缺该段时保持未知，不补 0 |
| 倍率 `rateMultiplier` | 该行上游分组倍率；请求级只在所有尝试倍率一致时展示 |
| 恒等式 | 四段之和 = 业务标准费用，业务标准费用 × 倍率 = 业务实际费用；不一致时行级标 `costCheck`（`components_mismatch` / `rate_mismatch`），金额照原样展示 |
| 已对账 `matched` | 拿到上游金额的**业务**日志行数（一次上游尝试算一行）；探测不计入 |
| 下游请求 `requests` | 上述行去重后的下游请求数；探测不是下游请求，不计入 |
| 待补账 `pending` | 本地已有请求、上游日志尚未入账；探测不进补账队列 |
| 无法对账 `unknown` | `expired`/`unmatchable`/`detached`，以及即使 `matched` 也缺金额的行 |
| 无需对账 `notApplicable` | 上游明确判定不计费；按定义贡献 0，不计入金额合计，也不计入 `matched`，更不进 `coverage` 的分母 |
| `quotaDerived` | 其中由额度换算得到的行数，页面单独标注，避免被当成精确美元扣费 |

四类硬规则：

1. **未知不等于 0。** 一条金额都没有时 `actualUsd` 为 `null`，接口返回 `null`，页面显示 `—`；只有真实上游金额才会显示 `$0.00`。探测同理：没命中账本时只计 token，`probe.actualUsd` 为 `null`，页面写「金额待对账」。
2. **不估算。** 不用本地价格表推算上游账单，也不把本地预占当作实际消费。
3. **不写回。** 报表不修改额度、预占、预算或路由，仅展示。
4. **口径写在卡上。** 探测并入的是**金额**合计：请求数、数据覆盖、待补账、倍率恒等式仍是业务口径，卡片注解与悬浮说明逐项写清，避免「合计涨了但请求数没涨」被读成漏账。

探测消耗来自 `model_pool_probe_events`：`cost_usd` 是对账 worker 命中上游账本后写回的实报金额，`rate_multiplier` 用来反推倍率前的标准费用（缺倍率时标准费用按实报金额计）。探测与业务共用同一份 `billing_ledger`（`client:<id>`），因此两边的金额可以相加；但探测没有 `billing_pending` 行，也不属于任何下游 Key——**按分发 Key 过滤时探测整段不参与**，否则会把别处发生的花费记到这个 Key 名下。

金额聚合使用 `math/big.Rat` 精确相加，输出 `FloatString(18)` 后再裁剪尾零，因此 `0.0002663967 + 0.0000000001` 得到 `0.0002663968` 而不是浮点近似值。极小的非零金额在 6 位小数下显示为 `<$0.000001`，不会退化成 `$0.00`。

## 时间窗口

- 日账按 **业务时区的自然日** 划分（默认 `Asia/Shanghai`，见 [business-timezone.md](business-timezone.md)），与上游 usage 查询时带的 `timezone` 参数同一个口径；存储仍是 UTC 时刻。
- 默认范围为业务时区今日；最长 31 天，且不早于今日前 30 天。
- 服务端每 10 秒推进一次补账扫描，单个账号/模型/日的作用域目标为 **≤ 5 分钟**补全。分页之间至少间隔 1 分钟并带抖动，并受同源小时预算与上游限流约束，因此高峰期可能超过 5 分钟；页面以"最近补账时间""最久待补账""下次查询"如实展示，而不是承诺固定延迟。

## API

### `GET /api/v1/admin/consumption`

| 参数 | 说明 |
|---|---|
| `start` / `end` | `YYYY-MM-DD`（业务时区，默认 `Asia/Shanghai`），默认今日；`start ≤ end`、不晚于今日、跨度 ≤ 31 天 |
| `siteId` / `accountId` / `tokenId` / `keyId` | 正整数，按归属过滤 |
| `model` | 上游模型名精确匹配 |

返回 `ConsumptionReport`：`window`、`totals`、`freshness`、`days[]`、`models[]`、`sites[]`、`accounts[]`、`tokens[]`、`keys[]`、`generatedAt`。每日状态为 `settled`（已结清）、`partial`（存在待补账/无法对账）、`empty`（无记录）、`today`（今日，仍在变化）；只有探测花费、没有业务请求的一天不是 `empty`，因为上游确实扣了钱。

`totals`、`days[]` 与各维度行都带同一组字段：业务口径的 `actualUsd`/`listedUsd`/`matched`/`pending`/`unknown`/`notApplicable`/`requests`，探测口径的 `probe{actualUsd,listedUsd,calls,unpriced,input,output,cacheRead,cacheCreation}`，以及两者相加的 `combinedActualUsd`/`combinedListedUsd`。分段费用四段只有业务段（探测没有分段成本），所以「四段之和 = 业务标准费用」，而不是 `combinedListedUsd`。`keyId` 过滤时 `probe` 全为 0：探测不归属任何下游 Key。

探测事件的读取走 `model_pool_probe_events`，按业务日聚合（`started_at` 换业务时区取日键），模型名统一折成小写以便和账本行合到同一行。

错误：`invalid_range`（日期非法/越界）、`invalid_filter`（ID 非正整数）。

### `GET /api/v1/admin/consumption/records`

同上过滤参数，外加 `page`（默认 1）、`pageSize`（默认 20，最大 100），按 `day DESC, matched_at DESC, queued_at DESC, request_id DESC, sequence DESC` 排序。用于明细表与按请求核对。错误：`invalid_pagination`。

两个接口都要求管理员令牌，且只访问本地数据库——`billing_reads` 不增加，这是回归测试的断言之一。

## 页面

- 页面默认打开 **近 7 天**（业务时区）：浏览器与服务器不同区时，"今日"按服务端配置算，预设标签直接写上时区名；预设仍可切回今日/昨日/近 30 天/自定义。预设只写预设名，起止日每次按今天的业务日重算，跨零点自动滚动；只有「自定义」才把具体日期写进 URL。
- 页面顺序就是读的顺序：口径提示 → 查询范围 → 结论 → 趋势与构成 → 补账与花费集中度 → 维度 → 明细 → 口径全文。
- 查询范围是一张带字段名的筛选卡：时间范围、站点、账号、模型（上游名称）、分发 Key 各占一格，自定义时多出起止日期；生效条件在下方逐个列成可关闭标签（去掉站点会一并清掉账号与上游 Key），右侧写出「窗口起止 · 天数 · 时区」与账单条数。
- 顶部统计卡（`components/StatGrid.tsx`）五条：第一条「实际消费」是主卡（占两列、字号更大、带业务/探测比例条），后四条「其中探测消耗」「标准费用」「下游请求」「数据覆盖」是它的旁证。实际消费与下游请求额外显示 **与上一等长周期的增减**（也用合计口径）：上一周期紧邻当前窗口之前、长度相同；若它会越出后端 31 天可用范围（例如「近 30 天」），则不显示增减，而不是拿残缺区间冒充上期。增减只影响注解，不参与任何合计。
- 左栏是趋势与构成。每日实际消费：柱高按合计（业务 + 探测）画、柱内按同一比例堆叠成业务与探测两段，缺口日期画斜纹而不是 0 高度，点击某天把范围切到当天；卡片顶部给本期合计、日均（只按拿到金额的天数算）与最高单日，悬浮给四段费用、请求数与探测条数。窗口超过两周时列变窄，只留日期与状态点，数值收进悬浮。费用构成只画业务四段（探测在上游只有实报总额，没有分段成本）：一条四段比例条 + 四个数值格，脚注给出「四段之和 = 标准费用，× 倍率 = 实际费用」与「合计 = 业务 + 探测」两个等式。
- 右栏是补账与花费集中度。补账与采集：状态标签 + 最近补账、采集心跳、最久待补账（分钟）、下次查询、目标延迟、待补账行，暂停时写出具体原因。花费 Top 5（按模型）：名称 + 占比条 + 合计金额，点击即按该模型筛选，与维度表的「筛选」按钮落到同一个 URL 条件。
- 维度拆分：模型 / 站点 / 账号 / 上游 Key / 分发 Key 五张表，可按行继续筛选；金额、占比与排序都按合计，实际费用列带一条占比条，含探测的行会额外标出探测次数与金额；四段构成收成一格（两列小格），不再单独铺四列；表尾有合计行，与窗口合计当场核对。
- 模型与分发 Key 的下拉选项取自报表本身，因此上游已删除、但账目里仍有记录的对象仍可筛选；站点/账号下拉来自管理接口的完整配置列表。
- 账单明细：分页表，时间、模型、站点/账号/上游 Key、实际费用、标准费用、四段构成、倍率、用量/缓存、对账状态与关联；金额列右对齐，四段构成同样收成一格。**关联列的下游请求 ID 是到「请求日志」页面的深链接**（`/requests?q=<requestId>`），从一条账单可以直接跳到产生它的那次请求。
- 所有筛选都写在 URL 上，并统一加 `cost` 前缀（`costPreset`、`costStart`、`costEnd`、`costSiteId`、`costAccountId`、`costTokenId`、`costKeyId`、`costModel`、`costPage`、`costDim`）：金额页现在是独立页面，`cost` 前缀仍然保留——它让「站点 + 日期 + 页码」的现场可以整段分享、刷新不丢，也避免与请求日志（`/requests`）的筛选参数同名。
- 前 30 秒自动刷新一次；页面的所有筛选都带进 API 参数，不依赖前端二次计算（上一周期是另一次同构请求，两段窗口各算各的，绝不合并）。

## 迁移

`migrateConsumption` 在 `Open` 中执行：

- 新增 `billing_pending.matched_at INTEGER NOT NULL DEFAULT 0`，用于"最近补账时间"与明细排序；
- 新增 `billing_pending(day,status)` 索引；
- 以 `schema_migrations` 中的 `consumption_matched_at_v1` 为守卫，从 `billing.matchedAt` 回填旧行的 `matched_at`，只执行一次。

补账匹配路径同时写入 `matched_at`，因此新数据无需回填。

## 验证

- `internal/persistence/consumption_test.go`：精确十进制求和（含 `quota_derived` 与极小值）、待补账不参与合计且金额保持 `null`、显式拒绝不计入已对账、维度与过滤、分页排序、补账新鲜度（心跳/暂停/下次查询）、窗口校验、`matched_at` 回填幂等。
- `internal/persistence/consumption_probe_test.go`：探测金额并入合计而业务金额不变、未命中探测只计 token（不按 0）、按分发 Key 过滤时探测整段不参与、模型名大小写合并成一行、只有探测的一天不算 `empty`、维度合计与窗口合计一致、探测按业务日切分（本地零点前后一分钟分属两天）。
- `internal/httpapi/consumption_test.go`：未认证 401、非法范围/ID/分页 400、正常返回结构与名称、凭据不泄漏、读取不触发上游调用。
- `web/tests/consumption.test.mjs`：金额格式化不丢精度、未知金额显示 `—`、极小值显示为界、覆盖度把待补账/无法对账算作未覆盖、业务时区预设、页面只调用本地管理接口、探测文案与合计拆分、按 Key 过滤的说明。
- `web/tests/overview.test.mjs`：概览柱子与金额页同口径（优先 `combinedActualUsd`）。
