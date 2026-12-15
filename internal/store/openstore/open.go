// Package openstore 按配置装配具体存储实现（memory 用于本地开发，mysql 用于生产）。
// 单独成包是为了避免 store 与实现子包之间的循环导入。
package openstore

import (
	"context"
	"fmt"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/store"
	"github.com/gatehub/gatehub/internal/store/mem"
	"github.com/gatehub/gatehub/internal/store/mysql"
)

// Open 按 cfg.Store.Driver 打开存储。
func Open(ctx context.Context, cfg *config.Config) (store.Store, error) {
	switch cfg.Store.Driver {
	case "memory", "":
		return mem.Open(ctx, cfg)
	case "mysql":
		return mysql.Open(ctx, cfg)
	default:
		return nil, fmt.Errorf("不支持的 store.driver: %q（可选 memory|mysql）", cfg.Store.Driver)
	}
}
