package webui

import (
	"io/fs"
	"testing"
)

// TestFSShapeIsConsistent 断言 FS()/Available() 的自洽性，且与「产物是否已同步」无关：
// 已同步时 FS 必须能读到 index.html；未同步时必须返回 (nil,false) 而不是空 FS。
func TestFSShapeIsConsistent(t *testing.T) {
	f, ok := FS()
	if Available() != ok {
		t.Fatalf("Available()=%v 与 FS() ok=%v 不一致", Available(), ok)
	}
	if !ok {
		if f != nil {
			t.Fatalf("不可用时 FS() 应为 nil，实际 %v", f)
		}
		t.Log("当前构建未同步前端产物（internal/webui/assets 只有 .gitkeep），符合仓库默认状态")
		return
	}

	st, err := fs.Stat(f, "index.html")
	if err != nil {
		t.Fatalf("已报告可用但读不到 index.html：%v", err)
	}
	if st.IsDir() {
		t.Fatal("index.html 不应是目录")
	}
	if st.Size() == 0 {
		t.Fatal("index.html 为空，内嵌站点不可用")
	}
	t.Logf("内嵌站点可用：index.html %d 字节", st.Size())
}

// TestEmbedAssetPrefix 断言 embed 指令本身可用：assets 前缀在 embed.FS 中始终存在。
func TestEmbedAssetPrefix(t *testing.T) {
	if _, err := assets.ReadDir(root); err != nil {
		t.Fatalf("内嵌根 %q 不可读：%v（go:embed all:assets 失效）", root, err)
	}
}

// TestFSDoesNotLeakEmbedRoot 断言剥离前缀后不再暴露 assets/ 层级（否则静态路由路径会多一层）。
func TestFSDoesNotLeakEmbedRoot(t *testing.T) {
	f, ok := FS()
	if !ok {
		t.Skip("未同步前端产物，跳过前缀检查")
	}
	if _, err := fs.Stat(f, root); err == nil {
		t.Fatalf("FS() 仍然暴露了内嵌根目录 %q", root)
	}
}
