package agents

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/0xfelixli/reef/internal/config"
)

type Status struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	ConfigPath   string   `json:"config_path"`
	Installed    bool     `json:"installed"`
	Connected    bool     `json:"connected"`
	Drifted      bool     `json:"drifted,omitempty"`
	CleanMode    bool     `json:"clean_mode,omitempty"`
	CurrentModel string   `json:"current_model,omitempty"`
	FastModel    string   `json:"fast_model,omitempty"`
	ModelCount   int      `json:"model_count"`
	SyncedModels []string `json:"synced_models,omitempty"`
	HasBackup    bool     `json:"has_backup"`
}

type SyncOptions struct {
	Model     string
	FastModel string
	Models    []string // Optional explicit subset of models for multi-model agents
	Clean     bool     // Multi-provider agents (pi/omp/opencode/fx): keep only reef provider
}

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func codexConfigPath() string    { return filepath.Join(homeDir(), ".codex", "config.toml") }
func piModelsPath() string       { return filepath.Join(homeDir(), ".pi", "agent", "models.json") }
func piSettingsPath() string     { return filepath.Join(homeDir(), ".pi", "agent", "settings.json") }
func claudeSettingsPath() string { return filepath.Join(homeDir(), ".claude", "settings.json") }
func opencodeConfigPath() string {
	return filepath.Join(homeDir(), ".config", "opencode", "opencode.json")
}
func geminiEnvPath() string  { return filepath.Join(homeDir(), ".gemini", ".env") }
func fxSettingsPath() string { return filepath.Join(homeDir(), ".fx", "settings.json") }
func ompModelsPath() string  { return filepath.Join(homeDir(), ".omp", "agent", "models.yml") }
func ompConfigPath() string  { return filepath.Join(homeDir(), ".omp", "agent", "config.yml") }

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

func writeFileAtomic(p string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(p)
	tmp, err := os.CreateTemp(dir, ".reef-sync-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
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
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	baseURL := "http://" + cfg.Server.Listen
	statuses := []Status{
		inspectCodex(baseURL),
		inspectPi(baseURL),
		inspectOmp(baseURL),
		inspectFx(baseURL),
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
				Models  []struct {
					ID string `json:"id"`
				} `json:"models"`
			} `json:"providers"`
		}
		if json.Unmarshal(data, &m) == nil {
			if rp, ok := m.Providers["reef"]; ok {
				if strings.HasPrefix(rp.BaseURL, baseURL) {
					st.Connected = true
					st.ModelCount = len(rp.Models)
					for _, mdl := range rp.Models {
						if mdl.ID != "" {
							st.SyncedModels = append(st.SyncedModels, mdl.ID)
						}
					}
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
				if first, _ := arr[0].(string); first == "reef/**" || first == "reef/*" {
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
				st.CleanMode = len(doc.Provider) == 1
				st.ModelCount = len(rp.Models)
				for id := range rp.Models {
					st.SyncedModels = append(st.SyncedModels, id)
				}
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

func inspectFx(baseURL string) Status {
	p := fxSettingsPath()
	st := Status{
		ID:         "fx",
		Name:       "fx",
		ConfigPath: p,
		Installed:  dirExists(filepath.Dir(p)),
		HasBackup:  fileExists(backupPath(p)),
	}
	if data, err := os.ReadFile(p); err == nil {
		var doc struct {
			Provider  string            `json:"provider"`
			Models    map[string]string `json:"models"`
			Providers map[string]struct {
				BaseURL       string         `json:"base_url"`
				ModelMetadata map[string]any `json:"model_metadata"`
			} `json:"providers"`
		}
		if json.Unmarshal(data, &doc) == nil {
			if rp, ok := doc.Providers["reef"]; ok && strings.HasPrefix(rp.BaseURL, baseURL) && doc.Provider == "reef" {
				st.Connected = true
				st.CleanMode = len(doc.Providers) == 1
				for m := range rp.ModelMetadata {
					st.SyncedModels = append(st.SyncedModels, m)
				}
				st.ModelCount = len(st.SyncedModels)
			}
			if doc.Provider != "" && doc.Models != nil {
				st.CurrentModel = doc.Models[doc.Provider]
			}
		}
	}
	return st
}

func inspectOmp(baseURL string) Status {
	mp := ompModelsPath()
	cp := ompConfigPath()
	st := Status{
		ID:         "omp",
		Name:       "OMP",
		ConfigPath: mp,
		Installed:  dirExists(filepath.Dir(mp)),
		HasBackup:  fileExists(backupPath(mp)) || fileExists(backupPath(cp)),
	}
	if data, err := os.ReadFile(mp); err == nil {
		var m struct {
			Providers map[string]struct {
				BaseURL string `yaml:"baseUrl"`
				Models  []struct {
					ID string `yaml:"id"`
				} `yaml:"models"`
			} `yaml:"providers"`
		}
		if yaml.Unmarshal(data, &m) == nil {
			if rp, ok := m.Providers["reef"]; ok && strings.HasPrefix(rp.BaseURL, baseURL) {
				st.Connected = true
				st.CleanMode = len(m.Providers) == 1
				st.ModelCount = len(rp.Models)
				for _, mdl := range rp.Models {
					if mdl.ID != "" {
						st.SyncedModels = append(st.SyncedModels, mdl.ID)
					}
				}
			}
		}
	}
	if data, err := os.ReadFile(cp); err == nil {
		var c struct {
			ModelRoles map[string]string `yaml:"modelRoles"`
		}
		if yaml.Unmarshal(data, &c) == nil {
			if def := strings.TrimSpace(c.ModelRoles["default"]); def != "" {
				if strings.HasPrefix(def, "reef/") {
					st.CurrentModel = strings.TrimPrefix(def, "reef/")
				} else {
					st.CurrentModel = def
					st.Connected = false
				}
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
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	agentID = CanonicalID(agentID)
	targetModels := models
	if len(opts.Models) > 0 {
		targetModels = opts.Models
	}
	targetModels = normalizeModelList(targetModels)
	defaultModel := strings.TrimSpace(opts.Model)
	if defaultModel == "" && len(targetModels) > 0 {
		defaultModel = targetModels[0]
	}
	// Ensure defaultModel is included in targetModels when syncing a custom subset
	if defaultModel != "" && len(opts.Models) > 0 {
		found := false
		for _, m := range targetModels {
			if m == defaultModel {
				found = true
				break
			}
		}
		if !found {
			targetModels = append([]string{defaultModel}, targetModels...)
		}
	}
	tok := config.ResolveSecret(cfg.Server.AuthToken)
	switch agentID {
	case "codex":
		if tok == "" {
			tok = "rk-codex-local"
		}
		return syncCodex(cfg.Server.Listen, tok, defaultModel)
	case "pi":
		if tok == "" {
			tok = "rk-pi-local"
		}
		return syncPi(cfg.Server.Listen, tok, defaultModel, targetModels, opts.Clean)
	case "omp":
		if tok == "" {
			tok = "rk-omp-local"
		}
		return syncOmp(cfg.Server.Listen, tok, defaultModel, targetModels, opts.Clean)
	case "claude":
		if tok == "" {
			tok = "rk-claude-local"
		}
		return syncClaude(cfg.Server.Listen, tok, defaultModel, strings.TrimSpace(opts.FastModel))
	case "opencode":
		if tok == "" {
			tok = "rk-opencode-local"
		}
		return syncOpenCode(cfg.Server.Listen, tok, defaultModel, targetModels, opts.Clean)
	case "gemini":
		if tok == "" {
			tok = "rk-gemini-local"
		}
		return syncGemini(cfg.Server.Listen, tok, defaultModel)
	case "fx":
		hasAuth := strings.TrimSpace(config.ResolveSecret(cfg.Server.AuthToken)) != ""
		return syncFx(cfg.Server.Listen, hasAuth, defaultModel, targetModels, opts.Clean)
	default:
		return fmt.Errorf("unsupported agent %q (supported: codex, pi, omp, fx, claude, opencode, gemini)", agentID)
	}
}

// CanonicalID collapses CLI and product aliases into one agent identifier.
func CanonicalID(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude", "claude-code":
		return "claude"
	case "gemini", "gemini-cli":
		return "gemini"
	case "omp", "oh-my-pi":
		return "omp"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func normalizeModelList(models []string) []string {
	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		if _, ok := seen[model]; ok {
			continue
		}
		seen[model] = struct{}{}
		out = append(out, model)
	}
	return out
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
	return writeFileAtomic(p, []byte(content), 0o600)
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
		modelEntries = append(modelEntries, map[string]any{"id": m, "reasoning": true})
	}
	if len(modelEntries) == 0 && defaultModel != "" {
		modelEntries = append(modelEntries, map[string]any{"id": defaultModel, "reasoning": true})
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
	if err := writeFileAtomic(mp, mb, 0o600); err != nil {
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
		settingsDoc["enabledModels"] = []string{"reef/**"}
	} else {
		var enabled []string
		hasReef := false
		if arr, ok := settingsDoc["enabledModels"].([]any); ok {
			for _, v := range arr {
				if s, ok := v.(string); ok {
					if s == "reef/*" || s == "reef/**" {
						if !hasReef {
							enabled = append(enabled, "reef/**")
							hasReef = true
						}
						continue
					}
					enabled = append(enabled, s)
				}
			}
		}
		if !hasReef {
			enabled = append([]string{"reef/**"}, enabled...)
		}
		settingsDoc["enabledModels"] = enabled
	}
	sb, err := json.MarshalIndent(settingsDoc, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(sp, sb, 0o600)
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
	return writeFileAtomic(p, b, 0o600)
}

func syncOpenCode(listen, token, defaultModel string, models []string, clean bool) error {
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
	if providers == nil || clean {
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
	return writeFileAtomic(p, b, 0o600)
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
	return writeFileAtomic(p, []byte(strings.Join(out, "\n")+"\n"), 0o600)
}

func syncFx(listen string, hasAuth bool, defaultModel string, models []string, clean bool) error {
	p := fxSettingsPath()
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
	providers, _ := doc["providers"].(map[string]any)
	var existingMeta map[string]any
	if existingReef, ok := providers["reef"].(map[string]any); ok {
		existingMeta, _ = existingReef["model_metadata"].(map[string]any)
	}
	if providers == nil || clean {
		providers = map[string]any{}
	}
	authObj := map[string]any{"type": "none"}
	if hasAuth {
		authObj = map[string]any{"type": "bearer", "env": "REEF_AUTH_TOKEN"}
	}
	buildFxMeta := func(model string) map[string]any {
		entry := map[string]any{}
		if prev, ok := existingMeta[model].(map[string]any); ok {
			for k, v := range prev {
				entry[k] = v
			}
		}
		if _, ok := entry["supports_tool_use"]; !ok {
			entry["supports_tool_use"] = true
		}
		if _, ok := entry["supports_vision"]; !ok {
			entry["supports_vision"] = true
		}
		if _, ok := entry["reasoning_efforts"].(map[string]any); !ok {
			entry["reasoning_efforts"] = map[string]any{
				"low":    map[string]any{"reasoning": map[string]any{"effort": "low"}},
				"medium": map[string]any{"reasoning": map[string]any{"effort": "medium"}},
				"high":   map[string]any{"reasoning": map[string]any{"effort": "high"}},
			}
		}
		return entry
	}
	meta := map[string]any{}
	for _, m := range models {
		meta[m] = buildFxMeta(m)
	}
	if len(meta) == 0 && defaultModel != "" {
		meta[defaultModel] = buildFxMeta(defaultModel)
	}
	providers["reef"] = map[string]any{
		"protocol":       "openai-responses",
		"base_url":       fmt.Sprintf("http://%s/v1", listen),
		"auth":           authObj,
		"fetch_models":   true,
		"model_metadata": meta,
	}
	doc["providers"] = providers

	modelsMap, _ := doc["models"].(map[string]any)
	if modelsMap == nil {
		modelsMap = map[string]any{}
	}
	if defaultModel != "" {
		modelsMap["reef"] = defaultModel
	}
	doc["models"] = modelsMap
	doc["provider"] = "reef"

	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, append(b, '\n'), 0o600)
}

func syncOmp(listen, token, defaultModel string, models []string, clean bool) error {
	mp := ompModelsPath()
	cp := ompConfigPath()
	if err := os.MkdirAll(filepath.Dir(mp), 0o755); err != nil {
		return err
	}
	if err := ensureBackup(mp); err != nil {
		return err
	}
	if err := ensureBackup(cp); err != nil {
		return err
	}

	// 1. Update ~/.omp/agent/models.yml
	modelsDoc := map[string]any{}
	if !clean {
		if data, err := os.ReadFile(mp); err == nil && len(data) > 0 {
			_ = yaml.Unmarshal(data, &modelsDoc)
		}
	}
	providersObj, _ := modelsDoc["providers"].(map[string]any)
	if providersObj == nil || clean {
		providersObj = map[string]any{}
	}
	entries := make([]map[string]any, 0, len(models))
	for _, m := range models {
		entries = append(entries, map[string]any{
			"id":            m,
			"name":          m,
			"api":           "openai-completions",
			"input":         []string{"text", "image"},
			"reasoning":     true,
			"contextWindow": 128000,
			"maxTokens":     8192,
		})
	}
	if len(entries) == 0 && defaultModel != "" {
		entries = append(entries, map[string]any{
			"id":            defaultModel,
			"name":          defaultModel,
			"api":           "openai-completions",
			"input":         []string{"text", "image"},
			"reasoning":     true,
			"contextWindow": 128000,
			"maxTokens":     8192,
		})
	}
	providersObj["reef"] = map[string]any{
		"baseUrl": fmt.Sprintf("http://%s/v1", listen),
		"apiKey":  token,
		"models":  entries,
	}
	modelsDoc["providers"] = providersObj
	mb, err := yaml.Marshal(modelsDoc)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(mp, mb, 0o600); err != nil {
		return err
	}

	// 2. Update ~/.omp/agent/config.yml (preserve theme, composer, dev, etc.)
	cfgDoc := map[string]any{}
	if data, err := os.ReadFile(cp); err == nil && len(data) > 0 {
		_ = yaml.Unmarshal(data, &cfgDoc)
	}
	roles, _ := cfgDoc["modelRoles"].(map[string]any)
	if roles == nil {
		roles = map[string]any{}
	}
	if defaultModel != "" {
		roles["default"] = "reef/" + defaultModel
	}
	cfgDoc["modelRoles"] = roles
	cb, err := yaml.Marshal(cfgDoc)
	if err != nil {
		return err
	}
	return writeFileAtomic(cp, cb, 0o600)
}

// PropagateModelAliases re-syncs already-connected agents whose CurrentModel,
// FastModel, or SyncedModels still reference an old upstream model name or a
// previous alias after provider aliases change. Returns IDs of updated agents.
func PropagateModelAliases(prevCfg, nextCfg *config.Config, activeModels []string) []string {
	if nextCfg == nil {
		return nil
	}
	rename := buildAliasRenameMap(prevCfg, nextCfg)
	if len(rename) == 0 {
		return nil
	}
	var updated []string
	for _, st := range ListStatus(nextCfg) {
		if !st.Connected {
			continue
		}
		changed := false
		nextModel := st.CurrentModel
		if mapped, ok := rename[nextModel]; ok && mapped != nextModel {
			nextModel = mapped
			changed = true
		}
		nextFast := st.FastModel
		if mapped, ok := rename[nextFast]; ok && mapped != nextFast {
			nextFast = mapped
			changed = true
		}
		var nextModels []string
		if len(st.SyncedModels) > 0 {
			seen := make(map[string]bool, len(st.SyncedModels))
			for _, m := range st.SyncedModels {
				target := m
				if mapped, ok := rename[m]; ok && mapped != m {
					target = mapped
					changed = true
				}
				if target != "" && !seen[target] {
					seen[target] = true
					nextModels = append(nextModels, target)
				}
			}
		}
		if !changed {
			continue
		}
		if err := SyncWithOptions(st.ID, SyncOptions{
			Model:     nextModel,
			FastModel: nextFast,
			Models:    nextModels,
			Clean:     st.CleanMode,
		}, nextCfg, activeModels); err == nil {
			updated = append(updated, st.ID)
		}
	}
	return updated
}

func buildAliasRenameMap(prevCfg, nextCfg *config.Config) map[string]string {
	rename := map[string]string{}
	bare := map[string]string{}
	bareAmbiguous := map[string]bool{}

	nextByID := make(map[string]config.ProviderConfig, len(nextCfg.Providers))
	for _, p := range nextCfg.Providers {
		nextByID[p.ID] = p
		for up, al := range p.ModelAliases {
			up = strings.TrimSpace(up)
			al = strings.TrimSpace(al)
			if up == "" || al == "" || up == al {
				continue
			}
			qualified := p.ID + "/" + al
			rename[p.ID+"/"+up] = qualified
			if prev, ok := bare[up]; ok && prev != qualified {
				bareAmbiguous[up] = true
			} else {
				bare[up] = qualified
			}
		}
	}
	for up, target := range bare {
		if !bareAmbiguous[up] {
			if _, exists := rename[up]; !exists {
				rename[up] = target
			}
		}
	}

	if prevCfg != nil {
		for _, prevP := range prevCfg.Providers {
			nextP, exists := nextByID[prevP.ID]
			if !exists {
				continue
			}
			for up, oldAl := range prevP.ModelAliases {
				up = strings.TrimSpace(up)
				oldAl = strings.TrimSpace(oldAl)
				if up == "" || oldAl == "" {
					continue
				}
				newAl := strings.TrimSpace(nextP.ModelAliases[up])
				target := nextP.ID + "/" + up
				if newAl != "" {
					target = nextP.ID + "/" + newAl
				}
				oldQualified := prevP.ID + "/" + oldAl
				if target != oldQualified {
					rename[oldQualified] = target
				}
				if target != oldAl {
					rename[oldAl] = target
				}
			}
		}
	}
	return rename
}

func Restore(agentID string) error {
	restoreFile := func(p string) error {
		bp := backupPath(p)
		data, err := os.ReadFile(bp)
		if err != nil {
			return fmt.Errorf("no backup found at %s", bp)
		}
		if err := writeFileAtomic(p, data, 0o600); err != nil {
			return err
		}
		_ = os.Remove(bp)
		return nil
	}
	agentID = CanonicalID(agentID)
	switch agentID {
	case "codex":
		return restoreFile(codexConfigPath())
	case "pi":
		err1 := restoreFile(piModelsPath())
		err2 := restoreFile(piSettingsPath())
		if err1 != nil && err2 != nil {
			return err1
		}
		return nil
	case "omp":
		err1 := restoreFile(ompModelsPath())
		err2 := restoreFile(ompConfigPath())
		if err1 != nil && err2 != nil {
			return err1
		}
		return nil
	case "claude":
		return restoreFile(claudeSettingsPath())
	case "opencode":
		return restoreFile(opencodeConfigPath())
	case "gemini":
		return restoreFile(geminiEnvPath())
	case "fx":
		return restoreFile(fxSettingsPath())
	default:
		return fmt.Errorf("unsupported agent %q", agentID)
	}
}
