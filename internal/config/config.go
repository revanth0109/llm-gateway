// Package config loads and validates the gateway configuration.
package config

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a YAML duration such as "30s" or "5m".
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	if s == "" {
		d.Duration = 0
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

type Config struct {
	Server     ServerConfig              `yaml:"server"`
	Redis      RedisConfig               `yaml:"redis"`
	Cache      CacheConfig               `yaml:"cache"`
	Guardrails GuardrailConfig           `yaml:"guardrails"`
	Routing    RoutingConfig             `yaml:"routing"`
	Providers  map[string]ProviderConfig `yaml:"providers"`
	Models     map[string]ModelConfig    `yaml:"models"`
	Routes     []RouteConfig             `yaml:"routes"`
	Keys       []KeyConfig               `yaml:"keys"`
}

type ServerConfig struct {
	Addr         string   `yaml:"addr"`
	ReadTimeout  Duration `yaml:"read_timeout"`
	WriteTimeout Duration `yaml:"write_timeout"`
	MaxBodyBytes int64    `yaml:"max_body_bytes"`
	LogLevel     string   `yaml:"log_level"`
}

type RedisConfig struct {
	Addr     string   `yaml:"addr"`
	Password string   `yaml:"password"`
	DB       int      `yaml:"db"`
	Prefix   string   `yaml:"prefix"`
	Timeout  Duration `yaml:"timeout"`
}

type CacheConfig struct {
	Enabled        bool     `yaml:"enabled"`
	TTL            Duration `yaml:"ttl"`
	MaxEntries     int      `yaml:"max_entries"`
	MaxTemperature float64  `yaml:"max_temperature"`
}

type GuardrailConfig struct {
	Enabled              bool     `yaml:"enabled"`
	MaxInputChars        int      `yaml:"max_input_chars"`
	BlockPromptInjection bool     `yaml:"block_prompt_injection"`
	PIIAction            string   `yaml:"pii_action"` // allow | redact | block
	PIIEntities          []string `yaml:"pii_entities"`
	RedactOutput         bool     `yaml:"redact_output"`
	BlockedInputPatterns []string `yaml:"blocked_input_patterns"`
	BlockedOutputPatterns []string `yaml:"blocked_output_patterns"`
}

type RoutingConfig struct {
	Default      string       `yaml:"default"`
	Strategy     string       `yaml:"strategy"` // priority | cheapest
	MaxAttempts  int          `yaml:"max_attempts"`
	RetryBackoff Duration     `yaml:"retry_backoff"`
	Rules        []RuleConfig `yaml:"rules"`
}

type RuleConfig struct {
	Route           string   `yaml:"route"`
	MinPromptTokens int      `yaml:"min_prompt_tokens"`
	MaxPromptTokens int      `yaml:"max_prompt_tokens"`
	MaxPromptChars  int      `yaml:"max_prompt_chars"`
	PromptContains  []string `yaml:"prompt_contains"`
}

type ProviderConfig struct {
	Type      string            `yaml:"type"` // openai | mock | bedrock
	BaseURL   string            `yaml:"base_url"`
	APIKey    string            `yaml:"api_key"`
	APIKeyEnv string            `yaml:"api_key_env"`
	Timeout   Duration          `yaml:"timeout"`
	Headers   map[string]string `yaml:"headers"`

	// Bedrock provider options. Credentials come from the standard AWS
	// environment (env vars, shared config, SSO or an IAM role).
	Region string `yaml:"region"`

	// Mock provider options.
	LatencyMS  int    `yaml:"latency_ms"`
	FailStatus int    `yaml:"fail_status"`
	ReplyPrefix string `yaml:"reply_prefix"`
}

type ModelConfig struct {
	Provider    string  `yaml:"provider"`
	Model       string  `yaml:"model"`
	InputPrice  float64 `yaml:"input_price_per_million"`
	OutputPrice float64 `yaml:"output_price_per_million"`
	ContextWindow int   `yaml:"context_window"`
}

type RouteConfig struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Models      []string `yaml:"models"`
}

type KeyConfig struct {
	Name          string   `yaml:"name"`
	Value         string   `yaml:"value"`
	BudgetUSD     float64  `yaml:"budget_usd"`
	RateLimitRPM  int      `yaml:"rate_limit_rpm"`
	AllowedRoutes []string `yaml:"allowed_routes"`
}

func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Addr:         ":8080",
			ReadTimeout:  Duration{30 * time.Second},
			WriteTimeout: Duration{0},
			MaxBodyBytes: 2 << 20,
			LogLevel:     "info",
		},
		Redis: RedisConfig{Prefix: "gw:", Timeout: Duration{2 * time.Second}},
		Cache: CacheConfig{
			Enabled:        true,
			TTL:            Duration{10 * time.Minute},
			MaxEntries:     2000,
			MaxTemperature: 0.2,
		},
		Guardrails: GuardrailConfig{
			Enabled:       true,
			MaxInputChars: 32000,
			PIIAction:     "redact",
			PIIEntities:   []string{"email", "phone", "ssn", "credit_card", "api_key"},
			RedactOutput:  true,
		},
		Routing: RoutingConfig{
			Strategy:     "priority",
			MaxAttempts:  2,
			RetryBackoff: Duration{150 * time.Millisecond},
		},
		Providers: map[string]ProviderConfig{},
		Models:    map[string]ModelConfig{},
	}
}

var envPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Load reads a YAML file, expands ${ENV} references and validates the result.
// It also returns the names of referenced environment variables that are unset.
func Load(path string) (*Config, []string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var missing []string
	seen := map[string]bool{}
	expanded := envPattern.ReplaceAllStringFunc(string(raw), func(m string) string {
		name := envPattern.FindStringSubmatch(m)[1]
		val, ok := os.LookupEnv(name)
		if !ok && !seen[name] {
			seen[name] = true
			missing = append(missing, name)
		}
		return val
	})

	cfg := Default()
	if err := yaml.Unmarshal([]byte(expanded), cfg); err != nil {
		return nil, missing, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, missing, err
	}
	return cfg, missing, nil
}

func (c *Config) Validate() error {
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	if c.Server.Addr == "" {
		c.Server.Addr = ":8080"
	}
	if c.Server.MaxBodyBytes <= 0 {
		c.Server.MaxBodyBytes = 2 << 20
	}
	if c.Cache.TTL.Duration <= 0 {
		c.Cache.TTL.Duration = 10 * time.Minute
	}
	if c.Cache.MaxEntries <= 0 {
		c.Cache.MaxEntries = 2000
	}
	if c.Routing.MaxAttempts <= 0 {
		c.Routing.MaxAttempts = 2
	}
	switch c.Routing.Strategy {
	case "", "priority":
		c.Routing.Strategy = "priority"
	case "cheapest":
	default:
		add("routing.strategy %q is not supported (use priority or cheapest)", c.Routing.Strategy)
	}
	switch c.Guardrails.PIIAction {
	case "":
		c.Guardrails.PIIAction = "redact"
	case "allow", "redact", "block":
	default:
		add("guardrails.pii_action %q is not supported (use allow, redact or block)", c.Guardrails.PIIAction)
	}

	if len(c.Providers) == 0 {
		add("at least one provider is required")
	}
	for name, p := range c.Providers {
		switch p.Type {
		case "", "openai", "mock", "bedrock":
		default:
			add("provider %q has unknown type %q", name, p.Type)
		}
		if p.Type == "bedrock" && p.Region == "" {
			add("provider %q needs region", name)
		}
		if p.Type == "openai" || p.Type == "" {
			if p.BaseURL == "" {
				add("provider %q needs base_url", name)
			}
			if p.APIKey == "" && (p.APIKeyEnv == "" || os.Getenv(p.APIKeyEnv) == "") {
				// Not fatal: a key can be missing in local development. Warn at startup.
			}
		}
	}

	if len(c.Models) == 0 {
		add("at least one model is required")
	}
	for name, m := range c.Models {
		if _, ok := c.Providers[m.Provider]; !ok {
			add("model %q references unknown provider %q", name, m.Provider)
		}
		if m.Model == "" {
			add("model %q needs model (the provider model id)", name)
		}
		if m.InputPrice < 0 || m.OutputPrice < 0 {
			add("model %q has a negative price", name)
		}
		if m.ContextWindow <= 0 {
			c.Models[name] = withContextWindow(m, 8192)
		}
	}

	if len(c.Routes) == 0 {
		add("at least one route is required")
	}
	routeNames := map[string]bool{}
	for i, rt := range c.Routes {
		if rt.Name == "" {
			add("route %d needs a name", i)
		}
		if routeNames[rt.Name] {
			add("route %q is defined twice", rt.Name)
		}
		routeNames[rt.Name] = true
		if len(rt.Models) == 0 {
			add("route %q needs at least one model", rt.Name)
		}
		for _, m := range rt.Models {
			if _, ok := c.Models[m]; !ok {
				add("route %q references unknown model %q", rt.Name, m)
			}
		}
	}
	if c.Routing.Default == "" {
		c.Routing.Default = c.Routes[0].Name
	} else if !routeNames[c.Routing.Default] {
		add("routing.default %q is not a route", c.Routing.Default)
	}
	for i, rule := range c.Routing.Rules {
		if !routeNames[rule.Route] {
			add("routing rule %d references unknown route %q", i, rule.Route)
		}
	}

	keys := map[string]bool{}
	for i, k := range c.Keys {
		if k.Name == "" {
			add("key %d needs a name", i)
		}
		if k.Value == "" {
			add("key %q needs a value", k.Name)
		}
		if keys[k.Value] {
			add("key value for %q is used twice", k.Name)
		}
		keys[k.Value] = true
		for _, rt := range k.AllowedRoutes {
			if rt != "*" && !routeNames[rt] && !hasModel(c.Models, rt) {
				add("key %q allows unknown route %q", k.Name, rt)
			}
		}
	}

	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("invalid config:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return nil
}

func withContextWindow(m ModelConfig, window int) ModelConfig {
	m.ContextWindow = window
	return m
}

func hasModel(models map[string]ModelConfig, name string) bool {
	_, ok := models[name]
	return ok
}
