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
