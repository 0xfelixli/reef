package config

import (
	"errors"
	"testing"
)

func aliasConfig() *Config {
	return &Config{
		Providers: []ProviderConfig{
			{
				ID:           "relay",
				Type:         "openai-compat",
				APIKey:       "sk-test",
				Enabled:      true,
				Models:       []string{"Axxx", "gpt-4o"},
				ModelAliases: map[string]string{"Axxx": "Axx"},
			},
		},
		Routes: map[string]RouteConfig{"route-name": {}},
	}
}

func TestParseModelAliases(t *testing.T) {
	got, err := ParseModelAliases("Axxx=Axx, Bxxx=Bxx\nCxxx=Cxx;Dxxx=Dxx")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := map[string]string{"Axxx": "Axx", "Bxxx": "Bxx", "Cxxx": "Cxx", "Dxxx": "Dxx"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for upstream, alias := range want {
		if got[upstream] != alias {
			t.Fatalf("got %v, want %v", got, want)
		}
	}

	if got, err := ParseModelAliases("  "); err != nil || got != nil {
		t.Fatalf("empty input = %v, %v; want nil, nil", got, err)
	}
	for _, bad := range []string{
		"Axxx",
		"Axxx=",
		"=Axx",
		"Axxx=two words",
		"Axxx=Axx,Bxxx=axx",
	} {
		if _, err := ParseModelAliases(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestFormatModelAliases(t *testing.T) {
	got := FormatModelAliases(map[string]string{"Bxxx": "Bxx", "Axxx": "Axx"})
	if got != "Axxx=Axx, Bxxx=Bxx" {
		t.Fatalf("FormatModelAliases() = %q", got)
	}
	if got := FormatModelAliases(nil); got != "" {
		t.Fatalf("FormatModelAliases(nil) = %q, want empty", got)
	}
}

func TestSetAndRemoveProviderModelAlias(t *testing.T) {
	cfg := aliasConfig()
	if err := cfg.SetProviderModelAlias("relay", "gpt-4o", "gpt-short"); err != nil {
		t.Fatalf("set: %v", err)
	}
	p, err := cfg.FindProvider("relay")
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if p.ModelAliases["gpt-4o"] != "gpt-short" {
		t.Fatalf("alias not stored: %v", p.ModelAliases)
	}

	if err := cfg.RemoveProviderModelAlias("relay", "gpt-4o"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := p.ModelAliases["gpt-4o"]; ok {
		t.Fatal("alias was not removed")
	}
	if err := cfg.RemoveProviderModelAlias("relay", "gpt-4o"); err == nil {
		t.Fatal("expected error removing a missing alias")
	}
}

func TestProviderModelAliasValidation(t *testing.T) {
	cfg := aliasConfig()

	if err := cfg.SetProviderModelAlias("relay", "Bxxx", "axx"); err == nil {
		t.Fatal("expected duplicate alias error")
	}
	if err := cfg.SetProviderModelAlias("relay", "Axxx", "gpt-4o"); err == nil {
		t.Fatal("expected collision with an existing model")
	}
	if err := cfg.SetProviderModelAlias("relay", "Axxx", "route-name"); err == nil {
		t.Fatal("expected collision with a route name")
	}
	if err := cfg.SetProviderModelAlias("relay", "Axxx", "two words"); err == nil {
		t.Fatal("expected whitespace error")
	}
	_, err := cfg.FindProvider("missing")
	if !errors.Is(err, ErrProviderNotFound) {
		t.Fatalf("FindProvider error = %v, want ErrProviderNotFound", err)
	}
	if err := cfg.SetProviderModelAlias("missing", "Axxx", "Axx"); !errors.Is(err, ErrProviderNotFound) {
		t.Fatalf("set on missing provider = %v, want ErrProviderNotFound", err)
	}
}

func TestValidateModelAliasesAllowsSameAliasOnDifferentUpstreamsAcrossCalls(t *testing.T) {
	// Two providers may share a public alias; failover handles it.
	cfg := aliasConfig()
	cfg.Providers = append(cfg.Providers, ProviderConfig{
		ID: "relay2", Type: "openai-compat", APIKey: "k2", Enabled: true,
		Models: []string{"Bxxx"}, ModelAliases: map[string]string{"Bxxx": "Axx"},
	})
	if err := cfg.SetProviderModelAlias("relay", "gpt-4o", "Cxx"); err != nil {
		t.Fatalf("set on unrelated provider: %v", err)
	}
}
