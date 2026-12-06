<#
.SYNOPSIS
    Runs the ModelHarbor acceptance suite: lint, isolated instance, cases, report.

.DESCRIPTION
    One command for the whole acceptance run described in docs/acceptance.md:
      1. da lint (case files must be valid; placeholder token, no secret needed)
      2. start the isolated instance on 18082 from a copy of data\ (web cases need it)
      3. da run against that instance (base and dbPath point at the copy)
      4. da report to a static HTML file
      5. stop the isolated instance

    Unless -SkipIsolated is passed, the instance the operator is using on 18080 is
    never touched.

    The admin token is never placed on the command line: a real token in argv is
    visible to every process and ends up in the recorded evidence bundle. da
    expands ${env:MODELHARBOR_ADMIN_TOKEN} itself, so only the variable name
    reaches the arguments.

    Which token that is depends on the mode. The isolated instance generates a
    fresh one-time token on every start and writes it to
    .tmp\acceptance-data\admin.token, so the isolated run reads that file;
    data\admin.token belongs to the live 18080 instance and would be rejected with
    401 there. -SkipIsolated keeps the old behaviour: an exported
    MODELHARBOR_ADMIN_TOKEN wins, otherwise data\admin.token is read.

    Exit code is the run's: 0 pass, 1 assertion failed, 2 usage, 3 invalid case,
    4 environment, 5 timeout. Only 0 means the acceptance run passed.

.PARAMETER Layer
    Comma separated layers to run, e.g. 'api,db' or 'web'. Empty runs all of them.

.PARAMETER SkipIsolated
    Do not start or stop the isolated instance. Every layer then runs against the
    instance already listening on 18080. Only valid when no web case is selected.

.PARAMETER Evidence
    Directory for --record. Defaults to acceptance\evidence\<yyyyMMdd-HHmmss>.

.PARAMETER Proxy
    Passed to install-da.ps1 when da.exe is missing (restricted networks).

.PARAMETER DryRun
    Print the resolved plan (layers, base, dbPath, evidence directory, token
    source, da binary) plus the start-isolated.ps1 plan, then exit without running
    lint, starting an instance, recording evidence or stopping anything. Offline
    self-check: it neither downloads da nor needs a live instance.
#>
param(
    [string]$Layer = '',
    [switch]$SkipIsolated,
    [string]$Evidence = '',
    [string]$Proxy = '',
    [switch]$DryRun
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$da = Join-Path $repoRoot 'bin\da.exe'
$liveTokenFile = Join-Path $repoRoot 'data\admin.token'
$isolatedWork = Join-Path $repoRoot '.tmp\acceptance-data'
$isolatedTokenFile = Join-Path $isolatedWork 'admin.token'

if (-not $DryRun -and -not (Test-Path $da)) {
    & (Join-Path $PSScriptRoot 'install-da.ps1') -Proxy $Proxy
}

$layers = @()
if ($Layer) { $layers = $Layer.Split(',') | ForEach-Object { $_.Trim() } | Where-Object { $_ } }
$runWeb = (-not $layers) -or ($layers -contains 'web')
if ($runWeb -and $SkipIsolated) {
    throw 'web cases need the isolated instance; drop -SkipIsolated or select -Layer api,db'
}

if (-not $Evidence) {
    $Evidence = Join-Path $repoRoot ('acceptance\evidence\' + (Get-Date -Format 'yyyyMMdd-HHmmss'))
}

# Where the run points, and where its token comes from, follow from the mode. Both
# are resolved here so -DryRun can print them without touching anything.
$base = 'http://127.0.0.1:18080'
$dbPath = 'data/modelharbor.db'
if ($SkipIsolated) {
    $tokenSource = if ($env:MODELHARBOR_ADMIN_TOKEN) { 'MODELHARBOR_ADMIN_TOKEN from the environment' } else { $liveTokenFile }
} else {
    $base = 'http://127.0.0.1:18082'
    $dbPath = '.tmp/acceptance-data/modelharbor.db'
    $tokenSource = $isolatedTokenFile
}

if ($DryRun) {
    Write-Host 'dry-run: nothing is linted, downloaded, started, recorded or stopped'
    Write-Host "  repo        : $repoRoot"
    Write-Host "  layers      : $(if ($layers) { $layers -join ',' } else { 'all' })"
    Write-Host "  isolated    : $(-not $SkipIsolated)"
    Write-Host "  base        : $base"
    Write-Host "  dbPath      : $dbPath"
    Write-Host "  evidence    : $Evidence"
    Write-Host "  da          : $da (exists: $(Test-Path $da))"
    Write-Host "  token source: $tokenSource"
    Write-Host '  start-isolated plan:'
    & (Join-Path $PSScriptRoot 'start-isolated.ps1') -DryRun
    return
}

# The run needs a real admin token, but it must never become an argument: da
# expands ${env:MODELHARBOR_ADMIN_TOKEN} itself. The value is set inside the try
# (after the isolated instance exists, so its generated token can be read) and the
# previous value is restored in finally, also when the script is dot-sourced.
$hadToken = Test-Path 'Env:MODELHARBOR_ADMIN_TOKEN'
$previousToken = $null
if ($hadToken) { $previousToken = (Get-Item 'Env:MODELHARBOR_ADMIN_TOKEN').Value }

Push-Location $repoRoot
$started = $false
try {
    Write-Host '== lint'
    & $da lint (Join-Path $repoRoot 'acceptance\cases') --var adminToken=unused
    if ($LASTEXITCODE -ne 0) { throw "da lint failed with exit code $LASTEXITCODE" }

    if (-not $SkipIsolated) {
        Write-Host '== isolated instance'
        & (Join-Path $PSScriptRoot 'start-isolated.ps1')
        $started = $true
        # The one-time token only exists after the instance started. Reading
        # data\admin.token here is what made a standalone isolated run answer 401
        # on every case, and it also required the live token file to be present.
        if (-not (Test-Path $isolatedTokenFile)) {
            throw "isolated token file missing: $isolatedTokenFile (start-isolated.ps1 should have written it)"
        }
        $env:MODELHARBOR_ADMIN_TOKEN = (Get-Content $isolatedTokenFile -Raw).Trim()
        Write-Host "== token: $isolatedTokenFile (one-time, this instance only)"
    } elseif (-not $env:MODELHARBOR_ADMIN_TOKEN) {
        if (-not (Test-Path $liveTokenFile)) {
            throw 'MODELHARBOR_ADMIN_TOKEN is not set and data\admin.token does not exist'
        }
        $env:MODELHARBOR_ADMIN_TOKEN = (Get-Content $liveTokenFile -Raw).Trim()
        Write-Host "== token: $liveTokenFile"
    }

    Write-Host "== run (base=$base)"
    $runArgs = @('run', (Join-Path $repoRoot 'acceptance\cases'),
        '--var', 'adminToken=${env:MODELHARBOR_ADMIN_TOKEN}',
        '--var', "base=$base",
        '--var', "dbPath=$dbPath",
        '--record', $Evidence)
    foreach ($l in $layers) { $runArgs += @('--layer', $l) }
    & $da @runArgs
    $code = $LASTEXITCODE

    Write-Host '== report'
    & $da report $Evidence -o (Join-Path $Evidence 'report.html')

    exit $code
} finally {
    if ($started) { & (Join-Path $PSScriptRoot 'start-isolated.ps1') -Stop }
    if ($hadToken) { Set-Item 'Env:MODELHARBOR_ADMIN_TOKEN' $previousToken }
    else { Remove-Item 'Env:MODELHARBOR_ADMIN_TOKEN' -ErrorAction SilentlyContinue }
    Pop-Location
}
