package config

import (
	"crypto/rand"
	"encoding/hex"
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

	RouteModeAuto   = "auto"
	RouteModeManual = "manual"

	RouteStrategyFailover   = "failover"
	RouteStrategyRoundRobin = "round-robin"
	RouteStrategyManual     = "manual"
)

type ServerConfig struct {
	Listen            string `yaml:"listen" json:"listen"`
	AdminListen       string `yaml:"admin_listen" json:"admin_listen"`
	Proxy             string `yaml:"proxy,omitempty" json:"proxy,omitempty"`
	AuthToken         string `yaml:"auth_token,omitempty" json:"auth_token,omitempty"`
	AdminToken        string `yaml:"admin_token,omitempty" json:"admin_token,omitempty"`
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
	ModelAliases    map[string]string `yaml:"model_aliases,omitempty" json:"model_aliases"`
}

// SplitAPIKeys resolves and splits newline- or comma-separated key lists, which
// is the format the WebUI writes into ProviderConfig.APIKey. Empty entries and
// comment lines are ignored.
func SplitAPIKeys(raw string) []string {
	seen := make(map[string]struct{})
	var out []string
	addResolved := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || strings.HasPrefix(value, "#") {
			return
		}
		if _, ok := seen[value]; ok {
			return
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	for _, token := range splitKeyTokens(raw) {
		for _, resolved := range splitKeyTokens(ResolveSecret(token)) {
			addResolved(resolved)
		}
	}
	return out
}

func splitKeyTokens(raw string) []string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		for _, part := range strings.Split(line, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// EffectiveAPIKeys returns all resolved, non-empty, deduplicated API keys for this provider.
func (p ProviderConfig) EffectiveAPIKeys() []string {
	out := SplitAPIKeys(p.APIKey)
	for _, raw := range p.APIKeys {
		out = append(out, SplitAPIKeys(raw)...)
	}
	seen := make(map[string]struct{}, len(out))
	deduped := out[:0]
	for _, key := range out {
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		deduped = append(deduped, key)
	}
	return deduped
}

// RawAPIKeyCount returns the number of usable key entries, matching the keys
// actually available to the pool (including newline/comma-separated lists).
func (p ProviderConfig) RawAPIKeyCount() int {
	return len(p.EffectiveAPIKeys())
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

func randomToken(prefix string) (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(buf), nil
}

// EnsureAccessTokens generates gateway and admin tokens when they are unset,
// persists the config, and reports whether anything changed. The gateway token
// is only generated for a new config: enabling it on an existing install would
// immediately 401 every agent that was synced before the token existed. The
// admin token is always generated because the CLI and WebUI read it live.
func EnsureAccessTokens(cfg *Config, path string) (bool, error) {
	if cfg == nil {
		return false, fmt.Errorf("config is nil")
	}
	fresh := path == ""
	if path != "" {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			fresh = true
		}
	}
	changed := false
	if fresh && strings.TrimSpace(cfg.Server.AuthToken) == "" {
		token, err := randomToken("rk-gw-")
		if err != nil {
			return false, err
		}
		cfg.Server.AuthToken = token
		changed = true
	}
	if strings.TrimSpace(cfg.Server.AdminToken) == "" {
		token, err := randomToken("rk-admin-")
		if err != nil {
			return false, err
		}
		cfg.Server.AdminToken = token
		changed = true
	}
	if changed && path != "" {
		if err := Save(path, cfg); err != nil {
			return false, err
		}
	}
	return changed, nil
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
			RouteMode:     RouteModeAuto,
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
	if c == nil {
		return
	}
	c.Server.Listen = strings.TrimSpace(c.Server.Listen)
	c.Server.AdminListen = strings.TrimSpace(c.Server.AdminListen)
	c.Server.Proxy = strings.TrimSpace(c.Server.Proxy)
	if c.Server.Listen == "" {
		c.Server.Listen = DefaultListen
	}
	if c.Server.AdminListen == "" {
		c.Server.AdminListen = DefaultAdminListen
	}
	if c.Server.RequestTimeoutSec <= 0 {
		c.Server.RequestTimeoutSec = 180
	}
	c.Defaults.RouteMode = NormalizeRouteMode(c.Defaults.RouteMode)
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
		p.ID = strings.TrimSpace(p.ID)
		p.Type = strings.ToLower(strings.TrimSpace(p.Type))
		p.APIKey = strings.TrimSpace(p.APIKey)
		p.APIKeys = normalizeStrings(p.APIKeys)
		if p.Type == "" {
			p.Type = "openai-compat"
		}
		p.Name = strings.TrimSpace(p.Name)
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
		p.BaseURL = strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
		p.Models = normalizeStrings(p.Models)
		p.ModelAliases = normalizeAliases(p.ModelAliases)
	}
	routes := make(map[string]RouteConfig, len(c.Routes))
	for k, r := range c.Routes {
		k = strings.TrimSpace(k)
		r.Strategy = NormalizeRouteStrategy(r.Strategy)
		if r.ActiveTarget < 0 || r.ActiveTarget >= len(r.Targets) {
			r.ActiveTarget = 0
		}
		for i := range r.Targets {
			r.Targets[i].Provider = strings.TrimSpace(r.Targets[i].Provider)
			r.Targets[i].Model = strings.TrimSpace(r.Targets[i].Model)
			if r.Targets[i].Weight < 0 {
				r.Targets[i].Weight = 0
			}
		}
		if k != "" {
			routes[k] = r
		}
	}
	c.Routes = routes
}

func NormalizeRouteMode(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), RouteModeManual) {
		return RouteModeManual
	}
	return RouteModeAuto
}

func NormalizeRouteStrategy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case RouteStrategyManual:
		return RouteStrategyManual
	case RouteStrategyRoundRobin:
		return RouteStrategyRoundRobin
	default:
		return RouteStrategyFailover
	}
}

func IsRouteStrategy(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case RouteStrategyFailover, RouteStrategyRoundRobin, RouteStrategyManual:
		return true
	default:
		return false
	}
}

func normalizeStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func normalizeAliases(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	for upstream, alias := range values {
		upstream = strings.TrimSpace(upstream)
		alias = strings.TrimSpace(alias)
		if upstream != "" && alias != "" {
			out[upstream] = alias
		}
	}
	return out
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
	if c == nil {
		return nil
	}
	out := *c
	out.Providers = make([]ProviderConfig, len(c.Providers))
	for i, provider := range c.Providers {
		out.Providers[i] = provider
		out.Providers[i].APIKeys = append([]string(nil), provider.APIKeys...)
		out.Providers[i].Models = append([]string(nil), provider.Models...)
		out.Providers[i].Headers = cloneStringMap(provider.Headers)
		out.Providers[i].ModelAliases = cloneStringMap(provider.ModelAliases)
	}
	out.Routes = make(map[string]RouteConfig, len(c.Routes))
	for name, route := range c.Routes {
		cloned := route
		cloned.Targets = append([]RouteTarget(nil), route.Targets...)
		out.Routes[name] = cloned
	}
	out.AgentOverrides = make(map[string]map[string]string, len(c.AgentOverrides))
	for agent, overrides := range c.AgentOverrides {
		out.AgentOverrides[agent] = cloneStringMap(overrides)
	}
	out.Normalize()
	return &out
}

func cloneStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}
