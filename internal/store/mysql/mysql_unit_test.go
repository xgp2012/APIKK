package mysql

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/gatehub/gatehub/internal/model"
)

// 本文件全部是纯函数单测：不依赖数据库，go test ./internal/store/mysql/ 可直接跑。

func TestBuildDSNAddsRequiredParams(t *testing.T) {
	raw := "gatehub:secret@tcp(127.0.0.1:3306)/gatehub"
	dsn, err := BuildDSN(raw)
	if err != nil {
		t.Fatalf("BuildDSN 出错: %v", err)
	}
	conf, err := drv.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("产物 DSN 无法被驱动解析: %v (%s)", err, dsn)
	}
	if !conf.ParseTime {
		t.Error("parseTime 应为 true")
	}
	if !conf.InterpolateParams {
		t.Error("interpolateParams 应为 true")
	}
	if conf.Loc == nil || conf.Loc.String() != "UTC" {
		t.Errorf("loc 应为 UTC，实际 %v", conf.Loc)
	}
	if conf.MultiStatements {
		t.Error("multiStatements 必须为 false（防止多语句注入）")
	}
	// charset 由驱动在 ParseDSN 时收进私有 charsets 字段，因此断言 DSN 文本本身。
	if !strings.Contains(dsn, "charset=utf8mb4") {
		t.Errorf("DSN 应包含 charset=utf8mb4，实际 %q", dsn)
	}
	if conf.DBName != "gatehub" {
		t.Errorf("库名应保留，实际 %q", conf.DBName)
	}
}

func TestBuildDSNKeepsExplicitCharset(t *testing.T) {
	dsn, err := BuildDSN("u:p@tcp(h:3306)/d?charset=latin1")
	if err != nil {
		t.Fatalf("BuildDSN 出错: %v", err)
	}
	if !strings.Contains(dsn, "charset=latin1") {
		t.Errorf("显式 charset 应被保留，实际 %q", dsn)
	}
	if strings.Contains(dsn, "charset=utf8mb4") {
		t.Errorf("不应再追加默认 charset，实际 %q", dsn)
	}
}

func TestBuildDSNForcesUTCAndParseTime(t *testing.T) {
	// 即使调用方写了别的 loc / parseTime，也必须被纠正为全库一致的 UTC 语义。
	dsn, err := BuildDSN("u:p@tcp(h:3306)/d?loc=Local&parseTime=false")
	if err != nil {
		t.Fatalf("BuildDSN 出错: %v", err)
	}
	conf, err := drv.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !conf.ParseTime {
		t.Error("parseTime 必须被强制为 true")
	}
	if conf.Loc.String() != "UTC" {
		t.Errorf("loc 必须被强制为 UTC，实际 %v", conf.Loc)
	}
}

func TestBuildDSNRejectsEmpty(t *testing.T) {
	if _, err := BuildDSN("   "); err == nil {
		t.Fatal("空 DSN 应当报错")
	}
	if _, err := BuildDSN("这不是 DSN"); err == nil {
		t.Fatal("非法 DSN 应当报错")
	}
}

func TestVerifyServerVersion(t *testing.T) {
	cases := []struct {
		version string
		wantErr bool
	}{
		{"8.0.36", false},
		{"8.0.36-0ubuntu0.22.04.1", false},
		{"8.4.2", false},
		{"9.1.0", false},
		{"5.7.44-log", true},
		{"10.11.6-MariaDB-1:10.11.6+maria~ubu2204", false},
		{"11.4.2-MariaDB", false},
		{"10.6.16-MariaDB", true},
		{"", true},
		{"unknown", true},
	}
	for _, tc := range cases {
		err := verifyServerVersion(tc.version)
		if tc.wantErr && err == nil {
			t.Errorf("版本 %q 应当被拒绝", tc.version)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("版本 %q 不应被拒绝: %v", tc.version, err)
		}
	}
}

func TestTranslateError(t *testing.T) {
	if err := translateError(nil); err != nil {
		t.Fatalf("nil 应保持 nil，实际 %v", err)
	}
	if err := translateError(errors.New("boom")); err == nil || err.Error() != "boom" {
		t.Errorf("普通错误应原样返回，实际 %v", err)
	}

	dup := &drv.MySQLError{Number: 1062, Message: "Duplicate entry"}
	if err := translateError(dup); !errors.Is(err, model.ErrDuplicate) {
		t.Errorf("1062 应翻译为 model.ErrDuplicate，实际 %v", err)
	}

	noRows := translateError(sql.ErrNoRows)
	if !errors.Is(noRows, model.ErrNoRows) {
		t.Errorf("sql.ErrNoRows 应翻译为 model.ErrNoRows，实际 %v", noRows)
	}
}

func TestPlaceholders(t *testing.T) {
	cases := map[int]string{0: "", 1: "?", 2: "?,?", 4: "?,?,?,?"}
	for n, want := range cases {
		if got := placeholders(n); got != want {
			t.Errorf("placeholders(%d) = %q，期望 %q", n, got, want)
		}
	}
}

func TestPage(t *testing.T) {
	cases := []struct {
		limit, offset, def, max int
		wantLimit, wantOffset   int
	}{
		{0, 0, 20, 200, 20, 0},
		{-1, -1, 20, 200, 20, 0},
		{10, 30, 20, 200, 10, 30},
		{1000, 0, 20, 200, 200, 0},
		{50, 0, 0, 100, 50, 0},
	}
	for _, tc := range cases {
		gotL, gotO := page(tc.limit, tc.offset, tc.def, tc.max)
		if gotL != tc.wantLimit || gotO != tc.wantOffset {
			t.Errorf("page(%d,%d,%d,%d) = (%d,%d)，期望 (%d,%d)",
				tc.limit, tc.offset, tc.def, tc.max, gotL, gotO, tc.wantLimit, tc.wantOffset)
		}
	}
}

func TestRatioConversion(t *testing.T) {
	if got := bpsToRatio(800); got != "0.0800" {
		t.Errorf("bpsToRatio(800) = %q", got)
	}
	if got := bpsToRatio(0); got != "0.0000" {
		t.Errorf("bpsToRatio(0) = %q", got)
	}
	if got := ratioToBps(0.08); got != 800 {
		t.Errorf("ratioToBps(0.08) = %d", got)
	}
	if got := ratioToBps(1.0); got != 10000 {
		t.Errorf("ratioToBps(1.0) = %d", got)
	}
	if got := ratioDecimal(1.23456); got != "1.2346" {
		t.Errorf("ratioDecimal 应四舍五入到 4 位，实际 %q", got)
	}
}

func TestEscapeLike(t *testing.T) {
	if got := escapeLike("50%_off!"); got != "50!%!_off!!" {
		t.Errorf("escapeLike 结果错误: %q", got)
	}
	if got := escapeLike("plain"); got != "plain" {
		t.Errorf("普通文本不应被改写: %q", got)
	}
}

func TestJSONValueRoundTrip(t *testing.T) {
	if got := jsonValueIn(`{"a":1}`); got != `{"a":1}` {
		t.Errorf("合法 JSON 应原样存储，实际 %v", got)
	}
	if got := jsonValueIn("hello"); got != `"hello"` {
		t.Errorf("普通字符串应被编码为 JSON 字符串，实际 %v", got)
	}
	if got := jsonValueIn(""); got != `""` {
		t.Errorf("空串应编码为 JSON 字符串，实际 %v", got)
	}
	if got := jsonValueOut([]byte(`"hello"`)); got != "hello" {
		t.Errorf("JSON 字符串应解出内层文本，实际 %q", got)
	}
	if got := jsonValueOut([]byte(`{"a":1}`)); got != `{"a":1}` {
		t.Errorf("非字符串 JSON 应返回原文，实际 %q", got)
	}
	if got := jsonValueOut(nil); got != "" {
		t.Errorf("NULL 应返回空串，实际 %q", got)
	}
}

func TestJSONArrayConversion(t *testing.T) {
	if got := jsonArrayIn(nil); got != nil {
		t.Errorf("空切片应写 NULL，实际 %v", got)
	}
	if got := jsonArrayIn([]string{"a", "b"}); got != `["a","b"]` {
		t.Errorf("数组编码错误: %v", got)
	}
	got := jsonArrayOut([]byte(`["a","b"]`))
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("数组解析错误: %v", got)
	}
	if got := jsonArrayOut([]byte(`not-json`)); got != nil {
		t.Errorf("非法 JSON 应返回 nil，实际 %v", got)
	}
	if got := jsonArrayOut(nil); got != nil {
		t.Errorf("NULL 应返回 nil，实际 %v", got)
	}
}

func TestVarbinaryIPRoundTrip(t *testing.T) {
	v4 := varbinaryIPIn("1.2.3.4")
	raw, ok := v4.([]byte)
	if !ok || len(raw) != 16 {
		t.Fatalf("IPv4 应编码为 16 字节，实际 %T", v4)
	}
	if got := varbinaryIPOut(raw); got != "1.2.3.4" {
		t.Errorf("IPv4 还原错误: %q", got)
	}

	v6 := varbinaryIPIn("2001:db8::1")
	raw6, ok := v6.([]byte)
	if !ok || len(raw6) != 16 {
		t.Fatalf("IPv6 编码错误: %T", v6)
	}
	if got := varbinaryIPOut(raw6); got != "2001:db8::1" {
		t.Errorf("IPv6 还原错误: %q", got)
	}

	if got := varbinaryIPIn(""); got != nil {
		t.Errorf("空 IP 应写 NULL，实际 %v", got)
	}
	if got := varbinaryIPIn("bad-ip"); got != nil {
		t.Errorf("非法 IP 应写 NULL，实际 %v", got)
	}
	if got := varbinaryIPOut(nil); got != "" {
		t.Errorf("NULL 应返回空串，实际 %q", got)
	}
}

func TestGroupListConversion(t *testing.T) {
	got := splitGroups("default, vip ,, svip")
	if len(got) != 3 || got[0] != "default" || got[2] != "svip" {
		t.Errorf("splitGroups 结果错误: %v", got)
	}
	if got := splitGroups("   "); got != nil {
		t.Errorf("空白串应返回 nil，实际 %v", got)
	}
	if got := joinGroups(nil); got != "default" {
		t.Errorf("空分组应回退 default，实际 %q", got)
	}
	if got := joinGroups([]string{"vip", "svip"}); got != "vip,svip" {
		t.Errorf("joinGroups 结果错误: %q", got)
	}
}

func TestGeneratedIdentifiers(t *testing.T) {
	uuid := newUUID()
	if len(uuid) != 36 || strings.Count(uuid, "-") != 4 {
		t.Fatalf("UUID 格式错误: %q", uuid)
	}
	if uuid[14] != '4' {
		t.Errorf("UUID 应为 v4，实际 %q", uuid)
	}
	if newUUID() == uuid {
		t.Error("UUID 不应重复")
	}

	code := newInviteCode()
	if len(code) != 8 {
		t.Fatalf("邀请码应为 8 位，实际 %q", code)
	}
	for _, r := range code {
		if !strings.ContainsRune(base62Alphabet, r) {
			t.Fatalf("邀请码含非法字符: %q", code)
		}
	}
}

func TestUsageWhere(t *testing.T) {
	uid := uint64(7)
	tid := uint64(9)
	slug := "gpt-4o"
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

	where, args := usageWhere(model.UsageQuery{
		UserID:    &uid,
		TokenID:   &tid,
		ModelSlug: &slug,
		From:      &from,
		To:        &to,
		OnlyError: true,
	})
	for _, frag := range []string{"user_id = ?", "token_id = ?", "model_slug = ?",
		"created_at >= ?", "created_at < ?", "status_code >= 400"} {
		if !strings.Contains(where, frag) {
			t.Errorf("WHERE 缺少片段 %q，实际 %q", frag, where)
		}
	}
	if len(args) != 5 {
		t.Errorf("参数个数应为 5，实际 %d", len(args))
	}

	where, args = usageWhere(model.UsageQuery{})
	if where != "" {
		t.Errorf("空条件不应生成 WHERE，实际 %q", where)
	}
	if len(args) != 0 {
		t.Errorf("空条件不应有参数，实际 %v", args)
	}

	empty := "  "
	where, _ = usageWhere(model.UsageQuery{ModelSlug: &empty})
	if where != "" {
		t.Errorf("空白模型名应被忽略，实际 %q", where)
	}
}

func TestQuotaExceededErrorCarriesConflictCode(t *testing.T) {
	if !errors.Is(ErrQuotaExceeded, ErrQuotaExceeded) {
		t.Fatal("errors.Is 应能识别额度超限错误")
	}
	ge, ok := ErrQuotaExceeded.(*model.GatewayError)
	if !ok {
		t.Fatalf("应为 *model.GatewayError，实际 %T", ErrQuotaExceeded)
	}
	if ge.Code != model.ErrConflict {
		t.Errorf("Code 应为 model.ErrConflict，实际 %v", ge.Code)
	}
	if ge.HTTPStatus != 409 {
		t.Errorf("HTTP 状态应为 409，实际 %d", ge.HTTPStatus)
	}
}
