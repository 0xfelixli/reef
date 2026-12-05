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
		{ID: "my-relay", Name: "Custom Relay", Type: "openai-compat", Enabled: true, State: provider.StateHealthy, Priority: 1, LastTTFTMs: 210},
	}
	m.agents = []agents.Status{
		{ID: "codex", Name: "Codex CLI", ConfigPath: "/Users/demo/.codex/config.toml", Installed: true, Connected: true, CurrentModel: "deepseek-chat"},
		{ID: "pi", Name: "Pi Agent", ConfigPath: "/Users/demo/.pi/agent/models.json", Installed: true, Connected: true, CurrentModel: "deepseek-chat"},
	}
	m.activeModels = []router.ModelEntry{
		{ID: "deepseek-chat", ProviderID: "my-relay", ProviderName: "Custom Relay"},
	}
	m.syncAgentModelIndices()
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
}
