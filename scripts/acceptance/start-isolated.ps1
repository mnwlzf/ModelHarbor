<#
.SYNOPSIS
    Starts (or stops) the isolated ModelHarbor instance used by the acceptance web cases.

.DESCRIPTION
    Snapshots the live database (VACUUM INTO), copies the master key into a scratch
    directory, and serves it on a separate port, so browser and destructive cases
    never touch the instance the user is working with.

    The copy keeps the real pool and probe data, which is what the web cases
    assert on; the live instance is never stopped or written to. Background
    workers are disabled in the copy (MODELHARBOR_DISABLE_WORKERS=1): a second
    refresh loop would rotate the live instance's one-time refresh token and a
    second pool worker would spend real probe quota upstream.

    The isolated instance never receives the live admin token. A fresh one-time
    token is generated on every start and written only to
    .tmp\acceptance-data\admin.token (plus the child's environment). Copying
    data\admin.token used to put the production credential in plain text inside a
    throwaway directory, where it also ended up in the `da` evidence bundle that
    gets archived and shared; a leaked acceptance artifact then handed out the
    live administrator token. The generated token is meaningless once the scratch
    directory is deleted, so no cleanup discipline is required to keep it secret.

    The database copy is still encrypted with the live master key, so master.key
    has to be copied with it: the snapshot is the live data re-encrypted with that
    key. Both stay inside .tmp\acceptance-data, which the run already treats as
    sensitive and deletes on the next start; unlike the admin token, the key alone
    grants no access to the live instance.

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
Copy-Item (Join-Path $repoRoot 'data\master.key') $work

# One-time administrator token for the isolated instance. Never read data\admin.token
# here: the live credential must not appear in the scratch directory or in the
# evidence bundle recorded from it. 32 random hex characters satisfy the server's
# 24-character minimum with room to spare.
$adminToken = 'mh_admin_' + [guid]::NewGuid().ToString('N')
$tokenFile = Join-Path $work 'admin.token'
Set-Content -Path $tokenFile -Value $adminToken -NoNewline -Encoding ascii

# The child process inherits this process's environment, so these variables only
# have to exist for the Start-Process call. Leaving them behind polluted the
# caller's shell: the next manual start of the live instance would inherit
# MODELHARBOR_DISABLE_WORKERS=1 (no background refresh, no probes) or the isolated
# data directory. Save the previous values and restore them in finally.
$managedEnv = @('MODELHARBOR_ADDRESS', 'MODELHARBOR_DATA_DIR', 'MODELHARBOR_DISABLE_WORKERS')
$savedEnv = @{}
foreach ($name in $managedEnv) {
    if (Test-Path "Env:$name") { $savedEnv[$name] = (Get-Item "Env:$name").Value }
}
# run.ps1 exports a token before calling this script and expands
# ${env:MODELHARBOR_ADMIN_TOKEN} when it runs the cases, so a caller that already
# had one must end up with *this* instance's token or every case fails with 401
# (run.ps1 restores its own value when its run ends). A caller that had no token
# only needs the file, so the variable is removed again instead of leaking into
# the operator's shell.
$hadAdminToken = Test-Path 'Env:MODELHARBOR_ADMIN_TOKEN'
try {
    $env:MODELHARBOR_ADDRESS = "127.0.0.1:$Port"
    $env:MODELHARBOR_DATA_DIR = $work
    $env:MODELHARBOR_ADMIN_TOKEN = $adminToken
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
    if (-not $hadAdminToken) { Remove-Item 'Env:MODELHARBOR_ADMIN_TOKEN' -ErrorAction SilentlyContinue }
}
$deadline = (Get-Date).AddSeconds(20)
while ((Get-Date) -lt $deadline) {
    try {
        $code = (Invoke-WebRequest -Uri "http://127.0.0.1:$Port/healthz" -UseBasicParsing -TimeoutSec 2).StatusCode
        if ($code -eq 200) {
            Write-Host "isolated instance ready: http://127.0.0.1:$Port (pid $($proc.Id), data $work)"
            Write-Host "admin token: $tokenFile (one-time, generated for this instance only)"
            return
        }
    } catch {
        Start-Sleep -Milliseconds 500
    }
}
# A child that never answered /healthz is an orphan: it would keep the port (and a
# second database copy) alive, and the next start would fail on the busy port while
# the stale pidfile pointed at it. Kill it and drop the pidfile before reporting.
if ($proc -and -not $proc.HasExited) { Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue }
Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
throw "isolated instance did not answer /healthz on port $Port; see $work\stdout.log"
