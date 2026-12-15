// Package security 提供密码哈希（Argon2id）、API Key 生成与哈希、AES-256-GCM 信封加密。
package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2id 参数（plan 14.2：m=64MiB, t=3, p=4）。
const (
	argonMemory  = 64 * 1024
	argonTime    = 3
	argonThreads = 4
	argonKeyLen  = 32
	saltLen      = 16
)

// ErrInvalidHash 哈希格式非法。
var ErrInvalidHash = errors.New("security: invalid password hash")

// ErrDecrypt AES-GCM 解密失败。
var ErrDecrypt = errors.New("security: decrypt failed")

// HashPassword 生成 Argon2id 哈希（PHC 字符串格式）。
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, uint8(argonThreads), argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifyPassword 校验密码（常量时间比较）。
func VerifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	var m uint32
	var t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// KeyPrefixLen 令牌可读前缀长度（sk- 之后取 8 位）。
const KeyPrefixLen = 8

const keyAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// NewAPIKey 生成 API Key：sk-<40 位 base62>。
// 返回明文（仅创建响应中出现一次）、可读前缀（sk-xxxxxxxx）、以及 sha256(pepper‖key) 十六进制哈希。
func NewAPIKey(pepper string) (plain, prefix, hash string, err error) {
	buf := make([]byte, 40)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", err
	}
	for i := range buf {
		buf[i] = keyAlphabet[int(buf[i])%len(keyAlphabet)]
	}
	body := string(buf)
	plain = "sk-" + body
	prefix = plain[:3+KeyPrefixLen]
	hash = HashAPIKey(pepper, plain)
	return plain, prefix, hash, nil
}

// HashAPIKey 计算 sha256(pepper‖key)。
func HashAPIKey(pepper, key string) string {
	m := hmac.New(sha256.New, []byte(pepper))
	m.Write([]byte(key))
	return hex.EncodeToString(m.Sum(nil))
}

// InviteCode 生成 8 位邀请码（去易混字符）。
func InviteCode() (string, error) {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	out := make([]byte, 8)
	for i := range buf {
		out[i] = alphabet[int(buf[i])%len(alphabet)]
	}
	return string(out), nil
}

// RandomToken 生成 n 字节随机数的 base64url 串（刷新令牌、验证码用）。
func RandomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// --- AES-256-GCM 信封加密 ---

// Cipher 持有 32 字节主密钥的 AEAD 封装。
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher 由 32 字节密钥创建 Cipher。
func NewCipher(key []byte) (*Cipher, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("security: master key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: aead}, nil
}

// Encrypt 加密明文，返回 nonce‖ciphertext。
func (c *Cipher) Encrypt(plain []byte) ([]byte, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return c.aead.Seal(nonce, nonce, plain, nil), nil
}

// Decrypt 解密 nonce‖ciphertext。
func (c *Cipher) Decrypt(sealed []byte) ([]byte, error) {
	ns := c.aead.NonceSize()
	if len(sealed) < ns+1 {
		return nil, ErrDecrypt
	}
	plain, err := c.aead.Open(nil, sealed[:ns], sealed[ns:], nil)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}

// LoadKeyFile 从文件读取 32 字节密钥（0600 权限），文件缺失返回错误（fail-closed）。
func LoadKeyFile(path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("security: key file path empty")
	}
	b, err := readFile(path)
	if err != nil {
		return nil, err
	}
	b = trimSpace(b)
	if len(b) != 32 {
		return nil, fmt.Errorf("security: %s must contain exactly 32 bytes, got %d", path, len(b))
	}
	return b, nil
}

// LoadKeyOrEnv 优先读文件，再读环境变量；都没有则生成临时随机密钥（仅开发模式，返回 ephemeral=true）。
func LoadKeyOrEnv(file, envVal string) (key []byte, ephemeral bool, err error) {
	if file != "" {
		if b, e := LoadKeyFile(file); e == nil {
			return b, false, nil
		}
	}
	if envVal != "" {
		if len(envVal) == 32 {
			return []byte(envVal), false, nil
		}
		if raw, e := base64.RawURLEncoding.DecodeString(envVal); e == nil && len(raw) == 32 {
			return raw, false, nil
		}
		return nil, false, errors.New("security: env key must be 32 bytes or base64url of 32 bytes")
	}
	buf := make([]byte, 32)
	if _, e := rand.Read(buf); e != nil {
		return nil, false, e
	}
	return buf, true, nil
}
