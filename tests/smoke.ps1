# GateHub 本地冒烟脚本（Windows PowerShell）
# 用法：
#   powershell -ExecutionPolicy Bypass -File tests/smoke.ps1
# 前置：已执行 scripts/dev.ps1 build（生成 bin/gatehub.exe）
# 说明：使用 config.local.yaml（内存存储 + 内存缓存），零外部依赖。
param(
    [string]$BaseUrl = "http://127.0.0.1:8420",
    [int]$WaitSeconds = 20
)

$ErrorActionPreference = "Stop"
$script:failed = 0

function Write-Step($name) { Write-Host "`n== $name" -ForegroundColor Cyan }
function Assert-True($cond, $msg) {
    if ($cond) { Write-Host "  ✅ $msg" -ForegroundColor Green }
    else { Write-Host "  ❌ $msg" -ForegroundColor Red; $script:failed++ }
}

# 1. 启动进程
Write-Step "启动 gateway"
$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$exe = Join-Path $root "bin\gatehub.exe"
$cfg = Join-Path $root "config.local.yaml"
if (-not (Test-Path $exe)) { Write-Host "缺少 $exe，请先运行 scripts/dev.ps1 build" -ForegroundColor Red; exit 1 }

$log = Join-Path $env:TEMP "gatehub-smoke.log"
$p = Start-Process -FilePath $exe -ArgumentList "--config", $cfg, "--listen", "127.0.0.1:8420" `
    -RedirectStandardOutput $log -RedirectStandardError "$log.err" -PassThru
Write-Host "  PID = $($p.Id)，日志：$log"

try {
    # 2. 等待就绪
    Write-Step "等待 /readyz（最多 ${WaitSeconds}s）"
    $ready = $false
    for ($i = 0; $i -lt $WaitSeconds; $i++) {
        Start-Sleep -Seconds 1
        try {
            $r = Invoke-WebRequest -Uri "$BaseUrl/readyz" -UseBasicParsing -TimeoutSec 3
            if ($r.StatusCode -eq 200) { $ready = $true; break }
        } catch { }
    }
    Assert-True $ready "readyz 200"
    if ($ready) {
        $body = $r.Content | ConvertFrom-Json
        Write-Host "  instance_id=$($body.instance_id) config_hash=$($body.config_hash) db_version=$($body.db_version)"
    }

    Write-Step "健康与指标"
    $h = Invoke-WebRequest -Uri "$BaseUrl/healthz" -UseBasicParsing
    Assert-True ($h.StatusCode -eq 200) "healthz 200"
    $m = Invoke-WebRequest -Uri "$BaseUrl/metrics" -UseBasicParsing
    Assert-True ($m.Content -match "gatehub_http_requests_total") "metrics 暴露自定义指标"

    Write-Step "注册 / 登录"
    $suffix = Get-Random -Minimum 1000 -Maximum 9999
    $regBody = @{ username = "smoke$suffix"; password = "Smoke@12345"; email = "smoke$suffix@test.local" } | ConvertTo-Json
    $reg = Invoke-WebRequest -Uri "$BaseUrl/api/v1/auth/register" -Method Post -Body $regBody `
        -ContentType "application/json" -UseBasicParsing
    Assert-True ($reg.StatusCode -eq 200) "注册成功"
    $tokens = $reg.Content | ConvertFrom-Json
    Assert-True ([bool]$tokens.access_token) "返回 access_token"

    $loginBody = @{ account = "smoke$suffix"; password = "Smoke@12345" } | ConvertTo-Json
    $login = Invoke-WebRequest -Uri "$BaseUrl/api/v1/auth/login" -Method Post -Body $loginBody `
        -ContentType "application/json" -UseBasicParsing
    Assert-True ($login.StatusCode -eq 200) "登录成功"

    Write-Step "令牌 CRUD"
    $headers = @{ Authorization = "Bearer $($tokens.access_token)" }
    $tkBody = @{ name = "smoke-key" } | ConvertTo-Json
    $tk = Invoke-WebRequest -Uri "$BaseUrl/api/v1/tokens" -Method Post -Body $tkBody `
        -Headers $headers -ContentType "application/json" -UseBasicParsing
    Assert-True ($tk.StatusCode -eq 200) "创建令牌成功"
    $tkObj = $tk.Content | ConvertFrom-Json
    $apiKey = $tkObj.key
    Assert-True ($apiKey -like "sk-*") "返回一次性明文 key"

    $list = Invoke-WebRequest -Uri "$BaseUrl/api/v1/tokens" -Headers $headers -UseBasicParsing
    Assert-True ($list.StatusCode -eq 200) "令牌列表可读"

    Write-Step "数据面 /v1/models"
    $vm = Invoke-WebRequest -Uri "$BaseUrl/v1/models" -Headers @{ Authorization = "Bearer $apiKey" } -UseBasicParsing
    Assert-True ($vm.StatusCode -eq 200) "有效 key 可访问 /v1/models"
    $models = $vm.Content | ConvertFrom-Json
    Assert-True ($models.data.Count -gt 0) "模型列表非空（$($models.data.Count) 个）"

    Write-Step "鉴权失败路径"
    try {
        Invoke-WebRequest -Uri "$BaseUrl/v1/models" -Headers @{ Authorization = "Bearer sk-invalid" } `
            -UseBasicParsing -ErrorAction Stop | Out-Null
        Assert-True $false "无效 key 应返回 401"
    } catch {
        Assert-True ($_.Exception.Response.StatusCode.value__ -eq 401) "无效 key 返回 401"
        $hdr = $_.Exception.Response.Headers["X-GateHub-Error-Code"]
        Assert-True ([bool]$hdr) "错误响应含 X-GateHub-Error-Code"
    }

    Write-Step "未鉴权控制面"
    try {
        Invoke-WebRequest -Uri "$BaseUrl/api/v1/user/me" -UseBasicParsing -ErrorAction Stop | Out-Null
        Assert-True $false "未登录访问 /user/me 应 401"
    } catch {
        Assert-True ($_.Exception.Response.StatusCode.value__ -eq 401) "未登录访问 /user/me 返回 401"
    }
}
finally {
    Write-Step "清理"
    if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force; Write-Host "  已停止 PID $($p.Id)" }
}

Write-Host ""
if ($script:failed -eq 0) {
    Write-Host "冒烟通过 ✅" -ForegroundColor Green
    exit 0
} else {
    Write-Host "冒烟失败：$($script:failed) 项 ❌（日志见 $log）" -ForegroundColor Red
    exit 1
}