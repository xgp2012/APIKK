// Package catalog 提供模型目录与定价的读取服务（带进程内缓存 + 版本失效）。
package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// Service 目录服务。
type Service struct {
	st    store.Store
	cache cache.Cache
	ttl   time.Duration
	// version 价格表版本号，改价时 Bump，使缓存键失效（plan 7.2）。
	version atomic.Int64
}

// New 创建目录服务。
func New(st store.Store, c cache.Cache, ttl time.Duration) *Service {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	return &Service{st: st, cache: c, ttl: ttl}
}

// ListModels 列出模型（publicOnly=true 只返回进 SEO 目录的）。
func (s *Service) ListModels(ctx context.Context, publicOnly bool) ([]model.ModelInfo, error) {
	key := fmt.Sprintf("catalog:models:v%d:%t", s.version.Load(), publicOnly)
	if s.cache != nil {
		if b, ok := s.cache.Get(ctx, key); ok {
			var out []model.ModelInfo
			if err := json.Unmarshal(b, &out); err == nil {
				return out, nil
			}
		}
	}
	out, err := s.st.Models().List(ctx, publicOnly)
	if err != nil {
		return nil, err
	}
	s.put(ctx, key, out)
	return out, nil
}

// Pricing 读取某模型在某分组下当前生效的定价。
func (s *Service) Pricing(ctx context.Context, slug, group string) (*model.ModelPricing, error) {
	key := fmt.Sprintf("pricing:%s:%s:v%d", slug, group, s.version.Load())
	if s.cache != nil {
		if b, ok := s.cache.Get(ctx, key); ok {
			var p model.ModelPricing
			if err := json.Unmarshal(b, &p); err == nil {
				return &p, nil
			}
		}
	}
	p, err := s.st.Pricing().Get(ctx, slug, group, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	s.put(ctx, key, p)
	return p, nil
}

// GetModel 读取单个模型。
func (s *Service) GetModel(ctx context.Context, slug string) (*model.ModelInfo, error) {
	return s.st.Models().GetBySlug(ctx, slug)
}

// Bump 使价格与目录缓存失效（改价/上架模型后调用）。
func (s *Service) Bump() int64 { return s.version.Add(1) }

// Version 当前缓存版本号。
func (s *Service) Version() int64 { return s.version.Load() }

func (s *Service) put(ctx context.Context, key string, v any) {
	if s.cache == nil {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.cache.Set(ctx, key, b, s.ttl)
}
