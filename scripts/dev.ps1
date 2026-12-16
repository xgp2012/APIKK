# ---------------------------------------------------------------------------
# GateHub Windows 本地开发脚本（等价于 Makefile 目标，供没有 make 的机器使用）
#
#   pwsh -File scripts/dev.ps1 run        启动网关（内存存储，零外部依赖）
#   pwsh -File scripts/dev.ps1 build      构建三个二进制到 bin/
#   pwsh -File scripts/dev.ps1 test       go test ./... 与 go test -race ./internal/...
#   pwsh -File scripts/dev.ps1 gc         清理 Go 构建/测试缓存
#   pwsh -File scripts/dev.ps1 web        启动 Nuxt 开发服务器
#   pwsh -File scripts/dev.ps1 clean      删除 bin/、coverage/、web/.output、web/.nuxt
#   pwsh -File scripts/dev.ps1 doctor     gatehubctl doctor（对 config.local.yaml 体检）
#   pwsh -File scripts/dev.ps1 embed      把前端产物编进二进制（单二进制/不分离形态）
#
# 参数：
#   -Config <path>   覆盖配置文件（默认 config.local.yaml）
#   -Port   <port>   覆盖监听端口（默认 8420）
# ---------------------------------------------------------------------------
[CmdletBinding()]
param(
    [Parameter(Position = 0)]
    [ValidateSet('run', 'build', 'test', 'gc', 'web', 'clean', 'doctor', 'smoke', 'embed')]
    [string]$Action = 'run',

    [string]$Config = 'config.local.yaml',
    [int]$Port = 8420
)

$ErrorActionPreference = 'Stop'
$RepoRoot = Split-Path -Parent $PSScriptRoot
Set-Location $RepoRoot

$BinDir = Join-Path $RepoRoot 'bin'
$Version = if ($env:GATEHUB_VERSION) { $env:GATEHUB_VERSION } else { '0.1.0' }

function Write-Step($msg) { Write-Host "==> $msg" -ForegroundColor Cyan }
function Write-Ok($msg) { Write-Host "✔ $msg" -ForegroundColor Green }
function Write-Warn2($msg) { Write-Host "⚠ $msg" -ForegroundColor Yellow }
function Fail($msg) { Write-Host "✘ $msg" -ForegroundColor Red; exit 1 }

function Assert-Command($name, $hint) {
    if (-not (Get-Command $name -ErrorAction SilentlyContinue)) {
        Fail "找不到 $name。$hint"
    }
}

function Invoke-Go {
    param([string[]]$GoArgs)
    & go @GoArgs
    if ($LASTEXITCODE -ne 0) { Fail "go $($GoArgs -join ' ') 失败（退出码 $LASTEXITCODE）" }
}

# ---------------------------------------------------------------------------
# build：三个二进制，-trimpath + 版本注入（与 Makefile 一致）
# ---------------------------------------------------------------------------
function Invoke-Build {
    Assert-Command go '请安装 Go 1.24+ 并加入 PATH（https://go.dev/dl/）'
    Write-Step "构建二进制到 $BinDir"
    New-Item -ItemType Directory -Force -Path $BinDir | Out-Null

    $env:CGO_ENABLED = '0'
    $ldflags = "-s -w -X main.version=$Version"

    $targets = @(
        @{ Out = 'gatehub'; Pkg = './cmd/gateway' },
        @{ Out = 'gatehub-worker'; Pkg = './cmd/worker' },
        @{ Out = 'gatehubctl'; Pkg = './cmd/cli' }
    )
    foreach ($t in $targets) {
        $out = Join-Path $BinDir ($t.Out + '.exe')
        Write-Host "    go build $($t.Pkg) -> $out"
        Invoke-Go @('build', '-trimpath', '-ldflags', $ldflags, '-o', $out, $t.Pkg)
    }
    Write-Ok "构建完成：$(($targets | ForEach-Object { $_.Out }) -join ', ')"
}

# ---------------------------------------------------------------------------
# run：内存存储 + 内存缓存，直接可跑（config.local.yaml）
# ---------------------------------------------------------------------------
function Invoke-Run {
    if (-not (Test-Path $Config)) {
        Fail "找不到配置文件 $Config（仓库根应有 config.local.yaml）"
    }
    Invoke-Build

    $exe = Join-Path $BinDir 'gatehub.exe'
    $listen = "127.0.0.1:$Port"

    Write-Host ''
    Write-Host '============================================================' -ForegroundColor Magenta
    Write-Host ' GateHub 本地开发服务' -ForegroundColor Magenta
    Write-Host '============================================================' -ForegroundColor Magenta
    Write-Host " 配置文件   : $Config（store.driver=memory，零外部依赖）"
    Write-Host " 访问地址   : http://$listen"
    Write-Host " 健康检查   : http://$listen/healthz   http://$listen/readyz"
    Write-Host " 指标       : http://$listen/metrics"
    Write-Host " 预置管理员 : root / Admin@12345   （仅内存模式种子数据，重启即重置）"
    Write-Host ' 控制台     : http://127.0.0.1:8421（另开一个终端执行 dev.ps1 web）'
    Write-Host ' 停止       : Ctrl+C' -ForegroundColor Yellow
    Write-Host '============================================================' -ForegroundColor Magenta
    Write-Host ''

    Write-Step "启动 $exe --config $Config --listen $listen"
    & $exe --config $Config --listen $listen
    if ($LASTEXITCODE -ne 0) { Fail "网关退出（退出码 $LASTEXITCODE），看上面的日志" }
}

# ---------------------------------------------------------------------------
# test：单元测试 + 竞态检测（-race 需要 CGO 与 gcc；Windows 上无 gcc 时会失败）
# ---------------------------------------------------------------------------
function Invoke-Test {
    Assert-Command go '请安装 Go 1.24+ 并加入 PATH'
    Write-Step 'go vet ./...'
    Invoke-Go @('vet', './...')

    Write-Step 'go test ./...'
    Invoke-Go @('test', './...')

    Write-Step 'go test -race ./internal/...（并发安全：限流/预扣/队列/SSE 解析）'
    if (-not (Get-Command gcc -ErrorAction SilentlyContinue)) {
        Write-Warn2 '-race 需要 CGO 与 gcc：本机无 gcc（Windows 装 mingw-w64，或用 WSL / CI 跑 test-race）。已跳过。'
        Write-Ok '测试通过（未含 race）'
        return
    }
    $env:CGO_ENABLED = '1'
    & go test -race ./internal/...
    $raceExit = $LASTEXITCODE
    $env:CGO_ENABLED = '0'
    if ($raceExit -ne 0) { Fail "go test -race ./internal/... 失败（退出码 $raceExit）" }
    Write-Ok '测试通过（含 race）'
}

# ---------------------------------------------------------------------------
# gc：清理 Go 构建缓存与测试缓存（不动 module 缓存，避免重新下载依赖）
# ---------------------------------------------------------------------------
function Invoke-Gc {
    Assert-Command go '请安装 Go 1.24+ 并加入 PATH'
    $before = (go env GOCACHE)
    Write-Step "清理构建/测试缓存（$before）"
    Invoke-Go @('clean', '-cache', '-testcache')
    Write-Ok '已清理 GOCACHE 与测试缓存（模块缓存保留：go clean -modcache 会重下依赖，慎用）'
}

# ---------------------------------------------------------------------------
# web：Nuxt 开发服务器（默认 3000 端口，/api 反代见 nuxt.config.ts）
# ---------------------------------------------------------------------------
function Invoke-Web {
    Assert-Command pnpm '请安装 Node 20+ 与 pnpm 9+（npm i -g pnpm 或 corepack enable）'
    $webDir = Join-Path $RepoRoot 'web'
    if (-not (Test-Path (Join-Path $webDir 'node_modules'))) {
        Write-Step '首次运行：pnpm install'
        Push-Location $webDir
        try {
            & pnpm install
            if ($LASTEXITCODE -ne 0) { Fail 'pnpm install 失败' }
        }
        finally { Pop-Location }
    }
    Write-Step 'pnpm run dev（Nuxt dev server，Ctrl+C 停止）'
    Push-Location $webDir
    try {
        & pnpm run dev
    }
    finally { Pop-Location }
}

function Invoke-Clean {
    Write-Step '清理构建产物'
    foreach ($p in @('bin', 'coverage', 'web/.output', 'web/.nuxt')) {
        $full = Join-Path $RepoRoot $p
        if (Test-Path $full) { Remove-Item -Recurse -Force $full; Write-Host "    - 已删除 $p" }
    }
    $embedScript = Join-Path $PSScriptRoot 'web-embed.ps1'
    if (Test-Path $embedScript) {
        & powershell -ExecutionPolicy Bypass -File $embedScript -Clean | Out-Null
        Write-Host '    - 已清空 internal/webui/assets（内嵌前端产物）'
    }
    Write-Ok '清理完成'
}

# ---------------------------------------------------------------------------
# embed：把 web/.output/public 同步进 internal/webui/assets（单二进制形态）
# ---------------------------------------------------------------------------
function Invoke-Embed {
    $embedScript = Join-Path $PSScriptRoot 'web-embed.ps1'
    if (-not (Test-Path $embedScript)) { Fail "缺少脚本 $embedScript" }
    if (-not (Test-Path (Join-Path $RepoRoot 'web\.output\public'))) {
        Write-Step '未找到 web/.output/public，先执行 pnpm build'
        Assert-Command pnpm '请安装 Node 20+ 与 pnpm 9+'
        Push-Location (Join-Path $RepoRoot 'web')
        try {
            & pnpm build
            if ($LASTEXITCODE -ne 0) { Fail 'pnpm build 失败' }
        }
        finally { Pop-Location }
    }
    & powershell -ExecutionPolicy Bypass -File $embedScript
    if ($LASTEXITCODE -ne 0) { Fail "前端产物同步失败（exit=$LASTEXITCODE）" }
}

# ---------------------------------------------------------------------------
# doctor：只检查不修复，每条结论带修复建议（plan 16.8）
# ---------------------------------------------------------------------------
function Invoke-Doctor {
    Invoke-Build
    $ctl = Join-Path $BinDir 'gatehubctl.exe'
    Write-Step "gatehubctl doctor（配置 $Config）"
    & $ctl -config $Config doctor
    if ($LASTEXITCODE -ne 0) {
        Write-Warn2 "doctor 返回 $LASTEXITCODE：按上面的「修复」建议处理"
    }
}

# ---------------------------------------------------------------------------
# smoke：三级验收（冒烟 → 数据面端到端 → 商业化端到端）
# ---------------------------------------------------------------------------
function Invoke-Smoke {
    Invoke-Build
    $scripts = @('tests/smoke.ps1', 'tests/e2e-chat.ps1', 'tests/e2e-commerce.ps1')
    foreach ($s in $scripts) {
        $full = Join-Path $RepoRoot $s
        if (-not (Test-Path $full)) { Write-Warn2 "跳过缺失脚本 $s"; continue }
        Write-Step "执行 $s"
        & powershell -ExecutionPolicy Bypass -File $full
        if ($LASTEXITCODE -ne 0) { Fail "$s 未通过（exit=$LASTEXITCODE）" }
    }
    Write-Ok '三级验收全部通过'
}

switch ($Action) {
    'run' { Invoke-Run }
    'build' { Invoke-Build }
    'test' { Invoke-Test }
    'gc' { Invoke-Gc }
    'web' { Invoke-Web }
    'clean' { Invoke-Clean }
    'doctor' { Invoke-Doctor }
    'smoke' { Invoke-Smoke }
    'embed' { Invoke-Embed }
    default { Fail "未知动作 $Action（可用：run|build|test|gc|web|clean|doctor|smoke|embed）" }
}