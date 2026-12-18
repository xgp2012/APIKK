package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestVersionCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"v1.0.0", "1.0.0", 0},
		{"1.0.1", "1.0.0", 1},
		{"1.1.0", "1.0.9", 1},
		{"2.0.0", "1.99.99", 1},
		{"1.0.0", "1.0.0-rc1", 1},
		{"1.0.0-rc1", "1.0.0-rc2", -1},
		{"dev", "1.0.0", -1},
		{"", "0.0.1", -1},
		{"1.0", "1.0.0", 0},
	}
	for _, tc := range cases {
		if got := ParseVersion(tc.a).Compare(ParseVersion(tc.b)); got != tc.want {
			t.Errorf("Compare(%q,%q) = %d，期望 %d", tc.a, tc.b, got, tc.want)
		}
	}
	if !ParseVersion("dev").IsDev() || ParseVersion("1.0.0").IsDev() {
		t.Fatal("IsDev 判断错误")
	}
}

func TestAssetName(t *testing.T) {
	v := ParseVersion("v1.2.3")
	cases := map[[2]string]string{
		{"linux", "amd64"}:   "gatehub_1.2.3_linux_amd64.tar.gz",
		{"linux", "arm64"}:   "gatehub_1.2.3_linux_arm64.tar.gz",
		{"darwin", "arm64"}:  "gatehub_1.2.3_darwin_arm64.tar.gz",
		{"windows", "amd64"}: "gatehub_1.2.3_windows_amd64.zip",
	}
	for k, want := range cases {
		if got := AssetName(v, k[0], k[1]); got != want {
			t.Errorf("AssetName(%s,%s) = %q，期望 %q", k[0], k[1], got, want)
		}
	}
}

func TestParseChecksums(t *testing.T) {
	sums := ParseChecksums([]byte("# comment\nABC123  gatehub_1.0.0_linux_amd64.tar.gz\nff00 *other.zip\n\nbad line\n"))
	if sums["gatehub_1.0.0_linux_amd64.tar.gz"] != "abc123" {
		t.Fatalf("解析结果 = %v", sums)
	}
	if sums["other.zip"] != "ff00" {
		t.Fatalf("带 * 的条目解析失败: %v", sums)
	}
}

func tarGz(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: "dist/" + name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipFile(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// payload 造一个 >1MB 的假二进制（大小下限检查会拒绝过小的产物）。
func payload(seed byte) []byte {
	b := bytes.Repeat([]byte{seed}, 1<<20+123)
	// Linux ELF 头，让「裸二进制」判定也成立。
	copy(b, []byte{0x7f, 'E', 'L', 'F'})
	return b
}

func TestExtractBinary(t *testing.T) {
	bin := payload(1)
	got, err := extractBinary(tarGz(t, "gatehub", bin), "linux")
	if err != nil || !bytes.Equal(got, bin) {
		t.Fatalf("tar.gz 解包失败: %v", err)
	}
	got, err = extractBinary(zipFile(t, "gatehub.exe", bin), "windows")
	if err != nil || !bytes.Equal(got, bin) {
		t.Fatalf("zip 解包失败: %v", err)
	}
	if _, err := extractBinary(tarGz(t, "other", bin), "linux"); err == nil {
		t.Fatal("产物里没有目标文件时应报错")
	}
	if _, err := extractBinary([]byte("hello"), "linux"); err == nil {
		t.Fatal("无法识别的格式应报错")
	}
}

// fakeRelease 起一个本地「发布站」：/api 返回 release JSON，/dl/<name> 返回产物。
type fakeRelease struct {
	version   string
	assetName string
	asset     []byte
	sums      []byte
	digest    string // 覆盖 GitHub digest 字段
	omitSums  bool
	status    int
	downloads int
}

func (f *fakeRelease) handler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/repos/"+DefaultRepo+"/releases/", func(w http.ResponseWriter, r *http.Request) {
		if f.status != 0 {
			w.WriteHeader(f.status)
			return
		}
		assets := []map[string]any{
			{"name": f.assetName, "size": len(f.asset), "digest": f.digest,
				"browser_download_url": "/dl/" + f.assetName},
		}
		if !f.omitSums {
			assets = append(assets, map[string]any{
				"name": ChecksumsAssetName, "size": len(f.sums), "digest": "",
				"browser_download_url": "/dl/" + ChecksumsAssetName,
			})
		}
		body, err := json.Marshal(map[string]any{
			"tag_name": f.version, "body": "release notes",
			"published_at": "2026-12-18T00:00:00Z",
			"assets":       assets,
		})
		if err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	mux.HandleFunc("/dl/", func(w http.ResponseWriter, r *http.Request) {
		f.downloads++
		name := strings.TrimPrefix(r.URL.Path, "/dl/")
		switch name {
		case f.assetName:
			_, _ = w.Write(f.asset)
		case ChecksumsAssetName:
			_, _ = w.Write(f.sums)
		default:
			http.NotFound(w, r)
		}
	})
	return mux
}

// newFakeRelease 构造一次可用发布（tar.gz，linux/amd64）。
func newFakeRelease(t *testing.T, version string) *fakeRelease {
	t.Helper()
	bin := payload(7)
	asset := tarGz(t, "gatehub", bin)
	name := AssetName(ParseVersion(version), "linux", "amd64")
	sums := []byte(SHA256Hex(asset) + "  " + name + "\n" + SHA256Hex([]byte("x")) + "  other\n")
	return &fakeRelease{version: version, assetName: name, asset: asset, sums: sums}
}

func TestRunUpdatesAndBacksUp(t *testing.T) {
	rel := newFakeRelease(t, "v1.1.0")
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	if err := os.WriteFile(exe, payload(2), 0o755); err != nil {
		t.Fatal(err)
	}

	var migrated, restarted, healthy bool
	res, err := Run(context.Background(), Options{
		Current:      "1.0.0",
		APIBase:      srv.URL + "/api",
		Repo:         DefaultRepo,
		DownloadBase: srv.URL + "/dl",
		GOOS:         "linux",
		GOARCH:       "amd64",
		Executable:   exe,
		ConfigPath:   "/etc/gatehub/config.yaml",
		HealthURL:    "http://127.0.0.1:1/healthz",
		Hooks: Hooks{
			Migrate: func(ctx context.Context, gotExe, cfg string) error {
				migrated = true
				if gotExe != exe {
					t.Errorf("迁移应使用新二进制 %s，实际 %s", exe, gotExe)
				}
				return nil
			},
			Restart: func(ctx context.Context, gotExe, service string) error {
				restarted = true
				return nil
			},
			Health: func(ctx context.Context, url string) error {
				healthy = true
				return nil
			},
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Updated || res.UpToDate || res.Latest != "1.1.0" {
		t.Fatalf("结果不符合预期: %+v", res)
	}
	if !migrated || !restarted || !healthy {
		t.Fatalf("钩子未全部执行: migrate=%v restart=%v health=%v", migrated, restarted, healthy)
	}
	if _, err := os.Stat(res.Backup); err != nil {
		t.Fatalf("应保留备份 %s: %v", res.Backup, err)
	}
	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload(7)) {
		t.Fatal("目标二进制没有被替换为新版本")
	}
}

func TestRunUpToDateAndCheckOnly(t *testing.T) {
	rel := newFakeRelease(t, "v1.0.0")
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	old := payload(3)
	if err := os.WriteFile(exe, old, 0o755); err != nil {
		t.Fatal(err)
	}
	base := Options{
		Current: "1.0.0", APIBase: srv.URL + "/api", Repo: DefaultRepo,
		DownloadBase: srv.URL + "/dl", GOOS: "linux", GOARCH: "amd64", Executable: exe,
	}
	res, err := Run(context.Background(), base)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.UpToDate || res.Updated {
		t.Fatalf("应判定为已是最新: %+v", res)
	}
	if rel.downloads != 0 {
		t.Fatalf("已是最新时不应下载产物（实际 %d 次）", rel.downloads)
	}

	rel2 := newFakeRelease(t, "v1.2.0")
	srv2 := httptest.NewServer(rel2.handler(t))
	defer srv2.Close()
	checkOpts := base
	checkOpts.APIBase = srv2.URL + "/api"
	checkOpts.DownloadBase = srv2.URL + "/dl"
	checkOpts.CheckOnly = true
	res, err = Run(context.Background(), checkOpts)
	if err != nil {
		t.Fatalf("Run(check): %v", err)
	}
	if res.Updated || res.Latest != "1.2.0" {
		t.Fatalf("--check 只应报告: %+v", res)
	}
	if rel2.downloads != 0 {
		t.Fatal("--check 不应下载产物")
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, old) {
		t.Fatal("--check 不应改动二进制")
	}
}

func TestRunRejectsBadChecksum(t *testing.T) {
	rel := newFakeRelease(t, "v1.1.0")
	rel.sums = []byte(SHA256Hex([]byte("tampered")) + "  " + rel.assetName + "\n")
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	old := payload(4)
	if err := os.WriteFile(exe, old, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Run(context.Background(), Options{
		Current: "1.0.0", APIBase: srv.URL + "/api", Repo: DefaultRepo,
		DownloadBase: srv.URL + "/dl", GOOS: "linux", GOARCH: "amd64", Executable: exe,
		Hooks: Hooks{Restart: func(context.Context, string, string) error { return ErrNoService }},
	})
	if err == nil || !strings.Contains(err.Error(), "SHA256 校验失败") {
		t.Fatalf("应因校验失败中止，实际 %v", err)
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, old) {
		t.Fatal("校验失败后不应改动二进制")
	}
}

func TestRunRequiresChecksums(t *testing.T) {
	rel := newFakeRelease(t, "v1.1.0")
	rel.omitSums = true
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()
	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	_ = os.WriteFile(exe, payload(5), 0o755)

	_, err := Run(context.Background(), Options{
		Current: "1.0.0", APIBase: srv.URL + "/api", Repo: DefaultRepo,
		DownloadBase: srv.URL + "/dl", GOOS: "linux", GOARCH: "amd64", Executable: exe,
	})
	if err == nil || !strings.Contains(err.Error(), ChecksumsAssetName) {
		t.Fatalf("缺少 SHA256SUMS 时必须拒绝，实际 %v", err)
	}
}

func TestRunRollsBackWhenMigrateFails(t *testing.T) {
	rel := newFakeRelease(t, "v1.1.0")
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()
	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	old := payload(6)
	if err := os.WriteFile(exe, old, 0o755); err != nil {
		t.Fatal(err)
	}
	var restarted int
	_, err := Run(context.Background(), Options{
		Current: "1.0.0", APIBase: srv.URL + "/api", Repo: DefaultRepo,
		DownloadBase: srv.URL + "/dl", GOOS: "linux", GOARCH: "amd64", Executable: exe,
		ConfigPath: "/etc/gatehub/config.yaml",
		Hooks: Hooks{
			Migrate: func(context.Context, string, string) error { return errors.New("SQL 语法错误") },
			Restart: func(context.Context, string, string) error { restarted++; return nil },
		},
	})
	if err == nil || !strings.Contains(err.Error(), "迁移失败") {
		t.Fatalf("迁移失败应中止，实际 %v", err)
	}
	got, readErr := os.ReadFile(exe)
	if readErr != nil || !bytes.Equal(got, old) {
		t.Fatal("迁移失败后应回滚到旧二进制")
	}
	if restarted != 1 {
		t.Fatalf("回滚后应重启一次服务，实际 %d 次", restarted)
	}
}

func TestRunRollsBackWhenHealthFails(t *testing.T) {
	rel := newFakeRelease(t, "v1.1.0")
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()
	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	old := payload(8)
	if err := os.WriteFile(exe, old, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Run(context.Background(), Options{
		Current: "1.0.0", APIBase: srv.URL + "/api", Repo: DefaultRepo,
		DownloadBase: srv.URL + "/dl", GOOS: "linux", GOARCH: "amd64", Executable: exe,
		HealthURL: "http://127.0.0.1:1/healthz",
		Hooks: Hooks{
			Restart: func(context.Context, string, string) error { return nil },
			Health:  func(context.Context, string) error { return errors.New("进程没起来") },
		},
	})
	if err == nil || !strings.Contains(err.Error(), "健康检查") {
		t.Fatalf("健康检查失败应中止，实际 %v", err)
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, old) {
		t.Fatal("健康检查失败后应回滚到旧二进制")
	}
}

func TestRunWithoutServiceSucceedsWithHint(t *testing.T) {
	rel := newFakeRelease(t, "v1.1.0")
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()
	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	_ = os.WriteFile(exe, payload(9), 0o755)

	var healthCalls int
	res, err := Run(context.Background(), Options{
		Current: "1.0.0", APIBase: srv.URL + "/api", Repo: DefaultRepo,
		DownloadBase: srv.URL + "/dl", GOOS: "linux", GOARCH: "amd64", Executable: exe,
		HealthURL: "http://127.0.0.1:1/healthz",
		Hooks: Hooks{
			Restart: func(context.Context, string, string) error { return ErrNoService },
			Health:  func(context.Context, string) error { healthCalls++; return nil },
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Updated || res.Restarted || res.ManualHint == "" {
		t.Fatalf("没有服务时应成功替换并提示手动重启: %+v", res)
	}
	if healthCalls != 0 {
		t.Fatal("没有重启时不应做健康检查")
	}
}

func TestRunBlocksDowngradeUnlessForced(t *testing.T) {
	rel := newFakeRelease(t, "v1.0.0")
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()
	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	_ = os.WriteFile(exe, payload(1), 0o755)
	opts := Options{
		Current: "2.0.0", APIBase: srv.URL + "/api", Repo: DefaultRepo,
		DownloadBase: srv.URL + "/dl", GOOS: "linux", GOARCH: "amd64", Executable: exe,
		Hooks: Hooks{Restart: func(context.Context, string, string) error { return ErrNoService }},
	}
	res, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.UpToDate {
		t.Fatalf("默认应拒绝降级: %+v", res)
	}
	opts.Force = true
	if res, err = Run(context.Background(), opts); err != nil || !res.Updated {
		t.Fatalf("--force 应允许降级: %+v, %v", res, err)
	}
}

func TestRunByTag(t *testing.T) {
	rel := newFakeRelease(t, "v1.1.0")
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()
	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	_ = os.WriteFile(exe, payload(2), 0o755)
	res, err := Run(context.Background(), Options{
		Current: "1.0.0", TargetVersion: "1.1.0", APIBase: srv.URL + "/api", Repo: DefaultRepo,
		DownloadBase: srv.URL + "/dl", GOOS: "linux", GOARCH: "amd64", Executable: exe,
		Hooks: Hooks{Restart: func(context.Context, string, string) error { return ErrNoService }},
	})
	if err != nil || !res.Updated || res.Latest != "1.1.0" {
		t.Fatalf("指定版本更新失败: %+v, %v", res, err)
	}
}

func TestRunMissingAsset(t *testing.T) {
	rel := newFakeRelease(t, "v1.1.0")
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()
	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	_ = os.WriteFile(exe, payload(1), 0o755)
	_, err := Run(context.Background(), Options{
		Current: "1.0.0", APIBase: srv.URL + "/api", Repo: DefaultRepo,
		DownloadBase: srv.URL + "/dl", GOOS: "linux", GOARCH: "arm64", Executable: exe,
	})
	if err == nil || !strings.Contains(err.Error(), "没有 gatehub_1.1.0_linux_arm64") {
		t.Fatalf("缺少对应架构产物时应报错并列出可用产物，实际 %v", err)
	}
}

func TestRunAPIError(t *testing.T) {
	rel := newFakeRelease(t, "v1.1.0")
	rel.status = http.StatusNotFound
	srv := httptest.NewServer(rel.handler(t))
	defer srv.Close()
	_, err := Run(context.Background(), Options{Current: "1.0.0", APIBase: srv.URL + "/api", Repo: DefaultRepo})
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("应把 HTTP 错误转成可读信息，实际 %v", err)
	}
}

func TestVerifySHA256(t *testing.T) {
	data := []byte("abc")
	hexSum := SHA256Hex(data)
	if err := VerifySHA256(data, hexSum); err != nil {
		t.Fatalf("裸 hex 应通过: %v", err)
	}
	if err := VerifySHA256(data, "sha256:"+hexSum); err != nil {
		t.Fatalf("sha256: 前缀应通过: %v", err)
	}
	if err := VerifySHA256(data, ""); err == nil {
		t.Fatal("空校验和必须拒绝")
	}
	if err := VerifySHA256(data, strings.Repeat("0", 64)); err == nil {
		t.Fatal("错误校验和必须拒绝")
	}
}

func TestInstallBinaryIsExecutable(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "gatehub")
	if err := os.WriteFile(exe, payload(1), 0o755); err != nil {
		t.Fatal(err)
	}
	backup, err := installBinary(Options{Executable: exe}, payload(2))
	if err != nil {
		t.Fatalf("installBinary: %v", err)
	}
	info, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	// Windows 的权限模型没有执行位（os.Chmod 只映射只读位），只在类 Unix 上断言。
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("新二进制必须可执行，权限 %v", info.Mode())
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("应生成备份: %v", err)
	}
	if err := restoreBinary(exe, backup); err != nil {
		t.Fatalf("restoreBinary: %v", err)
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, payload(1)) {
		t.Fatal("回滚后内容应为旧版本")
	}
}

func TestResultString(t *testing.T) {
	// 防止 fmt 误用导致结果打印不全（CLI 直接消费这些字段）。
	res := &Result{Current: "1.0.0", Latest: "1.1.0", Updated: true, Restarted: true}
	if s := fmt.Sprintf("%+v", res); !strings.Contains(s, "1.1.0") {
		t.Fatalf("Result 打印异常: %s", s)
	}
}

// recordingTransport 记录请求 URL，并返回固定 JSON（用于断言默认 API 地址）。
type recordingTransport struct {
	urls []string
	body string
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.urls = append(r.urls, req.URL.String())
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(r.body)),
		Request:    req,
	}, nil
}

// 回归：不带 --api-base 时必须打 https://api.github.com（曾经拼出空 scheme 的 /repos/...）。
func TestRunDefaultsToPublicAPI(t *testing.T) {
	rt := &recordingTransport{body: `{"tag_name":"v1.0.0","body":"notes","assets":[]}`}
	res, err := Run(context.Background(), Options{
		Current:   "1.0.0",
		CheckOnly: true,
		HTTP:      &http.Client{Transport: rt},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := DefaultAPIBase + "/repos/" + DefaultRepo + "/releases/latest"
	if len(rt.urls) != 1 || rt.urls[0] != want {
		t.Fatalf("默认 API 地址不对：%v（期望 %s）", rt.urls, want)
	}
	if !res.UpToDate || res.Latest != "1.0.0" {
		t.Fatalf("同版本应判定为已最新: %+v", res)
	}
}
