package mysql

import (
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"time"
)

// 本文件集中放「实体 <-> 列」之间的无副作用转换逻辑。
// 全部为纯函数，便于 mysql_unit_test.go 在不依赖数据库的前提下覆盖。

// ratioDecimal 把比率格式化为 DECIMAL(8,4)/(5,4) 可接受的十进制字面量。
// 用字符串而不是 float64 传参，避免驱动端科学计数法与精度抖动。
func ratioDecimal(v float64) string {
	return strconv.FormatFloat(v, 'f', 4, 64)
}

// bpsToRatio 把基点（800 = 8%）转成 DECIMAL(5,4) 字面量。
func bpsToRatio(bps int32) string {
	return ratioDecimal(float64(bps) / 10000.0)
}

// ratioToBps 把 DECIMAL(5,4) 读出的 float 转回基点，四舍五入到整数。
func ratioToBps(v float64) int32 {
	scaled := v*10000.0 + 0.5
	if scaled <= 0 {
		return 0
	}
	return int32(scaled)
}

// jsonArrayIn 把字符串切片编码为 JSON 数组文本；空切片写 NULL（列语义：空 = 不限制）。
func jsonArrayIn(items []string) any {
	if len(items) == 0 {
		return nil
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return nil
	}
	return string(raw)
}

// jsonArrayOut 解析 JSON 数组文本；NULL/非法 JSON 均返回 nil（视为不限制）。
func jsonArrayOut(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

// jsonValueIn 把任意文本按「JSON 优先」写入 JSON 列：
// 已经是合法 JSON 就原样存（对象/数组/数字/布尔），否则编码为 JSON 字符串。
// 这样后台既可以存对象结构，也可以存普通字符串而不报错。
func jsonValueIn(s string) any {
	trimmed := strings.TrimSpace(s)
	if trimmed != "" && json.Valid([]byte(trimmed)) {
		return trimmed
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return "null"
	}
	return string(raw)
}

// jsonValueOut 读取 JSON 列：字符串取内层文本，其余类型返回紧凑 JSON 文本。
func jsonValueOut(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

// varbinaryIPIn 把 IP 文本转 16 字节二进制；无法解析时写 NULL。
func varbinaryIPIn(ip string) any {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return nil
	}
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return nil
	}
	// net.IP.To16() 返回命名类型 net.IP，这里显式转成 []byte，便于驱动按 VARBINARY 绑定。
	return []byte(parsed.To16())
}

// varbinaryIPOut 把 16 字节二进制还原为 IP 文本；NULL 返回空串。
func varbinaryIPOut(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	return net.IP(raw).String()
}

// timeIn 归一化写入时间：零值回退到当前 UTC，其余转 UTC。
func timeIn(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t.UTC()
}

// nullTime 把可空时间转成驱动可接受的参数。
func nullTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC()
}

// nullString 把可空字符串指针转成参数。
func nullString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// emptyAsNull 把空串写成 NULL（用于 email/last_error 等「空即无」列）。
func emptyAsNull(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// nullableUint64 把可空主键转成参数。
func nullableUint64(p *uint64) any {
	if p == nil || *p == 0 {
		return nil
	}
	return *p
}

// nullableInt64 把可空 64 位整数转成参数。
func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// nullableIntPtr 把可空 int 指针转成参数（用于 context_len/max_output 这类 INT 列）。
func nullableIntPtr(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// escapeLike 转义 LIKE 模式里的通配符，配合 SQL 中的 ESCAPE '!' 使用。
// 用户搜索关键词里出现 % 或 _ 时不应被当成通配符。
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, "!", "!!")
	s = strings.ReplaceAll(s, "%", "!%")
	s = strings.ReplaceAll(s, "_", "!_")
	return s
}
