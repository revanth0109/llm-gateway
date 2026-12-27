// Command gateway runs the LLM gateway.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/revanth0109/llm-gateway/internal/api"
	"github.com/revanth0109/llm-gateway/internal/audit"
	"github.com/revanth0109/llm-gateway/internal/cache"
	"github.com/revanth0109/llm-gateway/internal/cluster"
	"github.com/revanth0109/llm-gateway/internal/config"
	"github.com/revanth0109/llm-gateway/internal/gateway"
	"github.com/revanth0109/llm-gateway/internal/guardrails"
	"github.com/revanth0109/llm-gateway/internal/keystore"
	"github.com/revanth0109/llm-gateway/internal/mcp"
	"github.com/revanth0109/llm-gateway/internal/oidc"
	"github.com/revanth0109/llm-gateway/internal/plugin"
	"github.com/revanth0109/llm-gateway/internal/provider"
	"github.com/revanth0109/llm-gateway/internal/ratelimit"
	"github.com/revanth0109/llm-gateway/internal/router"
	"github.com/revanth0109/llm-gateway/internal/telemetry"
	"github.com/revanth0109/llm-gateway/internal/usage"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	path := flag.String("config", env("GATEWAY_CONFIG", "config.yaml"), "path to the YAML config")
	flag.Parse()

	cfg, missing, err := config.Load(*path)
	usedDefault := false
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		cfg, err = config.LocalDefault()
		if err != nil {
			return err
		}
		usedDefault = true
		missing = nil
	}
	log := newLogger(cfg.Server.LogLevel)
	if usedDefault {
		log.Warn("config file not found, using built-in local config",
			"path", *path, "route", "default", "auth", "off")
	}
	if len(missing) > 0 {
		log.Warn("environment variables referenced by config are unset", "vars", missing)
	}
	if len(cfg.Keys) == 0 {
		log.Warn("no gateway keys configured: authentication is OFF")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	tel, err := telemetry.Setup(ctx, telemetry.Config{
		ServiceName:  env("OTEL_SERVICE_NAME", "llm-gateway"),
		OTLPEndpoint: otlpEndpoint(),
	})
	if err != nil {
		return err
	}

	redisClient, err := connectRedis(ctx, cfg, log)
	if err != nil {
		return err
	}
	if redisClient != nil {
		defer redisClient.Close()
	}

	var store cache.Cache = cache.NewMemory(cfg.Cache.MaxEntries)
	if redisClient != nil {
		store = cache.NewRedis(redisClient, cfg.Redis.Prefix)
	}
	var usageStore usage.Store = usage.NewMemory()
	var limiter ratelimit.Limiter = ratelimit.New()
	var keysStore keystore.Store = keystore.NewMemory()
	var auditStore audit.Store = audit.NewMemory()
	if redisClient != nil {
		usageStore = usage.NewRedis(redisClient, cfg.Redis.Prefix)
		limiter = ratelimit.NewRedis(redisClient, cfg.Redis.Prefix)
		auditStore = audit.NewRedis(redisClient, cfg.Redis.Prefix)
		redisKeys := keystore.NewRedis(redisClient, cfg.Redis.Prefix)
		if err := redisKeys.Migrate(ctx); err != nil {
			log.Warn("migrate virtual keys to SHA-256 hashes", "err", err)
		}
		keysStore = redisKeys
	}
	var sem cache.SemanticCache
	if cfg.Cache.SemanticEnabled {
		if redisClient != nil {
			sem = cache.NewRedisSemantic(redisClient, cfg.Redis.Prefix, cfg.Cache.SemanticMaxEntries)
		} else {
			sem = cache.NewSemantic(cfg.Cache.SemanticMaxEntries)
		}
	}
	var oidcProvider *oidc.Provider
	if cfg.OIDC.Enabled {
		if cfg.OIDC.SessionSecret == "" {
			log.Warn("oidc.session_secret is not set; using a random secret for this process, so sessions end on restart")
		}
		oidcProvider = oidc.New(oidc.Config{
			Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, ClientSecret: cfg.OIDC.ClientSecret,
			RedirectURL: cfg.OIDC.RedirectURL, Scopes: cfg.OIDC.Scopes,
			AllowedDomains: cfg.OIDC.AllowedDomains, AllowedEmails: cfg.OIDC.AllowedEmails,
			AdminEmails: cfg.OIDC.AdminEmails, SessionSecret: []byte(cfg.OIDC.SessionSecret),
			SessionTTL: cfg.OIDC.SessionTTL.Duration,
		})
	}
	advertise := cfg.Cluster.Advertise
	if advertise == "" {
		advertise = cfg.Server.Addr
	}
	clusterReg := cluster.New(redisClient, cfg.Redis.Prefix, cfg.Cluster.NodeID, advertise, version, cfg.Cluster.TTL.Duration)
	clusterReg.Start(ctx)
	defer clusterReg.Close()
	log.Info("features",
		"admin", cfg.Admin.Key != "", "oidc", oidcProvider != nil, "mcp", cfg.MCP.Enabled,
		"plugins", len(cfg.Plugins), "cluster", cfg.Cluster.Enabled, "node", clusterReg.ID())
	switch store.Kind() {
	case "redis":
		log.Info("redis backend in use", "addr", cfg.Redis.Addr, "stores", "cache, usage, rate limits")
	default:
		log.Info("memory backend in use", "cache_max_entries", cfg.Cache.MaxEntries)
	}

	var current atomic.Pointer[http.Handler]
	var reload func() error
	var reloadMu sync.Mutex
	setHandler := func(h http.Handler) { current.Store(&h) }

	// buildHandler turns one config into a complete HTTP handler. A reload
	// calls it again with the new config and swaps the handler in place.
	buildHandler := func(c *config.Config) (http.Handler, int, error) {
		providers, err := buildProviders(ctx, c, log)
		if err != nil {
			return nil, 0, err
		}
		rt, err := router.New(c)
		if err != nil {
			return nil, 0, err
		}
		guard, err := guardrails.New(c.Guardrails)
		if err != nil {
			return nil, 0, err
		}
		var semantic cache.SemanticCache
		if c.Cache.SemanticEnabled {
			semantic = sem
			if semantic == nil {
				if redisClient != nil {
					semantic = cache.NewRedisSemantic(redisClient, c.Redis.Prefix, c.Cache.SemanticMaxEntries)
				} else {
					semantic = cache.NewSemantic(c.Cache.SemanticMaxEntries)
				}
				sem = semantic
			}
		}
		mcpManager := mcp.NewManager(c.MCP)
		pluginRunner := plugin.New(c.Plugins)
		gw := gateway.New(gateway.Deps{
			Config:    c,
			Router:    rt,
			Providers: providers,
			Cache:     store,
			Semantic:  semantic,
			Keys:      keysStore,
			Plugins:   pluginRunner,
			MCP:       mcpManager,
			Guard:     guard,
			Usage:     usageStore,
			Limiter:   limiter,
			Telemetry: tel,
			Log:       log,
		})
		h := api.New(gw, c, tel, log, api.Services{
			Audit: auditStore, Keys: keysStore, OIDC: oidcProvider, Cluster: clusterReg, MCP: mcpManager, Plugins: pluginRunner,
			Reload: reload,
		})
		return h, len(rt.Routes()), nil
	}

	configPath := *path
	reload = func() error {
		reloadMu.Lock()
		defer reloadMu.Unlock()
		// A reload needs a valid config file. Never fall back to the open
		// local default here; keep the running config instead.
		c, _, err := config.Load(configPath)
		if err != nil {
			return err
		}
		if c.Server.Addr != cfg.Server.Addr {
			log.Warn("server.addr change needs a restart; keeping the current listen address", "old", cfg.Server.Addr, "new", c.Server.Addr)
		}
		h, routes, err := buildHandler(c)
		if err != nil {
			return err
		}
		setHandler(h)
		log.Info("config reloaded", "path", configPath, "routes", routes)
		return nil
	}

	initial, routeCount, err := buildHandler(cfg)
	if err != nil {
		return err
	}
	setHandler(initial)
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := current.Load()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		(*h).ServeHTTP(w, r)
	})

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				if err := reload(); err != nil {
					log.Warn("config reload failed", "err", err)
					continue
				}
				_ = auditStore.Add(context.Background(), audit.Entry{
					Time: time.Now().UTC(), Actor: "system", Action: "reload", Kind: "config", Name: configPath,
				})
			}
		}
	}()

	srv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           root,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       cfg.Server.ReadTimeout.Duration,
		WriteTimeout:      cfg.Server.WriteTimeout.Duration,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("gateway listening", "addr", cfg.Server.Addr, "routes", routeCount)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Warn("server shutdown", "err", err)
	}
	tel.Shutdown(shutdownCtx)
	return nil
}

func buildProviders(ctx context.Context, cfg *config.Config, log *slog.Logger) (map[string]provider.Provider, error) {
	out := make(map[string]provider.Provider, len(cfg.Providers))
	for name, pc := range cfg.Providers {
		switch pc.Type {
		case "bedrock":
			b, err := provider.NewBedrock(ctx, provider.BedrockConfig{
				Name:    name,
				Region:  pc.Region,
				Timeout: pc.Timeout.Duration,
			})
			if err != nil {
				return nil, err
			}
			out[name] = b
		case "mock":
			m := &provider.Mock{Name: name, FailStatus: pc.FailStatus, ReplyPrefix: pc.ReplyPrefix}
			if pc.LatencyMS > 0 {
				m.Latency = time.Duration(pc.LatencyMS) * time.Millisecond
			}
			out[name] = m
		default:
			var clients []provider.Provider
			for _, key := range providerKeys(pc, log, name) {
				switch pc.Type {
				case "anthropic":
					clients = append(clients, provider.NewAnthropic(provider.AnthropicConfig{
						Name: name, BaseURL: pc.BaseURL, APIKey: key,
						Timeout: pc.Timeout.Duration, Headers: pc.Headers,
					}))
				case "gemini":
					clients = append(clients, provider.NewGemini(provider.GeminiConfig{
						Name: name, BaseURL: pc.BaseURL, APIKey: key,
						Timeout: pc.Timeout.Duration, Headers: pc.Headers,
					}))
				default:
					clients = append(clients, provider.NewOpenAI(provider.OpenAIConfig{
						Name:    name,
						BaseURL: pc.BaseURL,
						APIKey:  key,
						Timeout: pc.Timeout.Duration,
						Headers: pc.Headers,
					}))
				}
			}
			out[name] = poolOrSingle(name, clients)
		}
	}
	return out, nil
}

// providerKeys collects the configured keys for a provider: api_key,
// api_key_env, api_keys and api_key_envs. Empty values are skipped.
func providerKeys(pc config.ProviderConfig, log *slog.Logger, name string) []string {
	raw := append([]string{pc.APIKey}, pc.APIKeys...)
	for _, envName := range append([]string{pc.APIKeyEnv}, pc.APIKeyEnvs...) {
		if envName = strings.TrimSpace(envName); envName != "" {
			raw = append(raw, os.Getenv(envName))
		}
	}
	seen := map[string]bool{}
	var keys []string
	for _, v := range raw {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		keys = append(keys, v)
	}
	if len(keys) == 0 {
		log.Warn("provider has no API key; calls will fail upstream", "provider", name)
		return []string{""}
	}
	if len(keys) > 1 {
		log.Info("provider key pool ready", "provider", name, "keys", len(keys))
	}
	return keys
}

func poolOrSingle(name string, clients []provider.Provider) provider.Provider {
	if len(clients) == 1 {
		return clients[0]
	}
	return provider.NewPool(name, clients...)
}

func connectRedis(ctx context.Context, cfg *config.Config, log *slog.Logger) (*redis.Client, error) {
	if cfg.Redis.Addr == "" {
		return nil, nil
	}
	client := redis.NewClient(&redis.Options{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		log.Warn("redis unavailable, using in-memory cache and usage store", "addr", cfg.Redis.Addr, "err", err)
		return nil, nil
	}
	return client, nil
}

func newLogger(level string) *slog.Logger {
	var l slog.Level
	switch strings.ToLower(level) {
	case "debug":
		l = slog.LevelDebug
	case "warn":
		l = slog.LevelWarn
	case "error":
		l = slog.LevelError
	default:
		l = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: l}))
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

// otlpEndpoint turns OTEL_EXPORTER_OTLP_ENDPOINT into the host:port form the
// exporter expects. An empty value disables trace export.
func otlpEndpoint() string {
	raw := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if raw == "" {
		return ""
	}
	raw = strings.TrimPrefix(raw, "http://")
	raw = strings.TrimPrefix(raw, "https://")
	return strings.TrimSuffix(raw, "/")
}
