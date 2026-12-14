# Build harbormaster (NFR-OPS-002): output goes to bin/harbormaster.exe.
# Go toolchain resolution is delegated to scripts/go.ps1 (PATH first, then the project toolchain dir).
# Keep this file ASCII-only: Windows PowerShell 5.1 reads BOM-less scripts as ANSI.
$ErrorActionPreference = 'Stop'

$root = Split-Path -Parent $PSScriptRoot
$binDir = Join-Path $root 'bin'
New-Item -ItemType Directory -Force -Path $binDir | Out-Null

# The Go binary embeds web/dist (DEC-004); build the frontend first.
$webDir = Join-Path $root 'web'
if (Test-Path -LiteralPath (Join-Path $webDir 'package.json')) {
    Push-Location -LiteralPath $webDir
    try {
        if (!(Test-Path -LiteralPath (Join-Path $webDir 'node_modules'))) {
            npm ci --no-audit --no-fund
            if ($LASTEXITCODE -ne 0) {
                Write-Error ('npm ci failed (exit {0})' -f $LASTEXITCODE)
                exit $LASTEXITCODE
            }
        }
        npm run build
        if ($LASTEXITCODE -ne 0) {
            Write-Error ('npm run build failed (exit {0})' -f $LASTEXITCODE)
            exit $LASTEXITCODE
        }
    } finally {
        Pop-Location
    }
}

$exe = Join-Path $binDir 'harbormaster.exe'
Push-Location -LiteralPath $root
try {
    & (Join-Path $PSScriptRoot 'go.ps1') build -o $exe ./cmd/harbormaster
    if ($LASTEXITCODE -ne 0) {
        Write-Error ('go build failed (exit {0})' -f $LASTEXITCODE)
        exit $LASTEXITCODE
    }
} finally {
    Pop-Location
}

if (!(Test-Path -LiteralPath $exe)) {
    Write-Error ('build finished but {0} is missing' -f $exe)
    exit 1
}

$size = (Get-Item -LiteralPath $exe).Length
$sizeMiB = [math]::Round($size / 1MB, 1)
Write-Host ('built {0} ({1} MiB)' -f $exe, $sizeMiB)
exit 0

