package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeCanonicalizesRoutingInputs(t *testing.T) {
	cfg := &Config{
		Server:   ServerConfig{Listen: " 127.0.0.1:9000/ ", AdminListen: " 127.0.0.1:9001 "},
		Defaults: DefaultsConfig{RouteMode: " MANUAL "},
		Providers: []ProviderConfig{{
			ID:           " p1 ",
			Type:         " OPENAI ",
			BaseURL:      " https://example.test/v1/// ",
			Models:       []string{" m1 ", "m1", ""},
			ModelAliases: map[string]string{" m1 ": " alias ", "": "ignored"},
		}},
		Routes: map[string]RouteConfig{
			" route ": {Strategy: " UNKNOWN ", Targets: []RouteTarget{{Provider: " p1 ", Model: " m1 ", Weight: -1}}},
		},
	}

	cfg.Normalize()
	if cfg.Defaults.RouteMode != RouteModeManual {
		t.Fatalf("route mode = %q", cfg.Defaults.RouteMode)
	}
	if cfg.Providers[0].ID != "p1" || cfg.Providers[0].Type != "openai" {
		t.Fatalf("provider was not canonicalized: %+v", cfg.Providers[0])
	}
	if len(cfg.Providers[0].Models) != 1 || cfg.Providers[0].Models[0] != "m1" {
		t.Fatalf("models were not deduplicated: %#v", cfg.Providers[0].Models)
	}
	if cfg.Routes["route"].Strategy != RouteStrategyFailover || cfg.Routes["route"].Targets[0].Weight != 0 {
		t.Fatalf("route was not canonicalized: %+v", cfg.Routes["route"])
	}
}

func TestCloneDoesNotShareMutableState(t *testing.T) {
	cfg := &Config{
		Providers: []ProviderConfig{{
			ID: "p1", Models: []string{"m1"}, Headers: map[string]string{"x": "1"},
			ModelAliases: map[string]string{"upstream": "alias"},
		}},
		Routes:         map[string]RouteConfig{"r": {Targets: []RouteTarget{{Provider: "p1"}}}},
		AgentOverrides: map[string]map[string]string{"pi": {"m1": "mapped"}},
	}
	clone := cfg.Clone()
	clone.Providers[0].Models[0] = "changed"
	clone.Providers[0].Headers["x"] = "changed"
	clone.Routes["r"].Targets[0].Provider = "changed"
	clone.AgentOverrides["pi"]["m1"] = "changed"

	if cfg.Providers[0].Models[0] != "m1" || cfg.Providers[0].Headers["x"] != "1" ||
		cfg.Routes["r"].Targets[0].Provider != "p1" || cfg.AgentOverrides["pi"]["m1"] != "mapped" {
		t.Fatal("clone shares mutable state with original config")
	}
}

func TestSplitAPIKeysHandlesListsAndEnv(t *testing.T) {
	t.Setenv("REEF_TEST_KEY_A", "sk-a")
	t.Setenv("REEF_TEST_KEY_B", "sk-b")
	got := SplitAPIKeys("${REEF_TEST_KEY_A}\n# comment\nsk-c, ${REEF_TEST_KEY_B}\nsk-a")
	want := []string{"sk-a", "sk-c", "sk-b"}
	if len(got) != len(want) {
		t.Fatalf("SplitAPIKeys() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SplitAPIKeys()[%d] = %q, want %q (all: %v)", i, got[i], want[i], got)
		}
	}
}

func TestEffectiveAPIKeysDedupesAcrossFields(t *testing.T) {
	p := ProviderConfig{APIKey: "sk-a,sk-b", APIKeys: []string{"sk-b", "sk-c"}}
	got := p.EffectiveAPIKeys()
	if len(got) != 3 || got[0] != "sk-a" || got[1] != "sk-b" || got[2] != "sk-c" {
		t.Fatalf("EffectiveAPIKeys() = %v, want [sk-a sk-b sk-c]", got)
	}
}

func TestEnsureAccessTokensDoesNotEnableGatewayAuthOnUpgrade(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{}
	if _, err := EnsureAccessTokens(cfg, path); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.AdminToken == "" {
		t.Fatal("admin token was not generated")
	}
	if cfg.Server.AuthToken != "" {
		t.Fatalf("gateway token unexpectedly generated for existing config: %q", cfg.Server.AuthToken)
	}

	fresh := &Config{}
	freshPath := filepath.Join(dir, "fresh.yaml")
	if _, err := EnsureAccessTokens(fresh, freshPath); err != nil {
		t.Fatal(err)
	}
	if fresh.Server.AuthToken == "" || fresh.Server.AdminToken == "" {
		t.Fatalf("fresh config tokens = %q / %q, want both set", fresh.Server.AuthToken, fresh.Server.AdminToken)
	}
}
