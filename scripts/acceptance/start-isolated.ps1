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

.PARAMETER DryRun
    Print what the script would do (paths, port, child environment, commands) and
    exit without stopping, deleting, snapshotting or starting anything. Offline
    self-check for this script; it never needs a live instance or a binary.
#>
param(
    [int]$Port = 18082,
    [string]$Exe = 'bin\modelharbor.exe',
    [switch]$Stop,
    [switch]$DryRun
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$work = Join-Path $repoRoot '.tmp\acceptance-data'
$pidFile = Join-Path $work 'instance.pid'
$exePath = [System.IO.Path]::GetFullPath((Join-Path $repoRoot $Exe))
$tokenFile = Join-Path $work 'admin.token'
$liveDB = Join-Path $repoRoot 'data\modelharbor.db'
$liveKey = Join-Path $repoRoot 'data\master.key'

# A pidfile outlives a reboot: the recorded pid may now belong to an unrelated
# process, and Stop-Process would kill it. Only stop a pid whose executable is
# provably ours; when the path cannot be read, refuse instead of guessing.
function Test-OwnBinary([int]$ProcessId) {
    $p = Get-Process -Id $ProcessId -ErrorAction SilentlyContinue
    if (-not $p) { return $false }
    $path = $null
    try { $path = $p.Path } catch { $path = $null }
    if (-not $path) { return $false }
    return ($path -ieq $exePath)
}

# Returns the pid listening on the port, or $null. Used before start so that a
# foreign listener is reported instead of being mistaken for the new instance.
function Get-Listener([int]$PortNumber) {
    if (-not (Get-Command Get-NetTCPConnection -ErrorAction SilentlyContinue)) { return $null }
    $conn = Get-NetTCPConnection -LocalPort $PortNumber -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($conn) { return $conn.OwningProcess }
    return $null
}

function Stop-Instance {
    if (-not (Test-Path $pidFile)) { return }
    $recorded = (Get-Content $pidFile | Select-Object -First 1)
    $oldPid = 0
    if ($recorded -and [int]::TryParse($recorded.Trim(), [ref]$oldPid)) {
        if (Test-OwnBinary $oldPid) {
            Stop-Process -Id $oldPid -Force
            Write-Host "stopped isolated instance $oldPid"
        } elseif (Get-Process -Id $oldPid -ErrorAction SilentlyContinue) {
            Write-Warning "pid $oldPid in $pidFile is not $exePath; leaving it running (check the pidfile by hand)"
            return
        }
    }
    Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
}

if ($Stop) {
    if ($DryRun) {
        Write-Host "dry-run: would stop the process recorded in $pidFile (only if it is $exePath)"
        return
    }
    Stop-Instance
    return
}

if ($DryRun) {
    Write-Host 'dry-run: no directory is created or deleted, no snapshot is taken, no process is started'
    Write-Host "  repo        : $repoRoot"
    Write-Host "  exe         : $exePath (exists: $(Test-Path $exePath))"
    Write-Host "  data dir    : $work (exists: $(Test-Path $work))"
    Write-Host "  pid file    : $pidFile"
    Write-Host "  token file  : $tokenFile (one-time token, generated on start; data\admin.token is never read)"
    $listener = Get-Listener $Port
    if ($listener) { Write-Host "  port $Port  : already in use by pid $listener" }
    else { Write-Host "  port $Port  : free" }
    Write-Host '  child env:'
    Write-Host "    MODELHARBOR_ADDRESS=127.0.0.1:$Port"
    Write-Host "    MODELHARBOR_DATA_DIR=$work"
    Write-Host '    MODELHARBOR_ADMIN_TOKEN=<one-time token for this instance>'
    Write-Host '    MODELHARBOR_DISABLE_WORKERS=1'
    Write-Host '  commands:'
    Write-Host "    & '$exePath' -snapshot '$liveDB' '$work\modelharbor.db'"
    Write-Host "    Copy-Item '$liveKey' '$work'"
    Write-Host "    Start-Process '$exePath' -WorkingDirectory '$repoRoot'"
    Write-Host "    poll http://127.0.0.1:$Port/healthz until 200 (fails as soon as the child exits)"
    Write-Host '  the caller environment (MODELHARBOR_ADDRESS, MODELHARBOR_DATA_DIR, MODELHARBOR_DISABLE_WORKERS, MODELHARBOR_ADMIN_TOKEN) is restored in finally'
    return
}

if (-not (Test-Path $exePath)) { throw "$Exe not found; build it first (scripts\go.ps1 build -trimpath -o bin\modelharbor.exe ./cmd/modelharbor)" }

Stop-Instance

# A listener left by something else on this port would answer /healthz for us and
# make a dead child look ready; refuse before snapshotting anything.
$holder = Get-Listener $Port
if ($holder) { throw "port $Port is already in use by pid $holder; stop that process or pass -Port so the isolated instance is not confused with it" }

if (Test-Path $work) { Remove-Item $work -Recurse -Force }
New-Item -ItemType Directory -Force $work | Out-Null

# Copy the database through the engine's own online backup path. A plain copy of
# modelharbor.db* while the live instance writes can capture a torn snapshot.
& $exePath -snapshot $liveDB (Join-Path $work 'modelharbor.db')
if ($LASTEXITCODE -ne 0) { throw "snapshot of data\modelharbor.db failed (exit $LASTEXITCODE)" }
Copy-Item $liveKey $work

# One-time administrator token for the isolated instance. Never read data\admin.token
# here: the live credential must not appear in the scratch directory or in the
# evidence bundle recorded from it. 32 random hex characters satisfy the server's
# 24-character minimum with room to spare.
$adminToken = 'mh_admin_' + [guid]::NewGuid().ToString('N')
Set-Content -Path $tokenFile -Value $adminToken -NoNewline -Encoding ascii

# The child process inherits this process's environment, so these variables only
# have to exist for the Start-Process call. Leaving them behind polluted the
# caller's shell: the next manual start of the live instance would inherit
# MODELHARBOR_DISABLE_WORKERS=1 (no background refresh, no probes) or the isolated
# data directory. MODELHARBOR_ADMIN_TOKEN belongs to the same set: this script
# replaces it with a throwaway token, so a caller that had exported the live token
# (or its own instance's token) must get that value back when the script returns,
# not a token that dies with the scratch directory. Every value is saved here and
# restored in finally, including when the start fails.
$managedEnv = @('MODELHARBOR_ADDRESS', 'MODELHARBOR_DATA_DIR', 'MODELHARBOR_DISABLE_WORKERS', 'MODELHARBOR_ADMIN_TOKEN')
$savedEnv = @{}
foreach ($name in $managedEnv) {
    if (Test-Path "Env:$name") { $savedEnv[$name] = (Get-Item "Env:$name").Value }
}

$proc = $null
$ready = $false
$failure = $null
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

    $deadline = (Get-Date).AddSeconds(20)
    while ((Get-Date) -lt $deadline) {
        # A child that died (busy port, unreadable master.key, corrupt database) must
        # fail the start. Polling /healthz alone would report the port as ready
        # whenever something else answers there, and the cases would then run
        # against a stale instance with a token nobody knows.
        if ($proc.HasExited) {
            # Refresh() populates ExitCode; a Start-Process child that has just
            # exited still reports a null exit code until the process object is
            # refreshed, and "exited with code" is the first thing to look at.
            $proc.Refresh()
            $exitCode = $null
            try { $exitCode = $proc.ExitCode } catch { $exitCode = $null }
            if ($null -eq $exitCode) { $failure = 'the process exited before answering /healthz' }
            else { $failure = "the process exited with code $exitCode before answering /healthz" }
            break
        }
        try {
            $code = (Invoke-WebRequest -Uri "http://127.0.0.1:$Port/healthz" -UseBasicParsing -TimeoutSec 2).StatusCode
            if ($code -eq 200) {
                $ready = $true
                break
            }
        } catch {
            # not listening yet: keep polling until the deadline or an exit
        }
        Start-Sleep -Milliseconds 500
    }
    if (-not $ready -and -not $failure) {
        $failure = "no /healthz answer on port $Port within 20s"
    }
} catch {
    $failure = $_.Exception.Message
} finally {
    if (-not $ready) {
        # Whatever went wrong, the child must not survive as an orphan: it would keep
        # the port (and a second database copy) alive, and the next start would fail
        # on the busy port while the stale pidfile pointed at it. This also covers a
        # failure between Start-Process and the first poll (Ctrl+C included).
        if ($proc -and -not $proc.HasExited) { Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue }
        Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
    }
    foreach ($name in $managedEnv) {
        if ($savedEnv.ContainsKey($name)) { Set-Item "Env:$name" $savedEnv[$name] }
        else { Remove-Item "Env:$name" -ErrorAction SilentlyContinue }
    }
}

if ($failure) {
    $detail = ''
    try {
        $errLog = Join-Path $work 'stderr.log'
        if (Test-Path $errLog) {
            $tail = Get-Content $errLog -Tail 3 -ErrorAction SilentlyContinue
            if ($tail) { $detail = ' (stderr: ' + ($tail -join ' | ') + ')' }
        }
    } catch {
        $detail = ''
    }
    throw "isolated instance failed: $failure; see $work\stdout.log and stderr.log$detail"
}

Write-Host "isolated instance ready: http://127.0.0.1:$Port (pid $($proc.Id), data $work)"
Write-Host "admin token: $tokenFile (one-time, generated for this instance only)"
