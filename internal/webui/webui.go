// Package webui 把前端构建产物（Nuxt .output/public）编进二进制，
// 使 GateHub 以「单个可执行文件」形态交付站点 + 数据面 + 控制面。
//
// 这对应部署形态「不分离」：不再需要把 web/ 目录单独下发、单独起一个静态服务器，
// 也不需要 Node 运行时；安装后只有 bin/gatehub 一个进程、一个端口。
//
// assets/ 目录由 `scripts/web-embed.ps1`（或 `make web-embed`）从 web/.output/public 同步而来，
// 内容属于构建产物，不纳入版本库；仓库里只保留 .gitkeep。
// 未同步时 go build 依然通过（`all:` 前缀让 .gitkeep 也参与匹配），
// 运行时 FS() 返回不可用，网关自动回退到 server.static_dir 外部目录模式。
package webui

import (
	"embed"
	"io/fs"
)

// assets 是内嵌的前端产物根（内嵌路径前缀为 assets/）。
//
//go:embed all:assets
var assets embed.FS

// root 是内嵌资源在 embed.FS 中的顶层目录名。
const root = "assets"

// FS 返回内嵌站点根目录（已剥离 assets/ 前缀）。
// 仅当产物里存在 index.html 时视为可用；空壳（只有 .gitkeep）返回 (nil,false)。
func FS() (fs.FS, bool) {
	sub, err := fs.Sub(assets, root)
	if err != nil {
		return nil, false
	}
	st, err := fs.Stat(sub, "index.html")
	if err != nil || st.IsDir() {
		return nil, false
	}
	return sub, true
}

// Available 报告当前二进制是否内嵌了可用站点。安装脚本与 `gatehub -version` 用它做探测。
func Available() bool {
	_, ok := FS()
	return ok
}
