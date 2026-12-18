//go:build integration

package mysql

// 站点自定义素材（site_assets 表）与设置往返的集成测试：需要真实 MySQL。
//
//	GATEHUB_TEST_DSN='gatehub:pass@tcp(127.0.0.1:3306)/gatehub_test?multiStatements=true' \
//	  go test -tags=integration ./internal/store/mysql -run TestIntegrationSiteAssets

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/siteassets"
)

// pngFixture 极简 PNG（只要求魔数正确：仓储不解析像素）。
func pngFixture(seed byte) []byte {
	out := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	return append(out, bytes.Repeat([]byte{seed}, 128)...)
}

// TestIntegrationSiteAssetsCRUD 覆盖「上传 → 覆盖 → 读取 → 列表 → 删除 → 再删」。
func TestIntegrationSiteAssetsCRUD(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	repo := st.SiteAssets()

	cleanup := func() {
		for _, kind := range siteassets.AllKinds {
			_, _ = st.DB().ExecContext(ctx, "DELETE FROM site_assets WHERE kind = ?", string(kind))
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	first, err := siteassets.New(siteassets.KindLogo, pngFixture(0x11), time.Now())
	if err != nil {
		t.Fatalf("构造素材失败: %v", err)
	}
	if err := repo.Put(ctx, first); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, err := repo.Get(ctx, siteassets.KindLogo)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ContentType != "image/png" || got.SHA256 != first.SHA256 || got.Size != first.Size {
		t.Fatalf("读回元数据不一致: %+v", got)
	}
	if !bytes.Equal(got.Bytes, first.Bytes) {
		t.Fatal("读回字节与写入不一致")
	}

	// 覆盖同一槽位：主键 kind，Put 必须替换而不是插入第二行。
	second, err := siteassets.New(siteassets.KindLogo, pngFixture(0x22), time.Now())
	if err != nil {
		t.Fatalf("构造素材失败: %v", err)
	}
	if err := repo.Put(ctx, second); err != nil {
		t.Fatalf("Put(覆盖): %v", err)
	}
	var rows int
	if err := st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM site_assets WHERE kind = 'logo'").Scan(&rows); err != nil {
		t.Fatalf("统计行数失败: %v", err)
	}
	if rows != 1 {
		t.Fatalf("覆盖写入后应仍只有 1 行，实际 %d", rows)
	}
	got, err = repo.Get(ctx, siteassets.KindLogo)
	if err != nil || got.SHA256 != second.SHA256 {
		t.Fatalf("覆盖后应读到新内容: %+v, %v", got, err)
	}

	// 列表只回元数据（不带字节）。
	list, err := repo.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].Kind != siteassets.KindLogo {
		t.Fatalf("List 结果不符合预期: %+v", list)
	}
	if len(list[0].Bytes) != 0 {
		t.Fatal("List 不应返回图片字节")
	}

	// 删除后读到 ErrNoRows；重复删除也是 ErrNoRows。
	if err := repo.Delete(ctx, siteassets.KindLogo); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := repo.Get(ctx, siteassets.KindLogo); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("删除后应 ErrNoRows，实际 %v", err)
	}
	if err := repo.Delete(ctx, siteassets.KindLogo); !errors.Is(err, model.ErrNoRows) {
		t.Fatalf("重复删除应 ErrNoRows，实际 %v", err)
	}
}

// TestIntegrationSettingsJSONStringUnwrap 控制面写的是 JSON 文本（纯文本被包成 JSON 字符串），
// 读出来必须是「值本身」而不是带引号的文本（内存实现已同语义，见 store/mem settingValueOut）。
func TestIntegrationSettingsJSONStringUnwrap(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	key := "it.brand.name." + uniqueSuffix()
	t.Cleanup(func() {
		_, _ = st.DB().ExecContext(context.Background(), "DELETE FROM settings WHERE k = ?", key)
	})

	// 模拟控制面 PATCH：纯文本被 jsonMarshalString 包成 JSON 字符串。
	if err := st.Settings().Set(ctx, key, `"Acme 网关"`); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := st.Settings().Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != "Acme 网关" {
		t.Fatalf("JSON 字符串应展开为内层文本，实际 %q", got)
	}
	all, err := st.Settings().All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if all[key] != "Acme 网关" {
		t.Fatalf("All 也应展开 JSON 字符串，实际 %q", all[key])
	}
}
