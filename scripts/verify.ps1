# GateHub 仓库自检（Windows PowerShell）：格式 → 编译 → 静态检查 → 单测
# 用法：powershell -ExecutionPolicy Bypass -File scripts/verify.ps1 [-Fast] [-Verbose]
param(
    [switch]$Fast,   # 只跑 go build 与受影响包的测试
    [switch]$SkipWeb # 跳过前端构建
)

$ErrorActionPreference = "Continue"
$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Set-Location $root
$fail = 0

function Step($name) { Write-Host "`n==== $name" -ForegroundColor Cyan }
function Fail($msg) { Write-Host "  ❌ $msg" -ForegroundColor Red; $script:fail++ }
function Ok($msg) { Write-Host "  ✅ $msg" -ForegroundColor Green }

# 1. gofmt
Step "1/5 gofmt 检查"
$unformatted = & gofmt -l cmd internal tests 2>$null
if ($unformatted) {
    Write-Host "  以下文件未格式化：" -ForegroundColor Yellow
    $unformatted | ForEach-Object { Write-Host "    $_" }
    Write-Host "  修复：gofmt -w cmd internal tests" -ForegroundColor Yellow
    $fail++
} else {
    Ok "全部已格式化"
}

# 2. 编译
Step "2/5 go build ./..."
$buildOut = & go build ./... 2>&1
if ($LASTEXITCODE -ne 0) {
    Fail "编译失败"
    $buildOut | Select-Object -First 40 | ForEach-Object { Write-Host "    $_" -ForegroundColor DarkGray }
} else {
    Ok "编译通过"
}

# 3. vet
Step "3/5 go vet ./..."
$vetOut = & go vet ./... 2>&1
if ($LASTEXITCODE -ne 0) {
    Fail "vet 发现问题"
    $vetOut | Select-Object -First 40 | ForEach-Object { Write-Host "    $_" -ForegroundColor DarkGray }
} else {
    Ok "vet 通过"
}

# 4. 单测
Step "4/5 go test ./..."
if ($Fast) {
    $testOut = & go test ./internal/... 2>&1
} else {
    $testOut = & go test ./... 2>&1
}
$testOut | Where-Object { $_ -match "^(ok|FAIL|---)" } | ForEach-Object { Write-Host "    $_" }
if ($LASTEXITCODE -ne 0) { Fail "单测失败" } else { Ok "单测通过" }

# 5. 前端
if (-not $SkipWeb) {
    Step "5/5 前端构建（web/）"
    if (Test-Path "web/package.json") {
        Push-Location web
        & pnpm run build 2>&1 | Select-Object -Last 12 | ForEach-Object { Write-Host "    $_" }
        if ($LASTEXITCODE -ne 0) { Fail "前端构建失败" } else { Ok "前端构建通过" }
        Pop-Location
    } else {
        Write-Host "  跳过：web/package.json 不存在" -ForegroundColor Yellow
    }
} else {
    Step "5/5 前端构建（已跳过）"
}

Write-Host ""
if ($fail -eq 0) { Write-Host "自检通过 ✅" -ForegroundColor Green; exit 0 }
Write-Host "自检失败：$fail 个步骤 ❌" -ForegroundColor Red
exit 1