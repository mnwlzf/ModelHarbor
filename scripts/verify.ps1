# 验证入口：构建、静态检查、全量测试、规格守卫。
# 用法：.\scripts\verify.ps1
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
try {
    $webDir = Join-Path $root 'web'
    if (Test-Path -LiteralPath (Join-Path $webDir 'package.json')) {
        Push-Location -LiteralPath $webDir
        try {
            if (!(Test-Path -LiteralPath (Join-Path $webDir 'node_modules'))) {
                npm ci --no-audit --no-fund
                if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            }
            Write-Host '== web check =='
            npm run check
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            Write-Host '== web build =='
            npm run build
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        } finally {
            Pop-Location
        }
    }

    Write-Host '== go build =='
    & (Join-Path $PSScriptRoot 'go.ps1') build ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host '== go vet =='
    & (Join-Path $PSScriptRoot 'go.ps1') vet ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host '== go test =='
    & (Join-Path $PSScriptRoot 'go.ps1') test ./... -count=1
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host '== spec guard =='
    node scripts/check-spec.mjs --code internal
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host '== web spec references =='
    node scripts/check-spec.mjs --code web/src
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host 'verify: OK'
} finally {
    Pop-Location
}
