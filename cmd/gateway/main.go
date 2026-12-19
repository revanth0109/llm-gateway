// Command gateway runs the LLM gateway.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/freebuff/llm-gateway/internal/api"
	"github.com/freebuff/llm-gateway/internal/cache"
	"github.com/freebuff/llm-gateway/internal/config"
	"github.com/freebuff/llm-gateway/internal/gateway"
	"github.com/freebuff/llm-gateway/internal/guardrails"
	"github.com/freebuff/llm-gateway/internal/provider"
	"github.com/freebuff/llm-gateway/internal/ratelimit"
	"github.com/freebuff/llm-gateway/internal/router"
	"github.com/freebuff/llm-gateway/internal/telemetry"
	"github.com/freebuff/llm-gateway/internal/usage"
)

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
	if err != nil {
		return err
	}
	log := newLogger(cfg.Server.LogLevel)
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
	if redisClient != nil {
		usageStore = usage.NewRedis(redisClient, cfg.Redis.Prefix)
		limiter = ratelimit.NewRedis(redisClient, cfg.Redis.Prefix)
	}
	switch store.Kind() {
	case "redis":
		log.Info("redis backend in use", "addr", cfg.Redis.Addr, "stores", "cache, usage, rate limits")
	default:
		log.Info("memory backend in use", "cache_max_entries", cfg.Cache.MaxEntries)
	}

	providers, err := buildProviders(ctx, cfg, log)
	if err != nil {
		return err
	}
	rt, err := router.New(cfg)
	if err != nil {
		return err
	}
	guard, err := guardrails.New(cfg.Guardrails)
	if err != nil {
		return err
	}

	gw := gateway.New(gateway.Deps{
		Config:    cfg,
		Router:    rt,
		Providers: providers,
		Cache:     store,
		Guard:     guard,
		Usage:     usageStore,
		Limiter:   limiter,
		Telemetry: tel,
		Log:       log,
	})

	srv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           api.New(gw, cfg, tel, log),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       cfg.Server.ReadTimeout.Duration,
		WriteTimeout:      cfg.Server.WriteTimeout.Duration,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("gateway listening", "addr", cfg.Server.Addr, "routes", len(rt.Routes()))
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
			key := pc.APIKey
			if key == "" && pc.APIKeyEnv != "" {
				key = os.Getenv(pc.APIKeyEnv)
			}
			if key == "" {
				log.Warn("provider has no API key; calls will fail upstream", "provider", name, "env", pc.APIKeyEnv)
			}
			out[name] = provider.NewOpenAI(provider.OpenAIConfig{
				Name:    name,
				BaseURL: pc.BaseURL,
				APIKey:  key,
				Timeout: pc.Timeout.Duration,
				Headers: pc.Headers,
			})
		}
	}
	return out, nil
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
