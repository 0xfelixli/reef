package provider

import (
	"testing"

	"github.com/0xfelixli/reef/internal/config"
)

func TestReloadResetsKeyCooldownsWhenKeysChange(t *testing.T) {
	cfg := &config.Config{Providers: []config.ProviderConfig{{
		ID: "relay", Type: "openai-compat", APIKeys: []string{"key-1", "key-2"}, Enabled: true,
	}}}
	cfg.Normalize()
	pool := NewPool(cfg)

	key, _ := pool.PickAPIKey("relay")
	if key != "key-1" {
		t.Fatalf("first key = %q", key)
	}
	if !pool.MarkKeyFailure("relay", key, 429, "rate limited") {
		t.Fatal("expected another key to remain available")
	}

	next := cfg.Clone()
	next.Providers[0].APIKeys = []string{"key-1", "key-3"}
	next.Normalize()
	pool.Reload(next)
	key, _ = pool.PickAPIKey("relay")
	if key != "key-1" {
		t.Fatalf("key cooldown survived key rotation, got %q", key)
	}
}

func TestPickAPIKeyReportsAllCooling(t *testing.T) {
	cfg := &config.Config{Providers: []config.ProviderConfig{{
		ID: "relay", Type: "openai-compat", APIKeys: []string{"key-1", "key-2"}, Enabled: true,
	}}}
	cfg.Normalize()
	pool := NewPool(cfg)
	for i := 0; i < 2; i++ {
		key, _ := pool.PickAPIKey("relay")
		pool.MarkKeyFailure("relay", key, 429, "rate limited")
	}
	if key, count := pool.PickAPIKey("relay"); key != "" || count != 2 {
		t.Fatalf("PickAPIKey with all keys cooling = (%q, %d), want (\"\", 2)", key, count)
	}
}
