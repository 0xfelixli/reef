package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/store"
)

func TestFailoverAndAnthropicToOpenAITranslation(t *testing.T) {
	// Primary Anthropic server always returns 429
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"type":"rate_limit_error","message":"too many requests"}}`))
	}))
	defer primary.Close()

	// Backup OpenAI-compat server handles translated request (non-stream & stream)
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello \"}}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"reef!\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":4}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl-123",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "Hello from backup"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 100, "completion_tokens": 25}
		}`))
	}))
	defer backup.Close()

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{ID: "ant-primary", Type: "anthropic", BaseURL: primary.URL, APIKey: "sk-ant", Priority: 1, Enabled: true},
			{ID: "oai-backup", Type: "openai-compat", BaseURL: backup.URL, APIKey: "sk-oai", Priority: 2, Enabled: true},
		},
		Routes: map[string]config.RouteConfig{
			"claude-sonnet-4-6": {
				Strategy: "failover",
				Targets: []config.RouteTarget{
					{Provider: "ant-primary", Model: "claude-sonnet-4-6"},
					{Provider: "oai-backup", Model: "anthropic/claude-sonnet-4.6"},
				},
			},
		},
	}
	cfg.Normalize()

	gw := New(cfg, "", st)
	ts := httptest.NewServer(gw.Handler())
	defer ts.Close()

	// 1. Non-streaming Anthropic request fails over from 429 primary -> OpenAI backup
	reqBody := `{"model":"claude-sonnet-4-6","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/messages", bytes.NewBufferString(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Reef-Agent", "claude-code")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after failover, got %d", resp.StatusCode)
	}
	var antResp map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&antResp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if antResp["type"] != "message" {
		t.Fatalf("expected anthropic message type, got %v", antResp["type"])
	}
	if !gw.Pool().IsInCooldown("ant-primary") {
		t.Fatalf("expected ant-primary to be in cooldown after 429")
	}

	// 2. Streaming Anthropic request directly hits backup (since primary is cooling down)
	streamBody := `{"model":"claude-sonnet-4-6","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	sreq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/messages", bytes.NewBufferString(streamBody))
	sreq.Header.Set("Content-Type", "application/json")
	sresp, err := http.DefaultClient.Do(sreq)
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	defer sresp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(sresp.Body)
	sse := buf.String()
	if !strings.Contains(sse, "event: content_block_delta") || !strings.Contains(sse, "reef!") {
		t.Fatalf("expected translated Anthropic SSE events, got:\n%s", sse)
	}

	// Verify SQLite recorded both requests (async worker)
	var recs []store.RequestRecord
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		recs, err = st.ListRecent(context.Background(), store.ListFilter{Limit: 10})
		if err == nil && len(recs) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || len(recs) != 2 {
		t.Fatalf("expected 2 stored requests, got %d (err=%v)", len(recs), err)
	}
}

func TestResponsesAPIFallbackToChatCompletions(t *testing.T) {
	// Relay does NOT support /v1/responses (returns 404), only /v1/chat/completions
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/responses") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"chatcmpl-fb","choices":[{"index":0,"message":{"role":"assistant","content":"hi from chat fallback"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer relay.Close()

	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{ID: "relay-1", Type: "openai-compat", BaseURL: relay.URL + "/v1", APIKey: "sk-test", Priority: 1, Enabled: true, Models: []string{"deepseek-chat"}},
		},
	}
	cfg.Normalize()
	gw := New(cfg, "", nil)
	ts := httptest.NewServer(gw.Handler())
	defer ts.Close()

	body := `{"model":"deepseek-chat","input":"hello"}`
	resp, err := http.Post(ts.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post /v1/responses: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 via fallback, got %d", resp.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["object"] != "response" || out["output_text"] != "hi from chat fallback" {
		t.Fatalf("unexpected responses fallback payload: %+v", out)
	}
}

func TestMultiKeyRotationAndPriceMultiplier(t *testing.T) {
	// First key returns 429, second key succeeds
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer sk-key-1" {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limit"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000000,"completion_tokens":0}}`))
	}))
	defer srv.Close()

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{
				ID:              "pooled",
				Type:            "openai-compat",
				BaseURL:         srv.URL + "/v1",
				APIKey:          "sk-key-1",
				APIKeys:         []string{"sk-key-2"},
				PriceMultiplier: 0.5,
				Priority:        1,
				Enabled:         true,
				Models:          []string{"gpt-4.1"},
			},
		},
	}
	cfg.Normalize()
	gw := New(cfg, "", st)
	ts := httptest.NewServer(gw.Handler())
	defer ts.Close()

	resp, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"gpt-4.1","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 via key rotation, got %d", resp.StatusCode)
	}
	if gw.Pool().IsInCooldown("pooled") {
		t.Fatalf("provider should NOT be in cooldown while second key succeeded")
	}

	var recs []store.RequestRecord
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		recs, _ = st.ListRecent(context.Background(), store.ListFilter{Limit: 5})
		if len(recs) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(recs) != 1 {
		t.Fatalf("expected 1 record, got %d", len(recs))
	}
	// gpt-4.1 input is $2.00 / 1M; with 0.5x multiplier should be $1.00
	if recs[0].CostUSD < 0.99 || recs[0].CostUSD > 1.01 {
		t.Fatalf("expected multiplied cost ~$1.00, got %f", recs[0].CostUSD)
	}
}

func TestNormalizeOpenAITrailingUsageChunk(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"bash\",\"arguments\":\"{}\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{}}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{
				ID:       "redtm",
				Type:     "openai-compat",
				BaseURL:  srv.URL + "/v1",
				APIKey:   "sk-test",
				Priority: 1,
				Enabled:  true,
				Models:   []string{"deepseek-v4.1"},
			},
		},
	}
	cfg.Normalize()
	gw := New(cfg, "", nil)
	ts := httptest.NewServer(gw.Handler())
	defer ts.Close()

	resp, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"redtm/deepseek-v4.1","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(resp.Body)
	body := string(bodyBytes)

	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Fatalf("expected finish_reason chunk preserved, got:\n%s", body)
	}
	if !strings.Contains(body, `"choices":[]`) {
		t.Fatalf("expected trailing usage chunk to have choices:[], got:\n%s", body)
	}
	if strings.Contains(body, `"choices":[{"index":0,"delta":{}}]`) {
		t.Fatalf("expected dummy choices[0] removed from trailing usage chunk, got:\n%s", body)
	}
}

func TestFailoverOnNonRetryable4xx(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"message":"model not found"}}`))
	}))
	defer primary.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":"backup"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
	}))
	defer backup.Close()

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	cfg := &config.Config{
		Providers: []config.ProviderConfig{
			{ID: "primary", Type: "openai-compat", BaseURL: primary.URL, APIKey: "k1", Priority: 1, Enabled: true},
			{ID: "backup", Type: "openai-compat", BaseURL: backup.URL, APIKey: "k2", Priority: 2, Enabled: true},
		},
		Routes: map[string]config.RouteConfig{
			"gpt-test": {Strategy: "failover", Targets: []config.RouteTarget{
				{Provider: "primary", Model: "gpt-test"},
				{Provider: "backup", Model: "gpt-test"},
			}},
		},
	}
	cfg.Normalize()
	gw := New(cfg, "", st)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"gpt-test","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200 after 404 failover, got %d: %s", resp.StatusCode, b)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if choices, _ := out["choices"].([]any); len(choices) == 0 {
		t.Fatalf("expected backup response, got %v", out)
	}
}

func TestUnresolvedGatewayTokenFailsClosed(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	cfg := &config.Config{Server: config.ServerConfig{AuthToken: "${REEF_TEST_MISSING_TOKEN}"}}
	cfg.Normalize()
	gw := New(cfg, "", st)
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"x","messages":[]}`))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 when configured token cannot resolve", resp.StatusCode)
	}
}
