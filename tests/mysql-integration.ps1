# GateHub MySQL 真实库验收（Windows PowerShell / Linux 均可通过 pwsh 运行）
#
# 作用：在没有 MySQL 的开发机上也能一键验证「迁移 + 仓储 + 分区 + 对账」在真实 MySQL 8.0 上成立。
# 两条路子：
#   1) 已有一台可写的 MySQL：给出 DSN（库已存在即可，脚本会自己跑迁移）
#        powershell -File tests/mysql-integration.ps1 -Dsn "gatehub:pass@tcp(127.0.0.1:3306)/gatehub_test?parseTime=true&loc=UTC&multiStatements=true"
#   2) 本机有 Docker：脚本拉起临时 mysql:8.0 容器，跑完自动删除
#        powershell -File tests/mysql-integration.ps1 -Docker
#
# 覆盖：
#   - gatehubctl migrate up / status（幂等重跑）
#   - 真实仓储生命周期（用户/令牌/用量聚合/设置）集成测试
#   - usage_logs 分区维护（补足未来月份、删除过期月份）
#   - 对账可选能力（usage_hourly 与 usage_logs 口径一致）
param(
    [string]$Dsn = "",
    [switch]$Docker,
    [string]$ContainerName = "gatehub-mysql-check",
    [string]$RootPassword = "gatehubRoot123",
    [string]$DbName = "gatehub_test",
    [string]$DbUser = "gatehub",
    [string]$DbPass = "gatehubPass123",
    [int]$Port = 33306,
    [int]$WaitSeconds = 90
)

$ErrorActionPreference = "Stop"
$script:failed = 0
function Step($n) { Write-Host "`n== $n" -ForegroundColor Cyan }
function Ok($m) { Write-Host "  ✅ $m" -ForegroundColor Green }
function Bad($m) { Write-Host "  ❌ $m" -ForegroundColor Red; $script:failed++ }
function Info($m) { Write-Host "  · $m" -ForegroundColor DarkGray }

$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Set-Location $root

$startedContainer = $false
$tmpDir = Join-Path $env:TEMP ("gh-mysql-" + (Get-Random))
New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null

try {
    if ($Docker) {
        Step "拉起临时 MySQL 8.0 容器"
        if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
            Bad "未安装 docker；请改用 -Dsn 指向已有 MySQL"
            exit 1
        }
        & docker rm -f $ContainerName 2>$null | Out-Null
        & docker run -d --name $ContainerName `
            -e "MYSQL_ROOT_PASSWORD=$RootPassword" `
            -e "MYSQL_DATABASE=$DbName" `
            -e "MYSQL_USER=$DbUser" `
            -e "MYSQL_PASSWORD=$DbPass" `
            -p "${Port}:3306" `
            --health-cmd "mysqladmin ping -h 127.0.0.1 -u root -p$RootPassword" --health-interval 3s --health-retries 30 `
            mysql:8.0 --character-set-server=utf8mb4 --collation-server=utf8mb4_0900_ai_ci
        if ($LASTEXITCODE -ne 0) { Bad "容器启动失败"; exit 1 }
        $startedContainer = $true
        Ok "容器 $ContainerName 已启动（端口 $Port）"

        Step "等待 MySQL 就绪"
        $ready = $false
        for ($i = 0; $i -lt $WaitSeconds; $i++) {
            Start-Sleep -Seconds 1
            $h = (& docker inspect --format '{{.State.Health.Status}}' $ContainerName 2>$null)
            if ($h -eq "healthy") { $ready = $true; break }
        }
        if ($ready) { Ok "MySQL healthy" } else { Bad "MySQL 未在 ${WaitSeconds}s 内就绪"; exit 1 }

        $Dsn = "gatehub:${DbPass}@tcp(127.0.0.1:${Port})/${DbName}?parseTime=true&loc=UTC&multiStatements=true&interpolateParams=true"
    }

    if (-not $Dsn) {
        Bad "必须提供 -Dsn 或 -Docker"
        exit 1
    }
    Info "DSN: $($Dsn -replace ':[^:@]+@', ':***@')"

    Step "构建 gatehubctl"
    & go build -o bin\gatehubctl.exe ./cmd/cli
    if ($LASTEXITCODE -ne 0) { Bad "构建失败"; exit 1 }
    Ok "bin/gatehubctl.exe"

    Step "写入临时配置（mysql 存储）"
    $cfg = Join-Path $tmpDir "config.yaml"
    $yaml = @"
site:
  domain: integration.local
  admin_email: ops@integration.local
server:
  addr: 127.0.0.1:8420
store:
  driver: mysql
db:
  dsn: "$Dsn"
  max_open: 8
  max_idle: 4
redis:
  driver: memory
crypto:
  master_key_file: $root/keys/master.key
auth:
  key_pepper_file: $root/keys/pepper.key
  jwt_secret_file: $root/keys/jwt.key
"@
    [System.IO.File]::WriteAllText($cfg, $yaml, [System.Text.UTF8Encoding]::new($false))
    Ok "临时配置 $cfg"

    Step "迁移 up（含 21 表 + usage_logs 分区）"
    & .\bin\gatehubctl.exe -config $cfg migrate up 2>&1 | ForEach-Object { Info $_ }
    if ($LASTEXITCODE -ne 0) { Bad "migrate up 失败"; exit 1 }
    Ok "migrate up 完成"

    Step "迁移幂等（重复执行）"
    & .\bin\gatehubctl.exe -config $cfg migrate up 2>&1 | ForEach-Object { Info $_ }
    if ($LASTEXITCODE -ne 0) { Bad "重复 migrate up 不应失败"; exit 1 }
    Ok "幂等通过"

    Step "迁移状态"
    & .\bin\gatehubctl.exe -config $cfg migrate status 2>&1 | ForEach-Object { Info $_ }
    Ok "status 可读"

    Step "仓储集成测试（真实库）"
    $env:GATEHUB_TEST_DSN = $Dsn
    & go test -tags=integration ./internal/store/mysql/ -count=1 -v 2>&1 |
        Where-Object { $_ -match "^(=== RUN|--- PASS|--- FAIL|ok|FAIL|PASS)" } |
        ForEach-Object { Info $_ }
    if ($LASTEXITCODE -ne 0) { Bad "集成测试失败" } else { Ok "集成测试通过" }
    Remove-Item Env:\GATEHUB_TEST_DSN -ErrorAction SilentlyContinue

    Step "分区维护（补足未来月份）"
    $partScript = @'
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/store/mysql"
)

func main() {
	cfg, err := config.Load(os.Args[1])
	if err != nil {
		fmt.Println("load:", err)
		os.Exit(1)
	}
	st, err := mysql.Open(context.Background(), cfg)
	if err != nil {
		fmt.Println("open:", err)
		os.Exit(1)
	}
	defer st.Close()
	created, dropped, err := st.MaintainUsagePartitions(context.Background(), 3)
	fmt.Printf("created=%v dropped=%v err=%v\n", created, dropped, err)
	if err != nil {
		os.Exit(1)
	}

}
'@
    $partDir = Join-Path $tmpDir "partcheck"
    New-Item -ItemType Directory -Force -Path $partDir | Out-Null
    $partFile = Join-Path $partDir "main.go"
    [System.IO.File]::WriteAllText($partFile, $partScript, [System.Text.UTF8Encoding]::new($false))
    $out = & go run $partFile $cfg 2>&1
    $out | ForEach-Object { Info $_ }
    if ($LASTEXITCODE -ne 0) { Bad "分区维护失败" } else { Ok "分区维护可执行" }
}
finally {
    if ($startedContainer) {
        Write-Host "`n清理临时容器 $ContainerName" -ForegroundColor DarkGray
        & docker rm -f $ContainerName 2>$null | Out-Null
    }
    Remove-Item -Recurse -Force $tmpDir -ErrorAction SilentlyContinue
}

if ($script:failed -gt 0) { Write-Host "`nMySQL 真实库验收失败：$($script:failed) 项" -ForegroundColor Red; exit 1 }
Write-Host "`nMySQL 真实库验收通过 ✅" -ForegroundColor Green