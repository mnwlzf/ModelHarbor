# QQ 发信渠道（NapCat）

本模块独立于站点、路由和日志采集。使用 NapCat 提供的 **OneBot v11 正向 HTTP 服务**，不直接登录 QQ，不依赖 NapCat 本地源码。默认关闭，启动时不探测、不发消息；不接收 QQ 消息、不扫描局域网、不启动 NapCat。

## 配置

先自行部署 NapCat 并登录 QQ，在 OneBot 网络配置中开启 HTTP 服务，配置访问令牌。不要把 HTTP API 无鉴权暴露到公网。ModelHarbor 与 NapCat 在同机时推荐仅监听回环地址；容器内的 `127.0.0.1` 指容器自身，请配置实际可达地址。

```powershell
$env:MODELHARBOR_NAPCAT_URL = 'http://127.0.0.1:3000'
$env:MODELHARBOR_NAPCAT_TOKEN = '<NapCat HTTP access token>'
.\scripts\go.ps1 run ./cmd/modelharbor
```

- URL 留空即关闭；修改环境变量后重启服务。
- 令牌仅通过 `Authorization: Bearer ...` 发送，不放在 URL，也不通过管理接口返回；不要提交真实令牌。
- URL 支持明确指定的 HTTP(S) 本机/内网服务及路径前缀，禁止 URL 内凭证、查询参数和片段，不跟随重定向。HTTP 仅应在可信网络使用。
- 不持久化 NapCat 配置到数据库；此阶段不提供设置页面、默认收件人或自动通知开关。
- 单次 HTTP 请求超时 10 秒；发现接口整体超时 15 秒；响应上限 4 MiB。

## 独立发现能力（无发信副作用）

管理接口沿用管理员 Bearer 令牌鉴权。它与 NapCat 的 access token 是两个不同令牌。

```powershell
$adminToken = (Get-Content ./data/admin.token -Raw).Trim()
$headers = @{ Authorization = "Bearer $adminToken" }
Invoke-RestMethod 'http://127.0.0.1:18080/api/v1/admin/qqbot' -Headers $headers
Invoke-RestMethod 'http://127.0.0.1:18080/api/v1/admin/qqbot/discover' -Method Post -Headers $headers
```

- `GET /api/v1/admin/qqbot`：仅返回 enabled、provider、transport；enabled 表示已配置，**不表示当前在线**。
- `POST /api/v1/admin/qqbot/discover`：依次调用 `get_login_info`、`get_friend_list`、`get_group_list`，返回 `account`、`friends`、`groups`，供后续选择发送目标。任一调用失败则整体失败，不返回误导性的部分结果。不缓存列表，不修改业务数据。
- 未配置时发现返回 HTTP 409；上游失败返回 HTTP 502，且不泄露上游原始报错。

## 业务代码直接调用

```go
bot, err := qqbot.New(cfg.NapCatURL, cfg.NapCatToken)
if err != nil {
    return err
}
// 可向业务组件注入 qqbot.Sender，测试时替换为假实现。
var sender qqbot.Sender = bot
receipt, err := sender.SendText(ctx, qqbot.Target{
    Type: "group", // 或 private
    ID:   "123456789", // 群号或 QQ 号：正十进制字符串
}, "需要发送的业务消息")
if err != nil {
    return err
}
_ = receipt.MessageID
```

实际业务应复用启动时构造的 client，而非每次发信重新构造。群消息调用 `send_group_msg`，私聊调用 `send_private_msg`；发送参数包含 `auto_escape: true`，消息作为纯文本处理，不解释 CQ 码。拒绝空白消息、超过 16000 字节的消息、未知目标类型及无效号码。

没有对外开放任意发信 HTTP 接口，没有测试消息自动发送、广播、队列、定时发送、重试或任何业务触发器。QQ/NapCat 权限和风控仍可能拒绝有效请求。**超时、断网或响应缺少 message_id 时可能已经送达，不要盲目自动重试**。错误信息不回显消息内容、令牌或原始上游响应。

## 验证范围

单元测试使用本地 httptest 模拟 NapCat，覆盖发现、群聊/私聊载荷、纯文本转义、输入校验、关闭状态、鉴权、错误脱敏、响应上限和禁止重定向。不需要真实 QQ 账号，也不会发送真实消息。真实 NapCat 连通性和实际收信需部署后另行验证。
