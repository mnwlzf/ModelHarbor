# 主链路端到端验收：真实装配（internal/app）+ mock 上游 + 真实 SQLite/主密钥。
# 覆盖：接入 → 目录 → 探测 → 自动路由 → 分发 Key → 非流式/流式转发 → 请求日志。
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
try {
    # internal/httpapi embeds web/dist; ensure a clean checkout has it before go test.
    if (!(Test-Path -LiteralPath (Join-Path $root 'web\dist\index.html'))) {
        & (Join-Path $PSScriptRoot 'build.ps1')
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    }
    & (Join-Path $PSScriptRoot 'go.ps1') test ./internal/e2e -count=1 -v
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}
