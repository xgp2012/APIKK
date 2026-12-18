// Package selfupdate 实现单二进制自更新：查 GitHub Release、校验 SHA256、
// 原子替换可执行文件、跑迁移并重启服务（失败自动回滚）。
//
// 设计约束：
//   - 校验失败或任一步出错都必须回到「原来的二进制可运行」的状态（不留下半更新）；
//   - 所有网络与进程动作都可注入（Hooks），便于离线单测；
//   - 不依赖 git；Linux 用 systemd 重启，Windows 用换名替换（运行中的 exe 不能覆盖）。
package selfupdate

import (
	"fmt"
	"strconv"
	"strings"
)

// Version 语义化版本（只处理 major.minor.patch[-pre]，足够本项目使用）。
type Version struct {
	Major, Minor, Patch int
	Pre                 string
	Valid               bool
}

// ParseVersion 解析 "1.2.3" / "v1.2.3" / "1.2.3-rc1"；无法解析时 Valid=false。
func ParseVersion(s string) Version {
	raw := strings.TrimSpace(s)
	raw = strings.TrimPrefix(raw, "v")
	if raw == "" {
		return Version{}
	}
	// 去掉构建元数据（+sha），保留预发布（-rc1）。
	if i := strings.IndexByte(raw, '+'); i >= 0 {
		raw = raw[:i]
	}
	core := raw
	pre := ""
	if i := strings.IndexByte(raw, '-'); i >= 0 {
		core, pre = raw[:i], raw[i+1:]
	}
	parts := strings.Split(core, ".")
	if len(parts) < 1 || len(parts) > 3 {
		return Version{}
	}
	nums := [3]int{}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return Version{}
		}
		nums[i] = n
	}
	return Version{Major: nums[0], Minor: nums[1], Patch: nums[2], Pre: pre, Valid: true}
}

// String 还原为 "1.2.3" 或 "1.2.3-rc1"。
func (v Version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Pre != "" {
		s += "-" + v.Pre
	}
	return s
}

// Compare 返回 -1/0/1；无效版本（dev）视为比任何发布版本都旧。
func (v Version) Compare(o Version) int {
	a, b := v, o
	if a.Valid {
		// 保留
	} else {
		a = Version{Valid: true, Pre: "dev"}
	}
	if b.Valid {
		// 保留
	} else {
		b = Version{Valid: true, Pre: "dev"}
	}
	if c := compareInt(a.Major, b.Major); c != 0 {
		return c
	}
	if c := compareInt(a.Minor, b.Minor); c != 0 {
		return c
	}
	if c := compareInt(a.Patch, b.Patch); c != 0 {
		return c
	}
	// 正式版 > 预发布版；两个预发布版按字符串比较（rc1 < rc2）。
	switch {
	case a.Pre == "" && b.Pre != "":
		return 1
	case a.Pre != "" && b.Pre == "":
		return -1
	}
	return strings.Compare(a.Pre, b.Pre)
}

func compareInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// IsDev 判断是否为本地构建（dev / 空 / 非语义化版本）。
func (v Version) IsDev() bool { return !v.Valid }

// NormalizeTag 把用户输入统一成 tag 形式（"1.2.3" → "v1.2.3"，"v1.2.3" 原样）。
func NormalizeTag(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "v") {
		return s
	}
	return "v" + s
}
