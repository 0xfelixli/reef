package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DefaultListen      = "127.0.0.1:8317"
	DefaultAdminListen = "127.0.0.1:8318"
)

type ServerConfig struct {
	Listen            string `yaml:"listen" json:"listen"`
	AdminListen       string `yaml:"admin_listen" json:"admin_listen"`
	Proxy             string `yaml:"proxy,omitempty" json:"proxy,omitempty"`
	AuthToken         string `yaml:"auth_token,omitempty" json:"auth_token,omitempty"`
	RequestTimeoutSec int    `yaml:"request_timeout_sec,omitempty" json:"request_timeout_sec,omitempty"`
}

type BudgetConfig struct {
	DailyWarnUSD  float64 `yaml:"daily_warn_usd,omitempty" json:"daily_warn_usd"`
	DailyLimitUSD float64 `yaml:"daily_limit_usd,omitempty" json:"daily_limit_usd"`
	HardStop      bool    `yaml:"hard_stop,omitempty" json:"hard_stop"`
}

type DefaultsConfig struct {
	RouteMode     string `yaml:"route_mode,omitempty" json:"route_mode"` // auto | manual
	StartupTab    int    `yaml:"startup_tab,omitempty" json:"startup_tab"`
	RetentionDays int    `yaml:"retention_days,omitempty" json:"retention_days"`
	LogPayloads   bool   `yaml:"log_payloads,omitempty" json:"log_payloads"`
}

type ProviderConfig struct {
	ID              string            `yaml:"id" json:"id"`
	Name            string            `yaml:"name,omitempty" json:"name,omitempty"`
	Type            string            `yaml:"type" json:"type"` // anthropic | openai | openai-compat | gemini | ollama
	BaseURL         string            `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	APIKey          string            `yaml:"api_key,omitempty" json:"api_key,omitempty"`
	APIKeys         []string          `yaml:"api_keys,omitempty" json:"api_keys,omitempty"`
	Priority        int               `yaml:"priority,omitempty" json:"priority"`
	Weight          int               `yaml:"weight,omitempty" json:"weight"`
	PriceMultiplier float64           `yaml:"price_multiplier,omitempty" json:"price_multiplier,omitempty"`
	Enabled         bool              `yaml:"enabled" json:"enabled"`
	Proxy           string            `yaml:"proxy,omitempty" json:"proxy,omitempty"`
	TimeoutSec      int               `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
	Headers         map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	Models          []string          `yaml:"models,omitempty" json:"models,omitempty"`
	ModelAliases    map[string]string `yaml:"model_aliases,omitempty" json:"model_aliases,omitempty"`
}

// EffectiveAPIKeys returns all resolved, non-empty, deduplicated API keys for this provider.
func (p ProviderConfig) EffectiveAPIKeys() []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(raw string) {
		k := strings.TrimSpace(ResolveSecret(raw))
		if k == "" {
			return
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	add(p.APIKey)
	for _, raw := range p.APIKeys {
		add(raw)
	}
	return out
}

// RawAPIKeyCount returns the total number of configured key entries (before env resolution).
func (p ProviderConfig) RawAPIKeyCount() int {
	n := 0
	if strings.TrimSpace(p.APIKey) != "" {
		n++
	}
	for _, k := range p.APIKeys {
		if strings.TrimSpace(k) != "" {
			n++
		}
	}
	return n
}

type RouteTarget struct {
	Provider string `yaml:"provider" json:"provider"`
	Model    string `yaml:"model,omitempty" json:"model,omitempty"`
	Weight   int    `yaml:"weight,omitempty" json:"weight,omitempty"`
}

type RouteConfig struct {
	Strategy     string        `yaml:"strategy,omitempty" json:"strategy"` // failover | round-robin | manual
	ActiveTarget int           `yaml:"active_target,omitempty" json:"active_target"`
	Targets      []RouteTarget `yaml:"targets" json:"targets"`
}

type Config struct {
	Server         ServerConfig                 `yaml:"server" json:"server"`
	Budget         BudgetConfig                 `yaml:"budget,omitempty" json:"budget"`
	Defaults       DefaultsConfig               `yaml:"defaults,omitempty" json:"defaults"`
	Providers      []ProviderConfig             `yaml:"providers" json:"providers"`
	Routes         map[string]RouteConfig       `yaml:"routes,omitempty" json:"routes"`
	AgentOverrides map[string]map[string]string `yaml:"agent_overrides,omitempty" json:"agent_overrides,omitempty"`
}

func ConfigDir() string {
	if dir := strings.TrimSpace(os.Getenv("REEF_CONFIG_DIR")); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".reef"
	}
	return filepath.Join(home, ".config", "reef")
}

func ConfigPath() string {
	return filepath.Join(ConfigDir(), "config.yaml")
}

func DBPath() string {
	return filepath.Join(ConfigDir(), "reef.db")
}

func PIDPath() string {
	return filepath.Join(ConfigDir(), "reef.pid")
}

func LogPath() string {
	return filepath.Join(ConfigDir(), "reef.log")
}

func EnsureConfigDir() error {
	return os.MkdirAll(ConfigDir(), 0o755)
}

func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			Listen:            DefaultListen,
			AdminListen:       DefaultAdminListen,
			RequestTimeoutSec: 180,
		},
		Budget: BudgetConfig{
			DailyWarnUSD:  15.0,
			DailyLimitUSD: 0,
			HardStop:      false,
		},
		Defaults: DefaultsConfig{
			RouteMode:     "auto",
			StartupTab:    0,
			RetentionDays: 30,
			LogPayloads:   false,
		},
		Providers: []ProviderConfig{
			{
				ID:       "anthropic-main",
				Name:     "Anthropic Official",
				Type:     "anthropic",
				BaseURL:  "https://api.anthropic.com",
				APIKey:   "${ANTHROPIC_API_KEY}",
				Priority: 1,
				Weight:   100,
				Enabled:  true,
				Models:   []string{"claude-sonnet-4-6", "claude-opus-4-6", "claude-haiku-4-5"},
			},
			{
				ID:       "openai-main",
				Name:     "OpenAI Official",
				Type:     "openai",
				BaseURL:  "https://api.openai.com/v1",
				APIKey:   "${OPENAI_API_KEY}",
				Priority: 2,
				Weight:   100,
				Enabled:  true,
				Models:   []string{"gpt-5", "gpt-4.1", "gpt-4o", "o4-mini"},
			},
			{
				ID:       "openrouter-bak",
				Name:     "OpenRouter Backup",
				Type:     "openai-compat",
				BaseURL:  "https://openrouter.ai/api/v1",
				APIKey:   "${OPENROUTER_API_KEY}",
				Priority: 3,
				Weight:   100,
				Enabled:  false,
				Models:   []string{"anthropic/claude-sonnet-4.6", "openai/gpt-4.1", "deepseek/deepseek-chat"},
			},
			{
				ID:       "ollama-local",
				Name:     "Ollama Local",
				Type:     "ollama",
				BaseURL:  "http://127.0.0.1:11434/v1",
				Priority: 10,
				Weight:   100,
				Enabled:  false,
				Models:   []string{"qwen2.5-coder:32b", "llama3.3"},
			},
		},
		Routes:         map[string]RouteConfig{},
		AgentOverrides: map[string]map[string]string{},
	}
}

func (c *Config) Normalize() {
	if c.Server.Listen == "" {
		c.Server.Listen = DefaultListen
	}
	if c.Server.AdminListen == "" {
		c.Server.AdminListen = DefaultAdminListen
	}
	if c.Server.RequestTimeoutSec <= 0 {
		c.Server.RequestTimeoutSec = 180
	}
	if c.Defaults.RouteMode == "" {
		c.Defaults.RouteMode = "auto"
	}
	if c.Defaults.RetentionDays <= 0 {
		c.Defaults.RetentionDays = 30
	}
	if c.Routes == nil {
		c.Routes = map[string]RouteConfig{}
	}
	if c.AgentOverrides == nil {
		c.AgentOverrides = map[string]map[string]string{}
	}
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Name == "" {
			p.Name = p.ID
		}
		if p.Priority <= 0 {
			p.Priority = i + 1
		}
		if p.Weight <= 0 {
			p.Weight = 100
		}
		if p.BaseURL == "" {
			p.BaseURL = DefaultBaseURL(p.Type)
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
	}
	for k, r := range c.Routes {
		if r.Strategy == "" {
			r.Strategy = "failover"
		}
		if r.ActiveTarget < 0 || r.ActiveTarget >= len(r.Targets) {
			r.ActiveTarget = 0
		}
		c.Routes[k] = r
	}
}

func DefaultBaseURL(providerType string) string {
	switch strings.ToLower(providerType) {
	case "anthropic":
		return "https://api.anthropic.com"
	case "openai":
		return "https://api.openai.com/v1"
	case "gemini":
		return "https://generativelanguage.googleapis.com"
	case "ollama":
		return "http://127.0.0.1:11434/v1"
	default:
		return "https://api.openai.com/v1"
	}
}

func Load(path string) (*Config, error) {
	if path == "" {
		path = ConfigPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			cfg := DefaultConfig()
			cfg.Normalize()
			return cfg, nil
		}
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	cfg.Normalize()
	return &cfg, nil
}

func Save(path string, cfg *Config) error {
	if path == "" {
		path = ConfigPath()
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	cfg.Normalize()
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

var envVarRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ResolveSecret expands ${ENV_VAR} references at runtime.
func ResolveSecret(raw string) string {
	if raw == "" {
		return ""
	}
	return envVarRe.ReplaceAllStringFunc(raw, func(match string) string {
		sub := envVarRe.FindStringSubmatch(match)
		if len(sub) != 2 {
			return match
		}
		return os.Getenv(sub[1])
	})
}

// MaskSecret returns a safe representation for UI/JSON output.
func MaskSecret(raw string) string {
	if raw == "" {
		return "(unset)"
	}
	if strings.HasPrefix(raw, "${") && strings.HasSuffix(raw, "}") {
		resolved := ResolveSecret(raw)
		if resolved == "" {
			return raw + " (empty)"
		}
		return raw + " (set)"
	}
	if len(raw) <= 8 {
		return "****"
	}
	return raw[:4] + "…" + raw[len(raw)-4:]
}

// Clone returns a deep copy of Config for safe concurrent mutation.
func (c *Config) Clone() *Config {
	data, _ := yaml.Marshal(c)
	var out Config
	_ = yaml.Unmarshal(data, &out)
	out.Normalize()
	return &out
}
