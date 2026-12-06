package router

import (
	"testing"

	"github.com/0xfelixli/reef/internal/config"
)

func TestModelAliasExposureAndResolution(t *testing.T) {
	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{
				ID:       "my-relay",
				Name:     "Custom Relay",
				Type:     "openai-compat",
				APIKey:   "sk-real-key",
				Enabled:  true,
				Priority: 1,
				Models:   []string{"upstream-deepseek-v3-2025", "vendor/claude-sonnet-4-6"},
				ModelAliases: map[string]string{
					"upstream-deepseek-v3-2025": "deepseek-flash",
					"vendor/claude-sonnet-4-6":  "claude-sonnet",
				},
			},
			{
				ID:       "empty-key-provider",
				Type:     "openai",
				APIKey:   "",
				Enabled:  true,
				Priority: 2,
				Models:   []string{"gpt-ghost"},
			},
		},
	}
	cfg.Normalize()

	rt := New(cfg, nil)
	active := rt.ListActiveModels()
	if len(active) != 2 {
		t.Fatalf("expected 2 active models (excluding empty-key provider), got %d: %+v", len(active), active)
	}
	if active[0].ID != "my-relay/claude-sonnet" || active[1].ID != "my-relay/deepseek-flash" {
		t.Fatalf("expected provider-qualified alias IDs, got %+v", active)
	}

	cands := rt.Resolve("pi", "deepseek-flash")
	if len(cands) == 0 {
		t.Fatalf("expected candidate for alias deepseek-flash")
	}
	if cands[0].UpstreamModel != "upstream-deepseek-v3-2025" {
		t.Fatalf("expected upstream upstream-deepseek-v3-2025, got %s", cands[0].UpstreamModel)
	}

	directCands := rt.Resolve("pi", "my-relay/deepseek-flash")
	if len(directCands) != 1 || directCands[0].Provider.ID != "my-relay" || directCands[0].UpstreamModel != "upstream-deepseek-v3-2025" {
		t.Fatalf("expected direct candidate for my-relay/deepseek-flash, got %+v", directCands)
	}

	// Uncredentialed provider should not be returned by Resolve
	ghostCands := rt.Resolve("pi", "gpt-ghost")
	for _, c := range ghostCands {
		if c.Provider.ID == "empty-key-provider" {
			t.Fatalf("expected uncredentialed provider to be skipped, got %+v", c)
		}
	}
}

func TestWeightedRoundRobin(t *testing.T) {
	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{ID: "p1", Type: "openai-compat", APIKey: "k1", Enabled: true, Priority: 1},
			{ID: "p2", Type: "openai-compat", APIKey: "k2", Enabled: true, Priority: 2},
		},
		Routes: map[string]config.RouteConfig{
			"balanced": {
				Strategy: "round-robin",
				Targets: []config.RouteTarget{
					{Provider: "p1", Model: "m1", Weight: 3},
					{Provider: "p2", Model: "m2", Weight: 1},
				},
			},
		},
	}
	cfg.Normalize()
	rt := New(cfg, nil)
	counts := map[string]int{}
	for i := 0; i < 8; i++ {
		cands := rt.Resolve("codex", "balanced")
		if len(cands) != 2 {
			t.Fatalf("expected 2 candidates, got %d", len(cands))
		}
		counts[cands[0].Provider.ID]++
	}
	if counts["p1"] != 6 || counts["p2"] != 2 {
		t.Fatalf("expected 6:2 split for 3:1 weights, got %+v", counts)
	}
}

func TestDuplicateModelAcrossProvidersExposedSeparately(t *testing.T) {
	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{ID: "relay-a", Name: "Custom OpenAI relay", Type: "openai-compat", APIKey: "k1", Enabled: true, Priority: 1, Models: []string{"claude-sonnet-4-6"}},
			{ID: "relay-b", Name: "Custom OpenAI relay", Type: "openai-compat", APIKey: "k2", Enabled: true, Priority: 2, Models: []string{"claude-sonnet-4-6"}},
		},
	}
	cfg.Normalize()
	rt := New(cfg, nil)
	active := rt.ListActiveModels()
	if len(active) != 2 {
		t.Fatalf("expected both providers' models to be exposed, got %d: %+v", len(active), active)
	}
	if active[0].ID != "relay-a/claude-sonnet-4-6" || active[1].ID != "relay-b/claude-sonnet-4-6" {
		t.Fatalf("expected symmetric provider-qualified IDs, got %+v", active)
	}
	cands := rt.Resolve("codex", "relay-b/claude-sonnet-4-6")
	if len(cands) != 1 || cands[0].Provider.ID != "relay-b" || cands[0].UpstreamModel != "claude-sonnet-4-6" {
		t.Fatalf("expected direct route to relay-b, got %+v", cands)
	}
}

func TestSharedAliasExposedOnceAndResolvesToAllProviders(t *testing.T) {
	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{
				ID: "relay-a", Type: "openai-compat", APIKey: "k1", Enabled: true, Priority: 1,
				Models:       []string{"Axxx"},
				ModelAliases: map[string]string{"Axxx": "Axx"},
			},
			{
				ID: "relay-b", Type: "openai-compat", APIKey: "k2", Enabled: true, Priority: 2,
				Models:       []string{"Axxx"},
				ModelAliases: map[string]string{"Axxx": "Axx"},
			},
		},
	}
	cfg.Normalize()
	rt := New(cfg, nil)

	active := rt.ListActiveModels()
	if len(active) != 2 || active[0].ID != "relay-a/Axx" || active[1].ID != "relay-b/Axx" {
		t.Fatalf("expected separate provider-qualified alias entries, got %+v", active)
	}
	if !active[0].IsAlias || !active[1].IsAlias {
		t.Fatalf("expected IsAlias=true on both entries, got %+v", active)
	}
	cands := rt.Resolve("codex", "Axx")
	if len(cands) != 2 {
		t.Fatalf("expected Axx to resolve to both providers, got %+v", cands)
	}
	cands = rt.Resolve("codex", "relay-b/Axx")
	if len(cands) != 1 || cands[0].Provider.ID != "relay-b" || cands[0].UpstreamModel != "Axxx" {
		t.Fatalf("expected relay-b/Axx to pin relay-b with upstream Axxx, got %+v", cands)
	}
}
