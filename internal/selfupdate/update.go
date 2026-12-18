package selfupdate

// 更新流程：查版本 → 下载 → 校验 → 换二进制 → 跑迁移 → 重启 → 健康检查（失败回滚）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ErrNoService 没有可重启的服务（未装 systemd 单元 / 手动运行）。
var ErrNoService = errors.New("未发现可重启的服务")

// ErrManualRestart 仅能由用户手动重启（Windows 或自定义启动方式）。
var ErrManualRestart = errors.New("需要手动重启进程")

// Hooks 外部动作，测试可替换为假实现。
type Hooks struct {
	// Migrate 用新二进制对该配置执行迁移；返回 nil 表示成功。
	Migrate func(ctx context.Context, exe, configPath string) error
	// Restart 重启服务；ErrNoService/ErrManualRestart 表示跳过（不视为失败）。
	Restart func(ctx context.Context, exe, service string) error
	// Health 健康检查；仅在真正重启过之后调用。
	Health func(ctx context.Context, url string) error
}

// Options 更新参数。
type Options struct {
	Current       string // 当前版本（构建期注入）
	TargetVersion string // 指定版本（空=最新）
	Repo          string
	APIBase       string
	DownloadBase  string // 覆盖下载根（镜像/离线测试）；空=用 API 给的 URL
	Token         string
	GOOS          string
	GOARCH        string
	Executable    string // 被替换的二进制；空=当前进程
	ConfigPath    string // 迁移用配置；空=跳过迁移
	Service       string // systemd 单元名
	HealthURL     string

	CheckOnly bool
	DryRun    bool
	Force     bool

	HTTP  *http.Client
	Out   io.Writer
	Hooks Hooks
}

// Result 更新结果（供 CLI 打印/脚本判定）。
type Result struct {
	Current    string
	Latest     string
	UpToDate   bool
	Updated    bool
	AssetName  string
	Backup     string
	Migrated   bool
	Restarted  bool
	Notes      string
	ManualHint string
}

// Run 执行（或只检查）更新。
func Run(ctx context.Context, opts Options) (*Result, error) {
	opts = withDefaults(opts)
	res := &Result{Current: versionOrDev(opts.Current)}

	client := NewClient(opts.APIBase, opts.Repo, opts.Token)
	if opts.HTTP != nil {
		client.HTTP = opts.HTTP
	}
	var rel *Release
	var err error
	if strings.TrimSpace(opts.TargetVersion) != "" {
		rel, err = client.ByTag(ctx, opts.TargetVersion)
	} else {
		rel, err = client.Latest(ctx)
	}
	if err != nil {
		return nil, err
	}
	res.Latest = rel.Version.String()
	res.Notes = rel.Notes

	cur := ParseVersion(opts.Current)
	if !opts.Force && cur.Valid && rel.Version.Compare(cur) <= 0 {
		res.UpToDate = true
		return res, nil
	}
	if opts.CheckOnly {
		return res, nil
	}

	assetName := AssetName(rel.Version, opts.GOOS, opts.GOARCH)
	asset, ok := rel.AssetByName(assetName)
	if !ok {
		return nil, fmt.Errorf("发布 %s 里没有 %s（可用产物：%s）", rel.Tag, assetName, assetNames(rel))
	}
	res.AssetName = assetName

	if opts.DryRun {
		return res, nil
	}

	archive, err := download(ctx, opts, assetURL(opts, asset))
	if err != nil {
		return nil, err
	}
	if asset.Size > 0 && int64(len(archive)) != asset.Size {
		return nil, fmt.Errorf("下载大小不符：期望 %d，实际 %d", asset.Size, len(archive))
	}
	if err := verifyReleaseAsset(ctx, opts, rel, assetName, asset, archive); err != nil {
		return nil, err
	}
	binary, err := extractBinary(archive, opts.GOOS)
	if err != nil {
		return nil, err
	}
	if len(binary) < 1<<20 {
		return nil, fmt.Errorf("解包出的二进制只有 %d 字节，明显不完整", len(binary))
	}

	backup, err := installBinary(opts, binary)
	if err != nil {
		return nil, err
	}
	res.Backup = backup

	rollback := func(cause error) error {
		if rbErr := restoreBinary(opts.Executable, backup); rbErr != nil {
			return fmt.Errorf("%w；回滚失败（备份仍在 %s）：%v", cause, backup, rbErr)
		}
		if opts.Hooks.Restart != nil {
			if rErr := opts.Hooks.Restart(ctx, opts.Executable, opts.Service); rErr == nil {
				return fmt.Errorf("%w（已回滚到 %s，服务已重启）", cause, res.Current)
			}
		}
		return fmt.Errorf("%w（已回滚到 %s，但需要手动重启）", cause, res.Current)
	}

	if opts.Hooks.Migrate != nil && opts.ConfigPath != "" {
		if err := opts.Hooks.Migrate(ctx, opts.Executable, opts.ConfigPath); err != nil {
			return nil, rollback(fmt.Errorf("执行数据库迁移失败: %w", err))
		}
		res.Migrated = true
	}

	if opts.Hooks.Restart != nil {
		switch err := opts.Hooks.Restart(ctx, opts.Executable, opts.Service); {
		case err == nil:
			res.Restarted = true
		case errors.Is(err, ErrNoService), errors.Is(err, ErrManualRestart):
			res.ManualHint = err.Error()
		default:
			return nil, rollback(fmt.Errorf("重启服务失败: %w", err))
		}
	}

	if res.Restarted && opts.Hooks.Health != nil && opts.HealthURL != "" {
		if err := opts.Hooks.Health(ctx, opts.HealthURL); err != nil {
			return nil, rollback(fmt.Errorf("新版本健康检查未通过: %w", err))
		}
	}

	res.Updated = true
	return res, nil
}

// assetURL 计算下载地址（DownloadBase 优先，便于镜像与离线测试）。
func assetURL(opts Options, a Asset) string {
	if opts.DownloadBase == "" {
		return a.URL
	}
	return strings.TrimRight(opts.DownloadBase, "/") + "/" + a.Name
}

// verifyReleaseAsset 双重校验：GitHub 的 digest 字段（若有）+ SHA256SUMS（必须有）。
func verifyReleaseAsset(ctx context.Context, opts Options, rel *Release, name string, a Asset, data []byte) error {
	if a.Digest != "" {
		if err := VerifySHA256(data, a.Digest); err != nil {
			return err
		}
	}
	sumsAsset, ok := rel.AssetByName(ChecksumsAssetName)
	if !ok {
		return fmt.Errorf("发布里没有 %s，拒绝在无校验和的情况下更新", ChecksumsAssetName)
	}
	body, err := download(ctx, opts, assetURL(opts, sumsAsset))
	if err != nil {
		return fmt.Errorf("下载 %s 失败: %w", ChecksumsAssetName, err)
	}
	sums := ParseChecksums(body)
	want, ok := sums[name]
	if !ok {
		return fmt.Errorf("%s 里没有 %s 的校验和", ChecksumsAssetName, name)
	}
	return VerifySHA256(data, want)
}

func download(ctx context.Context, opts Options, url string) ([]byte, error) {
	if strings.TrimSpace(url) == "" {
		return nil, fmt.Errorf("下载地址为空")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "gatehub-selfupdate")
	if opts.Token != "" {
		req.Header.Set("Authorization", "Bearer "+opts.Token)
	}
	resp, err := opts.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载 %s 失败: %w", filepath.Base(url), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载 %s 失败: HTTP %d", filepath.Base(url), resp.StatusCode)
	}
	// 上限 256MB：正常产物约 20MB。
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败: %w", filepath.Base(url), err)
	}
	return body, nil
}

// installBinary 写临时文件 → 备份旧文件 → 换名。返回备份路径。
//
// Linux/macOS 用一次 rename 覆盖（原子）；Windows 上运行中的 exe 不能覆盖但可以换名，
// 所以先旧→备份、再新→目标，失败时把备份换回去。
func installBinary(opts Options, binary []byte) (string, error) {
	target := opts.Executable
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".gatehub-new-*")
	if err != nil {
		return "", fmt.Errorf("无法在 %s 写入（权限不足？）: %w", dir, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(binary); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return "", err
	}

	backup := target + ".previous"
	_ = os.Remove(backup)
	info, err := os.Stat(target)
	if err != nil {
		return "", fmt.Errorf("找不到当前二进制 %s: %w", target, err)
	}
	mode := info.Mode().Perm()

	if runtime.GOOS != "windows" {
		// 先用硬链接留一份旧文件（同目录、几乎零成本；失败则复制），
		// 再用一次 rename 原子替换目标：运行中的旧进程继续用旧 inode。
		if err := os.Link(target, backup); err != nil {
			if cerr := copyFile(target, backup); cerr != nil {
				return "", fmt.Errorf("备份当前二进制失败: %w", cerr)
			}
		}
		if err := os.Rename(tmpPath, target); err != nil {
			return "", fmt.Errorf("替换二进制失败: %w", err)
		}
		return backup, nil
	}

	// Windows：先把当前文件改名（允许对运行中的 exe 改名），再把新文件放到目标位置。
	if err := os.Rename(target, backup); err != nil {
		return "", fmt.Errorf("暂存旧二进制失败: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Rename(backup, target)
		return "", fmt.Errorf("替换二进制失败（已还原）: %w", err)
	}
	_ = os.Chmod(target, mode)
	return backup, nil
}

// restoreBinary 回滚：把备份换回目标位置。
func restoreBinary(target, backup string) error {
	if backup == "" {
		return fmt.Errorf("没有备份可回滚")
	}
	if _, err := os.Stat(backup); err != nil {
		return fmt.Errorf("备份文件 %s 不存在: %w", backup, err)
	}
	if runtime.GOOS == "windows" {
		bad := target + ".bad"
		_ = os.Remove(bad)
		if err := os.Rename(target, bad); err != nil {
			return err
		}
		if err := os.Rename(backup, target); err != nil {
			_ = os.Rename(bad, target)
			return err
		}
		_ = os.Remove(bad)
		return nil
	}
	// Linux/macOS：先把备份复制到临时文件再原子 rename，保留 .previous 供人工回滚。
	tmp := target + ".restore"
	_ = os.Remove(tmp)
	if err := copyFile(backup, tmp); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// copyFile 逐字节复制并保留权限（仅作为硬链接不可用时的兜底）。
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

func withDefaults(opts Options) Options {
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.GOARCH == "" {
		opts.GOARCH = runtime.GOARCH
	}
	if opts.Executable == "" {
		if exe, err := os.Executable(); err == nil {
			if resolved, err := filepath.EvalSymlinks(exe); err == nil {
				exe = resolved
			}
			opts.Executable = exe
		}
	}
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 60 * time.Second}
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	return opts
}

func versionOrDev(v string) string {
	if strings.TrimSpace(v) == "" {
		return "dev"
	}
	return strings.TrimSpace(v)
}

func assetNames(rel *Release) string {
	names := make([]string, 0, len(rel.Assets))
	for _, a := range rel.Assets {
		names = append(names, a.Name)
	}
	if len(names) == 0 {
		return "（空）"
	}
	return strings.Join(names, ", ")
}
