# 进程级冒烟：启动 mock 上游与 harbormaster 两个真实进程，走一遍主链路后清理。
# 用法：.\scripts\smoke.ps1
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
# internal/httpapi embeds web/dist; ensure a clean checkout has it.
if (!(Test-Path -LiteralPath (Join-Path $root 'web\dist\index.html'))) {
    & (Join-Path $PSScriptRoot 'build.ps1')
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
}
$data = Join-Path $env:TEMP ("modelharbor-smoke-" + [guid]::NewGuid().ToString('N').Substring(0, 8))
$admin = 'smoke-admin-token-0123456789abcdef'
$appPort = 18083
$mockPort = 19090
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

try {
    New-Item -ItemType Directory -Force -Path $data, (Join-Path $root 'bin') | Out-Null
    & (Join-Path $PSScriptRoot 'go.ps1') build -o (Join-Path $root 'bin\mockupstream.exe') ./cmd/mockupstream
    if ($LASTEXITCODE -ne 0) { throw 'build mockupstream failed' }
    & (Join-Path $PSScriptRoot 'go.ps1') build -o (Join-Path $root 'bin\harbormaster.exe') ./cmd/harbormaster
    if ($LASTEXITCODE -ne 0) { throw 'build harbormaster failed' }

    $mockProc = Start-Process -FilePath (Join-Path $root 'bin\mockupstream.exe') `
        -ArgumentList @('-addr', "127.0.0.1:$mockPort", '-models', 'deepseek-v4-pro,qwen-max', '-key', 'sk-upstream') `
        -PassThru -WindowStyle Hidden
    if (-not (Wait-Port '127.0.0.1' $mockPort 15)) { throw 'mock upstream did not start' }

    $env:MODELHARBOR_ADDRESS = "127.0.0.1:$appPort"
    $env:MODELHARBOR_DATA_DIR = $data
    $env:MODELHARBOR_ADMIN_TOKEN = $admin
    $appProc = Start-Process -FilePath (Join-Path $root 'bin\harbormaster.exe') `
        -PassThru -WindowStyle Hidden -RedirectStandardOutput (Join-Path $data 'app.out.log') `
        -RedirectStandardError (Join-Path $data 'app.err.log')
    if (-not (Wait-Http "$appBase/healthz" 20)) { throw 'harbormaster did not start' }

    $site = (Admin 'POST' '/api/v1/admin/sites' @{ name = 'smoke'; platform = 'sub2api'; baseUrl = $mockBase; enabled = $true }).site
    $account = (Admin 'POST' "/api/v1/admin/sites/$($site.id)/accounts" @{ name = 'main'; credential = 'sk-upstream'; enabled = $true }).account
    $token = (Admin 'POST' "/api/v1/admin/accounts/$($account.id)/tokens" @{ name = 'key-1'; credential = 'sk-upstream'; enabled = $true }).token
    $gatewayBody = @{
        billingMode = 'balance'; billingValidUntil = (Get-Date).ToUniversalTime().AddHours(24).ToString('o')
        concurrency = 0; rpmLimit = 0; manualRate = 1.0
    }
    Admin 'PUT' "/api/v1/admin/tokens/$($token.id)/gateway" $gatewayBody | Out-Null
    # 冒烟实例提高同源探测速率（规格默认 2/分钟），让首探队列按 1 秒节拍完成。
    $poolBody = @{
        version = 0; enabled = $true; autoProbe = $true; probeRatePerMinute = 60
        refreshMinutes = 30; probeValidityHours = 24; discoveryDailyLimit = 1000; trafficFreshMinutes = 10
        protocols = @('chat', 'messages', 'responses')
    }
    Admin 'PUT' "/api/v1/admin/tokens/$($token.id)/model-pool" $poolBody | Out-Null
    $catalog = Admin 'POST' "/api/v1/admin/tokens/$($token.id)/models"
    Write-Host "catalog: $(@($catalog.models | ForEach-Object { $_.name }) -join ',')"

    # 首探队列 1 秒节拍；等待每个模型都有 chat 证据，再认为主链路可验收。
    $deadline = (Get-Date).AddSeconds(180)
    do {
        Start-Sleep -Seconds 3
        $pools = @((Admin 'GET' '/api/v1/admin/model-pools').models)
    } while (
        (@($pools | Where-Object { $_.protocols.chat -ge 1 }).Count -lt 2) -and ((Get-Date) -lt $deadline)
    )
    if (@($pools | Where-Object { $_.protocols.chat -ge 1 }).Count -lt 2) {
        $log = Join-Path $data 'app.out.log'
        if (Test-Path $log) { Copy-Item $log (Join-Path $root 'smoke-app.log') -Force; Get-Content $log -Tail 30 | ForEach-Object { Write-Host "app: $_" } }
        throw "chat evidence not ready: $($pools | ConvertTo-Json -Depth 6 -Compress)"
    }
    $routes = @((Admin 'GET' '/api/v1/admin/routes').routes)
    if (@($routes | Where-Object { $_.channels.Count -gt 0 }).Count -lt 2) { throw 'routes not ready' }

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
        name = 'smoke-key'; enabled = $true; budgetMicro = 100000000; scope = @{ mode = 'all' }
    }
    $secret = $issued.secret
    $headers = @{ Authorization = "Bearer $secret" }

    $models = Invoke-RestMethod -Uri "$appBase/v1/models" -Headers $headers -TimeoutSec 30
    $chatBody = @{ model = 'deepseek-v4-pro'; max_tokens = 16; messages = @(@{ role = 'user'; content = 'Reply with 42' }) } |
        ConvertTo-Json -Depth 8 -Compress
    $chat = Invoke-RestMethod -Uri "$appBase/v1/chat/completions" -Method Post -Headers $headers `
        -ContentType 'application/json; charset=utf-8' -Body $chatBody -TimeoutSec 60
    $reqs = Admin 'GET' '/api/v1/admin/requests?page=1&pageSize=20'
    $succeeded = @($reqs.items | Where-Object { $_.status -eq 'succeeded' })

    "site=$($site.id) account=$($account.id) token=$($token.id) routes=$($routes.Count) models=$($models.data.Count) chatModel=$($chat.model) requests=$($reqs.total) succeeded=$($succeeded.Count)"
    if ($models.data.Count -lt 2) { throw 'visible models missing' }
    if ($chat.model -ne 'deepseek-v4-pro') { throw "chat model mismatch: $($chat.model)" }
    if ($succeeded.Count -lt 1) { throw 'no succeeded request recorded' }
    if (-not $succeeded[0].settledMicro -or $succeeded[0].settledMicro -le 0) { throw 'settledMicro missing' }
    'smoke: OK'
} finally {
    foreach ($p in @($appProc, $mockProc)) {
        if ($null -ne $p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    }
    Start-Sleep -Milliseconds 300
    Remove-Item -LiteralPath $data -Recurse -Force -ErrorAction SilentlyContinue
}
