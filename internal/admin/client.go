package admin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/0xfelixli/reef/internal/agents"
	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/gateway"
	"github.com/0xfelixli/reef/internal/provider"
	"github.com/0xfelixli/reef/internal/router"
	"github.com/0xfelixli/reef/internal/store"
)

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func NewClient(adminListen string, adminToken ...string) *Client {
	base := strings.TrimSpace(adminListen)
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	base = strings.TrimRight(base, "/")
	c := &Client{
		baseURL: base,
		http:    &http.Client{Timeout: 12 * time.Second},
	}
	if len(adminToken) > 0 {
		c.token = strings.TrimSpace(adminToken[0])
	}
	return c
}

func (c *Client) authorize(req *http.Request) {
	if c.token != "" {
		req.Header.Set("X-Reef-Admin-Token", c.token)
	}
}

type BootstrapResponse struct {
	Status       StatusResponse        `json:"status"`
	Providers    []provider.Snapshot   `json:"providers"`
	Routes       []router.RouteInfo    `json:"routes"`
	Stats        store.StatsSummary    `json:"stats"`
	Traffic      []store.RequestRecord `json:"traffic"`
	Agents       []agents.Status       `json:"agents"`
	ActiveModels []router.ModelEntry   `json:"active_models"`
}

func (c *Client) Bootstrap(ctx context.Context, window string, onlyErrors bool) (*BootstrapResponse, error) {
	q := url.Values{}
	if window != "" {
		q.Set("window", window)
	}
	if onlyErrors {
		q.Set("errors", "1")
	}
	path := "/api/bootstrap"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out BootstrapResponse
	if err := c.getJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SyncAgent(ctx context.Context, id, model, fastModel string, models []string, clean bool) ([]agents.Status, error) {
	var out []agents.Status
	err := c.postJSON(ctx, "/api/agents/sync", map[string]any{
		"id":         id,
		"model":      model,
		"fast_model": fastModel,
		"models":     models,
		"clean":      clean,
	}, &out)
	return out, err
}

func (c *Client) RestoreAgent(ctx context.Context, id string) ([]agents.Status, error) {
	var out []agents.Status
	err := c.postJSON(ctx, "/api/agents/restore", map[string]string{"id": id}, &out)
	return out, err
}

func (c *Client) Status(ctx context.Context) (*StatusResponse, error) {
	var out StatusResponse
	if err := c.getJSON(ctx, "/api/status", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Providers(ctx context.Context) ([]provider.Snapshot, error) {
	var out []provider.Snapshot
	if err := c.getJSON(ctx, "/api/providers", &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) UpsertProvider(ctx context.Context, pc config.ProviderConfig) ([]provider.Snapshot, error) {
	var out []provider.Snapshot
	err := c.postJSON(ctx, "/api/providers/upsert", pc, &out)
	return out, err
}

func (c *Client) DeleteProvider(ctx context.Context, id string) ([]provider.Snapshot, error) {
	var out []provider.Snapshot
	err := c.postJSON(ctx, "/api/providers/delete", map[string]string{"id": id}, &out)
	return out, err
}

func (c *Client) ToggleProvider(ctx context.Context, id string, enabled *bool) ([]provider.Snapshot, error) {
	var out []provider.Snapshot
	err := c.postJSON(ctx, "/api/providers/toggle", map[string]any{"id": id, "enabled": enabled}, &out)
	return out, err
}

func (c *Client) AdjustPriority(ctx context.Context, id string, delta int) ([]provider.Snapshot, error) {
	var out []provider.Snapshot
	err := c.postJSON(ctx, "/api/providers/priority", map[string]any{"id": id, "delta": delta}, &out)
	return out, err
}

func (c *Client) ProbeProvider(ctx context.Context, id string) ([]ProbeResult, error) {
	var out []ProbeResult
	err := c.postJSON(ctx, "/api/providers/probe", map[string]any{"id": id}, &out)
	return out, err
}

type SmokeTestResult struct {
	OK         bool   `json:"ok"`
	Model      string `json:"model"`
	StatusCode int    `json:"status_code,omitempty"`
	TTFTMs     int64  `json:"ttft_ms"`
	Reply      string `json:"reply,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (c *Client) SmokeTestProvider(ctx context.Context, id, model string) (*SmokeTestResult, error) {
	var out SmokeTestResult
	err := c.postJSON(ctx, "/api/providers/smoke-test", map[string]any{"id": id, "model": model}, &out)
	return &out, err
}

type TestDraftRequest struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key,omitempty"`
	Proxy   string `json:"proxy,omitempty"`
}

type TestDraftResult struct {
	OK         bool     `json:"ok"`
	StatusCode int      `json:"status_code,omitempty"`
	TTFTMs     int64    `json:"ttft_ms"`
	Models     []string `json:"models,omitempty"`
	Error      string   `json:"error,omitempty"`
}

func (c *Client) TestDraftProvider(ctx context.Context, req TestDraftRequest) (*TestDraftResult, error) {
	var out TestDraftResult
	err := c.postJSON(ctx, "/api/providers/test-draft", req, &out)
	return &out, err
}

func (c *Client) ClearCooldown(ctx context.Context, id string) ([]provider.Snapshot, error) {
	var out []provider.Snapshot
	err := c.postJSON(ctx, "/api/providers/clear-cooldown", map[string]any{"id": id}, &out)
	return out, err
}

func (c *Client) SetProviderAlias(ctx context.Context, providerID, upstream, alias string, remove bool) ([]provider.Snapshot, error) {
	var out []provider.Snapshot
	err := c.postJSON(ctx, "/api/providers/alias", map[string]any{
		"provider": providerID,
		"upstream": upstream,
		"alias":    alias,
		"remove":   remove,
	}, &out)
	return out, err
}

func (c *Client) Routes(ctx context.Context) ([]router.RouteInfo, error) {
	var out []router.RouteInfo
	err := c.getJSON(ctx, "/api/routes", &out)
	return out, err
}

func (c *Client) UpsertRoute(ctx context.Context, name, strategy string, targets []config.RouteTarget) ([]router.RouteInfo, error) {
	var out []router.RouteInfo
	err := c.postJSON(ctx, "/api/routes/upsert", map[string]any{
		"name":     name,
		"strategy": strategy,
		"targets":  targets,
	}, &out)
	return out, err
}

func (c *Client) DeleteRoute(ctx context.Context, name string) ([]router.RouteInfo, error) {
	var out []router.RouteInfo
	err := c.postJSON(ctx, "/api/routes/delete", map[string]string{"name": name}, &out)
	return out, err
}

func (c *Client) SetRouteActive(ctx context.Context, name string, activeTarget int) ([]router.RouteInfo, error) {
	var out []router.RouteInfo
	err := c.postJSON(ctx, "/api/routes/active", map[string]any{"name": name, "active_target": activeTarget}, &out)
	return out, err
}

func (c *Client) SetRouteStrategy(ctx context.Context, name, strategy string) ([]router.RouteInfo, error) {
	var out []router.RouteInfo
	err := c.postJSON(ctx, "/api/routes/strategy", map[string]any{"name": name, "strategy": strategy}, &out)
	return out, err
}

func (c *Client) Stats(ctx context.Context, window string) (*store.StatsSummary, error) {
	var out store.StatsSummary
	path := "/api/stats"
	if window != "" {
		path += "?window=" + url.QueryEscape(window)
	}
	err := c.getJSON(ctx, path, &out)
	return &out, err
}

func (c *Client) Traffic(ctx context.Context, f store.ListFilter) ([]store.RequestRecord, error) {
	q := url.Values{}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	if f.Agent != "" {
		q.Set("agent", f.Agent)
	}
	if f.ProviderID != "" {
		q.Set("provider", f.ProviderID)
	}
	if f.OnlyErrors {
		q.Set("errors", "1")
	}
	path := "/api/traffic"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out []store.RequestRecord
	err := c.getJSON(ctx, path, &out)
	return out, err
}

func (c *Client) PatchSettings(ctx context.Context, patch SettingsPatch) (*StatusResponse, error) {
	var out StatusResponse
	err := c.postJSON(ctx, "/api/settings", patch, &out)
	return &out, err
}

func (c *Client) SubscribeEvents(ctx context.Context) (<-chan gateway.Event, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/events", nil)
	if err != nil {
		return nil, err
	}
	c.authorize(req)
	streamClient := &http.Client{}
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("events HTTP %d", resp.StatusCode)
	}
	ch := make(chan gateway.Event, 32)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var evt gateway.Event
			if err := json.Unmarshal([]byte(payload), &evt); err == nil {
				select {
				case ch <- evt:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return ch, nil
}

func (c *Client) getJSON(ctx context.Context, path string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	c.authorize(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(dst)
}

func (c *Client) postJSON(ctx context.Context, path string, body any, dst any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c.authorize(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		rb, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	if dst == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(dst)
}
