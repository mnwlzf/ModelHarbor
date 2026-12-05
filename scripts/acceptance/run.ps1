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

    The instance the operator is using on 18080 is never touched.

    Exit code is the run's: 0 pass, 1 assertion failed, 2 usage, 3 invalid case,
    4 environment, 5 timeout. Only 0 means the acceptance run passed.

.PARAMETER Layer
    Comma separated layers to run, e.g. 'api,db' or 'web'. Empty runs all of them.

.PARAMETER SkipIsolated
    Do not start the isolated instance. Only valid when no web case is selected;
    api/db cases are then pointed at the running instance on 18080.

.PARAMETER Evidence
    Directory for --record. Defaults to acceptance\evidence\<yyyyMMdd-HHmmss>.

.PARAMETER Proxy
    Passed to install-da.ps1 when da.exe is missing (restricted networks).
#>
param(
    [string]$Layer = '',
    [switch]$SkipIsolated,
    [string]$Evidence = '',
    [string]$Proxy = ''
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$da = Join-Path $repoRoot 'bin\da.exe'
$token = (Get-Content (Join-Path $repoRoot 'data\admin.token') -Raw).Trim()

if (-not (Test-Path $da)) {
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

Push-Location $repoRoot
$started = $false
try {
    Write-Host '== lint'
    & $da lint (Join-Path $repoRoot 'acceptance\cases') --var adminToken=unused
    if ($LASTEXITCODE -ne 0) { throw "da lint failed with exit code $LASTEXITCODE" }

    $base = 'http://127.0.0.1:18080'
    $dbPath = 'data/modelharbor.db'
    if ($runWeb) {
        Write-Host '== isolated instance'
        & (Join-Path $PSScriptRoot 'start-isolated.ps1')
        $started = $true
        $base = 'http://127.0.0.1:18082'
        $dbPath = '.tmp/acceptance-data/modelharbor.db'
    }

    Write-Host "== run (base=$base)"
    $runArgs = @('run', (Join-Path $repoRoot 'acceptance\cases'),
        '--var', "adminToken=$token",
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
    Pop-Location
}
