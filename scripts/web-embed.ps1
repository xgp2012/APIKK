# ---------------------------------------------------------------------------
# GateHub 前端产物内嵌脚本（单二进制 / 前后端不分离形态）
#
#   pwsh -File scripts/web-embed.ps1              把 web/.output/public 同步进二进制包
#   pwsh -File scripts/web-embed.ps1 -Clean       清空内嵌产物（回到纯 API 形态）
#   pwsh -File scripts/web-embed.ps1 -Check       只检查当前内嵌状态，不复制
#
# 原理：internal/webui 用 //go:embed all:assets 把目录编进二进制，
# 因此 go build 之前必须先把前端构建产物落到 internal/webui/assets/。
# 该目录属于构建产物，已 gitignore，仓库里只有 .gitkeep 占位。
#
# 参数：
#   -Source <dir>   前端产物目录（默认 web/.output/public）
#   -Clean          删除已同步产物（保留 .gitkeep）
#   -Check          只报告状态
# ---------------------------------------------------------------------------
[CmdletBinding()]
param(
    [string]$Source = '',
    [switch]$Clean,
    [switch]$Check
)

$ErrorActionPreference = 'Stop'
$RepoRoot = Split-Path -Parent $PSScriptRoot
Set-Location $RepoRoot

$Dest = Join-Path $RepoRoot 'internal\webui\assets'
if (-not $Source) { $Source = Join-Path $RepoRoot 'web\.output\public' }

function Write-Step($msg) { Write-Host "==> $msg" -ForegroundColor Cyan }
function Write-Ok($msg) { Write-Host "✔ $msg" -ForegroundColor Green }
function Write-Warn2($msg) { Write-Host "⚠ $msg" -ForegroundColor Yellow }
function Fail($msg) { Write-Host "✘ $msg" -ForegroundColor Red; exit 1 }

function Get-EmbedStats {
    if (-not (Test-Path $Dest)) { return @{ Files = 0; Bytes = 0; Index = $false } }
    $files = @(Get-ChildItem -Path $Dest -Recurse -File -Force | Where-Object { $_.Name -ne '.gitkeep' })
    $bytes = 0
    foreach ($f in $files) { $bytes += $f.Length }
    return @{
        Files = $files.Count
        Bytes = $bytes
        Index = (Test-Path (Join-Path $Dest 'index.html'))
    }
}

function Format-Size([double]$bytes) {
    if ($bytes -ge 1MB) { return ('{0:N2} MB' -f ($bytes / 1MB)) }
    if ($bytes -ge 1KB) { return ('{0:N1} KB' -f ($bytes / 1KB)) }
    return ('{0} B' -f [int]$bytes)
}

if ($Check) {
    $s = Get-EmbedStats
    if ($s.Index -and $s.Files -gt 0) {
        Write-Ok "已内嵌前端产物：$($s.Files) 个文件 / $(Format-Size $s.Bytes)（含 index.html）"
        Write-Host "   目录：$Dest"
        exit 0
    }
    Write-Warn2 "未内嵌前端产物（$($s.Files) 个文件）：当前构建只会提供 API"
    Write-Host "   先执行 pnpm build（web/），再运行本脚本同步产物"
    exit 2
}

New-Item -ItemType Directory -Force -Path $Dest | Out-Null

if ($Clean) {
    Write-Step "清理内嵌前端产物：$Dest"
    Get-ChildItem -Path $Dest -Force | Where-Object { $_.Name -ne '.gitkeep' } | ForEach-Object {
        Remove-Item -Path $_.FullName -Recurse -Force
    }
    Write-Ok "已清空（保留 .gitkeep）"
    exit 0
}

# ---- 校验来源 -------------------------------------------------------------
if (-not (Test-Path $Source)) {
    Fail "前端产物目录不存在：$Source`n   先执行：cd web; pnpm install; pnpm build"
}
$SourceIndex = Join-Path $Source 'index.html'
if (-not (Test-Path $SourceIndex)) {
    Fail "前端产物缺少 index.html：$SourceIndex`n   这不是有效的 Nuxt .output/public 目录"
}

$srcFiles = @(Get-ChildItem -Path $Source -Recurse -File -Force)
if ($srcFiles.Count -eq 0) { Fail "前端产物目录为空：$Source" }

Write-Step "同步前端产物：$Source → $Dest"

# ---- 全量替换（避免旧哈希资源残留） ---------------------------------------
Get-ChildItem -Path $Dest -Force | Where-Object { $_.Name -ne '.gitkeep' } | ForEach-Object {
    Remove-Item -Path $_.FullName -Recurse -Force
}

$copied = 0
$bytes = 0L
foreach ($f in $srcFiles) {
    $rel = $f.FullName.Substring($Source.Length).TrimStart('\', '/')
    $target = Join-Path $Dest $rel
    $dir = Split-Path -Parent $target
    if (-not (Test-Path $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
    Copy-Item -LiteralPath $f.FullName -Destination $target -Force
    $copied++
    $bytes += $f.Length
}

if (-not (Test-Path (Join-Path $Dest 'index.html'))) {
    Fail "同步后缺少 index.html，内嵌站点将不可用：$Dest"
}

Write-Ok "已同步 $copied 个文件 / $(Format-Size $bytes) 到 internal/webui/assets"
Write-Host "   下一步：go build -o bin\gatehub.exe ./cmd/gateway  → 网关将同源托管站点（无需 static_dir）"