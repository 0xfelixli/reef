package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/gateway"
	"github.com/0xfelixli/reef/internal/store"
)

func TestWebUIServed(t *testing.T) {
	cfg := config.DefaultConfig()
	gw := gateway.New(cfg, "", nil)
	srv := NewServer(gw)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("expected text/html, got %s", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "reef") {
		t.Fatalf("expected WebUI HTML body")
	}
}

func TestAdminAuthProtectsAPIAndAllowsLoopbackUI(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	cfg := &config.Config{Server: config.ServerConfig{AdminToken: "secret-token"}}
	cfg.Normalize()
	gw := gateway.New(cfg, "", st)
	srv := httptest.NewServer(NewServer(gw).Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/status")
	if err != nil {
		t.Fatalf("unauthorized request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("API without token status = %d, want 401", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/status", nil)
	req.Header.Set("X-Reef-Admin-Token", "secret-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("authorized request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("API with token status = %d, want 200", resp.StatusCode)
	}

	resp, err = http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("webui request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("loopback WebUI status = %d, want 200", resp.StatusCode)
	}
}

func TestProviderAliasSetAndRemove(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{ID: "relay", Type: "openai-compat", APIKey: "sk-test", Models: []string{"Axxx"}, Enabled: true},
		},
	}
	cfg.Normalize()
	gw := gateway.New(cfg, "", st)
	srv := httptest.NewServer(NewServer(gw).Handler())
	defer srv.Close()

	post := func(body string) int {
		resp, err := http.Post(srv.URL+"/api/providers/alias", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("post alias: %v", err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if code := post(`{"provider":"relay","upstream":"Axxx","alias":"Axx"}`); code != http.StatusOK {
		t.Fatalf("set alias status = %d, want 200", code)
	}
	if got := gw.Config().Providers[0].ModelAliases["Axxx"]; got != "Axx" {
		t.Fatalf("alias = %q, want Axx", got)
	}
	models := gw.Router().ListModels()
	if !containsString(models, "Axx") {
		t.Fatalf("expected alias-only Axx in models, got %v", models)
	}
	if containsString(models, "relay/Axx") {
		t.Fatalf("alias should not be provider-qualified, got %v", models)
	}

	if code := post(`{"provider":"relay","upstream":"Axxx","remove":true}`); code != http.StatusOK {
		t.Fatalf("remove alias status = %d, want 200", code)
	}
	if got := gw.Config().Providers[0].ModelAliases["Axxx"]; got != "" {
		t.Fatalf("alias was not removed, got %q", got)
	}
	models = gw.Router().ListModels()
	if containsString(models, "Axx") {
		t.Fatalf("stale alias still exposed: %v", models)
	}
	if !containsString(models, "relay/Axxx") {
		t.Fatalf("expected relay/Axxx after alias removal, got %v", models)
	}

	if code := post(`{"provider":"missing","upstream":"Axxx","alias":"Axx"}`); code != http.StatusNotFound {
		t.Fatalf("unknown provider status = %d, want 404", code)
	}
	if code := post(`{"provider":"relay","upstream":"Axxx"}`); code != http.StatusBadRequest {
		t.Fatalf("missing alias status = %d, want 400", code)
	}
}

func TestProviderUpsertValidatesAndClearsAliases(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{
				ID: "relay", Type: "openai-compat", APIKey: "sk-test", Enabled: true,
				Models:       []string{"Axxx"},
				ModelAliases: map[string]string{"Axxx": "Axx"},
			},
		},
	}
	cfg.Normalize()
	gw := gateway.New(cfg, "", st)
	srv := httptest.NewServer(NewServer(gw).Handler())
	defer srv.Close()

	post := func(body string) int {
		resp, err := http.Post(srv.URL+"/api/providers/upsert", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("post upsert: %v", err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	invalid := `{"id":"relay","type":"openai-compat","models":["Axxx","Bxxx"],"model_aliases":{"Axxx":"dup","Bxxx":"DUP"}}`
	if code := post(invalid); code != http.StatusBadRequest {
		t.Fatalf("duplicate alias upsert status = %d, want 400", code)
	}

	clear := `{"id":"relay","type":"openai-compat","enabled":true,"models":["Axxx"],"model_aliases":{}}`
	if code := post(clear); code != http.StatusOK {
		t.Fatalf("clear aliases upsert status = %d, want 200", code)
	}
	if got := gw.Config().Providers[0].ModelAliases; len(got) != 0 {
		t.Fatalf("aliases were not cleared: %v", got)
	}
	if models := gw.Router().ListModels(); !containsString(models, "relay/Axxx") {
		t.Fatalf("expected relay/Axxx after clearing aliases, got %v", models)
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func TestProviderTestDraftTriesAllKeys(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad key"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"model-a"}]}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{Server: config.ServerConfig{AdminToken: ""}}
	cfg.Normalize()
	gw := gateway.New(cfg, "", st)
	srv := httptest.NewServer(NewServer(gw).Handler())
	defer srv.Close()

	body := fmt.Sprintf(`{"type":"openai-compat","base_url":%q,"api_key":"bad-key,good-key"}`, upstream.URL)
	resp, err := http.Post(srv.URL+"/api/providers/test-draft", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("test-draft request: %v", err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["ok"] != true {
		t.Fatalf("expected ok=true after second key, got %v", out)
	}
	if out["key_index"].(float64) != 2 {
		t.Fatalf("expected key_index 2, got %v", out["key_index"])
	}
}

func TestSmokeTestRejectsEmptyAssistantReply(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant"}}],"usage":{"prompt_tokens":1,"completion_tokens":0}}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{}
	cfg.Normalize()
	gw := gateway.New(cfg, "", st)
	srv := httptest.NewServer(NewServer(gw).Handler())
	defer srv.Close()

	body := fmt.Sprintf(`{"type":"openai-compat","base_url":%q,"api_key":"key","model":"test"}`, upstream.URL)
	resp, err := http.Post(srv.URL+"/api/providers/smoke-test", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("smoke request: %v", err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["ok"] != false {
		t.Fatalf("expected ok=false for empty assistant reply, got %v", out)
	}
}
