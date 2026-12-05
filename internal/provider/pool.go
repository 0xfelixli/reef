package provider

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/0xfelixli/reef/internal/config"
)

type HealthState string

const (
	StateHealthy  HealthState = "healthy"
	StateDegraded HealthState = "degraded"
	StateCooldown HealthState = "cooldown"
	StateDisabled HealthState = "disabled"
)

type RuntimeState struct {
	Config           config.ProviderConfig
	Client           *http.Client
	clientProxy      string
	clientTimeout    time.Duration
	ConsecutiveFails int
	CooldownUntil    time.Time
	keyCooldowns     map[string]time.Time
	keyCursor        int
	BalanceText      string
	LastError        string
	LastStatusCode   int
	LastTTFTMs       int64
	LastChecked      time.Time
	TotalRequests    int64
	TotalErrors      int64
}

type Snapshot struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Type             string            `json:"type"`
	BaseURL          string            `json:"base_url"`
	APIKeyMasked     string            `json:"api_key_masked"`
	APIKeySet        bool              `json:"api_key_set"`
	KeyCount         int               `json:"key_count"`
	ActiveKeyCount   int               `json:"active_key_count"`
	Priority         int               `json:"priority"`
	Weight           int               `json:"weight"`
	PriceMultiplier  float64           `json:"price_multiplier,omitempty"`
	BalanceText      string            `json:"balance_text,omitempty"`
	Enabled          bool              `json:"enabled"`
	Proxy            string            `json:"proxy,omitempty"`
	Models           []string          `json:"models,omitempty"`
	ModelAliases     map[string]string `json:"model_aliases,omitempty"`
	State            HealthState       `json:"state"`
	CooldownSec      int64             `json:"cooldown_sec"`
	ConsecutiveFails int               `json:"consecutive_fails"`
	LastError        string            `json:"last_error,omitempty"`
	LastStatusCode   int               `json:"last_status_code,omitempty"`
	LastTTFTMs       int64             `json:"last_ttft_ms"`
	LastChecked      time.Time         `json:"last_checked,omitempty"`
	TotalRequests    int64             `json:"total_requests"`
	TotalErrors      int64             `json:"total_errors"`
}

type Pool struct {
	mu          sync.RWMutex
	globalProxy string
	globalTO    time.Duration
	providers   map[string]*RuntimeState
	order       []string
}

func NewPool(cfg *config.Config) *Pool {
	p := &Pool{
		providers: make(map[string]*RuntimeState),
	}
	p.Reload(cfg)
	return p
}

func (p *Pool) Reload(cfg *config.Config) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.globalProxy = strings.TrimSpace(cfg.Server.Proxy)
	toSec := cfg.Server.RequestTimeoutSec
	if toSec <= 0 {
		toSec = 180
	}
	p.globalTO = time.Duration(toSec) * time.Second

	next := make(map[string]*RuntimeState, len(cfg.Providers))
	order := make([]string, 0, len(cfg.Providers))

	for _, pc := range cfg.Providers {
		proxyURL := strings.TrimSpace(pc.Proxy)
		if proxyURL == "" {
			proxyURL = p.globalProxy
		}
		timeout := p.globalTO
		if pc.TimeoutSec > 0 {
			timeout = time.Duration(pc.TimeoutSec) * time.Second
		}
		if prev, ok := p.providers[pc.ID]; ok {
			keysChanged := !sameStrings(prev.Config.EffectiveAPIKeys(), pc.EffectiveAPIKeys())
			prev.Config = pc
			if keysChanged {
				prev.keyCooldowns = nil
				prev.keyCursor = 0
			}
			if prev.Client == nil || prev.clientProxy != proxyURL || prev.clientTimeout != timeout {
				if prev.Client != nil {
					prev.Client.CloseIdleConnections()
				}
				prev.Client = buildHTTPClient(proxyURL, timeout)
				prev.clientProxy = proxyURL
				prev.clientTimeout = timeout
			}
			next[pc.ID] = prev
		} else {
			next[pc.ID] = &RuntimeState{
				Config:        pc,
				Client:        buildHTTPClient(proxyURL, timeout),
				clientProxy:   proxyURL,
				clientTimeout: timeout,
			}
		}
		order = append(order, pc.ID)
	}

	// Close idle connections for removed providers
	for id, old := range p.providers {
		if _, kept := next[id]; !kept && old.Client != nil {
			old.Client.CloseIdleConnections()
		}
	}

	p.providers = next
	p.order = order
}

func buildHTTPClient(proxyRaw string, headerTimeout time.Duration) *http.Client {
	tr := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       120 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
		Proxy:                 http.ProxyFromEnvironment,
	}
	if proxyRaw != "" {
		if u, err := url.Parse(proxyRaw); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{Transport: tr}
}

// Provider returns a snapshot of a provider's static configuration.
// Runtime state stays owned by the pool and cannot escape its lock.
func (p *Pool) Provider(id string) (config.ProviderConfig, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	st, ok := p.providers[id]
	if !ok {
		return config.ProviderConfig{}, false
	}
	return cloneProviderConfig(st.Config), true
}

func (p *Pool) HTTPClient(id string) *http.Client {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if st, ok := p.providers[id]; ok && st.Client != nil {
		return st.Client
	}
	return buildHTTPClient(p.globalProxy, p.globalTO)
}

func (p *Pool) IsInCooldown(id string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	st, ok := p.providers[id]
	if !ok {
		return false
	}
	return time.Now().Before(st.CooldownUntil)
}

func (p *Pool) CooldownUntil(id string) time.Time {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if st, ok := p.providers[id]; ok {
		return st.CooldownUntil
	}
	return time.Time{}
}

func (p *Pool) MarkSuccess(id string, ttftMs int64) {
	p.markSuccess(id, ttftMs, true)
}

func (p *Pool) markSuccess(id string, ttftMs int64, countRequest bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.providers[id]
	if !ok {
		return
	}
	if countRequest {
		st.TotalRequests++
	}
	st.ConsecutiveFails = 0
	st.CooldownUntil = time.Time{}
	st.LastError = ""
	st.LastStatusCode = 200
	if ttftMs > 0 {
		st.LastTTFTMs = ttftMs
	}
	st.LastChecked = time.Now()
}

func (p *Pool) MarkFailure(id string, statusCode int, errMsg string) {
	p.markFailure(id, statusCode, errMsg, true)
}

func (p *Pool) markFailure(id string, statusCode int, errMsg string, countRequest bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.providers[id]
	if !ok {
		return
	}
	if countRequest {
		st.TotalRequests++
		st.TotalErrors++
	}
	st.LastStatusCode = statusCode
	st.LastError = truncateStr(errMsg, 200)
	st.LastChecked = time.Now()

	// Do not penalize provider health for client-side 400/404/422 errors.
	if statusCode >= 400 && statusCode < 500 && statusCode != 429 && statusCode != 402 && statusCode != 401 && statusCode != 403 {
		return
	}

	st.ConsecutiveFails++
	var cd time.Duration
	switch statusCode {
	case 401, 403:
		cd = 5 * time.Minute
	case 402:
		cd = 10 * time.Minute
	default:
		// Exponential backoff: 30s, 60s, 120s, 300s, 600s
		steps := []time.Duration{
			30 * time.Second,
			1 * time.Minute,
			2 * time.Minute,
			5 * time.Minute,
			10 * time.Minute,
		}
		idx := st.ConsecutiveFails - 1
		if idx >= len(steps) {
			idx = len(steps) - 1
		}
		cd = steps[idx]
	}
	st.CooldownUntil = time.Now().Add(cd)
}

func (p *Pool) PickAPIKey(id string) (string, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.providers[id]
	if !ok {
		return "", 0
	}
	keys := st.Config.EffectiveAPIKeys()
	if len(keys) == 0 {
		return "", 0
	}
	if len(keys) == 1 {
		return keys[0], 1
	}
	now := time.Now()
	for i := 0; i < len(keys); i++ {
		idx := (st.keyCursor + i) % len(keys)
		k := keys[idx]
		if st.keyCooldowns == nil || !now.Before(st.keyCooldowns[k]) {
			st.keyCursor = (idx + 1) % len(keys)
			return k, len(keys)
		}
	}
	// All keys cooling: pick the one with earliest expiry
	bestIdx := 0
	bestUntil := st.keyCooldowns[keys[0]]
	for i := 1; i < len(keys); i++ {
		if st.keyCooldowns[keys[i]].Before(bestUntil) {
			bestUntil = st.keyCooldowns[keys[i]]
			bestIdx = i
		}
	}
	st.keyCursor = (bestIdx + 1) % len(keys)
	return keys[bestIdx], len(keys)
}

// MarkKeyFailure cools down a specific key when a provider has multiple keys.
// Returns true if the provider still has at least one healthy (non-cooling) key to retry immediately.
func (p *Pool) MarkKeyFailure(id, key string, statusCode int, errMsg string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.providers[id]
	if !ok {
		return false
	}
	keys := st.Config.EffectiveAPIKeys()
	if len(keys) <= 1 || key == "" || !(statusCode == 429 || statusCode == 402 || statusCode == 401 || statusCode == 403) {
		return false
	}
	if st.keyCooldowns == nil {
		st.keyCooldowns = make(map[string]time.Time)
	}
	cd := 60 * time.Second
	if statusCode == 401 || statusCode == 403 {
		cd = 5 * time.Minute
	} else if statusCode == 402 {
		cd = 10 * time.Minute
	}
	now := time.Now()
	st.keyCooldowns[key] = now.Add(cd)
	st.LastError = truncateStr(errMsg, 200)
	st.LastStatusCode = statusCode
	st.LastChecked = now

	for _, k := range keys {
		if !now.Before(st.keyCooldowns[k]) {
			return true
		}
	}
	return false
}

func (p *Pool) SetBalance(id, text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if st, ok := p.providers[id]; ok {
		st.BalanceText = text
	}
}

func (p *Pool) ClearCooldown(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if id == "" || id == "*" {
		for _, st := range p.providers {
			st.CooldownUntil = time.Time{}
			st.ConsecutiveFails = 0
			st.LastError = ""
			st.keyCooldowns = nil
		}
		return
	}
	if st, ok := p.providers[id]; ok {
		st.CooldownUntil = time.Time{}
		st.ConsecutiveFails = 0
		st.LastError = ""
		st.keyCooldowns = nil
	}
}

func (p *Pool) Snapshots() []Snapshot {
	p.mu.RLock()
	defer p.mu.RUnlock()

	now := time.Now()
	out := make([]Snapshot, 0, len(p.order))
	for _, id := range p.order {
		st := p.providers[id]
		if st == nil {
			continue
		}
		state := StateHealthy
		var cdSec int64
		if !st.Config.Enabled {
			state = StateDisabled
		} else if now.Before(st.CooldownUntil) {
			state = StateCooldown
			cdSec = int64(time.Until(st.CooldownUntil).Seconds())
			if cdSec < 1 {
				cdSec = 1
			}
		} else if st.ConsecutiveFails > 0 {
			state = StateDegraded
		}

		keys := st.Config.EffectiveAPIKeys()
		activeKeys := 0
		for _, k := range keys {
			if st.keyCooldowns == nil || !now.Before(st.keyCooldowns[k]) {
				activeKeys++
			}
		}
		masked := config.MaskSecret(st.Config.APIKey)
		if masked == "(unset)" && len(st.Config.APIKeys) > 0 {
			masked = config.MaskSecret(st.Config.APIKeys[0])
		}
		if len(keys) > 1 {
			masked = fmt.Sprintf("%s (+%d)", masked, len(keys)-1)
		}
		out = append(out, Snapshot{
			ID:               st.Config.ID,
			Name:             st.Config.Name,
			Type:             st.Config.Type,
			BaseURL:          st.Config.BaseURL,
			APIKeyMasked:     masked,
			APIKeySet:        len(keys) > 0 || st.Config.Type == "ollama",
			KeyCount:         len(keys),
			ActiveKeyCount:   activeKeys,
			Priority:         st.Config.Priority,
			Weight:           st.Config.Weight,
			PriceMultiplier:  st.Config.PriceMultiplier,
			BalanceText:      st.BalanceText,
			Enabled:          st.Config.Enabled,
			Proxy:            st.Config.Proxy,
			Models:           append([]string(nil), st.Config.Models...),
			ModelAliases:     cloneStringMap(st.Config.ModelAliases),
			State:            state,
			CooldownSec:      cdSec,
			ConsecutiveFails: st.ConsecutiveFails,
			LastError:        st.LastError,
			LastStatusCode:   st.LastStatusCode,
			LastTTFTMs:       st.LastTTFTMs,
			LastChecked:      st.LastChecked,
			TotalRequests:    st.TotalRequests,
			TotalErrors:      st.TotalErrors,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Priority < out[j].Priority
	})
	return out
}

// Probe tests reachability & latency of a provider without spending tokens.
func (p *Pool) Probe(ctx context.Context, id string) (int64, int, error) {
	pc, ok := p.Provider(id)
	if !ok {
		return 0, 0, fmt.Errorf("provider %q not found", id)
	}
	apiKey, _ := p.PickAPIKey(id)

	probeURL := pc.BaseURL + "/models"
	switch strings.ToLower(pc.Type) {
	case "anthropic":
		if strings.HasSuffix(pc.BaseURL, "/v1") {
			probeURL = pc.BaseURL + "/models"
		} else {
			probeURL = pc.BaseURL + "/v1/models"
		}
	case "gemini":
		probeURL = pc.BaseURL + "/v1beta/models"
		if apiKey != "" {
			probeURL += "?key=" + url.QueryEscape(apiKey)
		}
	case "ollama":
		probeURL = pc.BaseURL + "/models"
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, probeURL, nil)
	if err != nil {
		return 0, 0, err
	}
	switch strings.ToLower(pc.Type) {
	case "anthropic":
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
	case "gemini":
		// key passed via query param
	default:
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}
	for k, v := range pc.Headers {
		req.Header.Set(k, v)
	}

	start := time.Now()
	resp, err := p.HTTPClient(id).Do(req)
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		p.markFailure(id, 0, err.Error(), false)
		return elapsed, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		p.markSuccess(id, elapsed, false)
		return elapsed, resp.StatusCode, nil
	}
	errMsg := fmt.Sprintf("probe HTTP %d", resp.StatusCode)
	p.markFailure(id, resp.StatusCode, errMsg, false)
	return elapsed, resp.StatusCode, fmt.Errorf("%s", errMsg)
}

func truncateStr(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func cloneProviderConfig(in config.ProviderConfig) config.ProviderConfig {
	in.APIKeys = append([]string(nil), in.APIKeys...)
	in.Models = append([]string(nil), in.Models...)
	in.Headers = cloneStringMap(in.Headers)
	in.ModelAliases = cloneStringMap(in.ModelAliases)
	return in
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
