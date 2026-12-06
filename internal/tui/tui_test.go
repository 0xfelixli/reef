package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/0xfelixli/reef/internal/admin"
	"github.com/0xfelixli/reef/internal/agents"
	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/provider"
	"github.com/0xfelixli/reef/internal/router"
	"github.com/0xfelixli/reef/internal/store"
	tea "github.com/charmbracelet/bubbletea"
	zone "github.com/lrstanley/bubblezone"
)

func TestAllTabsRender(t *testing.T) {
	zone.NewGlobal()
	m := NewModel("127.0.0.1:8318", "/tmp/config.yaml", nil)
	m.online = true
	m.status = &admin.StatusResponse{
		Running:   true,
		Version:   "0.1.0-dev",
		Listen:    "127.0.0.1:8317",
		RouteMode: "auto",
		Budget:    config.BudgetConfig{DailyWarnUSD: 15, DailyLimitUSD: 30},
	}
	m.providers = []provider.Snapshot{
		{ID: "my-relay", Name: "Custom Relay", Type: "openai-compat", Enabled: true, State: provider.StateHealthy, Priority: 1, LastTTFTMs: 210, ModelAliases: map[string]string{"Axxx": "Axx"}},
	}
	m.agents = []agents.Status{
		{ID: "codex", Name: "Codex CLI", ConfigPath: "/Users/demo/.codex/config.toml", Installed: true, Connected: true, CurrentModel: "deepseek-chat"},
		{ID: "pi", Name: "Pi Agent", ConfigPath: "/Users/demo/.pi/agent/models.json", Installed: true, Connected: true, CurrentModel: "deepseek-chat"},
	}
	m.activeModels = []router.ModelEntry{
		{ID: "deepseek-chat", ProviderID: "my-relay", ProviderName: "Custom Relay"},
	}
	m.stats = &store.StatsSummary{
		Requests:      42,
		InputTokens:   120000,
		OutputTokens:  18000,
		TotalCostUSD:  0.63,
		AvgTTFTMs:     240,
		RecentBuckets: []int64{0, 2, 5, 1, 8, 3},
	}
	m.traffic = []store.RequestRecord{
		{ID: 1, Timestamp: time.Now(), Agent: "claude-code", Protocol: "anthropic", RequestedModel: "deepseek-chat", ProviderID: "my-relay", StatusCode: 200, TTFTMs: 210, LatencyMs: 1200, InputTokens: 5000, OutputTokens: 600, CostUSD: 0.024},
	}

	for _, tab := range []tabID{tabDashboard, tabProviders, tabAgents, tabTraffic, tabSettings} {
		m.tab = tab
		out := m.View()
		if !strings.Contains(out, "reef") {
			t.Fatalf("tab %d missing reef brand header", tab)
		}
	}

	// Verify provider edit form renders when opened
	m.tab = tabProviders
	m.form, _ = newProviderForm(&m.providers[0])
	formOut := m.View()
	if !strings.Contains(formOut, "EDIT PROVIDER") || !strings.Contains(formOut, "Display Name") {
		t.Fatalf("expected provider edit form to render in View(), got:\n%s", formOut)
	}
	if !strings.Contains(formOut, "Model Aliases") || !strings.Contains(formOut, "Axxx=Axx") {
		t.Fatalf("expected aliases to be prefilled in the form, got:\n%s", formOut)
	}

	m.form.open = false
	provOut := m.View()
	if !strings.Contains(provOut, "Aliases") || !strings.Contains(provOut, "Axxx=Axx") {
		t.Fatalf("expected alias line in provider detail, got:\n%s", provOut)
	}
}

func TestProviderFormAliasPicker(t *testing.T) {
	zone.NewGlobal()
	m := NewModel("127.0.0.1:8318", "/tmp/config.yaml", nil)
	m.width = 100
	m.height = 40
	m.tab = tabProviders

	snap := provider.Snapshot{
		ID:     "coding",
		Name:   "Coding",
		Type:   "openai-compat",
		Models: []string{"deepseek-v4.1-flash-1017-cobo"},
	}
	m.form, _ = newProviderForm(&snap)
	m.form.fetched = []string{"bge-m3:567m", "deepseek-v4.1-flash-1017-cobo", "gpt-6-luna"}

	// 1. Inline alias inside SELECT MODELS via Tab
	m.form.openPicker()
	m.form.pickCursor = 1 // deepseek-v4.1-flash-1017-cobo
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyTab})
	if !m.form.aliasEditing || m.form.aliasTarget != "deepseek-v4.1-flash-1017-cobo" {
		t.Fatalf("expected aliasEditing for deepseek-v4.1-flash-1017-cobo, got editing=%v target=%q", m.form.aliasEditing, m.form.aliasTarget)
	}
	m.form.aliasInput.SetValue("ds-flash")
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyEnter})
	if m.form.aliasEditing {
		t.Fatal("expected aliasEditing to close after Enter")
	}
	if got := m.form.modelAliases["deepseek-v4.1-flash-1017-cobo"]; got != "ds-flash" {
		t.Fatalf("expected alias ds-flash, got %q", got)
	}
	pickView := m.renderProviderForm()
	if !strings.Contains(pickView, "ds-flash") || !strings.Contains(pickView, "Tab alias") {
		t.Fatalf("expected inline alias and hint in SELECT MODELS view, got:\n%s", pickView)
	}

	// Setting an alias on an unselected model in SELECT MODELS auto-selects it
	m.form.pickCursor = 2 // gpt-6-luna
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyCtrlR})
	m.form.aliasInput.SetValue("luna")
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.form.selectedSet()["gpt-6-luna"] {
		t.Fatal("expected aliasing an unselected model in SELECT MODELS to auto-select it")
	}

	// Reject duplicate alias (case-insensitive)
	m.form.pickCursor = 0 // bge-m3:567m
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyTab})
	m.form.aliasInput.SetValue("LUNA")
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.form.aliasEditing {
		t.Fatal("expected duplicate alias to keep aliasEditing open")
	}
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyEsc})

	// Close SELECT MODELS back to main form
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyEsc})
	if m.form.pickMode {
		t.Fatal("expected pickMode to close on Esc")
	}

	// 2. Open dedicated MODEL ALIASES picker from fldAliases
	m.form.focus = fldAliases
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.form.aliasMode {
		t.Fatal("expected aliasMode to open when pressing Enter on fldAliases")
	}
	aliasView := m.renderProviderForm()
	if !strings.Contains(aliasView, "MODEL ALIASES") || !strings.Contains(aliasView, "ds-flash") || !strings.Contains(aliasView, "luna") {
		t.Fatalf("expected MODEL ALIASES view to render existing aliases, got:\n%s", aliasView)
	}

	// Clear highlighted alias with Ctrl+X
	m.form.aliasCursor = 0 // deepseek-v4.1-flash-1017-cobo
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyCtrlX})
	if _, ok := m.form.modelAliases["deepseek-v4.1-flash-1017-cobo"]; ok {
		t.Fatal("expected Ctrl+X to clear alias for highlighted model")
	}

	// Esc returns to main form
	m.handleFormKey(tea.KeyMsg{Type: tea.KeyEsc})
	if m.form.aliasMode {
		t.Fatal("expected aliasMode to close on Esc")
	}
}

func TestProvidersTabEnterOpensEditForm(t *testing.T) {
	zone.NewGlobal()
	m := NewModel("127.0.0.1:8318", "/tmp/config.yaml", nil)
	m.tab = tabProviders
	m.providers = []provider.Snapshot{
		{ID: "coding", Name: "Coding", Type: "openai-compat", Enabled: true},
	}

	m.handleProvidersKey("enter")
	if !m.form.open || !m.form.isEdit || m.form.editID != "coding" {
		t.Fatalf("expected Enter on Providers tab to open edit form for coding, got open=%v isEdit=%v editID=%q", m.form.open, m.form.isEdit, m.form.editID)
	}
}

func TestPadRightAndAgentPickerStaleModels(t *testing.T) {
	if got := padRight("● synced", 14); got != "● synced      " {
		t.Fatalf("padRight(● synced, 14) = %q", got)
	}
	if got := padRight("—", 12); got != "—           " {
		t.Fatalf("padRight(—, 12) = %q", got)
	}

	zone.NewGlobal()
	m := NewModel("127.0.0.1:8318", "/tmp/config.yaml", nil)
	m.tab = tabAgents
	m.agents = []agents.Status{
		{
			ID:           "pi",
			Name:         "Pi Agent",
			Connected:    true,
			CurrentModel: "redtm/deepseek-v4.1-flash-1017-cobo",
			SyncedModels: []string{"redtm/deepseek-v4.1-flash-1017-cobo", "coding/deepseek-v4.1-flash", "coding/gpt-6.2-sol"},
		},
	}
	m.activeModels = []router.ModelEntry{
		{ID: "coding/deepseek-v4.1-flash", ProviderID: "coding"},
		{ID: "coding/gpt-6.2-sol", ProviderID: "coding"},
	}

	m.handleAgentsKey("enter")
	if len(m.agentPickSel) != 2 {
		t.Fatalf("expected stale synced model to be filtered out, got %v", m.agentPickSel)
	}
	if m.agentPickDef != "coding/deepseek-v4.1-flash" {
		t.Fatalf("expected agentPickDef to fall back to active checked model, got %q", m.agentPickDef)
	}
}

func TestAgentsStaleBadgeAliasOriginAndTrafficRoute(t *testing.T) {
	zone.NewGlobal()
	m := NewModel("127.0.0.1:8318", "/tmp/config.yaml", nil)
	m.width = 110
	m.height = 40
	m.online = true
	m.agents = []agents.Status{
		{ID: "pi", Name: "Pi Agent", Connected: true, CurrentModel: "old/model", SyncedModels: []string{"old/model"}},
	}
	m.activeModels = []router.ModelEntry{
		{ID: "deepseek-flash", UpstreamModel: "deepseek-v4.1-flash-1017-cobo", ProviderID: "coding", IsAlias: true, Providers: []string{"coding"}},
		{ID: "shared-fast", UpstreamModel: "m1", ProviderID: "coding", IsAlias: true, Providers: []string{"coding", "redtm"}},
	}

	m.tab = tabAgents
	agentsOut := m.renderAgents()
	if !strings.Contains(agentsOut, "⚠ stale") || !strings.Contains(agentsOut, "mode: reef-only") {
		t.Fatalf("expected stale status and sync mode in Agents view, got:\n%s", agentsOut)
	}

	m.agentPickOpen = true
	m.agentPickSel = map[string]bool{"deepseek-flash": true}
	m.agentPickDef = "deepseek-flash"
	pickOut := m.renderAgentModelPicker()
	if !strings.Contains(pickOut, "alias ← deepseek-v4.1-flash-1017-cobo") || !strings.Contains(pickOut, "alias [coding,redtm]") {
		t.Fatalf("expected alias origin and failover badges in picker, got:\n%s", pickOut)
	}

	m.agentPickOpen = false
	m.tab = tabTraffic
	m.trafficDetail = true
	m.traffic = []store.RequestRecord{
		{ID: 7, Timestamp: time.Now(), Agent: "fx", Protocol: "openai-responses", RequestedModel: "deepseek-flash", ResolvedModel: "deepseek-v4.1-flash-1017-cobo", ProviderID: "coding", StatusCode: 200},
	}
	trafficOut := m.renderTraffic()
	if !strings.Contains(trafficOut, "deepseek-flash  →  coding/deepseek-v4.1-flash-1017-cobo") {
		t.Fatalf("expected resolved route line in Traffic detail, got:\n%s", trafficOut)
	}
}

func TestUnifiedShortcutsAndHelpOverlay(t *testing.T) {
	zone.NewGlobal()
	m := NewModel("127.0.0.1:8318", "/tmp/config.yaml", nil)
	m.online = true
	m.tab = tabDashboard

	// Tab / Shift+Tab cycle tabs
	m.handleKey(tea.KeyMsg{Type: tea.KeyTab})
	if m.tab != tabProviders {
		t.Fatalf("expected Tab to move to tabProviders, got %d", m.tab)
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyShiftTab})
	if m.tab != tabDashboard {
		t.Fatalf("expected Shift+Tab to move back to tabDashboard, got %d", m.tab)
	}

	// ? opens and closes help overlay
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	if !m.helpOpen || !strings.Contains(m.View(), "KEYBOARD SHORTCUTS") {
		t.Fatal("expected ? to open KEYBOARD SHORTCUTS overlay")
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if m.helpOpen {
		t.Fatal("expected Esc to close help overlay")
	}

	// Esc closes traffic detail
	m.tab = tabTraffic
	m.trafficDetail = true
	m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if m.trafficDetail {
		t.Fatal("expected Esc to close traffic detail")
	}

	// m toggles merge/reef-only on Agents tab
	m.tab = tabAgents
	m.agents = []agents.Status{{ID: "pi", Name: "Pi Agent"}}
	before := m.reefOnly
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	if m.reefOnly == before {
		t.Fatal("expected m to toggle reefOnly on Agents tab")
	}
}
