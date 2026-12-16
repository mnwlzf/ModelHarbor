# Trigger the "构建镜像" GitHub Actions workflow (multi-arch image for ARM servers).
#
# Usage:
#   $env:GITHUB_TOKEN = '<token with actions:write>'
#   .\scripts\trigger-image-build.ps1
#   .\scripts\trigger-image-build.ps1 -Tag v0.1.0 -Platforms linux/arm64
#   .\scripts\trigger-image-build.ps1 -Ref main -NoPush
#
# Keep this file ASCII-only: Windows PowerShell 5.1 reads BOM-less scripts as ANSI.
[CmdletBinding()]
param(
    [string]$Repo = '',            # owner/name; defaults to the origin remote
    [string]$Workflow = 'docker.yml',
    [string]$Ref = 'main',
    [string]$Tag = '',
    [string]$Platforms = 'linux/arm64,linux/amd64',
    [switch]$NoPush,
    [string]$Token = '',
    [switch]$Wait
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot

if (-not $Token) { $Token = $env:GITHUB_TOKEN }
if (-not $Token) { $Token = $env:GH_TOKEN }

if (-not $Repo) {
    $remote = (& git -C $root remote get-url origin 2>$null)
    if ($LASTEXITCODE -eq 0 -and $remote) {
        if ($remote -match 'github\.com[:/](?<owner>[^/]+)/(?<name>[^/.]+?)(\.git)?$') {
            $Repo = "$($Matches.owner)/$($Matches.name)"
        }
    }
}
if (-not $Repo) { throw 'Repo not given and origin remote is not a GitHub URL. Pass -Repo owner/name.' }

$inputs = @{
    ref       = $Ref
    tag       = $Tag
    platforms = $Platforms
    push      = (-not $NoPush)
}

if ($Token) {
    $uri = "https://api.github.com/repos/$Repo/actions/workflows/$Workflow/dispatches"
    $body = @{ ref = $Ref; inputs = $inputs } | ConvertTo-Json -Depth 5
    $headers = @{
        Authorization        = "Bearer $Token"
        Accept               = 'application/vnd.github+json'
        'X-GitHub-Api-Version' = '2022-11-28'
        'User-Agent'         = 'modelharbor-trigger-script'
    }
    Invoke-RestMethod -Method Post -Uri $uri -Headers $headers -Body $body -ContentType 'application/json' | Out-Null
    Write-Host "dispatched $Workflow on $Repo@$Ref (platforms=$Platforms, push=$(-not $NoPush))"

    if ($Wait) {
        Write-Host 'waiting for the run to appear...'
        $runsUri = "https://api.github.com/repos/$Repo/actions/workflows/$Workflow/runs?event=workflow_dispatch&per_page=5"
        $deadline = (Get-Date).AddMinutes(2)
        $run = $null
        while ((Get-Date) -lt $deadline) {
            Start-Sleep -Seconds 5
            $runs = Invoke-RestMethod -Method Get -Uri $runsUri -Headers $headers
            $run = $runs.workflow_runs | Where-Object { $_.head_branch -eq $Ref } | Select-Object -First 1
            if ($run) { break }
        }
        if ($run) { Write-Host "run: $($run.html_url) (status=$($run.status))" }
        else { Write-Host 'run not found yet; check the Actions tab.' }
    }
}
elseif (Get-Command gh -ErrorAction SilentlyContinue) {
    $ghArgs = @('workflow', 'run', $Workflow, '--repo', $Repo, '--ref', $Ref,
        '-f', "ref=$Ref", '-f', "tag=$Tag", '-f', "platforms=$Platforms", '-f', "push=$((-not $NoPush).ToString().ToLower())")
    & gh @ghArgs
    if ($LASTEXITCODE -ne 0) { throw "gh workflow run failed (exit $LASTEXITCODE)" }
    Write-Host "dispatched $Workflow on $Repo@$Ref via gh"
}
else {
    throw 'No credentials: set GITHUB_TOKEN (or GH_TOKEN), pass -Token, or install the gh CLI.'
}
