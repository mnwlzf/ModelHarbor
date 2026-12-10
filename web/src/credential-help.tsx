import { Typography } from 'antd';

// 上游签发的是一整套凭证：Access Token 与 Refresh Token 一起拿到、一起更新。
// 「如何获取 Refresh Token」的小字说明只有这一份，添加账号、同步与设置、金额数据
// 三处共用，避免某一处漏掉后操作员不知道 Refresh Token 从哪来。
export const refreshTokenHelp = <span>可在已登录的上游站点浏览器控制台执行 <Typography.Text code>localStorage.getItem('refresh_token')</Typography.Text> 获取。Refresh Token 与 Access Token 配套签发，更新凭证时一起填写；加密保存，不回显。</span>;
