package agents

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/0xfelixli/reef/internal/config"
)

type Status struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	ConfigPath   string `json:"config_path"`
	Installed    bool   `json:"installed"`
	Connected    bool   `json:"connected"`
	Drifted      bool   `json:"drifted,omitempty"`
	CleanMode    bool   `json:"clean_mode,omitempty"`
	CurrentModel string `json:"current_model,omitempty"`
	FastModel    string `json:"fast_model,omitempty"`
	ModelCount   int    `json:"model_count"`
	HasBackup    bool   `json:"has_backup"`
}

type SyncOptions struct {
	Model     string
	FastModel string
	Clean     bool // Pi Agent: replace other providers with only reef
}

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func codexConfigPath() string    { return filepath.Join(homeDir(), ".codex", "config.toml") }
func piModelsPath() string       { return filepath.Join(homeDir(), ".pi", "agent", "models.json") }
func piSettingsPath() string     { return filepath.Join(homeDir(), ".pi", "agent", "settings.json") }
func claudeSettingsPath() string { return filepath.Join(homeDir(), ".claude", "settings.json") }
func opencodeConfigPath() string { return filepath.Join(homeDir(), ".config", "opencode", "opencode.json") }
func geminiEnvPath() string      { return filepath.Join(homeDir(), ".gemini", ".env") }

func backupPath(p string) string { return p + ".bak-reef" }

func ensureBackup(p string) error {
	bp := backupPath(p)
	if _, err := os.Stat(bp); err == nil {
		return nil // already backed up
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return os.WriteFile(bp, data, 0o600)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func ListStatus(cfg *config.Config) []Status {
	baseURL := "http://" + cfg.Server.Listen
	statuses := []Status{
		inspectCodex(baseURL),
		inspectPi(baseURL),
		inspectClaude(baseURL),
		inspectOpenCode(baseURL),
		inspectGemini(baseURL),
	}
	for i := range statuses {
		if statuses[i].HasBackup && !statuses[i].Connected {
			statuses[i].Drifted = true
		}
	}
	return statuses
}

func inspectCodex(baseURL string) Status {
	p := codexConfigPath()
	st := Status{
		ID:         "codex",
		Name:       "Codex CLI",
		ConfigPath: p,
		Installed:  dirExists(filepath.Dir(p)),
		HasBackup:  fileExists(backupPath(p)),
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return st
	}
	s := string(data)
	st.Connected = strings.Contains(s, baseURL) && regexp.MustCompile(`(?m)^\s*model_provider\s*=\s*"reef"`).MatchString(s)
	if m := regexp.MustCompile(`(?m)^\s*model\s*=\s*"([^"]+)"`).FindStringSubmatch(s); len(m) == 2 {
		st.CurrentModel = m[1]
	}
	return st
}

func inspectPi(baseURL string) Status {
	mp := piModelsPath()
	sp := piSettingsPath()
	st := Status{
		ID:         "pi",
		Name:       "Pi Agent",
		ConfigPath: mp,
		Installed:  dirExists(filepath.Dir(mp)),
		HasBackup:  fileExists(backupPath(mp)) || fileExists(backupPath(sp)),
	}
	if data, err := os.ReadFile(mp); err == nil {
		var m struct {
			Providers map[string]struct {
				BaseURL string `json:"baseUrl"`
				Models  []any  `json:"models"`
			} `json:"providers"`
		}
		if json.Unmarshal(data, &m) == nil {
			if rp, ok := m.Providers["reef"]; ok {
				if strings.HasPrefix(rp.BaseURL, baseURL) {
					st.Connected = true
					st.ModelCount = len(rp.Models)
				}
			}
		}
	}
	if data, err := os.ReadFile(sp); err == nil {
		var s map[string]any
		if json.Unmarshal(data, &s) == nil {
			if dm, _ := s["defaultModel"].(string); dm != "" {
				st.CurrentModel = dm
			}
			if dp, _ := s["defaultProvider"].(string); dp != "reef" {
				st.Connected = false
			}
			if arr, ok := s["enabledModels"].([]any); ok && len(arr) == 1 {
				if first, _ := arr[0].(string); first == "reef/*" {
					st.CleanMode = true
				}
			}
		}
	}
	return st
}

func inspectClaude(baseURL string) Status {
	p := claudeSettingsPath()
	st := Status{
		ID:         "claude",
		Name:       "Claude Code",
		ConfigPath: p,
		Installed:  dirExists(filepath.Dir(p)),
		HasBackup:  fileExists(backupPath(p)),
	}
	if data, err := os.ReadFile(p); err == nil {
		var s struct {
			Env map[string]string `json:"env"`
		}
		if json.Unmarshal(data, &s) == nil {
			if strings.HasPrefix(s.Env["ANTHROPIC_BASE_URL"], baseURL) {
				st.Connected = true
			}
			st.CurrentModel = s.Env["ANTHROPIC_MODEL"]
			st.FastModel = s.Env["ANTHROPIC_SMALL_FAST_MODEL"]
		}
	}
	return st
}

func inspectOpenCode(baseURL string) Status {
	p := opencodeConfigPath()
	st := Status{
		ID:         "opencode",
		Name:       "OpenCode",
		ConfigPath: p,
		Installed:  dirExists(filepath.Dir(p)),
		HasBackup:  fileExists(backupPath(p)),
	}
	if data, err := os.ReadFile(p); err == nil {
		var doc struct {
			Model    string `json:"model"`
			Provider map[string]struct {
				Options struct {
					BaseURL string `json:"baseURL"`
				} `json:"options"`
				Models map[string]any `json:"models"`
			} `json:"provider"`
		}
		if json.Unmarshal(data, &doc) == nil {
			if rp, ok := doc.Provider["reef"]; ok && strings.HasPrefix(rp.Options.BaseURL, baseURL) {
				st.Connected = strings.HasPrefix(doc.Model, "reef/")
				st.ModelCount = len(rp.Models)
			}
			st.CurrentModel = strings.TrimPrefix(doc.Model, "reef/")
		}
	}
	return st
}

func inspectGemini(baseURL string) Status {
	p := geminiEnvPath()
	st := Status{
		ID:         "gemini",
		Name:       "Gemini CLI",
		ConfigPath: p,
		Installed:  dirExists(filepath.Dir(p)),
		HasBackup:  fileExists(backupPath(p)),
	}
	if data, err := os.ReadFile(p); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			switch strings.TrimSpace(k) {
			case "GEMINI_API_BASE_URL":
				if strings.HasPrefix(v, baseURL) {
					st.Connected = true
				}
			case "GEMINI_MODEL":
				st.CurrentModel = v
			}
		}
	}
	return st
}

// Sync writes reef's gateway endpoint and exposed models directly into the target agent's config.
func Sync(agentID, defaultModel string, cfg *config.Config, models []string) error {
	return SyncWithOptions(agentID, SyncOptions{Model: defaultModel}, cfg, models)
}

func SyncWithOptions(agentID string, opts SyncOptions, cfg *config.Config, models []string) error {
	defaultModel := strings.TrimSpace(opts.Model)
	if defaultModel == "" && len(models) > 0 {
		defaultModel = models[0]
	}
	tok := config.ResolveSecret(cfg.Server.AuthToken)
	switch strings.ToLower(agentID) {
	case "codex":
		if tok == "" {
			tok = "rk-codex-local"
		}
		return syncCodex(cfg.Server.Listen, tok, defaultModel)
	case "pi":
		if tok == "" {
			tok = "rk-pi-local"
		}
		return syncPi(cfg.Server.Listen, tok, defaultModel, models, opts.Clean)
	case "claude", "claude-code":
		if tok == "" {
			tok = "rk-claude-local"
		}
		return syncClaude(cfg.Server.Listen, tok, defaultModel, strings.TrimSpace(opts.FastModel))
	case "opencode":
		if tok == "" {
			tok = "rk-opencode-local"
		}
		return syncOpenCode(cfg.Server.Listen, tok, defaultModel, models)
	case "gemini", "gemini-cli":
		if tok == "" {
			tok = "rk-gemini-local"
		}
		return syncGemini(cfg.Server.Listen, tok, defaultModel)
	default:
		return fmt.Errorf("unsupported agent %q (supported: codex, pi, claude, opencode, gemini)", agentID)
	}
}

func syncCodex(listen, token, defaultModel string) error {
	p := codexConfigPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := ensureBackup(p); err != nil {
		return err
	}
	rawBytes, _ := os.ReadFile(p)
	content := string(rawBytes)

	// 1. Update or prepend top-level model_provider & model
	content = upsertTopLevelTOMLKey(content, "model_provider", fmt.Sprintf("%q", "reef"))
	if defaultModel != "" {
		content = upsertTopLevelTOMLKey(content, "model", fmt.Sprintf("%q", defaultModel))
	}

	// 2. Remove any existing [model_providers.reef] block
	reBlock := regexp.MustCompile(`(?ms)\n?\[model_providers\.reef\]\n(?:[^\[].*\n?)*`)
	content = reBlock.ReplaceAllString(content, "\n")

	// 3. Append fresh [model_providers.reef] block
	reefBlock := fmt.Sprintf(`
[model_providers.reef]
name = "reef"
base_url = "http://%s/v1"
wire_api = "responses"
requires_openai_auth = false
http_headers = { "Authorization" = "Bearer %s", "X-Reef-Agent" = "codex" }
`, listen, token)

	content = strings.TrimRight(content, "\n") + "\n" + reefBlock
	return os.WriteFile(p, []byte(content), 0o600)
}

// upsertTopLevelTOMLKey replaces a top-level key before the first [section], or inserts it at top.
func upsertTopLevelTOMLKey(content, key, valueExpr string) string {
	lines := strings.Split(content, "\n")
	firstSection := len(lines)
	keyRe := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(key) + `\s*=`)
	for i, l := range lines {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "[") {
			firstSection = i
			break
		}
		if keyRe.MatchString(l) {
			lines[i] = fmt.Sprintf("%s = %s", key, valueExpr)
			return strings.Join(lines, "\n")
		}
	}
	newLine := fmt.Sprintf("%s = %s", key, valueExpr)
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:firstSection]...)
	out = append(out, newLine)
	out = append(out, lines[firstSection:]...)
	return strings.Join(out, "\n")
}

func syncPi(listen, token, defaultModel string, models []string, clean bool) error {
	mp := piModelsPath()
	sp := piSettingsPath()
	if err := os.MkdirAll(filepath.Dir(mp), 0o755); err != nil {
		return err
	}
	if err := ensureBackup(mp); err != nil {
		return err
	}
	if err := ensureBackup(sp); err != nil {
		return err
	}

	// 1. Update ~/.pi/agent/models.json
	modelsDoc := map[string]any{}
	if !clean {
		if data, err := os.ReadFile(mp); err == nil && len(data) > 0 {
			_ = json.Unmarshal(data, &modelsDoc)
		}
	}
	providersObj, _ := modelsDoc["providers"].(map[string]any)
	if providersObj == nil || clean {
		providersObj = map[string]any{}
	}

	modelEntries := make([]map[string]any, 0, len(models))
	for _, m := range models {
		modelEntries = append(modelEntries, map[string]any{"id": m})
	}
	if len(modelEntries) == 0 && defaultModel != "" {
		modelEntries = append(modelEntries, map[string]any{"id": defaultModel})
	}

	providersObj["reef"] = map[string]any{
		"baseUrl": fmt.Sprintf("http://%s/v1", listen),
		"apiKey":  token,
		"api":     "openai-completions",
		"models":  modelEntries,
	}
	modelsDoc["providers"] = providersObj
	mb, err := json.MarshalIndent(modelsDoc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(mp, mb, 0o600); err != nil {
		return err
	}

	// 2. Update ~/.pi/agent/settings.json (preserve all user preferences)
	settingsDoc := map[string]any{}
	if data, err := os.ReadFile(sp); err == nil && len(data) > 0 {
		_ = json.Unmarshal(data, &settingsDoc)
	}
	settingsDoc["defaultProvider"] = "reef"
	if defaultModel != "" {
		settingsDoc["defaultModel"] = defaultModel
	}
	if clean {
		settingsDoc["enabledModels"] = []string{"reef/*"}
	} else {
		var enabled []string
		hasReef := false
		if arr, ok := settingsDoc["enabledModels"].([]any); ok {
			for _, v := range arr {
				if s, ok := v.(string); ok {
					if s == "reef/*" {
						hasReef = true
					}
					enabled = append(enabled, s)
				}
			}
		}
		if !hasReef {
			enabled = append([]string{"reef/*"}, enabled...)
		}
		settingsDoc["enabledModels"] = enabled
	}
	sb, err := json.MarshalIndent(settingsDoc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(sp, sb, 0o600)
}

func syncClaude(listen, token, defaultModel, fastModel string) error {
	p := claudeSettingsPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := ensureBackup(p); err != nil {
		return err
	}
	doc := map[string]any{}
	if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
		_ = json.Unmarshal(data, &doc)
	}
	envObj, _ := doc["env"].(map[string]any)
	if envObj == nil {
		envObj = map[string]any{}
	}
	envObj["ANTHROPIC_BASE_URL"] = "http://" + listen
	envObj["ANTHROPIC_AUTH_TOKEN"] = token
	if defaultModel != "" {
		envObj["ANTHROPIC_MODEL"] = defaultModel
	}
	if fastModel != "" {
		envObj["ANTHROPIC_SMALL_FAST_MODEL"] = fastModel
	} else {
		delete(envObj, "ANTHROPIC_SMALL_FAST_MODEL")
	}
	doc["env"] = envObj
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}

func syncOpenCode(listen, token, defaultModel string, models []string) error {
	p := opencodeConfigPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := ensureBackup(p); err != nil {
		return err
	}
	doc := map[string]any{}
	if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
		_ = json.Unmarshal(data, &doc)
	}
	if _, ok := doc["$schema"]; !ok {
		doc["$schema"] = "https://opencode.ai/config.json"
	}
	providers, _ := doc["provider"].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
	}
	modelMap := map[string]any{}
	for _, m := range models {
		modelMap[m] = map[string]any{"name": m}
	}
	if len(modelMap) == 0 && defaultModel != "" {
		modelMap[defaultModel] = map[string]any{"name": defaultModel}
	}
	providers["reef"] = map[string]any{
		"npm":  "@ai-sdk/openai-compatible",
		"name": "reef",
		"options": map[string]any{
			"baseURL": fmt.Sprintf("http://%s/v1", listen),
			"apiKey":  token,
		},
		"models": modelMap,
	}
	doc["provider"] = providers
	if defaultModel != "" {
		doc["model"] = "reef/" + defaultModel
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}

func syncGemini(listen, token, defaultModel string) error {
	p := geminiEnvPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := ensureBackup(p); err != nil {
		return err
	}
	raw, _ := os.ReadFile(p)
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	updates := map[string]string{
		"GEMINI_API_BASE_URL": "http://" + listen,
		"GEMINI_API_KEY":      token,
	}
	if defaultModel != "" {
		updates["GEMINI_MODEL"] = defaultModel
	}
	seen := map[string]bool{}
	var out []string
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(trimmed, "#") {
			if k, _, ok := strings.Cut(trimmed, "="); ok {
				key := strings.TrimSpace(k)
				if v, match := updates[key]; match {
					out = append(out, fmt.Sprintf("%s=%s", key, v))
					seen[key] = true
					continue
				}
			}
		}
		out = append(out, l)
	}
	for _, key := range []string{"GEMINI_API_BASE_URL", "GEMINI_API_KEY", "GEMINI_MODEL"} {
		if v, ok := updates[key]; ok && !seen[key] {
			out = append(out, fmt.Sprintf("%s=%s", key, v))
		}
	}
	return os.WriteFile(p, []byte(strings.Join(out, "\n")+"\n"), 0o600)
}

func Restore(agentID string) error {
	restoreFile := func(p string) error {
		bp := backupPath(p)
		data, err := os.ReadFile(bp)
		if err != nil {
			return fmt.Errorf("no backup found at %s", bp)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return err
		}
		_ = os.Remove(bp)
		return nil
	}
	switch strings.ToLower(agentID) {
	case "codex":
		return restoreFile(codexConfigPath())
	case "pi":
		err1 := restoreFile(piModelsPath())
		err2 := restoreFile(piSettingsPath())
		if err1 != nil && err2 != nil {
			return err1
		}
		return nil
	case "claude", "claude-code":
		return restoreFile(claudeSettingsPath())
	case "opencode":
		return restoreFile(opencodeConfigPath())
	case "gemini", "gemini-cli":
		return restoreFile(geminiEnvPath())
	default:
		return fmt.Errorf("unsupported agent %q", agentID)
	}
}
