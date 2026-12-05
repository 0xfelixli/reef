package admin

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/0xfelixli/reef/internal/agents"
	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/gateway"
	"github.com/0xfelixli/reef/internal/provider"
	"github.com/0xfelixli/reef/internal/router"
	"github.com/0xfelixli/reef/internal/store"
	"github.com/0xfelixli/reef/internal/version"
)

type StatusResponse struct {
	Running        bool                `json:"running"`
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
	mux.HandleFunc("/api/providers/clear-cooldown", s.handleClearCooldown)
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
	return mux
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
	cfg := s.gw.Config()
	updated := false
	for i := range cfg.Providers {
		if cfg.Providers[i].ID == pc.ID {
			if pc.APIKey == "" {
				pc.APIKey = cfg.Providers[i].APIKey
			}
			if pc.Priority <= 0 {
				pc.Priority = cfg.Providers[i].Priority
			}
			if pc.Weight <= 0 {
				pc.Weight = cfg.Providers[i].Weight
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
		cfg.Providers = append(cfg.Providers, pc)
	}
	if err := s.gw.UpdateConfig(cfg, true); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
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
	rawKey := strings.TrimSpace(body.APIKey)
	if rawKey == "" && body.ID != "" {
		// Reuse existing saved key when editing
		for _, p := range s.gw.Config().Providers {
			if p.ID == body.ID {
				rawKey = p.APIKey
				break
			}
		}
	}
	apiKey := config.ResolveSecret(rawKey)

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
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "ttft_ms": ttft, "error": err.Error()})
		return
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if len(rb) > 0 {
			s := strings.TrimSpace(string(rb))
			if len(s) > 140 {
				s = s[:140] + "…"
			}
			msg += ": " + s
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "status_code": resp.StatusCode, "ttft_ms": ttft, "error": msg})
		return
	}

	models := extractModelIDs(rb)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"status_code": resp.StatusCode,
		"ttft_ms":     ttft,
		"models":      models,
	})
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
		body.Strategy = "failover"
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
	switch body.Strategy {
	case "failover", "round-robin", "manual":
		rc.Strategy = body.Strategy
	default:
		writeErr(w, http.StatusBadRequest, "strategy must be failover, round-robin, or manual")
		return
	}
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
		cfg.Defaults.RouteMode = *patch.RouteMode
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
		ID        string `json:"id"`
		Model     string `json:"model"`
		FastModel string `json:"fast_model"`
		Clean     bool   `json:"clean"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	models := s.gw.Router().ListModels()
	if err := agents.SyncWithOptions(body.ID, agents.SyncOptions{
		Model:     body.Model,
		FastModel: body.FastModel,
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

// Keep unused imports clean for type clarity
var (
	_ provider.Snapshot
	_ router.RouteInfo
)
