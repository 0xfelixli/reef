package agents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xfelixli/reef/internal/config"
)

func TestCanonicalID(t *testing.T) {
	tests := map[string]string{
		" Claude-Code ": "claude",
		"gemini-cli":    "gemini",
		"oh-my-pi":      "omp",
		"codex":         "codex",
	}
	for input, want := range tests {
		if got := CanonicalID(input); got != want {
			t.Fatalf("CanonicalID(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSyncAndRestoreCodexAndPi(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	// Seed existing Codex config with user sections
	codexDir := filepath.Join(tmp, ".codex")
	_ = os.MkdirAll(codexDir, 0o755)
	origCodex := `model_provider = "OpenAI"
model = "gpt-4.1"

[projects."/tmp/demo"]
trust_level = "trusted"

[mcp_servers.demo]
command = "/usr/local/bin/demo-mcp"
`
	_ = os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(origCodex), 0o600)

	// Seed existing Pi Agent config
	piDir := filepath.Join(tmp, ".pi", "agent")
	_ = os.MkdirAll(piDir, 0o755)
	_ = os.WriteFile(filepath.Join(piDir, "models.json"), []byte(`{"providers":{"old":{"baseUrl":"http://127.0.0.1:8181/v1"}}}`), 0o600)
	_ = os.WriteFile(filepath.Join(piDir, "settings.json"), []byte(`{"theme":"system","defaultProvider":"old","defaultModel":"old-m"}`), 0o600)

	cfg := config.DefaultConfig()
	models := []string{"claude-sonnet-4-6", "deepseek-chat"}

	// Sync Codex
	if err := Sync("codex", "deepseek-chat", cfg, models); err != nil {
		t.Fatalf("sync codex: %v", err)
	}
	gotCodex, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	sCodex := string(gotCodex)
	if !strings.Contains(sCodex, `model_provider = "reef"`) || !strings.Contains(sCodex, `model = "deepseek-chat"`) {
		t.Fatalf("codex config missing reef provider/model:\n%s", sCodex)
	}
	if !strings.Contains(sCodex, `[mcp_servers.demo]`) {
		t.Fatalf("codex sync lost existing sections:\n%s", sCodex)
	}

	// Sync Pi
	if err := Sync("pi", "claude-sonnet-4-6", cfg, models); err != nil {
		t.Fatalf("sync pi: %v", err)
	}
	var piModels map[string]any
	mb, _ := os.ReadFile(filepath.Join(piDir, "models.json"))
	if err := json.Unmarshal(mb, &piModels); err != nil {
		t.Fatalf("invalid pi models.json: %v", err)
	}
	provs := piModels["providers"].(map[string]any)
	if _, ok := provs["reef"]; !ok {
		t.Fatalf("pi models.json missing reef provider")
	}
	if _, ok := provs["old"]; !ok {
		t.Fatalf("pi models.json lost existing provider")
	}

	// Verify ListStatus reports both connected
	statuses := ListStatus(cfg)
	for _, st := range statuses {
		if (st.ID == "codex" || st.ID == "pi") && !st.Connected {
			t.Fatalf("expected %s to report connected: %+v", st.ID, st)
		}
	}

	// Restore Codex
	if err := Restore("codex"); err != nil {
		t.Fatalf("restore codex: %v", err)
	}
	restored, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	if string(restored) != origCodex {
		t.Fatalf("restored codex mismatch")
	}

	// Sync OpenCode, Gemini CLI & Felix (fx)
	if err := Sync("opencode", "deepseek-chat", cfg, models); err != nil {
		t.Fatalf("sync opencode: %v", err)
	}
	if err := Sync("gemini", "gemini-2.5-flash", cfg, models); err != nil {
		t.Fatalf("sync gemini: %v", err)
	}
	if err := Sync("fx", "deepseek-chat", cfg, models); err != nil {
		t.Fatalf("sync fx: %v", err)
	}
	if err := SyncWithOptions("omp", SyncOptions{Model: "deepseek-chat", Models: []string{"deepseek-chat"}}, cfg, models); err != nil {
		t.Fatalf("sync omp: %v", err)
	}
	statuses = ListStatus(cfg)
	for _, st := range statuses {
		if (st.ID == "opencode" || st.ID == "gemini" || st.ID == "fx" || st.ID == "omp") && !st.Connected {
			t.Fatalf("expected %s to report connected: %+v", st.ID, st)
		}
		if st.ID == "omp" && st.ModelCount != 1 {
			t.Fatalf("expected omp to sync only 1 explicitly selected model, got %d", st.ModelCount)
		}
	}

	// Simulate external config overwrite -> drift detection
	_ = os.WriteFile(filepath.Join(tmp, ".gemini", ".env.bak-reef"), []byte("GEMINI_API_KEY=old\n"), 0o600)
	_ = os.WriteFile(filepath.Join(tmp, ".gemini", ".env"), []byte("GEMINI_API_BASE_URL=https://other.example.com\n"), 0o600)
	statuses = ListStatus(cfg)
	for _, st := range statuses {
		if st.ID == "gemini" && !st.Drifted {
			t.Fatalf("expected gemini to report drifted=true after external overwrite: %+v", st)
		}
	}
}

func TestCleanModeAcrossMultiProviderAgents(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	// Seed existing external providers in fx and opencode
	fxDir := filepath.Join(tmp, ".fx")
	_ = os.MkdirAll(fxDir, 0o755)
	_ = os.WriteFile(filepath.Join(fxDir, "settings.json"), []byte(`{"providers":{"openrouter":{"base_url":"https://openrouter.ai/api/v1"}}}`), 0o600)

	ocDir := filepath.Join(tmp, ".config", "opencode")
	_ = os.MkdirAll(ocDir, 0o755)
	_ = os.WriteFile(filepath.Join(ocDir, "opencode.json"), []byte(`{"provider":{"custom":{"options":{"baseURL":"https://example.com/v1"}}}}`), 0o600)

	cfg := config.DefaultConfig()
	models := []string{"coding/gpt-6.2-sol"}

	// Merge mode preserves existing providers
	if err := SyncWithOptions("fx", SyncOptions{Model: "coding/gpt-6.2-sol", Clean: false}, cfg, models); err != nil {
		t.Fatalf("fx merge sync: %v", err)
	}
	if err := SyncWithOptions("opencode", SyncOptions{Model: "coding/gpt-6.2-sol", Clean: false}, cfg, models); err != nil {
		t.Fatalf("opencode merge sync: %v", err)
	}
	for _, st := range ListStatus(cfg) {
		if (st.ID == "fx" || st.ID == "opencode") && st.CleanMode {
			t.Fatalf("expected %s CleanMode=false in merge mode", st.ID)
		}
	}

	// Clean (reef-only) mode keeps only reef provider
	if err := SyncWithOptions("fx", SyncOptions{Model: "coding/gpt-6.2-sol", Clean: true}, cfg, models); err != nil {
		t.Fatalf("fx clean sync: %v", err)
	}
	if err := SyncWithOptions("opencode", SyncOptions{Model: "coding/gpt-6.2-sol", Clean: true}, cfg, models); err != nil {
		t.Fatalf("opencode clean sync: %v", err)
	}
	for _, st := range ListStatus(cfg) {
		if (st.ID == "fx" || st.ID == "opencode") && !st.CleanMode {
			t.Fatalf("expected %s CleanMode=true in reef-only mode", st.ID)
		}
	}

	// Verify fx uses openai-responses and sets default vision + reasoning_efforts metadata
	rawFx, err := os.ReadFile(filepath.Join(fxDir, "settings.json"))
	if err != nil {
		t.Fatalf("read fx settings: %v", err)
	}
	var fxDoc map[string]any
	if err := json.Unmarshal(rawFx, &fxDoc); err != nil {
		t.Fatalf("parse fx settings: %v", err)
	}
	reefProv := fxDoc["providers"].(map[string]any)["reef"].(map[string]any)
	if reefProv["protocol"] != "openai-responses" {
		t.Fatalf("expected fx protocol=openai-responses, got %v", reefProv["protocol"])
	}
	mdlMeta := reefProv["model_metadata"].(map[string]any)["coding/gpt-6.2-sol"].(map[string]any)
	if mdlMeta["supports_vision"] != true || mdlMeta["supports_tool_use"] != true {
		t.Fatalf("expected supports_vision and supports_tool_use=true, got %+v", mdlMeta)
	}
	efforts, _ := mdlMeta["reasoning_efforts"].(map[string]any)
	if len(efforts) != 3 {
		t.Fatalf("expected 3 default reasoning_efforts entries, got %+v", mdlMeta["reasoning_efforts"])
	}

	// Verify re-sync preserves user-customized model_metadata fields
	efforts["xhigh"] = map[string]any{"reasoning": map[string]any{"effort": "xhigh"}}
	mdlMeta["reasoning_efforts"] = efforts
	mdlMeta["context_window"] = 200000
	patched, _ := json.MarshalIndent(fxDoc, "", "  ")
	_ = os.WriteFile(filepath.Join(fxDir, "settings.json"), patched, 0o600)

	if err := SyncWithOptions("fx", SyncOptions{Model: "coding/gpt-6.2-sol", Clean: true}, cfg, models); err != nil {
		t.Fatalf("fx re-sync: %v", err)
	}
	rawFx2, _ := os.ReadFile(filepath.Join(fxDir, "settings.json"))
	var fxDoc2 map[string]any
	_ = json.Unmarshal(rawFx2, &fxDoc2)
	mdlMeta2 := fxDoc2["providers"].(map[string]any)["reef"].(map[string]any)["model_metadata"].(map[string]any)["coding/gpt-6.2-sol"].(map[string]any)
	if len(mdlMeta2["reasoning_efforts"].(map[string]any)) != 4 || mdlMeta2["context_window"].(float64) != 200000 {
		t.Fatalf("expected user-customized model_metadata to be preserved, got %+v", mdlMeta2)
	}
}

func TestPropagateModelAliasesUpdatesConnectedAgents(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	prevCfg := config.DefaultConfig()
	prevCfg.Providers = []config.ProviderConfig{
		{ID: "coding", Type: "openai-compat", APIKey: "sk-1", Enabled: true, Models: []string{"deepseek-v4.1-flash-1017-cobo", "gpt-6.2-sol"}},
	}

	// Sync pi and omp before alias exists
	if err := SyncWithOptions("pi", SyncOptions{Model: "coding/deepseek-v4.1-flash-1017-cobo", Models: []string{"coding/deepseek-v4.1-flash-1017-cobo", "coding/gpt-6.2-sol"}}, prevCfg, nil); err != nil {
		t.Fatalf("sync pi: %v", err)
	}
	if err := SyncWithOptions("omp", SyncOptions{Model: "deepseek-v4.1-flash-1017-cobo", Models: []string{"deepseek-v4.1-flash-1017-cobo", "coding/gpt-6.2-sol"}}, prevCfg, nil); err != nil {
		t.Fatalf("sync omp: %v", err)
	}

	nextCfg := config.DefaultConfig()
	nextCfg.Providers = []config.ProviderConfig{
		{
			ID:           "coding",
			Type:         "openai-compat",
			APIKey:       "sk-1",
			Enabled:      true,
			Models:       []string{"deepseek-v4.1-flash-1017-cobo", "gpt-6.2-sol"},
			ModelAliases: map[string]string{"deepseek-v4.1-flash-1017-cobo": "deepseek-v4.1-flash"},
		},
	}

	updated := PropagateModelAliases(prevCfg, nextCfg, []string{"coding/deepseek-v4.1-flash", "coding/gpt-6.2-sol"})
	if len(updated) != 2 {
		t.Fatalf("expected pi and omp to be updated, got %v", updated)
	}
	for _, st := range ListStatus(nextCfg) {
		if st.ID == "pi" || st.ID == "omp" {
			if st.CurrentModel != "coding/deepseek-v4.1-flash" {
				t.Fatalf("expected %s CurrentModel=coding/deepseek-v4.1-flash, got %q", st.ID, st.CurrentModel)
			}
		}
	}
}
