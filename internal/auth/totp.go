package auth

// 本文件按 RFC 6238 实现基于时间的一次性密码（TOTP），仅依赖标准库：
//   - 摘要算法 HMAC-SHA1（与 Google Authenticator / 主流验证器默认一致）；
//   - 30 秒时间步长、6 位十进制码；
//   - 校验时允许 ±1 个时间窗（容忍客户端与服务器的轻微时钟漂移）；
//   - 密钥使用 20 字节随机数并作 base32 无填充编码（160 bit，满足验证器要求）。
//
// 安全要点：
//  1. 动态码比较使用 crypto/subtle 常量时间比较，避免时序侧信道；
//  2. ±1 窗内的候选码全部比较后再汇总结果，不因命中某个窗口提前返回；
//  3. 密钥只在本包内部与持久层之间传递，绝不写日志（调用方同样不得记录）。

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// totpStepSeconds 时间步长（RFC 6238 默认 30 秒）。
	totpStepSeconds = 30
	// totpDigits 动态码位数（RFC 6238 默认 6 位）。
	totpDigits = 6
	// totpSecretBytes 生成密钥的随机字节数（20 字节 = 160 bit）。
	totpSecretBytes = 20
	// totpWindow 允许的时间窗偏移（±1 个步长）。
	totpWindow = 1
	// totpModulo 6 位动态码的取模基数。
	totpModulo = 1_000_000
	// totpMinSecretBytes 绑定密钥的最小长度（80 bit，低于此值安全性不足）。
	totpMinSecretBytes = 10
	// totpBase32 RFC 4648 base32 字母表（Google Authenticator 兼容，无 0/1/8/9）。
	totpBase32 = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
)

// errInvalidTOTPSecret 密钥为空、非法 base32 或长度不足。
var errInvalidTOTPSecret = errors.New("auth: invalid totp secret")

// totpEncoding 标准 base32 无填充编码（密钥以大写字母输出，不带 "="）。
func totpEncoding() *base32.Encoding {
	return base32.StdEncoding.WithPadding(base32.NoPadding)
}

// normalizeTOTPSecret 归一化密钥：去空白、转大写、去填充，并校验可解码与长度。
// 返回值可直接持久化，也可用于后续 TOTPCode / VerifyTOTP。
func normalizeTOTPSecret(secret string) (string, error) {
	norm := strings.ToUpper(strings.TrimSpace(secret))
	// 验证器展示时常用空格分组（如 "abcd efgh ..."），一并容忍。
	norm = strings.ReplaceAll(norm, " ", "")
	norm = strings.TrimRight(norm, "=")
	if norm == "" {
		return "", errInvalidTOTPSecret
	}
	for i := 0; i < len(norm); i++ {
		if !strings.ContainsRune(totpBase32, rune(norm[i])) {
			return "", errInvalidTOTPSecret
		}
	}
	key, err := totpEncoding().DecodeString(norm)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errInvalidTOTPSecret, err)
	}
	if len(key) < totpMinSecretBytes {
		return "", fmt.Errorf("%w: decoded length %d < %d", errInvalidTOTPSecret, len(key), totpMinSecretBytes)
	}
	return norm, nil
}

// decodeTOTPSecret 解码归一化后的密钥字节。
func decodeTOTPSecret(secret string) ([]byte, error) {
	norm, err := normalizeTOTPSecret(secret)
	if err != nil {
		return nil, err
	}
	key, err := totpEncoding().DecodeString(norm)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidTOTPSecret, err)
	}
	return key, nil
}

// GenerateTOTPSecret 生成新的 TOTP 密钥：20 字节随机数 → base32 无填充。
// 输出为 32 个大写字符、不带 "="，可直接录入 Google Authenticator 等验证器。
func GenerateTOTPSecret() (string, error) {
	buf := make([]byte, totpSecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("auth: generate totp secret: %w", err)
	}
	return totpEncoding().EncodeToString(buf), nil
}

// hotpValue 计算 RFC 4226 动态截断后的 31 位整数（RFC 6238 的 HMAC 内核）。
// counter 为时间步长计数（T / 30s）。
func hotpValue(key []byte, counter uint64) int {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)

	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)

	// 动态截断：取末字节低 4 位作为偏移，读 4 字节并屏蔽符号位。
	offset := sum[len(sum)-1] & 0x0f
	return int(binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff)
}

// hotpCode 把 hotpValue 格式化为 6 位十进制动态码（左补 0）。
func hotpCode(key []byte, counter uint64) string {
	return fmt.Sprintf("%0*d", totpDigits, hotpValue(key, counter)%totpModulo)
}

// TOTPCode 计算 secret 在时刻 t 的 6 位动态码。
// 密钥非法（空、非 base32、长度不足）时返回错误；t 使用 Unix 秒（UTC）计算步长。
func TOTPCode(secret string, t time.Time) (string, error) {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	step := t.Unix() / int64(totpStepSeconds)
	if step < 0 {
		return "", errors.New("auth: totp time before unix epoch")
	}
	return hotpCode(key, uint64(step)), nil
}

// VerifyTOTP 校验动态码：允许 ±1 个时间窗（当前、前 30s、后 30s）。
// 比较使用常量时间；密钥非法、码格式非法一律返回 false（fail-closed）。
func VerifyTOTP(secret, code string, t time.Time) bool {
	candidate := strings.TrimSpace(code)
	if len(candidate) != totpDigits {
		return false
	}
	for i := 0; i < len(candidate); i++ {
		if candidate[i] < '0' || candidate[i] > '9' {
			return false
		}
	}
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return false
	}

	base := t.Unix() / int64(totpStepSeconds)
	matched := 0
	for offset := -totpWindow; offset <= totpWindow; offset++ {
		step := base + int64(offset)
		if step < 0 {
			continue
		}
		want := hotpCode(key, uint64(step))
		// 比较全部窗口后再汇总，命中与否不改变比较次数。
		matched |= subtle.ConstantTimeCompare([]byte(want), []byte(candidate))
	}
	return matched == 1
}

// TOTPProvisioningURL 构造 otpauth://  provisioning URI（二维码明文）。
// 形如 otpauth://totp/GateHub:alice?secret=XXXX&issuer=GateHub&algorithm=SHA1&digits=6&period=30。
func TOTPProvisioningURL(issuer, account, secret string) string {
	iss := strings.TrimSpace(issuer)
	acc := strings.TrimSpace(account)
	label := acc
	if iss != "" && acc != "" {
		label = iss + ":" + acc
	} else if label == "" {
		label = "GateHub"
	}

	// 路径段与查询参数分别转义：路径保留 ":"（验证器约定的 issuer:account 分隔符），
	// 查询值把 url.QueryEscape 的空格 "+" 还原为 "%20"，兼容不支持 "+" 的验证器。
	query := "secret=" + escapeTOTPParam(strings.TrimSpace(secret))
	if iss != "" {
		query += "&issuer=" + escapeTOTPParam(iss)
	}
	// SHA1 / 6 位 / 30 秒为标准默认值，显式写出便于跨验证器互通。
	query += "&algorithm=SHA1&digits=6&period=30"
	return "otpauth://totp/" + url.PathEscape(label) + "?" + query
}

// escapeTOTPParam 转义 provisioning URI 的查询参数值。
func escapeTOTPParam(v string) string {
	return strings.ReplaceAll(url.QueryEscape(v), "+", "%20")
}
