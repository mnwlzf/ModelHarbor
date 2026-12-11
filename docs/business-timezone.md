# 业务时区（Business timezone）

更新日期：2026-12-11（北京时间）

一句话：**时刻仍存 UTC，凡是人看到的、按天聚合的，都按一个可配置的业务时区算。**

## 为什么要有这个概念

同一个"今天"在项目里曾经有四种定义，互相差几个小时：

| 口径 | 典型位置 | 结果 |
|---|---|---|
| UTC 自然日 | 账本 `billing_pending.day`、消费报表窗口 | 东八区用户的"今天"从早上 08:00 开始 |
| 硬编码 UTC+8 | 时间戳渲染、Key 到期输入 | 部署在 UTC 服务器上仍是 +8，但换时区部署就错 |
| 上游服务器的"今天" | `/usage/dashboard/stats` | `timezone=upstream-server`，与本地账本对不上 |
| 浏览器本地日 | 前端"今日"预设、日志时间列 | 换一台机器看到的日期就变了 |

后果不是显示不好看，而是**账目对不上**：页面按 UTC 今日查询、后端按 UTC 切日、上游按自己时区统计，同一笔消费在三处落在不同的一天。方案 B 用一个显式配置取代全部四种定义。

## 配置

| 变量 | 默认值 | 说明 |
|---|---|---|
| `MODELHARBOR_BUSINESS_ZONE` | `Asia/Shanghai` | IANA 时区名。启动时校验；`Local` 与未知名字直接启动失败，不做静默回退 |

- 取值必须能在 `time/tzdata`（已内嵌）里解析，例如 `Asia/Shanghai`、`UTC`、`America/New_York`。
- 默认值是 **行为变更**：升级后账本切日从 UTC 00:00 变成北京时间 00:00。想保持旧行为，显式设 `MODELHARBOR_BUSINESS_ZONE=UTC`。
- 兼容老的 `TZ` 习惯：`TZ` 只影响进程日志时间，不再影响任何一个"日"。

## 契约

单一时区来源在 `internal/bizclock`：`DayStart` / `NextDayStart` / `DayKey` / `ParseDayKey` / `Stamp` / `StampNano`。业务代码不得再自行 `time.Date(...)` 或拼 `2006-01-02`。

**存 UTC、算业务时区、显示带偏移。**

| 类别 | 规则 | 例子 |
|---|---|---|
| 时刻（`started_at`、`at`、`matched_at`、`next_at`、冷却） | SQLite 里仍是 UTC RFC3339 / Unix 秒，不随配置改变 | `2026-12-03T15:59:30Z` |
| 日键（`billing_pending.day`、`billing_tasks.day`、预算日） | `YYYY-MM-DD` 字符串，按业务时区切 | 上面那个时刻 = `2026-12-03`（北京时间 23:59:30） |
| 接口时间串 | RFC3339，带业务时区偏移 | `2026-12-03T23:59:30+08:00` |
| 页面输入 | 无时区的时间按业务时区解释 | `2027-01-01 00:00:00` → `2027-01-01T00:00:00+08:00` |

日界用日历加法（`AddDate(0, 0, 1)`）而不是加 86400 秒，因此夏令时地区的某一天是 23 或 25 小时也不会错位。

## 影响面

| 位置 | 现在的行为 |
|---|---|
| 账单补全（`internal/persistence/billing*.go`） | 任务按（账号 × 模型 × 业务日）建行；跨日界的一次请求仍在两天各建一条 |
| 上游 usage 查询（`internal/platform/usage.go`） | `start_date=end_date=业务日`，并显式带 `timezone=<业务时区>` |
| 消费报表（`internal/persistence/consumption.go`） | 窗口 `start`/`end` 是业务日；`window.timeZone` 回显配置；`generatedAt` 带偏移 |
| 探测预算与发现配额（`modelpool*.go`、`probeflow.go`） | `day` 与重置时刻都按业务日；`resetAt` = 下一个业务日零点 |
| 观测接口（`internal/httpapi/observability.go`） | 所有时间串按业务时区渲染，不再跟随进程 `time.Local` |
| 管理同步（`internal/platform/management.go`） | `/usage/dashboard/stats` 仍带 `timezone=` 参数，但该上游忽略它并返回 `timezone=upstream-server`——这条口径没有变，也不能当成日账 |
| 前端（`web/src/time.ts`） | `GET /status` 返回 `timeZone:{name,offsetMinutes,today}`，页面渲染、"今日/昨日"预设、日志日期列都按它算；浏览器时区不参与 |
| Key 到期时间（`internal/httpapi/timeparse.go`） | 无时区输入按业务时区解释，错误提示里的后缀跟着配置走（`UTC+8` / `UTC+0` / `UTC-h:mm`） |

不跟着变的：滚动 60 秒限速、冷却、TTL、重试间隔——这些都基于绝对时刻，与时区无关。

## 已知限制

- 服务端用真实 IANA 时区做日界与聚合，夏令时切换当天是 23 或 25 小时也正确。
- 前端拿到的是 `/status` 给的**当前偏移**（`offsetMinutes`），渲染与输入按这个固定偏移换算。对没有夏令时的时区（默认的 `Asia/Shanghai`、`UTC` 等）完全准确；对 `America/New_York` 这类有夏令时的时区，跨切换点的那半天会差一小时。需要精确到小时的夏令时支持时，应改用 `Intl.DateTimeFormat` 按时刻取偏移——目前没有实现，配置成有夏令时的时区请知悉这个取舍。
- 上游 `/usage/dashboard/stats` 的"今日"仍是上游服务器口径（返回 `timezone=upstream-server`），无法通过本配置改变；只有本地账本与 usage 账本跟随业务时区。

## 迁移

**存量日键不会自动重算。** 升级后：

- `billing_pending.day` / `billing_tasks.day` 的旧行是旧口径（默认部署下是 UTC 日）留下的标签，与新行混在同一列里。它们仍然是正确的"那天上游流水"分组，只是那一天的边界与新的业务日相差 8 小时。
- 消费报表按 `day` 聚合，因此历史区间的合计不变，只有"某天的边界"含义变了；跨升级日的区间会在交界处出现一次 8 小时的错位（老数据按 UTC 切、新数据按 +8 切）。
- 想完全复现旧行为：`MODELHARBOR_BUSINESS_ZONE=UTC` 重启即可，无需改数据。
- 想把历史统一到业务日：需要对 `billing_pending` 的 `matched_at`/`queued_at` 重新切日，属于一次性数据修正，不在本次改动内；建议先备份 `data/modelharbor.db` 再操作。

回滚同样只需改环境变量，代码里的存储格式没有变化（仍是 UTC 时刻 + `YYYY-MM-DD` 字符串）。

## 回归

- `internal/bizclock/bizclock_test.go`：默认 +8 的跨日、`Configure("UTC")`、`DayStart`/`NextDayStart`、非法名字与 `Local` 被拒绝。
- `internal/persistence/consumption_test.go`：窗口时区回显业务时区、时间串按偏移渲染（比较时刻而非字面量）。
- `internal/billing/incremental_test.go`：跨业务日界的请求在两天各建一条任务。
- `internal/httpapi/observability_test.go`：同一次读取在两种进程时区下输出完全一致（证明不再读 `time.Local`）。
- `internal/httpapi/probeflow_test.go`：发现额度只统计业务日内的 `probe` 车道。
- `web/tests/time.test.mjs`：切换业务时区后渲染、日键与输入跟着变；`web/tests/log-view.test.mjs`：日志"今日"从业务日零点开始。
