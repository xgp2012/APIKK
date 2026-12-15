# 生成本地开发密钥（master.key / pepper.key / jwt.key / origin.token）
# 用法：powershell -ExecutionPolicy Bypass -File scripts/gen-keys.ps1 [-Dir keys] [-Force]
param(
    [string]$Dir = "keys",
    [switch]$Force
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$target = if ([System.IO.Path]::IsPathRooted($Dir)) { $Dir } else { Join-Path $root $Dir }
if (-not (Test-Path $target)) { New-Item -ItemType Directory -Path $target | Out-Null }

function New-KeyFile($path, $bytes) {
    if ((Test-Path $path) -and -not $Force) {
        Write-Host "  已存在，跳过：$path" -ForegroundColor Yellow
        return
    }
    $buf = New-Object byte[] $bytes
    $rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
    $rng.GetBytes($buf)
    $rng.Dispose()
    [System.IO.File]::WriteAllBytes($path, $buf)
    Write-Host "  生成：$path（$bytes 字节）" -ForegroundColor Green
}

Write-Host "密钥目录：$target"
New-KeyFile (Join-Path $target "master.key") 32    # AES-256-GCM 上游密钥加密
New-KeyFile (Join-Path $target "pepper.key") 32    # API Key 哈希 pepper
New-KeyFile (Join-Path $target "jwt.key") 32       # 会话签名（HS256）
New-KeyFile (Join-Path $target "origin.token") 32  # 回源头令牌

# 尽量收紧 ACL：仅当前用户可读（等价于 Linux 0600）
foreach ($f in Get-ChildItem $target -File) {
    try {
        $acl = Get-Acl $f.FullName
        $acl.SetAccessRuleProtection($true, $false)
        foreach ($rule in @($acl.Access)) { $acl.RemoveAccessRule($rule) | Out-Null }
        $me = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
        $acl.AddAccessRule((New-Object System.Security.AccessControl.FileSystemAccessRule($me, "FullControl", "Allow")))
        Set-Acl $f.FullName $acl
    } catch {
        Write-Host "  警告：无法收紧 ACL（$($f.Name)）：$($_.Exception.Message)" -ForegroundColor Yellow
    }
}

Write-Host ""
Write-Host "在 config.yaml 中引用（相对路径以进程工作目录为准，建议绝对路径）：" -ForegroundColor Cyan
Write-Host @"
crypto:
  master_key_file: $((Join-Path $target 'master.key'))
auth:
  key_pepper_file: $((Join-Path $target 'pepper.key'))
  jwt_secret_file: $((Join-Path $target 'jwt.key'))
server:
  origin_token_file: $((Join-Path $target 'origin.token'))
"@
Write-Host ""
Write-Host "注意：master.key 一旦丢失，已加密的渠道密钥无法恢复，必须重新录入；请纳入备份。" -ForegroundColor Yellow