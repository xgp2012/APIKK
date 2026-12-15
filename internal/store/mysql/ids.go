package mysql

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// base62Alphabet 用于生成邀请码（8 位，约 2.18e14 组合）。
const base62Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// newUUID 生成 RFC 4122 v4 UUID 文本（36 字符）。
// store 层兜底生成，避免调用方漏填 uuid 导致唯一键出现空串。
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 失败属于不可恢复的环境故障；用时间戳兜底但仍保持格式合法。
		panic(fmt.Sprintf("store/mysql: 生成 UUID 失败: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant RFC 4122
	var dst [36]byte
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])
	return string(dst[:])
}

// newInviteCode 生成 8 位 base62 邀请码。
// 碰撞由 users.uk_users_invite 唯一键兜底（调用方遇到 ErrDuplicate 重新生成即可）。
func newInviteCode() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(fmt.Sprintf("store/mysql: 生成邀请码失败: %v", err))
	}
	out := make([]byte, 8)
	for i := 0; i < 8; i++ {
		out[i] = base62Alphabet[int(raw[i])%len(base62Alphabet)]
	}
	return string(out)
}
