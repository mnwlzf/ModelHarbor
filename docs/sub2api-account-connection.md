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
8. “跳过模型目录初始化”只跳过 `/v1/models`，不跳过 Session 验证、余额/分组/Key 同步。默认读取 Key 模型目录但不会开启新模型、重建路由或产生付费模型调用。

Refresh Token 托管续期是管理认证流程，不是调用 Key 更新。到期前 30 秒或管理请求返回 401 时尝试一次刷新，校验新凭证身份和原绑定一致后原子保存 Access/Refresh Token；失败保留旧凭证，同一账号同步互斥。手动轮换 Access Token 会清除原 refresh 绑定，避免旧 Refresh Token 覆盖新账号身份。未提供到期时间则按 401 触发，不靠未验证的 JWT 字段认定身份。

后台自动同步仍需账号“同步与设置”显式开启；未开启时只有手动请求会触发续期。不新增系统计划任务，不更改系统环境。

## API

- `POST /api/v1/admin/sites/{id}/accounts/verify`：`{accessToken}` → 安全 `{id,username,balance,status}`。
- `POST /api/v1/admin/sites/{id}/accounts/connect`：`{name?,accessToken,refreshToken?,tokenExpiresAt?,skipModelFetch?}` → `{id,initialized,warning?}`。
- `GET /api/v1/admin/accounts/{id}/session`：只显示 `hasRefreshToken,tokenExpiresAt,upstreamUserId`，不显示凭证。

本轮不新增 New API 登录/刷新适配，不开发 Sub2API admin OAuth 资源账号，也不声称覆盖 Metapi 全部连接类型。
