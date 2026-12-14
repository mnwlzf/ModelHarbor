# DEC-006 M0 数据访问层：手写 SQL 与 schema_migrations，ent 迁移后置

- 状态：已采纳（临时偏离 DEC-002；M1 恢复 DEC-002 实施后关闭本条）
- 日期：2026-12-14
- 影响需求：FR-DB-001~016、FR-LIB-003
- 背景：M0 主链路在独立 worktree 中以 Go 单二进制 + SQLite 落地，持久层采用手写 SQL 与 `schema_migrations` 版本守卫，并通过 e2e/smoke 验证；本地另一条并行线只完成了 ent + chi 骨架与选型文档，尚未实现业务持久层。合并时两者冲突，必须明确 M0 用哪套数据访问实现，且不能把“不手写 SQL”这条规范静默标成已满足。
- 决策：M0 保留手写 SQL 持久层（SQL 文本仅限 `internal/persistence`，参数化查询），以 DEC-002 的 ent + 迁移工具作为 M1 目标形态；本条只豁免 M0，FR-DB-001/002/011/016 在 MH-SPEC-11 仍标 ✗ 并登记 GAP-28，`scripts/check-no-raw-sql.mjs` 当前不通过，不纳入 CI 门禁，直到 ent 迁移完成。
- 与参考实现的差异：参考实现同样手写 SQL。本决策不是照搬参考实现，而是 M0 的范围取舍；目标形态仍按 DEC-002 不手写 SQL。
- 备选方案：
  1. M0 先把 worktree 的持久层改写为 ent 再合并：与 DEC-002 一致，但工作量大，需要重写全部持久层并重跑 e2e/smoke，主链路交付被拖慢。
  2. 丢弃 M0 实现、只保留本地 ent 骨架：没有可运行的主链路，e2e 无从验证。
  3. 永久放弃 ent 并把 DEC-002 标为已废弃：与需求方此前“数据库部分不要手写 SQL”的要求相反，应作为独立决策另行讨论，不在本次合并中顺带决定。
- 后果：
  - M0 期间 `internal/` 存在手写 SQL，FR-DB-001/002/011/016 不满足；`check-no-raw-sql.mjs` 失败是已知缺口，不是回归。
  - 迁移仍由手写版本守卫完成，schema 变更需要人工对齐；M1 迁移 ent 时需补迁移文件与回归测试。
  - SQLite 参数（WAL、busy_timeout、foreign_keys）与纯 Go 驱动仍满足 FR-DB-008 与 FR-LIB-009。
- 验证：`.\scripts\verify.ps1`（build/vet/test 通过）、`.\scripts\e2e.ps1` 与 `.\scripts\smoke.ps1` 主链路通过、`node scripts/check-spec.mjs --code internal` 通过；`node scripts/check-no-raw-sql.mjs` 在 M0 预期失败（GAP-28 的可见证据）。
