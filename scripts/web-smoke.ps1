# Browser smoke for the embedded console: builds the app, starts mock upstream +
# an isolated harbormaster, seeds one site/account/key/route/request, then drives
# the real UI with a local Edge/Chrome over DevTools (no browser library).
# M2 Wave A: browser-smoke.mjs also walks /cost, /pricing and /cache (zh + en),
# preflights the report endpoints and tolerates empty billing data (no amount required).
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$data = Join-Path $env:TEMP ('modelharbor-web-smoke-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
$shotDir = Join-Path $root '.tmp\web-smoke'
$admin = 'web-smoke-admin-token-0123456789abcdef'
$mgmtToken = 'smoke-mgmt-access-token'
$appPort = 18084
$mockPort = 19091
$appBase = "http://127.0.0.1:$appPort"
$mockBase = "http://127.0.0.1:$mockPort"
$mockProc = $null
$appProc = $null

function Wait-Http([string]$url, [int]$seconds = 20) {
    $deadline = (Get-Date).AddSeconds($seconds)
    while ((Get-Date) -lt $deadline) {
        try { Invoke-RestMethod -Uri $url -TimeoutSec 2 | Out-Null; return $true } catch { Start-Sleep -Milliseconds 250 }
    }
    return $false
}

function Wait-Port([string]$hostName, [int]$port, [int]$seconds = 20) {
    $deadline = (Get-Date).AddSeconds($seconds)
    while ((Get-Date) -lt $deadline) {
        $client = New-Object System.Net.Sockets.TcpClient
        try { $client.Connect($hostName, $port); $client.Close(); return $true }
        catch { $client.Dispose(); Start-Sleep -Milliseconds 250 }
    }
    return $false
}

function Admin([string]$method, [string]$path, $body = $null) {
    $params = @{
        Uri = "$appBase$path"; Method = $method; TimeoutSec = 30
        Headers = @{ Authorization = "Bearer $admin" }
    }
    if ($null -ne $body) {
        $params.ContentType = 'application/json; charset=utf-8'
        $params.Body = ($body | ConvertTo-Json -Depth 12 -Compress)
    }
    Invoke-RestMethod @params
}

function Find-Browser {
    if ($env:BROWSER_PATH -and (Test-Path -LiteralPath $env:BROWSER_PATH)) { return $env:BROWSER_PATH }
    $candidates = @(
        'C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe',
        'C:\Program Files\Microsoft\Edge\Application\msedge.exe',
        'C:\Program Files\Google\Chrome\Application\chrome.exe',
        'C:\Program Files (x86)\Google\Chrome\Application\chrome.exe'
    )
    foreach ($candidate in $candidates) {
        if (Test-Path -LiteralPath $candidate) { return $candidate }
    }
    throw 'No local Chromium browser found; set BROWSER_PATH.'
}

try {
    $browser = Find-Browser
    New-Item -ItemType Directory -Force -Path $data, (Join-Path $root 'bin'), $shotDir | Out-Null

    Write-Host 'building frontend and binaries...'
    & (Join-Path $PSScriptRoot 'build.ps1')
    if ($LASTEXITCODE -ne 0) { throw 'build failed' }
    & (Join-Path $PSScriptRoot 'go.ps1') build -o (Join-Path $root 'bin\mockupstream.exe') ./cmd/mockupstream
    if ($LASTEXITCODE -ne 0) { throw 'build mockupstream failed' }

    $mockProc = Start-Process -FilePath (Join-Path $root 'bin\mockupstream.exe') `
        -ArgumentList @('-addr', "127.0.0.1:$mockPort", '-models', 'deepseek-v4-pro,qwen-max', '-key', 'sk-upstream',
            '-mgmt-token', $mgmtToken) `
        -PassThru -WindowStyle Hidden
    if (-not (Wait-Port '127.0.0.1' $mockPort 15)) { throw 'mock upstream did not start' }

    $env:MODELHARBOR_ADDRESS = "127.0.0.1:$appPort"
    $env:MODELHARBOR_DATA_DIR = $data
    $env:MODELHARBOR_ADMIN_TOKEN = $admin
    # M2: let the reconciliation worker settle within the smoke run so /cost, /pricing and
    # /cache are walked with real settled rows when the mock usage ledger is available.
    # The walkthrough never requires amounts: an empty billing state still passes.
    $env:MODELHARBOR_BILLING_TICK_SECONDS = '1'
    $env:MODELHARBOR_BILLING_FIRST_READ_DELAY_SECONDS = '0'
    $env:MODELHARBOR_BILLING_PAGE_INTERVAL_SECONDS = '0'
    $env:MODELHARBOR_BILLING_PAGE_JITTER_SECONDS = '0'
    $env:MODELHARBOR_BILLING_ROUND_INTERVAL_SECONDS = '1'
    $appProc = Start-Process -FilePath (Join-Path $root 'bin\harbormaster.exe') `
        -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $data 'app.out.log') `
        -RedirectStandardError (Join-Path $data 'app.err.log')
    if (-not (Wait-Http "$appBase/healthz" 20)) { throw 'harbormaster did not start' }

    $site = (Admin 'POST' '/api/v1/admin/sites' @{ name = 'Demo Site'; platform = 'sub2api'; baseUrl = $mockBase; enabled = $true }).site
    # FR-UI-012: a second site with a session-connected account, so the site list shows
    # real upstream balance / today's cost instead of "unknown" on every row.
    $managedSite = (Admin 'POST' '/api/v1/admin/sites' @{ name = 'Managed Site'; platform = 'sub2api'; baseUrl = $mockBase; enabled = $true }).site
    Admin 'POST' "/api/v1/admin/sites/$($managedSite.id)/accounts/connect" @{
        name = 'Managed Account'; accessToken = $mgmtToken; refreshToken = 'smoke-refresh-token'
    } | Out-Null
    $account = (Admin 'POST' "/api/v1/admin/sites/$($site.id)/accounts" @{ name = 'Main Account'; credential = 'sk-upstream'; enabled = $true }).account
    $token = (Admin 'POST' "/api/v1/admin/accounts/$($account.id)/tokens" @{ name = 'Primary Key'; credential = 'sk-upstream'; enabled = $true }).token
    Admin 'PUT' "/api/v1/admin/tokens/$($token.id)/gateway" @{
        billingMode = 'balance'; billingValidUntil = (Get-Date).ToUniversalTime().AddHours(24).ToString('o')
        concurrency = 0; rpmLimit = 0; manualRate = 1.0
    } | Out-Null
    Admin 'PUT' "/api/v1/admin/tokens/$($token.id)/model-pool" @{
        version = 0; enabled = $true; autoProbe = $true; probeRatePerMinute = 60
        refreshMinutes = 30; probeValidityHours = 24; discoveryDailyLimit = 1000; trafficFreshMinutes = 10
        protocols = @('chat', 'messages', 'responses')
    } | Out-Null
    Admin 'POST' "/api/v1/admin/tokens/$($token.id)/models" | Out-Null

    $deadline = (Get-Date).AddSeconds(180)
    do {
        Start-Sleep -Seconds 2
        $pools = @((Admin 'GET' '/api/v1/admin/model-pools').models)
    } while (
        (@($pools | Where-Object { $_.protocols.chat -ge 1 }).Count -lt 2) -and ((Get-Date) -lt $deadline)
    )
    if (@($pools | Where-Object { $_.protocols.chat -ge 1 }).Count -lt 2) { throw 'probe evidence not ready' }

    $routes = @((Admin 'GET' '/api/v1/admin/routes').routes)
    if ($routes.Count -lt 1) { throw 'routes not ready' }
    foreach ($route in $routes) {
        $settings = Admin 'GET' "/api/v1/admin/routes/$($route.id)/gateway"
        $channels = @($route.channels | ForEach-Object {
            @{ channelId = $_.id; inputPriceMicro = 1000000; outputPriceMicro = 2000000 }
        })
        Admin 'PUT' "/api/v1/admin/routes/$($route.id)/gateway" @{
            strategy = 'priority'; maxAttempts = 3; timeoutSeconds = 60
            allowConversion = $false; channels = $channels; version = $settings.version
        } | Out-Null
    }

    $issued = Admin 'POST' '/api/v1/admin/downstream-keys' @{
        name = 'demo-key'; enabled = $true; budgetMicro = 100000000; scope = @{ mode = 'all' }
    }
    $secret = $issued.secret
    $chatBody = @{ model = 'deepseek-v4-pro'; max_tokens = 16; messages = @(@{ role = 'user'; content = 'Reply with 42' }) } |
        ConvertTo-Json -Depth 8 -Compress
    Invoke-RestMethod -Uri "$appBase/v1/chat/completions" -Method Post `
        -Headers @{ Authorization = "Bearer $secret" } `
        -ContentType 'application/json; charset=utf-8' -Body $chatBody -TimeoutSec 60 | Out-Null

    # Billing state is informational here: browser-smoke.mjs preflights the M2 report
    # endpoints (/consumption, /pricing, /cache, /billing-sync, ...) and fails with the
    # exact missing endpoint when the backend integration has not landed yet.
    try {
        $sync = Admin 'GET' '/api/v1/admin/billing-sync'
        Write-Host ("billing-sync: enabled={0} scopes={1}" -f $sync.enabled, @($sync.scopes).Count)
    } catch {
        Write-Host "billing-sync not available yet: $($_.Exception.Message)"
    }

    # Give the worker a short, bounded window to match the seeded rows so the pages can be
    # walked with real amounts. This never fails the run: empty billing data is valid.
    $billingDeadline = (Get-Date).AddSeconds(25)
    $billingReport = $null
    do {
        Start-Sleep -Milliseconds 500
        try { $billingReport = Admin 'GET' '/api/v1/admin/consumption' } catch { $billingReport = $null }
    } while (($null -eq $billingReport -or [int]$billingReport.totals.matched -lt 1) -and ((Get-Date) -lt $billingDeadline))
    if ($null -ne $billingReport) {
        Write-Host ("billing seed: matched={0} pending={1} probeCalls={2}" -f $billingReport.totals.matched, $billingReport.totals.pending, $billingReport.totals.probe.calls)
    } else {
        Write-Host 'billing seed: report not ready yet (empty-state walkthrough)'
    }

    $env:WEB_BASE = $appBase
    $env:ADMIN_TOKEN = $admin
    $env:BROWSER_PATH = $browser
    $env:SHOT_DIR = $shotDir
    & node (Join-Path $PSScriptRoot 'browser-smoke.mjs')
    if ($LASTEXITCODE -ne 0) { throw 'browser smoke failed' }
    'web-smoke: OK'
} catch {
    Write-Host "web-smoke failed: $($_.Exception.Message)"
    $log = Join-Path $data 'app.out.log'
    if (Test-Path -LiteralPath $log) { Get-Content -LiteralPath $log -Tail 30 | ForEach-Object { Write-Host "app: $_" } }
    exit 1
} finally {
    foreach ($p in @($appProc, $mockProc)) {
        if ($null -ne $p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    }
    Start-Sleep -Milliseconds 300
    Remove-Item -LiteralPath $data -Recurse -Force -ErrorAction SilentlyContinue
}
