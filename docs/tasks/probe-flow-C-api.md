# 任务 C：探测流程查询 API（overview / matrix / timeline / 事件详情 / CSV 导出）

> **先读 [`docs/probe-flow-contract.md`](../probe-flow-contract.md)**，§5 的响应结构是硬契约，字段名与嵌套层级必须逐字一致（D 组按它开发前端）。

## 目标

把 B 组落库的事件/决策，以及 A 组的调度状态，暴露成 5 个只读接口，供「探测流程」页面消费。

## 写域（不得越界）

```
internal/httpapi/probeflow.go   ← 新建（全部实现）
internal/httpapi/server.go      ← 仅注册路由
```

**不得修改**：`internal/persistence/**`（如需新查询，直接在 `probeflow.go` 里用 `s.Store.DB` 写 SQL；若确实需要 store 层函数，先在提交信息里说明，等 B/A 组合并后再补）、`web/**`。

## 接口清单（契约 §5）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/v1/admin/probe-flow/overview` | 每 Key 一行：档位、队列、今日用量、速率、阻塞原因、下次动作、近 1 小时三色统计 |
| GET | `/api/v1/admin/probe-flow/matrix?siteId=` | 行=模型、列=账号；每格状态与失败原因 |
| GET | `/api/v1/admin/probe-flow/timeline` | events + decisions 合并按 `at` 倒序，`kind` 区分 |
| GET | `/api/v1/admin/probe-flow/events/{id}` | 单条事件全字段 + `detail` |
| GET | `/api/v1/admin/probe-flow/export` | 同 timeline 参数，返回 CSV（UTF-8 BOM） |

### 通用要求

- 鉴权：与其它 `/api/v1/admin/*` 一致（走现有 admin 中间件）
- 时间参数：`from`/`to` 用 RFC3339；非法格式返回 400 `invalid_time`
- `limit`：默认 200，上限 1000，超上限**截断**而非报错
- 空数据必须返回 `[]`，**不得返回 `null`**
- 所有面向界面的枚举（`tier`/`status`/`failure_class`/`reason`）同时返回中文文案字段（`reasonText`/`errorText`/`tierText`），映射表见契约 §6
- 表尚未创建时（B 组未合并）不得 panic：捕获 `sql.ErrNoRows`/无表错误，返回空数组

### overview 的关键推导

`blockedBy` 取该 Key **最近一条** `model_pool_probe_decisions` 的 `reason`（若 `decision != skipped` 则为空）；`queueLen` 统计该 Key 下 `next_at <= now` 或 overdue 的探测行；`discoveryUsed`/`revalidationToday` 从 `model_pool_visits` 按 `kind` 聚合当日。

## 验收

```bash
go test ./internal/httpapi -count=1
go vet ./...
```

必须新增的测试：

1. **空库**：5 个接口都返回 200，数组为空 `[]`（不是 null）
2. **契约字段**：overview 至少断言 `keys[].tokenId/tier/queueLen/nextActionAt/blockedByText` 存在；timeline 断言 `kind` 取值 ∈ {event, decision}
3. **参数校验**：`from=abc` → 400；`limit=99999` → 截断到 1000 且 200
4. **中文映射**：`reason=budget_rate` 时 `reasonText` 必须是「同站点速率上限，已排队」，不得是英文 key
5. **导出**：`export` 返回 `text/csv` 且首字节为 BOM

## 约束

- 只读接口，不写任何表
- 不向真实上游发起请求
- 提交信息：`feat(接口): 组C 探测流程查询 API`
