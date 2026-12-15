package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// hashOf 计算任意值的稳定 SHA-256 指纹（JSON 序列化后取前 16 字节）。
func hashOf(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "unhashable"
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}
