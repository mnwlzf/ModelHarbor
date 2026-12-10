# Sub2API 添加账号（参照 Metapi Session 连接）

站点详情 → 账号管理 → 添加账号，会为 Sub2API 打开专用 Ant Design 弹窗，非 Sub2API 平台保留原路径。

## 字段与流程

1. 当前站点只读展示。
2. 连接名称可选；留空使用上游用户名，无用户名时使用上游用户 ID。
3. Session Access Token 必填，不能填写调用 API Key；不提供用户名密码或 Cookie 登录。
4. Refresh Token 可选、加密保存，不在列表或响应回显。
5. `token_expires_at` 可选，单位是毫秒时间戳。
6. 点击“验证 Token”：用管理凭证读取 `/api/v1/auth/me`，返回安全身份、余额与状态；不会创建账号或读取模型目录。
7. 验证成功后添加，后端再次验证，创建账号并同步用户、消费、分组与 Key 元数据；Token 有效不保证初始化所有接口都有权限，初始化失败仍返回已创建 ID 和警告，避免前端重复创建。
8. 导入新 Key 后持久化进入独立快速首次检测队列，目录获取与基础模型探测异步执行，不阻塞账号连接响应；只有对应 Key、模型、协议探测成功后才进入自动路由。它不占用常规探测的访问门和次数配额，但仍有独立同源间隔、首次检测上限、有效余额确认、Key/账号/站点启用及凭据检查。首次队列与普通后台任务共享持久化 lease，同一 Key/模型/协议不重复请求。`skipModelFetch` 跳过本次快速首检队列，但已有自动维护配置的 Key 仍按常规计划运行；不会跳过 Session 验证和管理快照同步。

Refresh Token 托管续期是管理认证流程，不是调用 Key 更新。参考 Metapi 独立后台检查：已启用且绑定用户的 Sub2API 账号每分钟检查一次，已知到期时间提前 120 秒续期；首次未填到期时间但已提供 Refresh Token 时视为待刷新，成功后自动补齐。未填 Refresh Token 也可添加和使用 Access Token，但不能凭空生成刷新凭证；失效时提示重新登录并手动补录。

预刷新失败保留旧凭证，若当前 Access Token 仍可用则继续操作，不会仅因 Refresh Token 失败停用账号。401 时只有存在有效托管条件才尝试一次刷新；失败状态和重试时间持久化，退避从 5 分钟指数增长至最长 6 小时，避免每分钟冲击上游。新凭证身份须与绑定用户一致并通过双凭证 CAS 保存。上游签发的是一整套凭证，“同步与设置”与金额数据页的凭证更新一次提交 Access Token 与配套 Refresh Token：验证为同一上游用户时两者在同一事务写入并绑定该身份，托管续期继续；只提交 Access Token 会清除旧 Refresh Token，托管续期随之失效；Access Token 不变时可在同一表单补录新的 Refresh Token。新 Access Token 无法验证上游身份时整套拒绝（`credential_set_unverified`），不写入任何一半；“托管续期”表单仍可只补录 Refresh Token，空字段保留原值，关闭托管需显式确认。

托管续期与管理数据自动同步分开：保存 Refresh Token 即具备进程内后台续期条件；消费/分组等管理数据同步始终开启，只有间隔可配（默认 15 分钟，另加 0–5 分钟抖动）。服务停止时不运行，不新增系统计划任务，不更改系统环境。

## API

- `POST /api/v1/admin/sites/{id}/accounts/verify`：`{accessToken}` → 安全 `{id,username,balance,status}`。
- `POST /api/v1/admin/sites/{id}/accounts/connect`：`{name?,accessToken,refreshToken?,tokenExpiresAt?,skipModelFetch?}` → `{id,initialized,modelInitialization,warning?}`；`initialized` 仅表示管理快照成功，`modelInitialization` 为 `background_first_check` 或 `skipped_first_check`，不伪装为已经完成探测。
- `GET /api/v1/admin/accounts/{id}/session`：安全续期状态、最后成功/尝试时间、脱敏错误、失败次数及下次重试时间，不显示凭证。
- `PUT /api/v1/admin/accounts/{id}/session`：验证当前 Access Token 身份后补录 `{refreshToken?,tokenExpiresAt?,clearRefreshToken?}`，空值不清除。
- `PUT /api/v1/admin/accounts/{id}` 与 `PUT /api/v1/admin/accounts/{id}/credential`：整套更新 `{accessToken,refreshToken?,tokenExpiresAt?}`（`PUT /accounts/{id}` 另需 `name`）→ `{ok,refreshToken}`；`refreshToken` 为 `stored`（已保存配套 Refresh Token）/`cleared`（只换了 Access Token，旧 Refresh Token 已清除）/`unchanged`（Access Token 未变）。
- `POST /api/v1/admin/accounts/{id}/session/refresh`：手动尝试一次续期，仍遵守退避；需要重新认证或尚在退避时返回明确提示。

本轮不新增 New API 登录/刷新适配，不开发 Sub2API admin OAuth 资源账号，也不声称覆盖 Metapi 全部连接类型。
