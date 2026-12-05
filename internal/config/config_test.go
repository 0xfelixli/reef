package config

import "testing"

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
