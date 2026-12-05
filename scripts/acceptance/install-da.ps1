<#
.SYNOPSIS
    Installs the pinned do-anything (`da`) binary used by the acceptance specification.

.DESCRIPTION
    Downloads the release archive for this machine, verifies it against the
    release's SHA256SUMS, and installs bin\da.exe (bin\ is git-ignored).

    Re-running is a no-op when the installed binary already reports the requested
    version. See docs/acceptance.md for why the version is pinned.

.PARAMETER Version
    Release tag to install. Default v0.2.3.

.PARAMETER Proxy
    Optional HTTP proxy for restricted networks, e.g. http://127.0.0.1:10809.

.PARAMETER Force
    Reinstall even when the installed binary already matches the version.
#>
param(
    [string]$Version = 'v0.2.3',
    [string]$Proxy,
    [switch]$Force
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$binDir = Join-Path $repoRoot 'bin'
$daExe = Join-Path $binDir 'da.exe'

$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'aarch64' } else { 'x86_64' }
$asset = "da-$Version-$arch-pc-windows-msvc.zip"
$shorthand = $Version.TrimStart('v')

if (-not $Force -and (Test-Path $daExe)) {
    $installed = & $daExe --version 2>$null
    if ($installed -match [regex]::Escape($shorthand)) {
        Write-Host "da already installed: $installed"
        return
    }
}

$work = Join-Path $repoRoot '.tmp\da-install'
New-Item -ItemType Directory -Force $work | Out-Null
$base = "https://github.com/LnYo-Cly/do-anything/releases/download/$Version"
$fetch = @{ UseBasicParsing = $true; TimeoutSec = 300 }
if ($Proxy) { $fetch['Proxy'] = $Proxy }

Write-Host "downloading $asset"
Invoke-WebRequest -Uri "$base/$asset" -OutFile (Join-Path $work $asset) @fetch
Invoke-WebRequest -Uri "$base/SHA256SUMS" -OutFile (Join-Path $work 'SHA256SUMS') @fetch

$line = (Get-Content (Join-Path $work 'SHA256SUMS')) | Where-Object { $_ -match [regex]::Escape($asset) }
if (-not $line) { throw "SHA256SUMS has no entry for $asset" }
$want = $line.Split(' ')[0].Trim().ToLower()
$got = (Get-FileHash (Join-Path $work $asset) -Algorithm SHA256).Hash.ToLower()
if ($want -ne $got) { throw "sha256 mismatch for $asset (want=$want got=$got)" }
Write-Host "sha256 verified: $got"

$extract = Join-Path $work 'extract'
if (Test-Path $extract) { Remove-Item $extract -Recurse -Force }
Expand-Archive -Path (Join-Path $work $asset) -DestinationPath $extract -Force

$candidate = Get-ChildItem $extract -Recurse -Filter 'da.exe' | Select-Object -First 1
if (-not $candidate) { throw 'da.exe not found in the archive' }
New-Item -ItemType Directory -Force $binDir | Out-Null
Copy-Item $candidate.FullName $daExe -Force
Write-Host ("installed {0} -> {1}" -f (& $daExe --version), $daExe)
