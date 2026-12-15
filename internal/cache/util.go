package cache

import "strconv"

// parseInt 解析数字，失败返回 0。
func parseInt(b []byte) int64 {
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// formatInt 格式化数字。
func formatInt(n int64) string { return strconv.FormatInt(n, 10) }
