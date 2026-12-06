<#
.SYNOPSIS
    Starts (or stops) the isolated ModelHarbor instance used by the acceptance web cases.

.DESCRIPTION
    Snapshots the live database (VACUUM INTO), copies the master key and admin
    token into a scratch directory, and serves it on a separate port, so browser
    and destructive cases never touch the instance the user is working with.

    The copy keeps the real pool and probe data, which is what the web cases
    assert on; the live instance is never stopped or written to. Background
    workers are disabled in the copy (MODELHARBOR_DISABLE_WORKERS=1): a second
    refresh loop would rotate the live instance's one-time refresh token and a
    second pool worker would spend real probe quota upstream.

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

$exePath = Join-Path $repoRoot $Exe
if (-not (Test-Path $exePath)) { throw "$Exe not found; build it first (scripts\go.ps1 build -trimpath -o bin\modelharbor.exe ./cmd/modelharbor)" }

# Copy the database through the engine's own online backup path. A plain copy of
# modelharbor.db* while the live instance writes can capture a torn snapshot.
& $exePath -snapshot (Join-Path $repoRoot 'data\modelharbor.db') (Join-Path $work 'modelharbor.db')
if ($LASTEXITCODE -ne 0) { throw "snapshot of data\modelharbor.db failed (exit $LASTEXITCODE)" }
Copy-Item (Join-Path $repoRoot 'data\admin.token'), (Join-Path $repoRoot 'data\master.key') $work

# The child process inherits this process's environment, so these variables only
# have to exist for the Start-Process call. Leaving them behind polluted the
# caller's shell: the next manual start of the live instance would inherit
# MODELHARBOR_DISABLE_WORKERS=1 (no background refresh, no probes) or the isolated
# data directory. Save the previous values and restore them in finally.
$managedEnv = @('MODELHARBOR_ADDRESS', 'MODELHARBOR_DATA_DIR', 'MODELHARBOR_ADMIN_TOKEN', 'MODELHARBOR_DISABLE_WORKERS')
$savedEnv = @{}
foreach ($name in $managedEnv) {
    if (Test-Path "Env:$name") { $savedEnv[$name] = (Get-Item "Env:$name").Value }
}
try {
    $env:MODELHARBOR_ADDRESS = "127.0.0.1:$Port"
    $env:MODELHARBOR_DATA_DIR = $work
    $env:MODELHARBOR_ADMIN_TOKEN = (Get-Content (Join-Path $repoRoot 'data\admin.token') -Raw).Trim()
    # A second instance must never run the background loops: its credential refresh
    # would rotate the one-time refresh token the live instance still owns (forcing
    # it into reauth_required), and its pool worker would spend real probe quota
    # against the providers.
    $env:MODELHARBOR_DISABLE_WORKERS = '1'

    $proc = Start-Process -FilePath $exePath -WorkingDirectory $repoRoot -PassThru -WindowStyle Hidden `
        -RedirectStandardOutput (Join-Path $work 'stdout.log') -RedirectStandardError (Join-Path $work 'stderr.log')
    $proc.Id | Set-Content $pidFile
} finally {
    foreach ($name in $managedEnv) {
        if ($savedEnv.ContainsKey($name)) { Set-Item "Env:$name" $savedEnv[$name] }
        else { Remove-Item "Env:$name" -ErrorAction SilentlyContinue }
    }
}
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
