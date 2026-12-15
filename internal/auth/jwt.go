package auth

// 本文件是访问令牌（JWT/HS256）的独立签发与解析实现，便于单测与后续替换。
// 说明：go.mod 未引入外部 JWT 库（且本次任务禁止 go get / go mod tidy），
// 因此这里用标准库（crypto/hmac + crypto/sha256 + encoding/json）实现紧凑序列化 JWT。
// 语义与 github.com/golang-jwt/jwt/v5 的 HS256 一致：
//   header 固定 {"alg":"HS256","typ":"JWT"}，payload 为 Claims，签名 = HMAC-SHA256(secret, header.payload)。
//
// 安全要点：
//  1. 只接受 alg=HS256（不读 kid、不允许 none、不允许算法混淆）。
//  2. 签名比较用 hmac.Equal（常量时间），避免时序侧信道。
//  3. exp 为唯一强制校验项（本地时钟，UTC Unix 秒）；无 exp 的令牌一律视为非法。

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// jwtHeaderJSON 固定头部，避免每次签发重新序列化。
const jwtHeaderJSON = `{"alg":"HS256","typ":"JWT"}`

// jwtAlg 唯一允许的签名算法。
const jwtAlg = "HS256"

var (
	// errInvalidToken 结构非法、算法不符或签名不匹配。
	errInvalidToken = errors.New("auth: invalid jwt")
	// errTokenExpired 令牌已过期（调用方应返回 401）。
	errTokenExpired = errors.New("auth: jwt expired")
)

// Claims 会话访问令牌载荷。
// sub=用户 uuid、uid=自增主键（内部使用）、role、group、jti=吊销键、iat/exp（Unix 秒）。
type Claims struct {
	Subject   string `json:"sub"`
	UserID    uint64 `json:"uid"`
	Role      string `json:"role"`
	Group     string `json:"group"`
	JTI       string `json:"jti"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

// signHS256 计算 header.payload 的 HS256 签名（base64url 无填充）。
func signHS256(secret []byte, signingInput string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(signingInput))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// signClaims 签发紧凑序列化 JWT（三段式）。
func signClaims(secret []byte, c Claims) (string, error) {
	if len(secret) == 0 {
		return "", errors.New("auth: empty jwt secret")
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("auth: marshal claims: %w", err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(jwtHeaderJSON))
	body := base64.RawURLEncoding.EncodeToString(payload)
	input := header + "." + body
	return input + "." + signHS256(secret, input), nil
}

// parseClaims 校验结构、算法、签名与过期时间，返回载荷。
// now 由调用方传入，便于在生产与测试中使用同一套逻辑。
func parseClaims(secret []byte, raw string, now time.Time) (*Claims, error) {
	if len(secret) == 0 {
		return nil, errors.New("auth: empty jwt secret")
	}
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, errInvalidToken
	}
	hdrRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errInvalidToken
	}
	var hdr struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(hdrRaw, &hdr); err != nil || hdr.Alg != jwtAlg {
		return nil, errInvalidToken
	}
	if want := signHS256(secret, parts[0]+"."+parts[1]); !hmac.Equal([]byte(want), []byte(parts[2])) {
		return nil, errInvalidToken
	}
	bodyRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errInvalidToken
	}
	var c Claims
	if err := json.Unmarshal(bodyRaw, &c); err != nil {
		return nil, errInvalidToken
	}
	if c.Subject == "" || c.ExpiresAt <= 0 {
		return nil, errInvalidToken
	}
	if !now.Before(time.Unix(c.ExpiresAt, 0)) {
		return nil, errTokenExpired
	}
	return &c, nil
}

// newUUIDv4 生成 RFC 4122 v4 UUID（对外暴露的不可枚举标识）。
func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant RFC4122
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
