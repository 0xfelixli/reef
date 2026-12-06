package cli

import (
	"testing"

	"github.com/0xfelixli/reef/internal/config"
)

func aliasTestConfig() *config.Config {
	return &config.Config{
		Providers: []config.ProviderConfig{
			{
				ID:           "relay",
				Type:         "openai-compat",
				APIKey:       "sk-test",
				Models:       []string{"Axxx", "gpt-4o"},
				ModelAliases: map[string]string{"Axxx": "Axx"},
			},
			{ID: "other", Models: []string{"Bxxx"}},
		},
	}
}

func TestSetListRemoveProviderAlias(t *testing.T) {
	cfg := aliasTestConfig()

	aliases, err := listProviderAliases(cfg, "relay")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if aliases["Axxx"] != "Axx" {
		t.Fatalf("expected Axxx→Axx, got %v", aliases)
	}

	if err := setProviderAlias(cfg, "relay", "gpt-4o", "gpt-short"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if cfg.Providers[0].ModelAliases["gpt-4o"] != "gpt-short" {
		t.Fatalf("alias not stored: %v", cfg.Providers[0].ModelAliases)
	}

	// Same mapping again is idempotent.
	if err := setProviderAlias(cfg, "relay", "Axxx", "Axx"); err != nil {
		t.Fatalf("idempotent set: %v", err)
	}

	if err := removeProviderAlias(cfg, "relay", "Axxx"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := cfg.Providers[0].ModelAliases["Axxx"]; ok {
		t.Fatal("alias was not removed")
	}
	if err := removeProviderAlias(cfg, "relay", "Axxx"); err == nil {
		t.Fatal("expected error removing a missing alias")
	}
}

func TestSetProviderAliasRejectsConflicts(t *testing.T) {
	cfg := aliasTestConfig()

	if err := setProviderAlias(cfg, "relay", "Ayyy", "axx"); err == nil {
		t.Fatal("expected error for alias already used by another upstream")
	}
	if err := setProviderAlias(cfg, "relay", "Axxx", "gpt-4o"); err == nil {
		t.Fatal("expected error for alias colliding with an existing model")
	}
	if err := setProviderAlias(cfg, "relay", "Axxx", "two words"); err == nil {
		t.Fatal("expected error for whitespace in alias")
	}
	if err := setProviderAlias(cfg, "relay", "Axxx", "  "); err == nil {
		t.Fatal("expected error for empty alias")
	}
	if err := setProviderAlias(cfg, "relay", "", "Axx"); err == nil {
		t.Fatal("expected error for empty upstream model")
	}
	if err := setProviderAlias(cfg, "missing", "Axxx", "Axx"); err == nil {
		t.Fatal("expected error for unknown provider")
	}

	cfg.Routes = map[string]config.RouteConfig{"Axx": {}}
	if err := setProviderAlias(cfg, "other", "Bxxx", "Axx"); err == nil {
		t.Fatal("expected error for alias colliding with a route name")
	}
}

func TestListProviderAliasesIsCopy(t *testing.T) {
	cfg := aliasTestConfig()
	aliases, err := listProviderAliases(cfg, "relay")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	aliases["Axxx"] = "mutated"
	if cfg.Providers[0].ModelAliases["Axxx"] != "Axx" {
		t.Fatal("listProviderAliases returned the provider's live map")
	}
}
