package admin

import (
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/0xfelixli/reef/internal/agents"
	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/gateway"
	"github.com/0xfelixli/reef/internal/store"
	"github.com/0xfelixli/reef/internal/version"
)

type StatusResponse struct {
	Running        bool                `json:"running"`
	PID            int                 `json:"pid"`
	Version        string              `json:"version"`
	UptimeSec      int64               `json:"uptime_sec"`
	Listen         string              `json:"listen"`
	AdminListen    string              `json:"admin_listen"`
	Proxy          string              `json:"proxy,omitempty"`
	RouteMode      string              `json:"route_mode"`
	ActiveRequests int64               `json:"active_requests"`
	Budget         config.BudgetConfig `json:"budget"`
	TodayCostUSD   float64             `json:"today_cost_usd"`
	LogPayloads    bool                `json:"log_payloads"`
	RetentionDays  int                 `json:"retention_days"`
}

type ProbeResult struct {
	ID         string `json:"id"`
	TTFTMs     int64  `json:"ttft_ms"`
	StatusCode int    `json:"status_code"`
	Error      string `json:"error,omitempty"`
}

type SettingsPatch struct {
	RouteMode     *string  `json:"route_mode,omitempty"`
	Proxy         *string  `json:"proxy,omitempty"`
	DailyWarnUSD  *float64 `json:"daily_warn_usd,omitempty"`
	DailyLimitUSD *float64 `json:"daily_limit_usd,omitempty"`
	HardStop      *bool    `json:"hard_stop,omitempty"`
	LogPayloads   *bool    `json:"log_payloads,omitempty"`
	RetentionDays *int     `json:"retention_days,omitempty"`
}

//go:embed webui/index.html
var webUIHTML []byte

type Server struct {
	gw *gateway.Gateway
}

func NewServer(gw *gateway.Gateway) *Server {
	return &Server{gw: gw}
}

const adminCookieName = "reef_admin_token"

func (s *Server) adminToken() (configured, resolved string) {
	cfg := s.gw.ConfigSnapshot()
	if cfg == nil {
		return "", ""
	}
	configured = strings.TrimSpace(cfg.Server.AdminToken)
	if configured == "" {
		return "", ""
	}
	return configured, strings.TrimSpace(config.ResolveSecret(configured))
}

func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *Server) adminAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		configured, token := s.adminToken()
		if configured == "" {
			next.ServeHTTP(w, r)
			return
		}
		if token == "" {
			// A configured token whose environment variable is missing must not
			// silently disable admin authentication.
			writeErr(w, http.StatusServiceUnavailable, "admin_token is configured but could not be resolved")
			return
		}
		if constantTimeEqual(requestAdminToken(r), token) {
			if r.URL.Path == "/" || r.URL.Path == "/index.html" {
				setAdminCookie(w, token)
			}
			next.ServeHTTP(w, r)
			return
		}
		// The WebUI HTML itself may be fetched from loopback without a token so
		// `reef web` works; API calls still need the cookie set by this response.
		if (r.URL.Path == "/" || r.URL.Path == "/index.html") && isLoopbackRemote(r.RemoteAddr) {
			setAdminCookie(w, token)
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeErr(w, http.StatusUnauthorized, "admin token required")
			return
		}
		http.Error(w, "unauthorized: open this WebUI from localhost or append ?token=<admin_token>", http.StatusUnauthorized)
	})
}

func requestAdminToken(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("X-Reef-Admin-Token")); v != "" {
		return v
	}
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if v := strings.TrimSpace(r.URL.Query().Get("token")); v != "" {
		return v
	}
	if c, err := r.Cookie(adminCookieName); err == nil {
		if decoded, err := url.QueryUnescape(c.Value); err == nil {
			return strings.TrimSpace(decoded)
		}
	}
	return ""
}

func setAdminCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminCookieName,
		Value:    url.QueryEscape(token),
		Path:     "/",
		MaxAge:   int((12 * time.Hour).Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func validateOutboundURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("URL must use http or https")
	}
	if u.Hostname() == "" {
		return fmt.Errorf("URL is missing a host")
	}
	if ip := net.ParseIP(strings.Trim(u.Hostname(), "[]")); ip != nil {
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
			return fmt.Errorf("URL target is not a routable host")
		}
	}
	return nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleWebUI)
	mux.HandleFunc("/api/bootstrap", s.handleBootstrap)
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/providers", s.handleProviders)
	mux.HandleFunc("/api/providers/upsert", s.handleProviderUpsert)
	mux.HandleFunc("/api/providers/delete", s.handleProviderDelete)
	mux.HandleFunc("/api/providers/toggle", s.handleProviderToggle)
	mux.HandleFunc("/api/providers/priority", s.handleProviderPriority)
	mux.HandleFunc("/api/providers/probe", s.handleProviderProbe)
	mux.HandleFunc("/api/providers/test-draft", s.handleProviderTestDraft)
	mux.HandleFunc("/api/providers/smoke-test", s.handleProviderSmokeTest)
	mux.HandleFunc("/api/providers/balance", s.handleProviderBalance)
	mux.HandleFunc("/api/providers/clear-cooldown", s.handleClearCooldown)
	mux.HandleFunc("/api/providers/alias", s.handleProviderAlias)
	mux.HandleFunc("/api/routes", s.handleRoutes)
	mux.HandleFunc("/api/routes/upsert", s.handleRouteUpsert)
	mux.HandleFunc("/api/routes/delete", s.handleRouteDelete)
	mux.HandleFunc("/api/routes/active", s.handleRouteActive)
	mux.HandleFunc("/api/routes/strategy", s.handleRouteStrategy)
	mux.HandleFunc("/api/stats", s.handleStats)
	mux.HandleFunc("/api/traffic", s.handleTraffic)
	mux.HandleFunc("/api/settings", s.handleSettings)
	mux.HandleFunc("/api/agents", s.handleAgents)
	mux.HandleFunc("/api/agents/sync", s.handleAgentSync)
	mux.HandleFunc("/api/agents/restore", s.handleAgentRestore)
	mux.HandleFunc("/api/models", s.handleModels)
	mux.HandleFunc("/api/events", s.handleEvents)
	return s.adminAuth(mux)
}

func (s *Server) handleWebUI(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(webUIHTML)
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	cfg := s.gw.ConfigSnapshot()
	st := s.gw.Store()
	var todayCost float64
	var summary *store.StatsSummary
	var traffic []store.RequestRecord
	if st != nil {
		todayCost, _ = st.TodayCost(r.Context())
		now := time.Now()
		var since time.Time
		switch strings.ToLower(r.URL.Query().Get("window")) {
		case "24h":
			since = now.Add(-24 * time.Hour)
		case "7d":
			since = now.AddDate(0, 0, -7)
		case "30d":
			since = now.AddDate(0, 0, -30)
		default:
			since = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		}
		summary, _ = st.StatsSummary(r.Context(), since)
		onlyErr := r.URL.Query().Get("errors") == "1"
		traffic, _ = st.ListRecent(r.Context(), store.ListFilter{Limit: 80, OnlyErrors: onlyErr})
	}
	if summary == nil {
		summary = &store.StatsSummary{}
	}
	if traffic == nil {
		traffic = []store.RequestRecord{}
	}
	status := StatusResponse{
		Running:        true,
		PID:            os.Getpid(),
		Version:        version.Version,
		UptimeSec:      int64(time.Since(s.gw.StartedAt()).Seconds()),
		Listen:         cfg.Server.Listen,
		AdminListen:    cfg.Server.AdminListen,
		Proxy:          cfg.Server.Proxy,
		RouteMode:      cfg.Defaults.RouteMode,
		ActiveRequests: s.gw.ActiveRequests(),
		Budget:         cfg.Budget,
		TodayCostUSD:   todayCost,
		LogPayloads:    cfg.Defaults.LogPayloads,
		RetentionDays:  cfg.Defaults.RetentionDays,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        status,
		"providers":     s.gw.Pool().Snapshots(),
		"routes":        s.gw.Router().ListRoutes(),
		"stats":         summary,
		"traffic":       traffic,
		"agents":        agents.ListStatus(cfg),
		"active_models": s.gw.Router().ListActiveModels(),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.gw.ConfigSnapshot()
	var todayCost float64
	if st := s.gw.Store(); st != nil {
		todayCost, _ = st.TodayCost(r.Context())
	}
	writeJSON(w, http.StatusOK, StatusResponse{
		Running:        true,
		PID:            os.Getpid(),
		Version:        version.Version,
		UptimeSec:      int64(time.Since(s.gw.StartedAt()).Seconds()),
		Listen:         cfg.Server.Listen,
		AdminListen:    cfg.Server.AdminListen,
		Proxy:          cfg.Server.Proxy,
		RouteMode:      cfg.Defaults.RouteMode,
		ActiveRequests: s.gw.ActiveRequests(),
		Budget:         cfg.Budget,
		TodayCostUSD:   todayCost,
		LogPayloads:    cfg.Defaults.LogPayloads,
		RetentionDays:  cfg.Defaults.RetentionDays,
	})
}

func (s *Server) handleProviders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.gw.Pool().Snapshots())
}

func (s *Server) handleProviderUpsert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var pc config.ProviderConfig
	if err := json.NewDecoder(r.Body).Decode(&pc); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	pc.ID = strings.TrimSpace(pc.ID)
	if pc.ID == "" {
		writeErr(w, http.StatusBadRequest, "provider id is required")
		return
	}
	if pc.Type == "" {
		pc.Type = "openai-compat"
	}
	prevCfg := s.gw.ConfigSnapshot()
	cfg := s.gw.Config()
	updated := false
	for i := range cfg.Providers {
		if cfg.Providers[i].ID == pc.ID {
			if pc.APIKey == "" {
				pc.APIKey = cfg.Providers[i].APIKey
			}
			if pc.APIKeys == nil {
				pc.APIKeys = cfg.Providers[i].APIKeys
			}
			if pc.Priority <= 0 {
				pc.Priority = cfg.Providers[i].Priority
			}
			if pc.Weight <= 0 {
				pc.Weight = cfg.Providers[i].Weight
			}
			if pc.PriceMultiplier <= 0 {
				pc.PriceMultiplier = cfg.Providers[i].PriceMultiplier
			}
			if pc.TimeoutSec <= 0 {
				pc.TimeoutSec = cfg.Providers[i].TimeoutSec
			}
			if pc.Headers == nil {
				pc.Headers = cfg.Providers[i].Headers
			}
			if pc.ModelAliases == nil {
				pc.ModelAliases = cfg.Providers[i].ModelAliases
			}
			if err := cfg.ValidateModelAliases(pc.ID, pc.Models, pc.ModelAliases); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			cfg.Providers[i] = pc
			updated = true
			break
		}
	}
	if !updated {
		if pc.Priority <= 0 {
			pc.Priority = len(cfg.Providers) + 1
		}
		if pc.Weight <= 0 {
			pc.Weight = 100
		}
		if err := cfg.ValidateModelAliases(pc.ID, pc.Models, pc.ModelAliases); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		cfg.Providers = append(cfg.Providers, pc)
	}
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	agents.PropagateModelAliases(prevCfg, s.gw.ConfigSnapshot(), s.gw.Router().ListModels())
	writeJSON(w, http.StatusOK, s.gw.Pool().Snapshots())
}

func (s *Server) handleProviderDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg := s.gw.Config()
	next := make([]config.ProviderConfig, 0, len(cfg.Providers))
	found := false
	for _, p := range cfg.Providers {
		if p.ID == body.ID {
			found = true
			continue
		}
		next = append(next, p)
	}
	if !found {
		writeErr(w, http.StatusNotFound, "provider not found")
		return
	}
	cfg.Providers = next
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gw.Pool().Snapshots())
}

func (s *Server) handleProviderToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		ID      string `json:"id"`
		Enabled *bool  `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg := s.gw.Config()
	found := false
	for i := range cfg.Providers {
		if cfg.Providers[i].ID == body.ID {
			if body.Enabled != nil {
				cfg.Providers[i].Enabled = *body.Enabled
			} else {
				cfg.Providers[i].Enabled = !cfg.Providers[i].Enabled
			}
			found = true
			break
		}
	}
	if !found {
		writeErr(w, http.StatusNotFound, "provider not found")
		return
	}
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gw.Pool().Snapshots())
}

func (s *Server) handleProviderPriority(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		ID    string `json:"id"`
		Delta int    `json:"delta"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg := s.gw.Config()
	found := false
	for i := range cfg.Providers {
		if cfg.Providers[i].ID == body.ID {
			cfg.Providers[i].Priority += body.Delta
			if cfg.Providers[i].Priority < 1 {
				cfg.Providers[i].Priority = 1
			}
			found = true
			break
		}
	}
	if !found {
		writeErr(w, http.StatusNotFound, "provider not found")
		return
	}
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gw.Pool().Snapshots())
}

func (s *Server) handleProviderProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	if body.ID == "" || body.ID == "*" {
		snaps := s.gw.Pool().Snapshots()
		var results []ProbeResult
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, sn := range snaps {
			if !sn.Enabled {
				continue
			}
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				ttft, code, err := s.gw.Pool().Probe(r.Context(), id)
				pr := ProbeResult{ID: id, TTFTMs: ttft, StatusCode: code}
				if err != nil {
					pr.Error = err.Error()
				}
				mu.Lock()
				results = append(results, pr)
				mu.Unlock()
			}(sn.ID)
		}
		wg.Wait()
		writeJSON(w, http.StatusOK, results)
		return
	}

	ttft, code, err := s.gw.Pool().Probe(r.Context(), body.ID)
	pr := ProbeResult{ID: body.ID, TTFTMs: ttft, StatusCode: code}
	if err != nil {
		pr.Error = err.Error()
	}
	writeJSON(w, http.StatusOK, []ProbeResult{pr})
}

func (s *Server) handleProviderTestDraft(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
		Proxy   string `json:"proxy"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	pType := strings.ToLower(strings.TrimSpace(body.Type))
	if pType == "" {
		pType = "openai-compat"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(body.BaseURL), "/")
	if baseURL == "" {
		baseURL = config.DefaultBaseURL(pType)
	}
	if err := validateOutboundURL(baseURL); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rawKey := strings.TrimSpace(body.APIKey)
	if rawKey == "" && body.ID != "" {
		// Reuse every saved key when editing without retyping credentials.
		for _, p := range s.gw.Config().Providers {
			if p.ID == body.ID {
				rawKey = strings.Join(append([]string{p.APIKey}, p.APIKeys...), "\n")
				break
			}
		}
	}
	keys := config.SplitAPIKeys(rawKey)
	if len(keys) == 0 {
		keys = []string{""}
	}

	proxyRaw := strings.TrimSpace(body.Proxy)
	if proxyRaw == "" {
		proxyRaw = strings.TrimSpace(s.gw.Config().Server.Proxy)
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if proxyRaw != "" {
		if u, err := url.Parse(proxyRaw); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}

	var lastFailure map[string]any
	for idx, apiKey := range keys {
		probeURL := baseURL + "/models"
		switch pType {
		case "anthropic":
			if strings.HasSuffix(baseURL, "/v1") {
				probeURL = baseURL + "/models"
			} else {
				probeURL = baseURL + "/v1/models"
			}
		case "gemini":
			probeURL = baseURL + "/v1beta/models"
			if apiKey != "" {
				probeURL += "?key=" + url.QueryEscape(apiKey)
			}
		}

		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, probeURL, nil)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		switch pType {
		case "anthropic":
			if apiKey != "" {
				req.Header.Set("x-api-key", apiKey)
			}
			req.Header.Set("anthropic-version", "2023-06-01")
		case "gemini":
		default:
			if apiKey != "" {
				req.Header.Set("Authorization", "Bearer "+apiKey)
			}
		}

		start := time.Now()
		resp, err := client.Do(req)
		ttft := time.Since(start).Milliseconds()
		if err != nil {
			lastFailure = map[string]any{"ok": false, "ttft_ms": ttft, "error": err.Error()}
			continue
		}
		rb, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			msg := fmt.Sprintf("HTTP %d", resp.StatusCode)
			if len(rb) > 0 {
				s := strings.TrimSpace(string(rb))
				if len(s) > 140 {
					s = s[:140] + "…"
				}
				msg += ": " + s
			}
			lastFailure = map[string]any{"ok": false, "status_code": resp.StatusCode, "ttft_ms": ttft, "error": msg}
			if !retryableKeyStatus(resp.StatusCode) {
				break
			}
			continue
		}

		models := extractModelIDs(rb)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"status_code": resp.StatusCode,
			"ttft_ms":     ttft,
			"models":      models,
			"key_index":   idx + 1,
			"keys_tried":  idx + 1,
		})
		return
	}

	if lastFailure == nil {
		lastFailure = map[string]any{"ok": false, "error": "no API key candidates"}
	}
	lastFailure["keys_tried"] = len(keys)
	writeJSON(w, http.StatusOK, lastFailure)
}

func retryableKeyStatus(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusPaymentRequired ||
		code == http.StatusForbidden || code == http.StatusTooManyRequests || code >= 500
}

func extractModelIDs(body []byte) []string {
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(strings.TrimPrefix(id, "models/"))
		if id == "" {
			return
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	// OpenAI / Anthropic: {"data": [{"id": "..."}]}
	if arr, ok := root["data"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				if id, _ := m["id"].(string); id != "" {
					add(id)
				}
			}
		}
	}
	// Gemini: {"models": [{"name": "models/..."}]}
	if arr, ok := root["models"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				if id, _ := m["name"].(string); id != "" {
					add(id)
				}
			}
		}
	}
	sort.Strings(out)
	if len(out) > 2000 {
		out = out[:2000]
	}
	return out
}

func (s *Server) handleProviderSmokeTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
		Proxy   string `json:"proxy"`
		Model   string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	var saved *config.ProviderConfig
	if body.ID != "" {
		for _, p := range s.gw.ConfigSnapshot().Providers {
			if p.ID == body.ID {
				cp := p
				saved = &cp
				break
			}
		}
	}

	pType := strings.ToLower(strings.TrimSpace(body.Type))
	if pType == "" && saved != nil {
		pType = strings.ToLower(saved.Type)
	}
	if pType == "" {
		pType = "openai-compat"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(body.BaseURL), "/")
	if baseURL == "" && saved != nil {
		baseURL = saved.BaseURL
	}
	if baseURL == "" {
		baseURL = config.DefaultBaseURL(pType)
	}
	if err := validateOutboundURL(baseURL); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	apiKey := strings.TrimSpace(config.ResolveSecret(body.APIKey))
	if apiKey == "" && saved != nil {
		if k, _ := s.gw.Pool().PickAPIKey(saved.ID); k != "" {
			apiKey = k
		} else {
			apiKey = config.ResolveSecret(saved.APIKey)
		}
	}
	model := strings.TrimSpace(body.Model)
	if model == "" && saved != nil && len(saved.Models) > 0 {
		model = saved.Models[0]
	}
	if model == "" {
		switch pType {
		case "anthropic":
			model = "claude-sonnet-4-6"
		case "gemini":
			model = "gemini-2.5-flash"
		default:
			model = "gpt-4o-mini"
		}
	}

	var endpoint string
	var payload map[string]any
	switch pType {
	case "anthropic":
		if strings.HasSuffix(baseURL, "/v1") {
			endpoint = baseURL + "/messages"
		} else {
			endpoint = baseURL + "/v1/messages"
		}
		payload = map[string]any{
			"model":      model,
			"max_tokens": 12,
			"messages":   []map[string]any{{"role": "user", "content": "Reply with OK"}},
		}
	case "gemini":
		endpoint = fmt.Sprintf("%s/v1beta/models/%s:generateContent", baseURL, url.PathEscape(model))
		if apiKey != "" {
			endpoint += "?key=" + url.QueryEscape(apiKey)
		}
		payload = map[string]any{
			"contents":         []map[string]any{{"parts": []map[string]any{{"text": "Reply with OK"}}}},
			"generationConfig": map[string]any{"maxOutputTokens": 12},
		}
	default:
		endpoint = baseURL + "/chat/completions"
		payload = map[string]any{
			"model":      model,
			"max_tokens": 12,
			"messages":   []map[string]any{{"role": "user", "content": "Reply with OK"}},
		}
	}

	proxyRaw := strings.TrimSpace(body.Proxy)
	if proxyRaw == "" && saved != nil {
		proxyRaw = strings.TrimSpace(saved.Proxy)
	}
	if proxyRaw == "" {
		proxyRaw = strings.TrimSpace(s.gw.ConfigSnapshot().Server.Proxy)
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if proxyRaw != "" {
		if u, err := url.Parse(proxyRaw); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	client := &http.Client{Transport: tr, Timeout: 20 * time.Second}

	pb, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(pb))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "model": model, "error": err.Error()})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	switch pType {
	case "anthropic":
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
	case "gemini":
	default:
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}
	if saved != nil {
		for k, v := range saved.Headers {
			req.Header.Set(k, v)
		}
	}

	start := time.Now()
	resp, err := client.Do(req)
	ttft := time.Since(start).Milliseconds()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "model": model, "ttft_ms": ttft, "error": err.Error()})
		return
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if len(rb) > 0 {
			s := strings.TrimSpace(string(rb))
			if len(s) > 160 {
				s = s[:160] + "…"
			}
			msg += ": " + s
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "model": model, "status_code": resp.StatusCode, "ttft_ms": ttft, "error": msg})
		return
	}

	readMs := time.Since(start).Milliseconds()
	reply, hasReply := extractSmokeReply(rb)
	if !hasReply {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          false,
			"model":       model,
			"status_code": resp.StatusCode,
			"ttft_ms":     ttft,
			"error":       "upstream returned no assistant reply",
		})
		return
	}
	providerID := ""
	if saved != nil {
		providerID = saved.ID
	}
	s.recordSmokeTest(r.Context(), pType, model, providerID, resp.StatusCode, ttft, readMs, rb)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"model":       model,
		"status_code": resp.StatusCode,
		"ttft_ms":     ttft,
		"reply":       reply,
	})
}

func extractSmokeReply(body []byte) (string, bool) {
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		return "", false
	}
	// OpenAI
	if choices, ok := root["choices"].([]any); ok && len(choices) > 0 {
		if c0, ok := choices[0].(map[string]any); ok {
			if msg, ok := c0["message"].(map[string]any); ok {
				if txt, _ := msg["content"].(string); txt != "" {
					return strings.TrimSpace(txt), true
				}
			}
		}
	}
	// Anthropic
	if content, ok := root["content"].([]any); ok {
		for _, item := range content {
			if blk, ok := item.(map[string]any); ok && blk["type"] == "text" {
				if txt, _ := blk["text"].(string); txt != "" {
					return strings.TrimSpace(txt), true
				}
			}
		}
	}
	// Gemini
	if cands, ok := root["candidates"].([]any); ok && len(cands) > 0 {
		if c0, ok := cands[0].(map[string]any); ok {
			if content, ok := c0["content"].(map[string]any); ok {
				if parts, ok := content["parts"].([]any); ok && len(parts) > 0 {
					if p0, ok := parts[0].(map[string]any); ok {
						if txt, _ := p0["text"].(string); txt != "" {
							return strings.TrimSpace(txt), true
						}
					}
				}
			}
		}
	}
	return "", false
}

// recordSmokeTest records a successful explicit smoke test so the traffic and
// spend appear in the dashboard instead of being invisible side effects.
func (s *Server) recordSmokeTest(ctx context.Context, pType, model, providerID string, status int, ttftMs, latencyMs int64, body []byte) {
	in, out, cacheRead, cacheWrite := extractSmokeUsage(body, pType)
	rec := &store.RequestRecord{
		Agent:            "smoke-test",
		Protocol:         pType,
		RequestedModel:   model,
		ResolvedModel:    model,
		ProviderID:       providerID,
		StatusCode:       status,
		TTFTMs:           ttftMs,
		LatencyMs:        latencyMs,
		InputTokens:      in,
		OutputTokens:     out,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
	}
	_ = s.gw.Store().RecordRequest(ctx, rec)
}

func extractSmokeUsage(body []byte, pType string) (input, output, cacheRead, cacheWrite int64) {
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		return 0, 0, 0, 0
	}
	num := func(m map[string]any, key string) int64 {
		if m == nil {
			return 0
		}
		switch v := m[key].(type) {
		case float64:
			return int64(v)
		case int64:
			return v
		}
		return 0
	}
	usage, _ := root["usage"].(map[string]any)
	if usage == nil {
		if resp, ok := root["response"].(map[string]any); ok {
			usage, _ = resp["usage"].(map[string]any)
		}
	}
	switch pType {
	case "anthropic":
		input = num(usage, "input_tokens")
		output = num(usage, "output_tokens")
		cacheRead = num(usage, "cache_read_input_tokens")
		cacheWrite = num(usage, "cache_creation_input_tokens")
	case "gemini":
		if meta, ok := root["usageMetadata"].(map[string]any); ok {
			input = num(meta, "promptTokenCount")
			output = num(meta, "candidatesTokenCount")
		}
	default:
		input = num(usage, "prompt_tokens")
		output = num(usage, "completion_tokens")
		if input == 0 && output == 0 {
			input = num(usage, "input_tokens")
			output = num(usage, "output_tokens")
		}
	}
	return input, output, cacheRead, cacheWrite
}

func (s *Server) handleProviderBalance(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	pc, ok := s.gw.Pool().Provider(body.ID)
	if !ok {
		writeErr(w, http.StatusNotFound, "provider not found")
		return
	}
	apiKey, _ := s.gw.Pool().PickAPIKey(pc.ID)
	if apiKey == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "no API key configured"})
		return
	}
	client := s.gw.Pool().HTTPClient(pc.ID)
	base := strings.ToLower(pc.BaseURL)

	fetchJSON := func(u string) (map[string]any, int, error) {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		resp, err := client.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		rb, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		var m map[string]any
		_ = json.Unmarshal(rb, &m)
		return m, resp.StatusCode, nil
	}

	var balText string
	switch {
	case strings.Contains(base, "deepseek.com"):
		if m, code, err := fetchJSON("https://api.deepseek.com/user/balance"); err == nil && code == 200 {
			if infos, ok := m["balance_infos"].([]any); ok && len(infos) > 0 {
				if b0, ok := infos[0].(map[string]any); ok {
					cur, _ := b0["currency"].(string)
					tot, _ := b0["total_balance"].(string)
					if tot != "" {
						sym := "$"
						if cur == "CNY" {
							sym = "¥"
						}
						balText = sym + tot
					}
				}
			}
		}
	case strings.Contains(base, "openrouter.ai"):
		if m, code, err := fetchJSON("https://openrouter.ai/api/v1/credits"); err == nil && code == 200 {
			if d, ok := m["data"].(map[string]any); ok {
				tot, _ := d["total_credits"].(float64)
				used, _ := d["total_usage"].(float64)
				balText = fmt.Sprintf("$%.2f left", tot-used)
			}
		}
	default:
		// One-API / New-API / OpenAI-compatible billing subscription endpoint
		subURL := strings.TrimRight(pc.BaseURL, "/") + "/dashboard/billing/subscription"
		if m, code, err := fetchJSON(subURL); err == nil && code == 200 {
			if lim, ok := m["hard_limit_usd"].(float64); ok && lim > 0 {
				balText = fmt.Sprintf("$%.2f limit", lim)
			}
		}
	}

	if balText == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "balance endpoint not supported by this provider"})
		return
	}
	s.gw.Pool().SetBalance(pc.ID, balText)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "balance": balText})
}

func (s *Server) handleClearCooldown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.gw.Pool().ClearCooldown(body.ID)
	writeJSON(w, http.StatusOK, s.gw.Pool().Snapshots())
}

// handleProviderAlias sets or removes one model alias. It exists because a full
// provider upsert cannot distinguish "no aliases" from "leave aliases alone":
// an empty map is omitted from JSON, which used to resurrect removed aliases.
func (s *Server) handleProviderAlias(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		Provider string `json:"provider"`
		Upstream string `json:"upstream"`
		Alias    string `json:"alias"`
		Remove   bool   `json:"remove"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	body.Provider = strings.TrimSpace(body.Provider)
	body.Upstream = strings.TrimSpace(body.Upstream)
	body.Alias = strings.TrimSpace(body.Alias)
	if body.Provider == "" || body.Upstream == "" {
		writeErr(w, http.StatusBadRequest, "provider and upstream are required")
		return
	}
	if !body.Remove && body.Alias == "" {
		writeErr(w, http.StatusBadRequest, "alias is required unless remove=true")
		return
	}
	prevCfg := s.gw.ConfigSnapshot()
	cfg := s.gw.Config()
	var applyErr error
	if body.Remove {
		applyErr = cfg.RemoveProviderModelAlias(body.Provider, body.Upstream)
	} else {
		applyErr = cfg.SetProviderModelAlias(body.Provider, body.Upstream, body.Alias)
	}
	if applyErr != nil {
		if errors.Is(applyErr, config.ErrProviderNotFound) {
			writeErr(w, http.StatusNotFound, applyErr.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, applyErr.Error())
		return
	}
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	agents.PropagateModelAliases(prevCfg, s.gw.ConfigSnapshot(), s.gw.Router().ListModels())
	writeJSON(w, http.StatusOK, s.gw.Pool().Snapshots())
}

func (s *Server) handleRoutes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.gw.Router().ListRoutes())
}

func (s *Server) handleRouteUpsert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		Name     string               `json:"name"`
		Strategy string               `json:"strategy"`
		Targets  []config.RouteTarget `json:"targets"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" || len(body.Targets) == 0 {
		writeErr(w, http.StatusBadRequest, "name and at least one target are required")
		return
	}
	if body.Strategy == "" {
		body.Strategy = config.RouteStrategyFailover
	}
	cfg := s.gw.Config()
	if cfg.Routes == nil {
		cfg.Routes = map[string]config.RouteConfig{}
	}
	cfg.Routes[body.Name] = config.RouteConfig{
		Strategy: body.Strategy,
		Targets:  body.Targets,
	}
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gw.Router().ListRoutes())
}

func (s *Server) handleRouteDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg := s.gw.Config()
	if _, ok := cfg.Routes[body.Name]; !ok {
		writeErr(w, http.StatusNotFound, "route not found")
		return
	}
	delete(cfg.Routes, body.Name)
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gw.Router().ListRoutes())
}

func (s *Server) handleRouteActive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		Name         string `json:"name"`
		ActiveTarget int    `json:"active_target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg := s.gw.Config()
	rc, ok := cfg.Routes[body.Name]
	if !ok {
		writeErr(w, http.StatusNotFound, "route not found")
		return
	}
	if body.ActiveTarget < 0 || body.ActiveTarget >= len(rc.Targets) {
		writeErr(w, http.StatusBadRequest, "invalid active_target index")
		return
	}
	rc.ActiveTarget = body.ActiveTarget
	cfg.Routes[body.Name] = rc
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gw.Router().ListRoutes())
}

func (s *Server) handleRouteStrategy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		Name     string `json:"name"`
		Strategy string `json:"strategy"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg := s.gw.Config()
	rc, ok := cfg.Routes[body.Name]
	if !ok {
		writeErr(w, http.StatusNotFound, "route not found")
		return
	}
	if !config.IsRouteStrategy(body.Strategy) {
		writeErr(w, http.StatusBadRequest, "strategy must be failover, round-robin, or manual")
		return
	}
	rc.Strategy = config.NormalizeRouteStrategy(body.Strategy)
	cfg.Routes[body.Name] = rc
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gw.Router().ListRoutes())
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	st := s.gw.Store()
	if st == nil {
		writeJSON(w, http.StatusOK, &store.StatsSummary{})
		return
	}
	now := time.Now()
	var since time.Time
	switch strings.ToLower(r.URL.Query().Get("window")) {
	case "24h":
		since = now.Add(-24 * time.Hour)
	case "7d":
		since = now.AddDate(0, 0, -7)
	case "30d":
		since = now.AddDate(0, 0, -30)
	default:
		since = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	}
	sum, err := st.StatsSummary(r.Context(), since)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleTraffic(w http.ResponseWriter, r *http.Request) {
	st := s.gw.Store()
	if st == nil {
		writeJSON(w, http.StatusOK, []store.RequestRecord{})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 100
	}
	f := store.ListFilter{
		Agent:      r.URL.Query().Get("agent"),
		ProviderID: r.URL.Query().Get("provider"),
		Model:      r.URL.Query().Get("model"),
		OnlyErrors: r.URL.Query().Get("errors") == "1" || r.URL.Query().Get("errors") == "true",
		Limit:      limit,
	}
	recs, err := st.ListRecent(r.Context(), f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if recs == nil {
		recs = []store.RequestRecord{}
	}
	writeJSON(w, http.StatusOK, recs)
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.handleStatus(w, r)
		return
	}
	if r.Method != http.MethodPatch && r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "PATCH or POST required")
		return
	}
	var patch SettingsPatch
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg := s.gw.Config()
	if patch.RouteMode != nil {
		cfg.Defaults.RouteMode = config.NormalizeRouteMode(*patch.RouteMode)
	}
	if patch.Proxy != nil {
		cfg.Server.Proxy = strings.TrimSpace(*patch.Proxy)
	}
	if patch.DailyWarnUSD != nil {
		cfg.Budget.DailyWarnUSD = *patch.DailyWarnUSD
	}
	if patch.DailyLimitUSD != nil {
		cfg.Budget.DailyLimitUSD = *patch.DailyLimitUSD
	}
	if patch.HardStop != nil {
		cfg.Budget.HardStop = *patch.HardStop
	}
	if patch.LogPayloads != nil {
		cfg.Defaults.LogPayloads = *patch.LogPayloads
	}
	if patch.RetentionDays != nil && *patch.RetentionDays > 0 {
		cfg.Defaults.RetentionDays = *patch.RetentionDays
	}
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.handleStatus(w, r)
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.gw.Router().ListModels())
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, agents.ListStatus(s.gw.ConfigSnapshot()))
}

func (s *Server) handleAgentSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		ID        string   `json:"id"`
		Model     string   `json:"model"`
		FastModel string   `json:"fast_model"`
		Models    []string `json:"models"`
		Clean     bool     `json:"clean"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	models := s.gw.Router().ListModels()
	if err := agents.SyncWithOptions(body.ID, agents.SyncOptions{
		Model:     body.Model,
		FastModel: body.FastModel,
		Models:    body.Models,
		Clean:     body.Clean,
	}, s.gw.ConfigSnapshot(), models); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, agents.ListStatus(s.gw.ConfigSnapshot()))
}

func (s *Server) handleAgentRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := agents.Restore(body.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, agents.ListStatus(s.gw.Config()))
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch, unsub := s.gw.Hub().Subscribe()
	defer unsub()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case evt := <-ch:
			b, _ := json.Marshal(evt)
			fmt.Fprintf(w, "data: %s\n\n", string(b))
			flusher.Flush()
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
