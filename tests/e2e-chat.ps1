# GateHub 端到端数据面验收（Windows PowerShell）
# 覆盖：root 登录 → 创建渠道（指向本地假上游）→ 用户令牌 → 非流式 chat → 流式 chat → 用量与余额变化
# 用法：powershell -ExecutionPolicy Bypass -File tests/e2e-chat.ps1
param(
    [string]$BaseUrl = "http://127.0.0.1:8420",
    [string]$MockUrl = "http://127.0.0.1:9100",
    [int]$WaitSeconds = 20
)

$ErrorActionPreference = "Stop"
$script:failed = 0
function Step($n) { Write-Host "`n== $n" -ForegroundColor Cyan }
function Assert-True($cond, $msg) {
    if ($cond) { Write-Host "  ✅ $msg" -ForegroundColor Green }
    else { Write-Host "  ❌ $msg" -ForegroundColor Red; $script:failed++ }
}
function Invoke-Json($uri, $method, $body, $headers) {
    $p = @{ Uri = $uri; Method = $method; UseBasicParsing = $true; TimeoutSec = 30 }
    if ($headers) { $p.Headers = $headers }
    if ($body) { $p.Body = ($body | ConvertTo-Json -Depth 8); $p.ContentType = "application/json" }
    try {
        $r = Invoke-WebRequest @p
        return @{ ok = $true; status = $r.StatusCode; data = ($r.Content | ConvertFrom-Json); raw = $r.Content; headers = $r.Headers }
    } catch {
        $resp = $_.Exception.Response
        $code = if ($resp) { $resp.StatusCode.value__ } else { 0 }
        $text = ""
        try { $text = (New-Object System.IO.StreamReader($resp.GetResponseStream())).ReadToEnd() } catch { }
        return @{ ok = $false; status = $code; raw = $text; data = $null; headers = $null }
    }
}

$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$gw = Join-Path $root "bin\gatehub.exe"
$mock = Join-Path $root "bin\mockupstream.exe"
$cfg = Join-Path $root "config.local.yaml"
foreach ($f in @($gw, $mock)) { if (-not (Test-Path $f)) { Write-Host "缺少 $f，先运行 scripts/dev.ps1 build" -ForegroundColor Red; exit 1 } }

$p1 = Start-Process -FilePath $mock -ArgumentList "--addr", "127.0.0.1:9100", "--latency", "10ms", "--per-token", "5ms", "--tokens", "8" `
    -RedirectStandardOutput "$env:TEMP\gh-mock.log" -RedirectStandardError "$env:TEMP\gh-mock.err" -PassThru
$p2 = Start-Process -FilePath $gw -ArgumentList "--config", $cfg `
    -RedirectStandardOutput "$env:TEMP\gh-e2e.log" -RedirectStandardError "$env:TEMP\gh-e2e.err" -PassThru
Write-Host "mock PID=$($p1.Id) gateway PID=$($p2.Id)"

try {
    # 假上游也可能被 Defender 首次扫描拖慢（进程起来了但还没 listen），
    # 先等它自己可用，避免把「上游未就绪」误判成「渠道不可用」。
    Step "等待假上游就绪"
    $mockReady = $false
    for ($i = 0; $i -lt $WaitSeconds; $i++) {
        try { if ((Invoke-WebRequest "$MockUrl/v1/models" -UseBasicParsing -TimeoutSec 2).StatusCode -eq 200) { $mockReady = $true; break } } catch { }
        if ($p1.HasExited) { break }
        Start-Sleep -Milliseconds 500
    }
    Assert-True $mockReady "假上游 $MockUrl 可用（PID=$($p1.Id)）"
    if (-not $mockReady) {
        if ($p1.HasExited) { throw "假上游进程已退出（exit=$($p1.ExitCode)），日志：$env:TEMP\gh-mock.err" }
        throw "假上游 ${WaitSeconds}s 内未就绪：$MockUrl"
    }

    Step "等待就绪"
    $ready = $false
    for ($i = 0; $i -lt $WaitSeconds; $i++) {
        Start-Sleep -Seconds 1
        try { if ((Invoke-WebRequest "$BaseUrl/healthz" -UseBasicParsing -TimeoutSec 2).StatusCode -eq 200) { $ready = $true; break } } catch { }
    }
    Assert-True $ready "gateway healthz 200"

    Step "root 登录"
    $login = Invoke-Json "$BaseUrl/api/v1/auth/login" "Post" @{ account = "root"; password = "Admin@12345" }
    Assert-True $login.ok "root 登录成功（$($login.status)）"
    if (-not $login.ok) { throw "root 登录失败：$($login.raw)（检查 mem 种子管理员口令是否为 Admin@12345）" }
    $rootH = @{ Authorization = "Bearer $($login.data.access_token)" }

    Step "创建渠道（指向假上游）"
    $chBody = @{
        name     = "mock-openai"
        type     = "openai"
        base_url = $MockUrl
        api_key  = "sk-mock-upstream"
        groups   = @("default")
        models   = @("gpt-4o-mini")
        priority = 10
        weight   = 100
    }
    $ch = Invoke-Json "$BaseUrl/api/v1/admin/channels" "Post" $chBody $rootH
    Assert-True $ch.ok "渠道创建成功（$($ch.status)）"
    if (-not $ch.ok) {
        Write-Host "    响应：$($ch.raw)" -ForegroundColor Yellow
        Write-Host "    若提示 master.key 相关 → 说明本地 master.key 未配置，属预期（ephemeral 模式仍可加密）" -ForegroundColor Yellow
    }

    Step "渠道连通性测试"
    # 后端 loadChannel 支持用渠道名精确定位（避开列表返回 id 形态差异）
    $t = Invoke-Json "$BaseUrl/api/v1/admin/channels/mock-openai/test" "Post" @{} $rootH
    Assert-True ($t.ok -and $t.data.ok) "测试接口可用（ok=$($t.data.ok), latency=$($t.data.latency_ms)ms, err=$($t.data.error)）"

    Step "普通用户与令牌"
    $sfx = Get-Random -Minimum 10000 -Maximum 99999
    $reg = Invoke-Json "$BaseUrl/api/v1/auth/register" "Post" @{ username = "e2e$sfx"; password = "E2e@123456"; email = "e2e$sfx@test.local" }
    Assert-True $reg.ok "注册成功"
    $userH = @{ Authorization = "Bearer $($reg.data.access_token)" }

    # 新用户余额为 0，预扣会 402：由 root 给该用户充值 10 元（模拟人工充值）
    $me = Invoke-Json "$BaseUrl/api/v1/user/me" "Get" $null $userH
    Assert-True ($me.ok) "读取自身资料"
    $userUuid = $me.data.user.id
    Assert-True ([bool]$userUuid) "拿到用户 UUID（$userUuid）"
    $recharge = Invoke-Json "$BaseUrl/api/v1/admin/users/$userUuid" "Patch" @{ quota_delta_yuan = "10" } $rootH
    Assert-True ($recharge.ok) "额度充值成功（10 元，状态 $($recharge.status)）"

    $tk = Invoke-Json "$BaseUrl/api/v1/tokens" "Post" @{ name = "e2e-key" } $userH
    Assert-True $tk.ok "令牌创建成功"
    $apiKey = $tk.data.key
    $dataH = @{ Authorization = "Bearer $apiKey" }

    Step "非流式 chat"
    $chatBody = @{ model = "gpt-4o-mini"; messages = @(@{ role = "user"; content = "你好" }); max_tokens = 8; stream = $false }
    $chat = Invoke-Json "$BaseUrl/v1/chat/completions" "Post" $chatBody $dataH
    Assert-True $chat.ok "chat 200（$($chat.status)）"
    if ($chat.ok) {
        Assert-True ([bool]$chat.data.choices) "响应含 choices"
        Assert-True ([int]$chat.data.usage.total_tokens -gt 0) "响应含 usage（total=$($chat.data.usage.total_tokens)）"
        Assert-True ([bool]$chat.headers["X-Gatehub-Channel"]) "响应头含 X-GateHub-Channel"
    } else { Write-Host "    $($chat.raw)" -ForegroundColor Yellow }

    Step "流式 chat（逐块到达）"
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $req = [System.Net.HttpWebRequest]::Create("$BaseUrl/v1/chat/completions")
    $req.Method = "POST"
    $req.ContentType = "application/json"
    $req.Headers.Add("Authorization", "Bearer $apiKey")
    $req.Timeout = 60000
    $req.ReadWriteTimeout = 60000
    $payload = [System.Text.Encoding]::UTF8.GetBytes((@{ model = "gpt-4o-mini"; messages = @(@{ role = "user"; content = "数到 8" }); max_tokens = 8; stream = $true } | ConvertTo-Json -Depth 5))
    $req.ContentLength = $payload.Length
    $rs = $req.GetRequestStream(); $rs.Write($payload, 0, $payload.Length); $rs.Close()
    $resp = $req.GetResponse()
    $cc = $resp.Headers["Cache-Control"]
    $accel = $resp.Headers["X-Accel-Buffering"]
    Assert-True ($cc -and $cc.Contains("no-transform")) "响应头 Cache-Control 含 no-transform（实际：$cc）"
    Assert-True ($accel -eq "no") "响应头 X-Accel-Buffering=no（实际：$accel）"
    $reader = New-Object System.IO.StreamReader($resp.GetResponseStream())
    $lines = @()
    $firstChunkMs = -1
    while (-not $reader.EndOfStream) {
        $line = $reader.ReadLine()
        if ($null -eq $line) { break }
        if ($line.StartsWith("data: ")) {
            if ($firstChunkMs -lt 0) { $firstChunkMs = $sw.ElapsedMilliseconds }
            $lines += $line
        }
        if ($line -eq "data: [DONE]") { break }
    }
    $reader.Close(); $resp.Close()
    $totalMs = $sw.ElapsedMilliseconds
    Assert-True ($lines.Count -ge 2) "收到多个 SSE 事件（$($lines.Count) 个）"
    Assert-True ($firstChunkMs -ge 0 -and $firstChunkMs -lt $totalMs) "首块先于结束到达（TTFT≈${firstChunkMs}ms，总 ${totalMs}ms）"
    Assert-True ($lines[-1] -eq "data: [DONE]") "以 [DONE] 结束"

    Step "计费与用量落库"
    Start-Sleep -Milliseconds 800
    $dash = Invoke-Json "$BaseUrl/api/v1/user/dashboard" "Get" $null $userH
    Assert-True ($dash.ok) "dashboard 可用"
    if ($dash.ok) {
        $logs = Invoke-Json "$BaseUrl/api/v1/usage/logs" "Get" $null $userH
        Assert-True ($logs.ok -and $logs.data.total -ge 2) "用量明细已落库（$($logs.data.total) 条，期望 ≥2）"
        $sum = Invoke-Json "$BaseUrl/api/v1/usage/summary" "Get" $null $userH
        $costMicro = $sum.data.summary.cost_micro
        Assert-True ($sum.ok -and $costMicro -gt 0) "用量汇总可用（cost_micro=$costMicro，约 $(($costMicro / 1000000).ToString('0.######')) 元）"
        # 余额应因两次调用而减少（10 元 - 实际消耗）
        $me2 = Invoke-Json "$BaseUrl/api/v1/user/me" "Get" $null $userH
        $bal = $me2.data.user.quota_available
        Assert-True ($bal -gt 0 -and $bal -lt 10000000) "余额已扣减（quota_available_micro=$bal < 10,000,000）"
    }
}
catch {
    Write-Host "`n异常：$($_.Exception.Message)" -ForegroundColor Red
    $script:failed++
}
finally {
    foreach ($p in @($p2, $p1)) { if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force } }
    Write-Host "`n已停止测试进程"
}

Write-Host ""
if ($script:failed -eq 0) { Write-Host "端到端验收通过 ✅" -ForegroundColor Green; exit 0 }
Write-Host "端到端验收失败：$($script:failed) 项 ❌（日志：$env:TEMP\gh-e2e.log）" -ForegroundColor Red
exit 1