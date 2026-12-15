// Package config 负责加载与校验 GateHub 配置。
// 分层优先级（低→高）：内置默认值 < config.yaml < 环境变量 < 命令行 flag。
// 只需 site.domain 与 site.admin_email 两项即可启动，其余走默认值。
package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/structs"
	"github.com/knadh/koanf/v2"
)

// Config 全局配置。
type Config struct {
	Site          SiteConfig          `koanf:"site"`
	Server        ServerConfig        `koanf:"server"`
	Store         StoreConfig         `koanf:"store"`
	DB            DBConfig            `koanf:"db"`
	Redis         RedisConfig         `koanf:"redis"`
	Auth          AuthConfig          `koanf:"auth"`
	Crypto        CryptoConfig        `koanf:"crypto"`
	Billing       BillingConfig       `koanf:"billing"`
	Pricing       PricingConfig       `koanf:"pricing"`
	Routing       RoutingConfig       `koanf:"routing"`
	RateLimit     RateLimitConfig     `koanf:"ratelimit"`
	Payment       PaymentConfig       `koanf:"payment"`
	Affiliate     AffiliateConfig     `koanf:"affiliate"`
	Usage         UsageConfig         `koanf:"usage"`
	SEO           SEOConfig           `koanf:"seo"`
	Runtime       RuntimeConfig       `koanf:"runtime"`
	Cache         CacheConfig         `koanf:"cache"`
	Queue         QueueConfig         `koanf:"queue"`
	Observability ObservabilityConfig `koanf:"observability"`
}

// SiteConfig 站点与域名。
type SiteConfig struct {
	Domain      string `koanf:"domain"`
	AdminEmail  string `koanf:"admin_email"`
	WWW         string `koanf:"www"`
	API         string `koanf:"api"`
	Console     string `koanf:"console"`
	Admin       string `koanf:"admin"`
	Origin      string `koanf:"origin"`
	APIDirect   string `koanf:"api_direct"`
	InstallDone bool   `koanf:"install_done"`
}

// ServerConfig HTTP 服务参数。
type ServerConfig struct {
	Addr              string        `koanf:"addr"`
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout"`
	ReadTimeout       time.Duration `koanf:"read_timeout"`
	WriteTimeout      time.Duration `koanf:"write_timeout"`
	IdleTimeout       time.Duration `koanf:"idle_timeout"`
	MaxHeaderBytes    int           `koanf:"max_header_bytes"`
	MaxInflight       int           `koanf:"max_inflight"`
	TrustedProxies    []string      `koanf:"trusted_proxies"`
	TrustCDNSegments  bool          `koanf:"trust_cdn_segments"`
	OriginTokenFile   string        `koanf:"origin_token_file"`
	Mode              string        `koanf:"mode"` // lite | full | cluster
	AutoTLS           bool          `koanf:"auto_tls"`
	AutoTLSDomain     string        `koanf:"auto_tls_domain"`
	// AutoTLSCacheDir ACME 证书缓存目录（默认 <os.UserCacheDir>/gatehub/acme）。
	AutoTLSCacheDir  string   `koanf:"acme_cache_dir"`
	CORSAllowOrigins []string `koanf:"cors_allow_origins"`
	// AllowPrivateUpstream 允许渠道 base_url 指向环回/私网/明文 http。
	// 生产必须为 false（SSRF 防线，plan 14.4）；仅供本地联调与纯内网部署（vLLM/Ollama）开启。
	AllowPrivateUpstream bool `koanf:"allow_private_upstream"`
	// StaticDir 前端构建产物目录（Nuxt .output/public）。非空时由网关同源托管站点：
	// 未命中的页面请求回退 index.html，/_nuxt/** 长缓存。留空则由独立 web 服务或 CDN 承载。
	StaticDir string `koanf:"static_dir"`
}

// StoreConfig 存储驱动选择（本地开发可用内存实现）。
type StoreConfig struct {
	Driver string `koanf:"driver"` // mysql | memory
}

// DBConfig MySQL 参数。
type DBConfig struct {
	DSN             string        `koanf:"dsn"`
	ReaderDSN       string        `koanf:"reader_dsn"`
	MaxOpen         int           `koanf:"max_open"`
	MaxIdle         int           `koanf:"max_idle"`
	ConnMaxLifetime time.Duration `koanf:"conn_max_lifetime"`
}

// RedisConfig Redis 参数。
type RedisConfig struct {
	Addr     string `koanf:"addr"`
	Password string `koanf:"password"`
	DB       int    `koanf:"db"`
	PoolSize int    `koanf:"pool_size"`
	Driver   string `koanf:"driver"` // redis | memory
}

// AuthConfig 认证。
type AuthConfig struct {
	JWTSecretFile   string        `koanf:"jwt_secret_file"`
	JWTSecretEnv    string        `koanf:"jwt_secret_env"`
	AccessTTL       time.Duration `koanf:"access_ttl"`
	RefreshTTL      time.Duration `koanf:"refresh_ttl"`
	KeyPepperFile   string        `koanf:"key_pepper_file"`
	KeyPepperEnv    string        `koanf:"key_pepper_env"`
	TokenMaxAgeDays int           `koanf:"token_max_age_days"`
	Require2FAAdmin bool          `koanf:"require_2fa_admin"`
	StepUpTTL       time.Duration `koanf:"step_up_ttl"`
}

// CryptoConfig 加密。
type CryptoConfig struct {
	MasterKeyFile string `koanf:"master_key_file"`
	MasterKeyEnv  string `koanf:"master_key_env"`
}

// BillingConfig 计费参数。
type BillingConfig struct {
	Currency              string  `koanf:"currency"`
	MicroPerYuan          int64   `koanf:"micro_per_yuan"`
	DefaultRatio          float64 `koanf:"default_ratio"`
	SafetyMargin          float64 `koanf:"safety_margin"`
	ChargeOnClientError   bool    `koanf:"charge_on_client_error"`
	ChargeOnUpstreamError bool    `koanf:"charge_on_upstream_error"`
	FirstChargeBonusBps   int32   `koanf:"first_charge_bonus_bps"`
}

// PricingConfig 价格缓存。
type PricingConfig struct {
	CacheTTL         time.Duration `koanf:"cache_ttl"`
	HotReload        bool          `koanf:"hot_reload"`
	DefaultMaxTokens int           `koanf:"default_max_tokens"`
}

// RoutingConfig 路由与容错。
type RoutingConfig struct {
	RetryMax            int           `koanf:"retry_max"`
	RetryBudget         time.Duration `koanf:"retry_budget"`
	CircuitErrorRate    float64       `koanf:"circuit_error_rate"`
	CircuitMinSamples   int           `koanf:"circuit_min_samples"`
	CircuitOpenSec      time.Duration `koanf:"circuit_open_sec"`
	CircuitMaxOpen      time.Duration `koanf:"circuit_max_open_sec"`
	AffinityTTL         time.Duration `koanf:"affinity_ttl"`
	HealthProbeInterval time.Duration `koanf:"health_probe_interval"`
}

// RateLimitConfig 限流。
type RateLimitConfig struct {
	LocalBucket         bool    `koanf:"local_bucket"`
	RedisBucket         bool    `koanf:"redis_bucket"`
	Global              bool    `koanf:"global"`
	FallbackOnRedisDown bool    `koanf:"local_fallback_on_redis_down"`
	FallbackFactor      float64 `koanf:"local_fallback_factor"`
	DefaultTokenQPS     int     `koanf:"default_token_qps"`
	DefaultUserQPS      int     `koanf:"default_user_qps"`
}

// PaymentConfig 支付。
type PaymentConfig struct {
	Epay EpayConfig `koanf:"epay"`
}

// EpayConfig 易支付。
type EpayConfig struct {
	Enabled               bool          `koanf:"enabled"`
	Gateway               string        `koanf:"gateway"`
	PID                   string        `koanf:"pid"`
	Key                   string        `koanf:"key"`
	KeyFile               string        `koanf:"key_file"`
	SignType              string        `koanf:"sign_type"`
	PlatformPublicKeyFile string        `koanf:"platform_public_key_file"`
	Methods               []string      `koanf:"methods"`
	NotifyURL             string        `koanf:"notify_url"`
	ReturnURL             string        `koanf:"return_url"`
	OrderTTL              time.Duration `koanf:"order_ttl"`
}

// AffiliateConfig 分销。
type AffiliateConfig struct {
	Level1RatioBps    int32 `koanf:"level1_ratio_bps"`
	Level2RatioBps    int32 `koanf:"level2_ratio_bps"`
	SettleCoolingDays int   `koanf:"settle_cooling_days"`
	MinWithdrawMicro  int64 `koanf:"min_withdraw_micro"`
}

// UsageConfig 计量。
type UsageConfig struct {
	StreamMaxLen      int           `koanf:"stream_maxlen"`
	BatchSize         int           `koanf:"batch_size"`
	FlushInterval     time.Duration `koanf:"flush_interval"`
	SampleWhenLagOver int64         `koanf:"sample_when_lag_over"`
	HoldTTL           time.Duration `koanf:"hold_ttl"`
	Shards            int           `koanf:"shards"`
}

// SEOConfig SEO。
type SEOConfig struct {
	SiteURL         string `koanf:"site_url"`
	DefaultTitle    string `koanf:"default_title"`
	RevalidateToken string `koanf:"revalidate_token"`
}

// RuntimeConfig 运行形态。
type RuntimeConfig struct {
	Mode            string `koanf:"mode"` // single | cluster
	InstanceID      string `koanf:"instance_id"`
	WorkerEmbedded  bool   `koanf:"worker_embedded"`
	ConfigVersion   string `koanf:"config_version"`
	ConfigHashCheck bool   `koanf:"config_hash_check"`
	Region          string `koanf:"region"`
	NTPCheck        bool   `koanf:"ntp_check"`
}

// CacheConfig 缓存。
type CacheConfig struct {
	LocalTTL            time.Duration `koanf:"local_ttl"`
	InvalidateViaPubSub bool          `koanf:"invalidate_via_pubsub"`
	CDN                 CDNConfig     `koanf:"cdn"`
}

// CDNConfig CDN 接入。
type CDNConfig struct {
	Enabled              bool     `koanf:"enabled"`
	Provider             string   `koanf:"provider"`
	SecondaryProvider    string   `koanf:"secondary_provider"`
	PurgeAPITokenFile    string   `koanf:"purge_api_token_file"`
	PurgeOnPricingChange bool     `koanf:"purge_on_pricing_change"`
	PurgePaths           []string `koanf:"purge_paths"`
	SSEDirectFallback    bool     `koanf:"sse_direct_fallback"`
	EdgeRateLimitHint    bool     `koanf:"edge_rate_limit_hint"`
}

// QueueConfig 队列。
type QueueConfig struct {
	Mode                 string `koanf:"mode"`
	ConsumerGroup        string `koanf:"consumer_group"`
	ConsumersPerInstance int    `koanf:"consumers_per_instance"`
	ShardBy              string `koanf:"shard_by"`
	SpillDir             string `koanf:"spill_dir"`
	SpillMaxMB           int    `koanf:"spill_max_mb"`
}

// ObservabilityConfig 观测。
type ObservabilityConfig struct {
	MetricsAddr  string `koanf:"metrics_addr"`
	OTelEndpoint string `koanf:"otel_endpoint"`
	LogLevel     string `koanf:"log_level"`
	LogPrompt    bool   `koanf:"log_prompt"`
	LogFormat    string `koanf:"log_format"`
}

// Default 返回内置默认配置。
func Default() *Config {
	return &Config{
		Site: SiteConfig{
			Domain:     "localhost",
			AdminEmail: "admin@localhost",
			WWW:        "http://localhost:8420",
			API:        "http://localhost:8420",
			Console:    "http://localhost:8420",
			Admin:      "http://localhost:8420",
		},
		Server: ServerConfig{
			Addr:              "127.0.0.1:8420",
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       0,
			WriteTimeout:      0,
			IdleTimeout:       90 * time.Second,
			MaxHeaderBytes:    1 << 20,
			MaxInflight:       8000,
			TrustedProxies:    []string{"127.0.0.1/32"},
			Mode:              "lite",
			CORSAllowOrigins:  []string{"*"},
		},
		Store: StoreConfig{Driver: "memory"},
		DB: DBConfig{
			MaxOpen:         64,
			MaxIdle:         32,
			ConnMaxLifetime: 30 * time.Minute,
		},
		Redis: RedisConfig{
			Addr:     "127.0.0.1:6379",
			PoolSize: 128,
			Driver:   "memory",
		},
		Auth: AuthConfig{
			AccessTTL:       15 * time.Minute,
			RefreshTTL:      168 * time.Hour,
			TokenMaxAgeDays: 90,
			Require2FAAdmin: false,
			StepUpTTL:       5 * time.Minute,
		},
		Billing: BillingConfig{
			Currency:     "CNY",
			MicroPerYuan: 1_000_000,
			DefaultRatio: 1.0,
			SafetyMargin: 0.03,
		},
		Pricing: PricingConfig{
			CacheTTL:         60 * time.Second,
			HotReload:        true,
			DefaultMaxTokens: 4096,
		},
		Routing: RoutingConfig{
			RetryMax:            2,
			RetryBudget:         3 * time.Second,
			CircuitErrorRate:    0.5,
			CircuitMinSamples:   20,
			CircuitOpenSec:      60 * time.Second,
			CircuitMaxOpen:      600 * time.Second,
			AffinityTTL:         30 * time.Minute,
			HealthProbeInterval: 60 * time.Second,
		},
		RateLimit: RateLimitConfig{
			LocalBucket:         true,
			RedisBucket:         true,
			Global:              false,
			FallbackOnRedisDown: true,
			FallbackFactor:      2.0,
			DefaultTokenQPS:     20,
			DefaultUserQPS:      50,
		},
		Payment: PaymentConfig{Epay: EpayConfig{
			Enabled:  false,
			SignType: "MD5",
			Methods:  []string{"alipay", "wxpay", "qqpay"},
			OrderTTL: 15 * time.Minute,
		}},
		Affiliate: AffiliateConfig{
			Level1RatioBps:    800,
			Level2RatioBps:    200,
			SettleCoolingDays: 7,
			MinWithdrawMicro:  10_000_000,
		},
		Usage: UsageConfig{
			StreamMaxLen:      1_000_000,
			BatchSize:         500,
			FlushInterval:     200 * time.Millisecond,
			SampleWhenLagOver: 50_000,
			HoldTTL:           5 * time.Minute,
			Shards:            8,
		},
		SEO: SEOConfig{
			DefaultTitle: "GateHub - 统一 AI API 网关",
		},
		Runtime: RuntimeConfig{
			Mode:            "single",
			InstanceID:      "auto",
			WorkerEmbedded:  true,
			ConfigVersion:   "2026-12-15.1",
			ConfigHashCheck: true,
			Region:          "cn-east",
		},
		Cache: CacheConfig{
			LocalTTL:            30 * time.Second,
			InvalidateViaPubSub: true,
		},
		Queue: QueueConfig{
			Mode:                 "redis_streams",
			ConsumerGroup:        "gatehub",
			ConsumersPerInstance: 2,
			ShardBy:              "user_id_mod_8",
			SpillDir:             "spill",
			SpillMaxMB:           2048,
		},
		Observability: ObservabilityConfig{
			MetricsAddr: "127.0.0.1:8420",
			LogLevel:    "info",
			LogFormat:   "json",
		},
	}
}

// Load 加载配置：默认值 → YAML 文件（可选）→ 环境变量。
// path 为空或文件不存在时不报错，直接使用默认值（空配置可启动，走向导）。
func Load(path string) (*Config, error) {
	k := koanf.New(".")
	if err := k.Load(structs.Provider(Default(), "koanf"), nil); err != nil {
		return nil, fmt.Errorf("load defaults: %w", err)
	}
	if path != "" {
		if _, statErr := os.Stat(path); statErr == nil {
			if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
				return nil, fmt.Errorf("load config %s: %w", path, err)
			}
		} else if !os.IsNotExist(statErr) {
			return nil, fmt.Errorf("stat config %s: %w", path, statErr)
		}
	}
	// GATEHUB_SITE_DOMAIN=example.com → site.domain
	if err := k.Load(env.Provider("GATEHUB_", ".", func(s string) string {
		s = strings.TrimPrefix(s, "GATEHUB_")
		s = strings.ToLower(s)
		return strings.ReplaceAll(s, "_", ".")
	}), nil); err != nil {
		return nil, fmt.Errorf("load env: %w", err)
	}
	cfg := &Config{}
	if err := k.Unmarshal("", cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// normalize 归一化与校验。
func (c *Config) normalize() error {
	if c.Site.Domain == "" {
		c.Site.Domain = "localhost"
	}
	if strings.HasPrefix(c.Server.Addr, ":") {
		c.Server.Addr = "127.0.0.1" + c.Server.Addr
	}
	if c.Runtime.InstanceID == "" || c.Runtime.InstanceID == "auto" {
		c.Runtime.InstanceID = fmt.Sprintf("gh-%d", os.Getpid())
	}
	if c.Store.Driver == "" {
		c.Store.Driver = "memory"
	}
	switch c.Store.Driver {
	case "memory", "mysql":
	default:
		return fmt.Errorf("store.driver 仅支持 memory|mysql，当前 %q", c.Store.Driver)
	}
	if c.Store.Driver == "mysql" && c.DB.DSN == "" {
		return fmt.Errorf("store.driver=mysql 时必须配置 db.dsn")
	}
	if c.Billing.MicroPerYuan <= 0 {
		c.Billing.MicroPerYuan = 1_000_000
	}
	if c.Usage.BatchSize <= 0 {
		c.Usage.BatchSize = 500
	}
	if c.Usage.FlushInterval <= 0 {
		c.Usage.FlushInterval = 200 * time.Millisecond
	}
	if c.Usage.HoldTTL <= 0 {
		c.Usage.HoldTTL = 5 * time.Minute
	}
	return nil
}

// Hash 返回配置的稳定指纹（用于 /readyz 的 config_hash 一致性校验）。
func (c *Config) Hash() string { return hashOf(c) }
