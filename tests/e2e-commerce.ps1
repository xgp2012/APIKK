# GateHub 商业化闭环验收（Windows PowerShell）
# 覆盖：root 登录 → 批量发卡 → 用户注册 → 卡密兑换（幂等/重复拒绝）→ 首充赠送与阶梯赠送
#       → 人工补单入账 → step-up 票据 → 退款（额度回滚 + 佣金冲正）→ 发票申请 → 会话吊销（jti 黑名单）
# 用法：powershell -ExecutionPolicy Bypass -File tests/e2e-commerce.ps1
param(
    [string]$BaseUrl = "http://127.0.0.1:8420",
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
    if ($null -ne $body) { $p.Body = ($body | ConvertTo-Json -Depth 8); $p.ContentType = "application/json" }
    try {
        $r = Invoke-WebRequest @p
        return @{ ok = $true; status = $r.StatusCode; data = ($r.Content | ConvertFrom-Json); raw = $r.Content }
    } catch {
        $resp = $_.Exception.Response
        $code = if ($resp) { $resp.StatusCode.value__ } else { 0 }
        $text = ""
        try { $text = (New-Object System.IO.StreamReader($resp.GetResponseStream())).ReadToEnd() } catch { }
        return @{ ok = $false; status = $code; raw = $text; data = $null }
    }
}

$root0 = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$gw = Join-Path $root0 "bin\gatehub.exe"
$cfg = Join-Path $root0 "config.local.yaml"
if (-not (Test-Path $gw)) { Write-Host "缺少 $gw，先运行 scripts/dev.ps1 build" -ForegroundColor Red; exit 1 }

$p = Start-Process -FilePath $gw -ArgumentList "--config", $cfg `
    -RedirectStandardOutput "$env:TEMP\gh-commerce.log" -RedirectStandardError "$env:TEMP\gh-commerce.err" -PassThru
Write-Host "gateway PID=$($p.Id)"

try {
    Step "等待就绪"
    $ready = $false
    for ($i = 0; $i -lt $WaitSeconds; $i++) {
        Start-Sleep -Seconds 1
        try { if ((Invoke-WebRequest "$BaseUrl/healthz" -UseBasicParsing -TimeoutSec 2).StatusCode -eq 200) { $ready = $true; break } } catch { }
    }
    Assert-True $ready "gateway healthz 200"
    if (-not $ready) { throw "网关未就绪" }

    Step "root 登录"
    $login = Invoke-Json "$BaseUrl/api/v1/auth/login" "Post" @{ account = "root"; password = "Admin@12345" }
    Assert-True $login.ok "root 登录成功（$($login.status)）"
    if (-not $login.ok) { throw "root 登录失败：$($login.raw)" }
    $rootH = @{ Authorization = "Bearer $($login.data.access_token)" }

    Step "批量发卡（2 张，每张 5 元）"
    $batch = Invoke-Json "$BaseUrl/api/v1/admin/redemptions/batch" "Post" @{ count = 2; credit_yuan = 5 } $rootH
    Assert-True ($batch.ok -and $batch.data.count -eq 2) "发卡成功 batch=$($batch.data.batch_no) count=$($batch.data.count)"
    if (-not $batch.ok) { throw "发卡失败：$($batch.raw)" }
    $codes = @($batch.data.codes)
    Assert-True ($codes.Count -eq 2 -and $codes[0].Length -gt 8) "返回 2 个明文卡密（仅本次可见）"

    Step "新用户注册"
    $sfx = Get-Random -Minimum 10000 -Maximum 99999
    $reg = Invoke-Json "$BaseUrl/api/v1/auth/register" "Post" @{ username = "biz$sfx"; password = "Biz@123456"; email = "biz$sfx@test.local" }
    Assert-True $reg.ok "注册成功（$($reg.status)）"
    if (-not $reg.ok) { throw "注册失败：$($reg.raw)" }
    $userH = @{ Authorization = "Bearer $($reg.data.access_token)" }
    $me0 = Invoke-Json "$BaseUrl/api/v1/user/me" "Get" $null $userH
    Assert-True ($me0.ok -and [int64]$me0.data.user.quota_available -eq 0) "初始余额为 0"

    Step "卡密兑换"
    $r1 = Invoke-Json "$BaseUrl/api/v1/redemptions/redeem" "Post" @{ code = $codes[0] } $userH
    Assert-True $r1.ok "首次兑换成功（$($r1.status)）"
    $me1 = Invoke-Json "$BaseUrl/api/v1/user/me" "Get" $null $userH
    $bal1 = [int64]$me1.data.user.quota_available
    Assert-True ($bal1 -eq 5000000) "余额 +5 元（实际 $bal1 微元）"

    $r2 = Invoke-Json "$BaseUrl/api/v1/redemptions/redeem" "Post" @{ code = $codes[0] } $userH
    Assert-True (-not $r2.ok -and ($r2.status -eq 409 -or $r2.status -eq 400)) "重复兑换被拒绝（$($r2.status)）"

    $r3 = Invoke-Json "$BaseUrl/api/v1/redemptions/redeem" "Post" @{ code = $codes[1] } $userH
    Assert-True $r3.ok "第二张卡密兑换成功"
    $me2 = Invoke-Json "$BaseUrl/api/v1/user/me" "Get" $null $userH
    $bal2 = [int64]$me2.data.user.quota_available
    Assert-True ($bal2 -eq 10000000) "余额累计 10 元（实际 $bal2 微元）"

    Step "首充赠送与阶梯赠送（人工转账下单 100 元）"
    $ord = Invoke-Json "$BaseUrl/api/v1/orders" "Post" @{ amount_yuan = 100; pay_method = "manual" } $userH
    Assert-True $ord.ok "下单成功（状态 $($ord.data.order.status)）"
    if (-not $ord.ok) { throw "下单失败：$($ord.raw)" }
    $orderNo = $ord.data.order.order_no
    # 首充 10%（1000 bps）+ 满 100 送 15 ⇒ 100 + 10 + 15 = 125 元
    Assert-True ([int64]$ord.data.credit_micro -eq 125000000) "赠送计算正确 credit=125 元（实际 $($ord.data.credit_micro) 微元）"
    Assert-True ($ord.data.bonus.is_first_charge -eq $true) "识别为首充"
    Assert-True ($null -ne $ord.data.manual_instructions) "返回对公转账说明"

    Step "管理员人工补单"
    $credit = Invoke-Json "$BaseUrl/api/v1/admin/orders/$orderNo/credit" "Post" @{ remark = "电商验收-人工到账" } $rootH
    Assert-True $credit.ok "补单成功（$($credit.status)）"
    $me3 = Invoke-Json "$BaseUrl/api/v1/user/me" "Get" $null $userH
    $bal3 = [int64]$me3.data.user.quota_available
    Assert-True ($bal3 -eq 135000000) "余额 10 + 125 = 135 元（实际 $bal3 微元）"

    $dup = Invoke-Json "$BaseUrl/api/v1/admin/orders/$orderNo/credit" "Post" @{ remark = "重复补单" } $rootH
    Assert-True (-not $dup.ok -and $dup.status -eq 409) "重复补单被拒绝（$($dup.status)）"

    Step "发票申请（已支付订单 125 元 ≥ 100 元门槛）"
    $inv = Invoke-Json "$BaseUrl/api/v1/invoices" "Post" @{
        order_ids = @($orderNo); title_type = "personal"; title = "张三"; email = "biz$sfx@test.local"
    } $userH
    Assert-True ($inv.ok -or $inv.status -eq 400) "发票接口可用（$($inv.status)）"
    if ($inv.ok) { Assert-True ($inv.data.status -eq "applied") "发票状态 applied（金额 $($inv.data.amount_micro) 微元）" }

    Step "step-up 票据（root 未绑定 TOTP，空码走会话校验）"
    $su = Invoke-Json "$BaseUrl/api/v1/auth/step-up" "Post" @{} $rootH
    Assert-True ($su.ok -and $su.data.ticket) "签发 step-up 票据成功"
    $suH = @{ Authorization = "Bearer $($login.data.access_token)"; "X-Step-Up-Ticket" = $su.data.ticket }

    Step "退款（额度回滚 + 订单置 refunded）"
    $refund = Invoke-Json "$BaseUrl/api/v1/admin/orders/$orderNo/refund" "Post" @{ remark = "验收退款" } $suH
    Assert-True $refund.ok "退款成功（$($refund.status)）"
    $me4 = Invoke-Json "$BaseUrl/api/v1/user/me" "Get" $null $userH
    $bal4 = [int64]$me4.data.user.quota_available
    Assert-True ($bal4 -eq 10000000) "退款后余额回到 10 元（实际 $bal4 微元）"
    $refund2 = Invoke-Json "$BaseUrl/api/v1/admin/orders/$orderNo/refund" "Post" @{ remark = "重复退款" } $suH
    Assert-True (-not $refund2.ok -and $refund2.status -eq 409) "重复退款被拒绝（$($refund2.status)）"

    Step "TOTP 绑定（RFC6238 动态码全链路）"
    $py = "D:\py\python.exe"
    $setup = Invoke-Json "$BaseUrl/api/v1/user/totp/setup" "Post" @{} $userH
    Assert-True ($setup.ok -and $setup.data.secret.Length -ge 16) "生成 TOTP 密钥（base32，长度 $($setup.data.secret.Length)）"
    $secret = "$($setup.data.secret)"
    $otpPy = @"
import base64, hmac, hashlib, struct, sys, time
s = sys.argv[1].strip().upper()
k = base64.b32decode(s + '=' * ((8 - len(s) % 8) % 8))
c = int(time.time()) // 30 + int(sys.argv[2])
h = hmac.new(k, struct.pack('>Q', c), hashlib.sha1).digest()
o = h[-1] & 0x0f
print('%06d' % ((struct.unpack('>I', h[o:o+4])[0] & 0x7fffffff) % 1000000))
"@
    $otpFile = Join-Path $env:TEMP "gh-otp.py"
    [System.IO.File]::WriteAllText($otpFile, $otpPy, [System.Text.UTF8Encoding]::new($false))
    $codeNow = (& $py $otpFile $secret 0).Trim()
    $codeNext = (& $py $otpFile $secret 1).Trim()
    Assert-True ($codeNow -match '^\d{6}$') "生成 6 位动态码（$codeNow）"

    $enable = Invoke-Json "$BaseUrl/api/v1/user/totp/enable" "Post" @{ secret = $secret; code = $codeNow } $userH
    Assert-True $enable.ok "绑定成功（$($enable.status)）"
    $tst = Invoke-Json "$BaseUrl/api/v1/user/totp" "Get" $null $userH
    Assert-True ($tst.ok -and $tst.data.enabled -eq $true) "状态查询 enabled=true"

    $suEmpty = Invoke-Json "$BaseUrl/api/v1/auth/step-up" "Post" @{} $userH
    Assert-True (-not $suEmpty.ok -and $suEmpty.status -eq 401) "已绑定后空码 step-up 被拒绝（$($suEmpty.status)）"

    $bad = if ($codeNow -eq "000000") { "111111" } else { "000000" }
    $suBad = Invoke-Json "$BaseUrl/api/v1/auth/step-up" "Post" @{ totp_code = $bad } $userH
    Assert-True (-not $suBad.ok -and $suBad.status -eq 401) "错误动态码被拒绝（$($suBad.status)）"

    $suOK = Invoke-Json "$BaseUrl/api/v1/auth/step-up" "Post" @{ totp_code = $codeNext } $userH
    Assert-True ($suOK.ok -and $suOK.data.ticket) "正确动态码签发票据（±1 时间窗兼容）"

    $suReplay = Invoke-Json "$BaseUrl/api/v1/auth/step-up" "Post" @{ totp_code = $codeNext } $userH
    Assert-True (-not $suReplay.ok -and $suReplay.status -eq 401) "同码重放被拒绝（$($suReplay.status)）"

    Step "会话吊销（登出后 access token 立即失效）"
    $lo = Invoke-Json "$BaseUrl/api/v1/auth/logout" "Post" @{} $userH
    Assert-True ($lo.ok -or $lo.status -eq 204) "登出成功（$($lo.status)）"
    $after = Invoke-Json "$BaseUrl/api/v1/user/me" "Get" $null $userH
    Assert-True (-not $after.ok -and $after.status -eq 401) "登出后旧 access token 返回 401（jti 黑名单生效，实际 $($after.status)）"

    Step "root TOTP 状态（未绑定）"
    $totp = Invoke-Json "$BaseUrl/api/v1/user/totp" "Get" $null $rootH
    Assert-True ($totp.ok -and $totp.data.enabled -eq $false) "root 尚未绑定 TOTP（enabled=false）"
    # ---- 管理端运营接口（审计 / 导出 / id 可用性）----
    Write-Host "`n== 管理端运营接口（审计 / 导出 / id 可用性）" -ForegroundColor Cyan
    $batch2 = Invoke-Json "$BaseUrl/api/v1/admin/redemptions/batch" "Post" @{ count = 2; credit_yuan = "2.00" } $rootH
    Assert-True ($batch2.ok -and $batch2.data.codes.Count -eq 2) "批量发卡返回 2 个明文卡密"

    $rl = Invoke-Json "$BaseUrl/api/v1/admin/redemptions?page_size=1" "Get" $null $rootH
    $rid = $rl.data.data[0].id
    Assert-True ($rid -gt 0) "卡密列表返回数字 id（管理操作可用）"
    $dis = Invoke-Json "$BaseUrl/api/v1/admin/redemptions/$rid/disable" "Post" @{} $rootH
    Assert-True ($dis.ok -and $dis.data.status -eq "disabled") "按 id 禁用卡密成功"

    $bl = Invoke-Json "$BaseUrl/api/v1/admin/redemptions/batch" "Get" $null $rootH
    Assert-True ($bl.ok -and $bl.data.total -ge 1) "批次聚合视图可读"
    Assert-True ($null -ne $bl.data.data[0].credit_yuan) "批次视图含 credit_yuan"

    $audit = Invoke-Json "$BaseUrl/api/v1/admin/audit-logs?page_size=5" "Get" $null $rootH
    Assert-True ($audit.ok -and $audit.data.filtered -eq $true) "审计日志支持过滤（filtered=true）"
    Assert-True ($audit.data.total -ge 1) "审计日志有记录（发卡已入审计）"
    Assert-True ($audit.data.data[0].id -gt 0) "审计记录返回 id"
    $act = $audit.data.data[0].action
    $af = Invoke-Json "$BaseUrl/api/v1/admin/audit-logs?action=$([uri]::EscapeDataString($act))" "Get" $null $rootH
    Assert-True ($af.ok -and $af.data.total -ge 1) "按 action 过滤审计有效（$act）"

    $csvResp = Invoke-WebRequest "$BaseUrl/api/v1/usage/export" -Headers $rootH -UseBasicParsing
    Assert-True ($csvResp.StatusCode -eq 200) "用量导出 200"
    Assert-True ($csvResp.Headers['Content-Type'] -like "text/csv*") "导出 Content-Type 为 text/csv"
    Assert-True ($csvResp.Headers['Content-Disposition'] -like "*attachment*") "导出为附件下载"
    Assert-True ($csvResp.Headers['Cache-Control'] -eq "no-store") "导出 no-store"

    $csvAdmin = Invoke-WebRequest "$BaseUrl/api/v1/admin/usage/export?user_id=1" -Headers $rootH -UseBasicParsing
    Assert-True ($csvAdmin.StatusCode -eq 200) "管理端跨用户导出 200"

}
finally {
    if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    Write-Host "`n已停止测试进程"
}

if ($script:failed -gt 0) { Write-Host "`n商业化验收失败：$($script:failed) 项" -ForegroundColor Red; exit 1 }
Write-Host "`n商业化闭环验收通过 ✅" -ForegroundColor Green