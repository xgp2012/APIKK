package httpapi

// 本文件是 httpapi 与 internal/affiliate 的唯一适配点。
// 说明：httpapi.Deps 已冻结，没有 Affiliate 字段；按任务要求在此「按需构造 + 缓存单例」，
// 用 sync.Mutex + map[*Server] 保证并发安全，也让单测/多实例（同一进程多 Server）互不串味。

import (
	"log/slog"
	"net/http"
	"sync"

	"github.com/gatehub/gatehub/internal/affiliate"
	"github.com/gatehub/gatehub/internal/model"
)

var (
	affMu       sync.Mutex
	affCache    = map[*Server]*affiliate.Service{}
	affErrCache = map[*Server]error{}
)

// affiliateService 返回（必要时构造）两级分销服务。
// 构造失败（配置缺 Store 等）返回 503 错误，调用方按「非关键路径」处理：
// 佣金计算失败不得阻断充值入账（plan 9.3：结算由 worker 冷却后统一执行，可重算）。
func (s *Server) affiliateService() (*affiliate.Service, error) {
	if s.Store == nil || s.Cfg == nil {
		return nil, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable,
			"分销服务依赖未装配（store/config 缺失）")
	}
	affMu.Lock()
	defer affMu.Unlock()
	if svc, ok := affCache[s]; ok {
		return svc, nil
	}
	if err, ok := affErrCache[s]; ok && err != nil {
		return nil, err
	}
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	svc := affiliate.New(s.Cfg, s.Store, log)
	if svc == nil {
		err := model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable,
			"分销服务构造失败")
		affErrCache[s] = err
		return nil, err
	}
	affCache[s] = svc
	return svc, nil
}
