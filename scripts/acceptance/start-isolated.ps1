<#
.SYNOPSIS
    Starts (or stops) the isolated ModelHarbor instance used by the acceptance web cases.

.DESCRIPTION
    Copies the live data directory (database, master key, admin token) into a
    scratch directory and serves it on a separate port, so browser and
    destructive cases never touch the instance the user is working with.

    The copy keeps the real pool and probe data, which is what the web cases
    assert on; the live instance is never stopped or written to.

    See docs/acceptance.md section 4 rule 6 (data isolation).

.PARAMETER Port
    Port of the isolated instance. Default 18082.

.PARAMETER Exe
    Binary to run. Default bin\modelharbor.exe (build it with scripts\go.ps1 first).

.PARAMETER Stop
    Stop the instance recorded in the scratch directory and exit.
#>
param(
    [int]$Port = 18082,
    [string]$Exe = 'bin\modelharbor.exe',
    [switch]$Stop
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$work = Join-Path $repoRoot '.tmp\acceptance-data'
$pidFile = Join-Path $work 'instance.pid'

function Stop-Instance {
    if (Test-Path $pidFile) {
        $old = Get-Content $pidFile | Select-Object -First 1
        if ($old -and (Get-Process -Id $old -ErrorAction SilentlyContinue)) {
            Stop-Process -Id $old -Force
            Write-Host "stopped isolated instance $old"
        }
        Remove-Item $pidFile -Force
    }
}

if ($Stop) {
    Stop-Instance
    return
}

Stop-Instance
if (Test-Path $work) { Remove-Item $work -Recurse -Force }
New-Item -ItemType Directory -Force $work | Out-Null
Copy-Item (Join-Path $repoRoot 'data\modelharbor.db*') $work
Copy-Item (Join-Path $repoRoot 'data\admin.token'), (Join-Path $repoRoot 'data\master.key') $work

$env:MODELHARBOR_ADDRESS = "127.0.0.1:$Port"
$env:MODELHARBOR_DATA_DIR = $work
$env:MODELHARBOR_ADMIN_TOKEN = (Get-Content (Join-Path $repoRoot 'data\admin.token') -Raw).Trim()

$exePath = Join-Path $repoRoot $Exe
if (-not (Test-Path $exePath)) { throw "$Exe not found; build it first (scripts\go.ps1 build -trimpath -o bin\modelharbor.exe ./cmd/modelharbor)" }
$proc = Start-Process -FilePath $exePath -WorkingDirectory $repoRoot -PassThru -WindowStyle Hidden `
    -RedirectStandardOutput (Join-Path $work 'stdout.log') -RedirectStandardError (Join-Path $work 'stderr.log')
$proc.Id | Set-Content $pidFile

$deadline = (Get-Date).AddSeconds(20)
while ((Get-Date) -lt $deadline) {
    try {
        $code = (Invoke-WebRequest -Uri "http://127.0.0.1:$Port/healthz" -UseBasicParsing -TimeoutSec 2).StatusCode
        if ($code -eq 200) {
            Write-Host "isolated instance ready: http://127.0.0.1:$Port (pid $($proc.Id), data $work)"
            return
        }
    } catch {
        Start-Sleep -Milliseconds 500
    }
}
throw "isolated instance did not answer /healthz on port $Port; see $work\stdout.log"
