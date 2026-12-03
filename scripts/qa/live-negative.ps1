$ErrorActionPreference='Stop'
$root='http://127.0.0.1:18080';$base="$root/api/v1/admin"
New-Item -ItemType Directory -Path '.tmp/adversarial' -Force | Out-Null
$admin=@{Authorization='Bearer '+(Get-Content data/admin.token -Raw).Trim()}
$preflight=Invoke-RestMethod "$base/tokens/2/gateway" -Headers $admin
if ([DateTimeOffset]::Parse($preflight.validUntil) -ge [DateTimeOffset]::UtcNow) {
 throw '本脚本仅对计费确认已过期的数据运行，以保证异常请求不会访问真实推理上游。请在隔离环境验证有效计费配置。'
}
$results=[Collections.Generic.List[object]]::new();$temporary=[Collections.Generic.List[int]]::new()
function Snapshot {
 $s=[ordered]@{}
 foreach($p in @('sites','sites/1/accounts','accounts/1/tokens','routes','routes/1/gateway','routes/2/gateway','tokens/2/gateway','tokens/2/models','accounts/1/session')) { $s[$p]=Invoke-RestMethod "$base/$p" -Headers $admin }
 $s | ConvertTo-Json -Depth 20 -Compress
}
function Check($name,$method,$path,$body,$expected,$headers=$admin,$expectedCode='') {
 $args=@{Uri="$root$path";Method=$method;Headers=$headers;SkipHttpErrorCheck=$true;TimeoutSec=20}
 if($null -ne $body){$args.Body=if($body -is [string]){$body}else{$body|ConvertTo-Json -Depth 12 -Compress};$args.ContentType='application/json'}
 $response=Invoke-WebRequest @args
 $code='';try { $obj=$response.Content|ConvertFrom-Json; if($obj.error.code){$code=[string]$obj.error.code}else{$code=[string]$obj.error.message} }catch{}
 $pass=($expected -contains [int]$response.StatusCode) -and (!$expectedCode -or $code -eq $expectedCode)
 $results.Add([pscustomobject]@{test=$name;method=$method;path=$path;expected=($expected -join '/');http=[int]$response.StatusCode;code=$code;passed=$pass;requestId=[string]($response.Headers['X-Request-Id']|Select-Object -First 1)})
}
function NewTestKey($rpm=200,$expires='') {
 if(!$expires){$expires=[DateTime]::UtcNow.AddMinutes(15).ToString('o')}
 $data=@{name=('异常测试-'+[Guid]::NewGuid().ToString('N').Substring(0,8));enabled=$true;routeIds=@(1);siteIds=@(1);accountIds=@(1);tokenIds=@(2);maxRpm=$rpm;maxInflight=1;expiresAt=$expires}
 $k=Invoke-RestMethod "$base/downstream-keys" -Method Post -Headers $admin -ContentType 'application/json' -Body ($data|ConvertTo-Json)
 $temporary.Add([int]$k.key.id);return $k
}
$before=Snapshot
try {
 Check '管理接口无凭证' GET '/api/v1/admin/sites' $null @(401) @{}
 Check '管理接口错误凭证' GET '/api/v1/admin/sites' $null @(401) @{Authorization='Bearer invalid-test'}
 Check '管理接口错误鉴权格式' GET '/api/v1/admin/sites' $null @(401) @{Authorization='Basic invalid'}
 Check '查询参数不能替代管理鉴权' GET '/api/v1/admin/sites?key=invalid' $null @(401) @{}
 foreach($id in @('0','-1','abc','9223372036854775808')) {Check "非法记录编号 $id" GET "/api/v1/admin/sites/$id/accounts" $null @(400)}
 Check '不存在站点' GET '/api/v1/admin/sites/999999/accounts' $null @(404)
 Check '不存在账号' GET '/api/v1/admin/accounts/999999/tokens' $null @(404)
 Check '不存在请求' GET '/api/v1/admin/requests/does-not-exist' $null @(404)
 foreach($q in @('page=0','page=-1','page=abc','page=1000001','pageSize=0','pageSize=101','keyId=-1','keyId=abc','status=made_up','model=bad%0Amodel')) {Check "日志查询非法参数 $q" GET "/api/v1/admin/requests?$q" $null @(400)}
 Check '管理接口空 JSON' POST '/api/v1/admin/sites' '' @(400)
 Check '管理接口截断 JSON' POST '/api/v1/admin/sites' '{' @(400)
 Check '管理接口多份 JSON' POST '/api/v1/admin/sites' '{} {}' @(400)
 Check '管理接口未知字段' POST '/api/v1/admin/sites' @{surprise='invalid'} @(400)
 foreach($url in @('file:///etc/passwd','ftp://example.test','https://user:pass@example.test','https://example.test/v1','https://example.test?key=value')) {Check "非法站点地址 $url" POST '/api/v1/admin/sites' @{name='invalid-test';platform='sub2api';baseUrl=$url} @(400)}
 Check '预留平台不开放' POST '/api/v1/admin/sites' @{name='invalid-test';platform='one-api';baseUrl='https://example.test'} @(400)
 Check '空白站点名称' POST '/api/v1/admin/sites' @{name=' ';platform='sub2api';baseUrl='https://example.test'} @(400)
 foreach($patch in @(@{globalWeight=-1},@{globalWeight=101},@{proxyUrl='file:///tmp/proxy'},@{customHeaders=@(@{key='Authorization';value='invalid-test'})},@{paramOverride=@{model='override'}},@{paramOverride=@{temperature=3}})) {
  $b=@{name='invalid-test';platform='sub2api';baseUrl='https://example.test'};foreach($k in $patch.Keys){$b[$k]=$patch[$k]};Check ('非法站点选项 '+($patch.Keys -join ',')) POST '/api/v1/admin/sites' $b @(400)
 }
 Check '站点开关缺值' PATCH '/api/v1/admin/sites/1' @{} @(400)
 Check '账号开关类型错误' PATCH '/api/v1/admin/accounts/1' @{enabled='yes'} @(400)
 Check 'Key 开关缺值' PATCH '/api/v1/admin/tokens/2' @{} @(400)
 Check '不存在站点不能添加账号' POST '/api/v1/admin/sites/999999/accounts' @{name='invalid-parent'} @(404)
 Check '模型 Key 不得为空' POST '/api/v1/admin/accounts/1/tokens' @{name='invalid-test';apiKey=''} @(400)
 Check '管理凭证不得含换行' PUT '/api/v1/admin/accounts/999999/credential' @{accessToken="invalid`ncredential"} @(400,404)
 foreach($size in @(0,1,201,1001,-1)) {Check "非法账单分页 $size" PUT '/api/v1/admin/accounts/1/billing-options' @{pageSize=$size} @(400)}
 Check '非法同步间隔' PUT '/api/v1/admin/accounts/1/management' @{autoSync=$false;intervalMinutes=1;notes=''} @(400)
 Check '过期计费有效期不允许保存' PUT '/api/v1/admin/tokens/2/gateway' @{billingMode='balance';effectiveRate=0.08;validUntil='2000-01-01T00:00:00Z';maxAccountInflight=2;maxKeyInflight=2} @(400)
 Check '负数倍率不允许保存' PUT '/api/v1/admin/tokens/2/gateway' @{billingMode='balance';effectiveRate=-1;validUntil=[DateTime]::UtcNow.AddMinutes(1).ToString('o');maxAccountInflight=2;maxKeyInflight=2} @(400)
 $validPolicy=@{name='invalid-policy';routeIds=@(1);maxRpm=20;maxInflight=1}
 foreach($patch in @(@{routeIds=@()},@{routeIds=@(999999)},@{routeIds=@(1,1)},@{siteIds=@(999999)},@{accountIds=@(999999)},@{tokenIds=@(999999)},@{maxRpm=0},@{maxInflight=0},@{budgetMicro=-1},@{maxRequestMicro=-1},@{minRate=2;maxRate=1},@{strategy='invalid'},@{expiresAt='2000-01-01T00:00:00Z'})) {
  $b=@{};foreach($k in $validPolicy.Keys){$b[$k]=$validPolicy[$k]};foreach($k in $patch.Keys){$b[$k]=$patch[$k]};Check ('非法下游策略 '+($patch.Keys -join ',')) POST '/api/v1/admin/downstream-keys' $b @(400)
 }
 $key=NewTestKey;$dh=@{Authorization='Bearer '+$key.secret}
 Check '下游 Key 不得访问管理接口' GET '/api/v1/admin/sites' $null @(401) $dh
 $chat=@{model='test-ds-deepseek-v4-pro';messages=@(@{role='user';content='Never send upstream.'});max_tokens=8}
 Check '转发无凭证' POST '/v1/chat/completions' $chat @(401) @{}
 Check '转发错误鉴权格式' POST '/v1/chat/completions' $chat @(401) @{Authorization='Basic invalid'}
 Check '互相冲突的凭证' POST '/v1/chat/completions' $chat @(401) @{Authorization='Bearer '+$key.secret;'x-api-key'='conflicting-test'}
 Check '普通接口拒绝查询参数鉴权' POST '/v1/chat/completions?key=invalid-test' $chat @(401) @{}
 Check '不支持的接口' POST '/v1/invalid' $chat @(404) $dh
 Check '错误 HTTP 方法' GET '/v1/chat/completions' $null @(404) $dh
 foreach($raw in @('','{','null','[]','true','{} {}')) {Check "转发非法 JSON [$raw]" POST '/v1/chat/completions' $raw @(400) $dh}
 foreach($m in @($null,'','bad model',"bad`nmodel",123)) {Check '非法模型名称或类型' POST '/v1/chat/completions' @{model=$m;max_tokens=8} @(400) $dh}
 Check '越权模型路由' POST '/v1/chat/completions' @{model='test-ds-deepseek-v4.1-flash';max_tokens=8;messages=$chat.messages} @(403) $dh
 Check 'SQL 字符串不被当作路由' POST '/v1/chat/completions' @{model="x' OR 1=1 --";max_tokens=8} @(400,403) $dh
 Check 'stream 类型错误' POST '/v1/chat/completions' @{model=$chat.model;max_tokens=8;stream='true'} @(400) $dh
 foreach($n in @(0,-1,1000001,1.5,'eight')) {Check "输出上限非法 $n" POST '/v1/chat/completions' @{model=$chat.model;max_tokens=$n} @(400) $dh}
 Check '冲突输出上限字段' POST '/v1/chat/completions' @{model=$chat.model;max_tokens=8;max_completion_tokens=8} @(400) $dh
 Check 'Chat 不能使用 Responses 上限字段' POST '/v1/chat/completions' @{model=$chat.model;max_output_tokens=8} @(400) $dh
 Check 'Messages 缺少必填输出上限' POST '/v1/messages' @{model=$chat.model;messages=$chat.messages} @(400) $dh
 Check 'Responses 拒绝状态续接' POST '/v1/responses' @{model=$chat.model;input='test';max_output_tokens=8;previous_response_id='resp-invalid'} @(400) $dh
 Check 'Responses 拒绝后台执行' POST '/v1/responses' @{model=$chat.model;input='test';max_output_tokens=8;background=$true} @(400) $dh
 Check '拒绝跨请求会话引用' POST '/v1/chat/completions' @{model=$chat.model;max_tokens=8;conversation='invalid'} @(400) $dh
 Check '拒绝多模态图片' POST '/v1/chat/completions' @{model=$chat.model;max_tokens=8;messages=@(@{role='user';content=@(@{type='image_url';image_url=@{url='https://example.test/image.png'}})})} @(400) $dh
 Check '拒绝付费内建工具' POST '/v1/responses' @{model=$chat.model;max_output_tokens=8;input='test';tools=@(@{type='web_search'})} @(400) $dh
 Check '拒绝超过 8MiB 正文' POST '/v1/chat/completions' ('x'*(8*1024*1024+1)) @(413) $dh
 Check 'Gemini 凭证冲突' POST "/v1beta/models/$($chat.model):generateContent?key=conflicting-test" @{contents=@()} @(401) $dh
 Check 'Gemini 错误 generationConfig 类型' POST "/v1beta/models/$($chat.model):generateContent" @{generationConfig='bad'} @(400) $dh
 Check 'Gemini 非法输出上限' POST "/v1beta/models/$($chat.model):generateContent" @{generationConfig=@{maxOutputTokens=0}} @(400) $dh
 # These calls can only proceed to local routing while the existing confirmation is expired.
 $cfg=Invoke-RestMethod "$base/tokens/2/gateway" -Headers $admin
 if([DateTimeOffset]::Parse($cfg.validUntil) -lt [DateTimeOffset]::UtcNow) {
  $rateKey=NewTestKey 2;$rh=@{Authorization='Bearer '+$rateKey.secret}
  Check '过期计费拦截/RPM 第一次' POST '/v1/chat/completions' $chat @(503) $rh 'no_eligible_upstream'
  Check '过期计费拦截/RPM 第二次' POST '/v1/chat/completions' $chat @(503) $rh 'no_eligible_upstream'
  Check 'RPM 超限第三次' POST '/v1/chat/completions' $chat @(429) $rh 'key_limit_or_budget_exceeded'
 }
 Invoke-RestMethod "$base/downstream-keys/$($key.key.id)" -Method Patch -Headers $admin -ContentType 'application/json' -Body '{"enabled":false}' | Out-Null
 Check '停用 Key 立即拒绝' POST '/v1/chat/completions' $chat @(401) $dh
 Invoke-RestMethod "$base/downstream-keys/$($key.key.id)" -Method Patch -Headers $admin -ContentType 'application/json' -Body '{"revoke":true}' | Out-Null
 Check '吊销 Key 不能重新启用' PATCH "/api/v1/admin/downstream-keys/$($key.key.id)" @{enabled=$true} @(409)
 Check '吊销 Key 请求拒绝' POST '/v1/chat/completions' $chat @(401) $dh
 Check '吊销 Key 不能获取模型列表' GET '/v1/models' $null @(401) $dh
} finally {
 foreach($id in $temporary){Invoke-RestMethod "$base/downstream-keys/$id" -Method Patch -Headers $admin -ContentType 'application/json' -Body '{"revoke":true}' | Out-Null}
 $after=Snapshot
 $keys=Invoke-RestMethod "$base/downstream-keys" -Headers $admin
 $cleanup=@($keys | Where-Object {$_.id -in $temporary}) | Select-Object id,enabled,revoked
 $report=[ordered]@{testedAt=(Get-Date -Format o);total=$results.Count;passed=@($results|Where-Object passed).Count;failed=@($results|Where-Object {!$_.passed}).Count;configurationUnchanged=($before -eq $after);temporaryKeys=$cleanup;tests=$results;billing=(Invoke-RestMethod "$base/billing-sync" -Headers $admin);health=(Invoke-RestMethod "$root/healthz").status}
 $report | ConvertTo-Json -Depth 15 | Set-Content '.tmp/adversarial/live-results.json' -Encoding utf8
 [pscustomobject]$report | Select-Object testedAt,total,passed,failed,configurationUnchanged,temporaryKeys,health | ConvertTo-Json -Depth 6
 $results | Where-Object {!$_.passed} | ConvertTo-Json -Depth 5
}

if ($report.failed -gt 0 -or !$report.configurationUnchanged -or @($cleanup | Where-Object { !$_.revoked -or $_.enabled }).Count -gt 0) { exit 1 }
