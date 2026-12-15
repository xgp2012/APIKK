package security

import (
	"bytes"
	"os"
)

// readFile 读取文件内容（包内辅助，便于测试替换）。
func readFile(p string) ([]byte, error) { return os.ReadFile(p) }

// trimSpace 去掉首尾空白（密钥文件常带换行）。
func trimSpace(b []byte) []byte { return bytes.TrimSpace(b) }
