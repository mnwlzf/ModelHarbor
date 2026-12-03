# 异常流程测试工具

2026-12-03，基线 e981d2a。结论和边界见 [测试报告](../../docs/negative-flow-test-report.md)。

在仓库根目录运行：

```powershell
# 本机现有数据：110 项受控异常请求，创建短期测试 Key，结束时吊销。
./scripts/qa/live-negative.ps1

# 独立数据库与模拟上游：19 项协议、鉴权和账单契约探针。
./scripts/go.ps1 run ./scripts/qa/adversarial
```

本机脚本仅适用于当前 18080 实例及文档列出的资源 ID。不要把真实凭证写进脚本或输出文件；脚本从 data/admin.token 读取，不输出密钥。

QA-01～QA-05 修复后，隔离探针 19 项应全部 pass=true、退出 0；任意失败返回 1。新增 main_test.go 已将探针纳入 go test ./... 自动运行，不再只做编译检查。原始“缺少 messages”用例曾误带合法 messages，本轮恢复其真正缺失输入，没有放宽期望值。

隔离探针的请求与响应均为合成数据。所有临时数据库/模拟密钥在内存和系统临时目录中使用，结束时关闭与删除。它不会访问真实上游。
