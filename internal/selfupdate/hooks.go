package selfupdate

// 默认 Hooks：systemd 重启、执行迁移、健康检查。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/config"
)

// SystemdUnitExists 判断单元是否存在（只查文件，不依赖 systemctl）。
func SystemdUnitExists(name string) bool {
	if name == "" || runtime.GOOS != "linux" {
		return false
	}
	for _, dir := range []string{"/etc/systemd/system", "/lib/systemd/system", "/usr/lib/systemd/system"} {
		if _, err := os.Stat(dir + "/" + name + ".service"); err == nil {
			return true
		}
	}
	return false
}

// DefaultHooks 返回生产环境的动作实现。
func DefaultHooks() Hooks {
	return Hooks{
		Migrate: migrateHook,
		Restart: restartHook,
		Health:  healthHook,
	}
}

// migrateHook 用新二进制跑迁移；memory 存储时该子命令会直接说明无需迁移。
func migrateHook(ctx context.Context, exe, configPath string) error {
	if configPath != "" {
		// memory 存储没有表结构，跳过迁移（否则 update 会误判为失败并回滚）。
		if cfg, err := config.Load(configPath); err == nil && cfg.Store.Driver != "mysql" {
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	args := []string{"migrate", "up"}
	if configPath != "" {
		args = append(args, "-config", configPath)
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w（%s）", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// restartHook 通过 systemd 重启；没有 unit 时返回 ErrNoService 由调用方提示手动重启。
func restartHook(ctx context.Context, exe, service string) error {
	if service == "" {
		service = "gatehub"
	}
	if runtime.GOOS != "linux" || !SystemdUnitExists(service) {
		return ErrNoService
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", "restart", service)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl restart %s: %w（%s）", service, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// healthHook 轮询 /healthz，最多等 30s。
func healthHook(ctx context.Context, url string) error {
	if url == "" {
		return nil
	}
	client := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(30 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Errorf("HTTP %d", resp.StatusCode)
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if last == nil {
		last = errors.New("超时")
	}
	return fmt.Errorf("健康检查 %s 未通过: %w", url, last)
}
