package security

import "os"

// writeTestFile 测试辅助：写入文件。
func writeTestFile(path string, b []byte) error {
	return os.WriteFile(path, b, 0o600)
}
