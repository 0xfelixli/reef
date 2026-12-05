package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/protocol"
	"github.com/0xfelixli/reef/internal/provider"
	"github.com/0xfelixli/reef/internal/router"
	"github.com/0xfelixli/reef/internal/store"
	"github.com/0xfelixli/reef/internal/version"
)

type Gateway struct {
	mu         sync.RWMutex
	cfg        atomic.Pointer[config.Config]
	cfgPath    string
	pool       *provider.Pool
	router     *router.Router
	store      *store.Store
	hub        *EventHub
	activeReqs atomic.Int64
	startedAt  time.Time
	recordCh   chan *store.RequestRecord
}

func New(cfg *config.Config, cfgPath string, st *store.Store) *Gateway {
	cloned := cfg.Clone()
	pool := provider.NewPool(cloned)
	rt := router.New(cloned, pool)
	g := &Gateway{
		cfgPath:   cfgPath,
		pool:      pool,
		router:    rt,
		store:     st,
		hub:       NewEventHub(),
		startedAt: time.Now(),
		recordCh:  make(chan *store.RequestRecord, 512),
	}
	g.cfg.Store(cloned)
	go g.recordWorker()
	return g
}

func (g *Gateway) recordWorker() {
	for rec := range g.recordCh {
		if g.store != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = g.store.RecordRequest(ctx, rec)
			cancel()
		}
		g.hub.Publish(Event{Type: "request", Request: rec})
	}
}

// ConfigSnapshot returns a read-only, zero-allocation pointer to the current config.
func (g *Gateway) ConfigSnapshot() *config.Config {
	return g.cfg.Load()
}

// Config returns a deep copy safe for mutation.
func (g *Gateway) Config() *config.Config {
	return g.cfg.Load().Clone()
}

func (g *Gateway) ConfigPath() string { return g.cfgPath }
func (g *Gateway) Pool() *provider.Pool { return g.pool }
func (g *Gateway) Router() *router.Router { return g.router }
func (g *Gateway) Store() *store.Store { return g.store }
func (g *Gateway) Hub() *EventHub { return g.hub }
func (g *Gateway) ActiveRequests() int64 { return g.activeReqs.Load() }
func (g *Gateway) StartedAt() time.Time { return g.startedAt }

func (g *Gateway) UpdateConfig(next *config.Config, persist bool) error {
	next = next.Clone()
	next.Normalize()
	if persist && g.cfgPath != "" {
		if err := config.Save(g.cfgPath, next); err != nil {
			return err
		}
	}
	g.mu.Lock()
	g.cfg.Store(next)
	g.mu.Unlock()
	g.pool.Reload(next)
	g.router.Reload(next)
	g.hub.Publish(Event{Type: "config"})
	return nil
}

func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", g.handleHealth)
	mux.HandleFunc("/v1/models", g.handleModels)
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		g.handleProxy(w, r, "openai", "/chat/completions")
	})
	mux.HandleFunc("/v1/responses", func(w http.ResponseWriter, r *http.Request) {
		g.handleProxy(w, r, "openai-responses", "/responses")
	})
	mux.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		g.handleProxy(w, r, "anthropic", "/v1/messages")
	})
	mux.HandleFunc("/v1/messages/count_tokens", func(w http.ResponseWriter, r *http.Request) {
		g.handleProxy(w, r, "anthropic", "/v1/messages/count_tokens")
	})
	mux.HandleFunc("/v1beta/models/", func(w http.ResponseWriter, r *http.Request) {
		g.handleProxy(w, r, "gemini", r.URL.Path)
	})
	return mux
}

func (g *Gateway) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "ok",
		"version":         version.Version,
		"uptime_sec":      int64(time.Since(g.startedAt).Seconds()),
		"active_requests": g.activeReqs.Load(),
	})
}

func (g *Gateway) handleModels(w http.ResponseWriter, r *http.Request) {
	models := g.router.ListModels()
	data := make([]map[string]any, 0, len(models))
	now := time.Now().Unix()
	for _, m := range models {
		data = append(data, map[string]any{
			"id":       m,
			"object":   "model",
			"created":  now,
			"owned_by": "reef",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   data,
	})
}

func (g *Gateway) handleProxy(w http.ResponseWriter, r *http.Request, inProto, pathSuffix string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, x-api-key, anthropic-version, X-Reef-Agent")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeProxyError(w, inProto, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	cfg := g.ConfigSnapshot()

	// Optional gateway auth check
	if want := config.ResolveSecret(cfg.Server.AuthToken); want != "" {
		got := extractAuthToken(r)
		if got != want {
			writeProxyError(w, inProto, http.StatusUnauthorized, "invalid gateway auth token")
			return
		}
	}

	// Optional daily budget hard-stop
	if cfg.Budget.HardStop && cfg.Budget.DailyLimitUSD > 0 && g.store != nil {
		if spent, err := g.store.TodayCost(r.Context()); err == nil && spent >= cfg.Budget.DailyLimitUSD {
			writeProxyError(w, inProto, http.StatusTooManyRequests,
				fmt.Sprintf("daily budget limit reached ($%.2f / $%.2f)", spent, cfg.Budget.DailyLimitUSD))
			return
		}
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		writeProxyError(w, inProto, http.StatusBadRequest, "failed to read request body")
		return
	}

	requestedModel, isStream := extractRequestMeta(inProto, r.URL.Path, rawBody)
	if requestedModel == "" {
		writeProxyError(w, inProto, http.StatusBadRequest, "missing model field")
		return
	}
	agent := detectAgent(r)

	cands := g.router.Resolve(agent, requestedModel)
	if len(cands) == 0 {
		writeProxyError(w, inProto, http.StatusServiceUnavailable,
			fmt.Sprintf("no enabled provider/route found for model %q", requestedModel))
		return
	}

	g.activeReqs.Add(1)
	defer g.activeReqs.Add(-1)

	reqStart := time.Now()
	var trace []string
	var lastStatus int
	var lastBody []byte
	var lastContentType string
	var lastErr string
	var lastProvider string
	var lastModel string
	var lastTranslateMode string

	for attempt, cand := range cands {
		lastProvider = cand.Provider.ID
		lastModel = cand.UpstreamModel

		// Try up to N keys on the same provider if it has a multi-key pool
		maxKeyTries := max(1, len(cand.Provider.EffectiveAPIKeys()))
		for keyTry := 0; keyTry < maxKeyTries; keyTry++ {
			apiKey, _ := g.pool.PickAPIKey(cand.Provider.ID)
			upReq, translateMode, err := buildUpstreamRequest(r.Context(), r.Header, cand, apiKey, inProto, pathSuffix, r.URL.RawQuery, rawBody, isStream)
			if err != nil {
				trace = append(trace, fmt.Sprintf("%s:build_err(%v)", cand.Provider.ID, err))
				lastErr = err.Error()
				break
			}
			lastTranslateMode = translateMode

			attemptStart := time.Now()
			resp, err := g.pool.HTTPClient(cand.Provider.ID).Do(upReq)
			ttftMs := time.Since(attemptStart).Milliseconds()
			if err != nil {
				// Never penalize a healthy provider when the client cancelled the request (e.g. Ctrl+C).
				if errors.Is(err, context.Canceled) || r.Context().Err() == context.Canceled {
					return
				}
				g.pool.MarkFailure(cand.Provider.ID, 0, err.Error())
				trace = append(trace, fmt.Sprintf("%s:net_err(%v)", cand.Provider.ID, err))
				lastErr = err.Error()
				lastStatus = 0
				break
			}

			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				g.pool.MarkSuccess(cand.Provider.ID, ttftMs)
				usage, respPreview, streamErr := writeUpstreamResponse(w, resp, inProto, translateMode, requestedModel, isStream, cfg.Defaults.LogPayloads)
				_ = resp.Body.Close()

				rec := &store.RequestRecord{
					Timestamp:        reqStart,
					Agent:            agent,
					Protocol:         inProto,
					RequestedModel:   requestedModel,
					ResolvedModel:    cand.UpstreamModel,
					ProviderID:       cand.Provider.ID,
					StatusCode:       resp.StatusCode,
					Stream:           isStream,
					TTFTMs:           ttftMs,
					LatencyMs:        time.Since(reqStart).Milliseconds(),
					InputTokens:      usage.InputTokens,
					OutputTokens:     usage.OutputTokens,
					CacheReadTokens:  usage.CacheReadTokens,
					CacheWriteTokens: usage.CacheWriteTokens,
					CostUSD:          calcProviderCost(cand.UpstreamModel, requestedModel, cand.Provider.PriceMultiplier, usage),
					Retries:          attempt + keyTry,
					FailoverTrace:    strings.Join(trace, " -> "),
				}
				if streamErr != nil {
					rec.ErrorMsg = streamErr.Error()
				}
				if cfg.Defaults.LogPayloads {
					rec.RequestPreview = truncatePreview(string(rawBody), 500)
					rec.ResponsePreview = truncatePreview(respPreview, 500)
				}
				g.recordAndPublish(rec)
				return
			}

			// If an OpenAI-compat relay doesn't implement /v1/responses (404/405/501),
			// transparently fall back to /v1/chat/completions with Responses <-> Chat translation.
			if inProto == "openai-responses" && translateMode == translateNone &&
				(resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented) {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
				if fbReq, fbMode, fbErr := buildResponsesFallbackRequest(r.Context(), cand, apiKey, rawBody, isStream); fbErr == nil {
					fbStart := time.Now()
					fbResp, fbDoErr := g.pool.HTTPClient(cand.Provider.ID).Do(fbReq)
					if fbDoErr == nil {
						fbTTFT := time.Since(fbStart).Milliseconds()
						if fbResp.StatusCode >= 200 && fbResp.StatusCode < 300 {
							g.pool.MarkSuccess(cand.Provider.ID, fbTTFT)
							usage, respPreview, streamErr := writeUpstreamResponse(w, fbResp, inProto, fbMode, requestedModel, isStream, cfg.Defaults.LogPayloads)
							_ = fbResp.Body.Close()
							rec := &store.RequestRecord{
								Timestamp:        reqStart,
								Agent:            agent,
								Protocol:         inProto,
								RequestedModel:   requestedModel,
								ResolvedModel:    cand.UpstreamModel,
								ProviderID:       cand.Provider.ID,
								StatusCode:       fbResp.StatusCode,
								Stream:           isStream,
								TTFTMs:           fbTTFT,
								LatencyMs:        time.Since(reqStart).Milliseconds(),
								InputTokens:      usage.InputTokens,
								OutputTokens:     usage.OutputTokens,
								CacheReadTokens:  usage.CacheReadTokens,
								CacheWriteTokens: usage.CacheWriteTokens,
								CostUSD:          calcProviderCost(cand.UpstreamModel, requestedModel, cand.Provider.PriceMultiplier, usage),
								Retries:          attempt + keyTry,
								FailoverTrace:    strings.Join(append(trace, cand.Provider.ID+":responses->chat"), " -> "),
							}
							if streamErr != nil {
								rec.ErrorMsg = streamErr.Error()
							}
							if cfg.Defaults.LogPayloads {
								rec.RequestPreview = truncatePreview(string(rawBody), 500)
								rec.ResponsePreview = truncatePreview(respPreview, 500)
							}
							g.recordAndPublish(rec)
							return
						}
						resp = fbResp
						lastTranslateMode = fbMode
					}
				}
			}

			// Non-2xx upstream response
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			lastStatus = resp.StatusCode
			lastBody = errBody
			lastContentType = resp.Header.Get("Content-Type")
			lastErr = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, truncatePreview(string(errBody), 180))

			// If this provider has another healthy key in its pool, rotate key immediately without cooling the whole provider
			if g.pool.MarkKeyFailure(cand.Provider.ID, apiKey, resp.StatusCode, lastErr) {
				trace = append(trace, fmt.Sprintf("%s:key_rotate(HTTP_%d)", cand.Provider.ID, resp.StatusCode))
				continue
			}

			g.pool.MarkFailure(cand.Provider.ID, resp.StatusCode, lastErr)
			trace = append(trace, fmt.Sprintf("%s:HTTP_%d", cand.Provider.ID, resp.StatusCode))

			// Retry on 429, 402, 5xx, 401, 403; stop immediately on 400/404/422 client errors
			if !isRetryableStatus(resp.StatusCode) {
				goto allFailed
			}
			break
		}
	}

allFailed:

	// All candidates failed
	statusOut := lastStatus
	if statusOut == 0 {
		statusOut = http.StatusBadGateway
	}
	if len(lastBody) > 0 && lastStatus != 0 && lastTranslateMode == translateNone {
		if lastContentType != "" {
			w.Header().Set("Content-Type", lastContentType)
		}
		w.WriteHeader(statusOut)
		_, _ = w.Write(lastBody)
	} else {
		writeProxyError(w, inProto, statusOut, fmt.Sprintf("all upstream candidates failed: %s", lastErr))
	}

	rec := &store.RequestRecord{
		Timestamp:      reqStart,
		Agent:          agent,
		Protocol:       inProto,
		RequestedModel: requestedModel,
		ResolvedModel:  lastModel,
		ProviderID:     lastProvider,
		StatusCode:     statusOut,
		Stream:         isStream,
		LatencyMs:      time.Since(reqStart).Milliseconds(),
		Retries:        max(0, len(trace)-1),
		ErrorMsg:       lastErr,
		FailoverTrace:  strings.Join(trace, " -> "),
	}
	if cfg.Defaults.LogPayloads {
		rec.RequestPreview = truncatePreview(string(rawBody), 500)
	}
	g.recordAndPublish(rec)
}

func (g *Gateway) recordAndPublish(rec *store.RequestRecord) {
	if g.recordCh != nil {
		select {
		case g.recordCh <- rec:
			return
		default:
		}
	}
	if g.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = g.store.RecordRequest(ctx, rec)
		cancel()
	}
	g.hub.Publish(Event{Type: "request", Request: rec})
}

const (
	translateNone                 = ""
	translateAnthropicToOAI       = "ant->oai"
	translateOAIToAnthropic       = "oai->ant"
	translateResponsesToChat      = "resp->chat"
	translateResponsesToAnthropic = "resp->ant"
)

func anthropicURL(baseURL, path string) string {
	b := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(b, "/v1") && strings.HasPrefix(path, "/v1/") {
		return b + strings.TrimPrefix(path, "/v1")
	}
	return b + path
}

func calcProviderCost(resolvedModel, requestedModel string, multiplier float64, u protocol.Usage) float64 {
	if u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadTokens == 0 && u.CacheWriteTokens == 0 {
		return 0
	}
	model := resolvedModel
	if model == "" {
		model = requestedModel
	}
	cost := store.EstimateCost(model, u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens)
	if multiplier > 0 {
		cost *= multiplier
	}
	return cost
}

func buildUpstreamRequest(
	ctx context.Context,
	inHeaders http.Header,
	cand router.Candidate,
	apiKey string,
	inProto, pathSuffix, rawQuery string,
	rawBody []byte,
	isStream bool,
) (*http.Request, string, error) {
	pc := cand.Provider
	pType := strings.ToLower(pc.Type)
	if apiKey == "" {
		apiKey = config.ResolveSecret(pc.APIKey)
	}

	var bodyOut []byte
	var targetURL string
	translateMode := translateNone

	switch {
	case inProto == "anthropic" && (pType == "openai" || pType == "openai-compat" || pType == "ollama"):
		if strings.HasSuffix(pathSuffix, "/count_tokens") {
			return nil, "", fmt.Errorf("count_tokens is not supported on %s provider %s", pType, pc.ID)
		}
		var err error
		bodyOut, _, err = protocol.AnthropicToOpenAIRequest(rawBody, cand.UpstreamModel)
		if err != nil {
			return nil, "", err
		}
		targetURL = pc.BaseURL + "/chat/completions"
		translateMode = translateAnthropicToOAI

	case inProto == "openai" && pType == "anthropic":
		var err error
		bodyOut, _, err = protocol.OpenAIToAnthropicRequest(rawBody, cand.UpstreamModel)
		if err != nil {
			return nil, "", err
		}
		targetURL = anthropicURL(pc.BaseURL, "/v1/messages")
		translateMode = translateOAIToAnthropic

	case inProto == "openai-responses" && pType == "anthropic":
		chatBody, _, err := protocol.ResponsesToChatCompletionsRequest(rawBody, cand.UpstreamModel)
		if err != nil {
			return nil, "", err
		}
		bodyOut, _, err = protocol.OpenAIToAnthropicRequest(chatBody, cand.UpstreamModel)
		if err != nil {
			return nil, "", err
		}
		targetURL = anthropicURL(pc.BaseURL, "/v1/messages")
		translateMode = translateResponsesToAnthropic

	case inProto == "openai-responses" && pType == "ollama":
		var err error
		bodyOut, _, err = protocol.ResponsesToChatCompletionsRequest(rawBody, cand.UpstreamModel)
		if err != nil {
			return nil, "", err
		}
		targetURL = pc.BaseURL + "/chat/completions"
		translateMode = translateResponsesToChat

	case inProto == "anthropic":
		var err error
		bodyOut, err = protocol.ReplaceModelField(rawBody, cand.UpstreamModel)
		if err != nil {
			bodyOut = rawBody
		}
		targetURL = anthropicURL(pc.BaseURL, pathSuffix)

	case inProto == "gemini":
		bodyOut = rawBody
		// Replace model segment in /v1beta/models/<model>:<action>
		p := pathSuffix
		if cand.UpstreamModel != "" {
			if idx := strings.Index(p, "/models/"); idx >= 0 {
				rest := p[idx+len("/models/"):]
				if colon := strings.Index(rest, ":"); colon >= 0 {
					p = p[:idx+len("/models/")] + cand.UpstreamModel + rest[colon:]
				}
			}
		}
		targetURL = pc.BaseURL + p
		q, _ := url.ParseQuery(rawQuery)
		if apiKey != "" && q.Get("key") == "" {
			q.Set("key", apiKey)
		}
		if encoded := q.Encode(); encoded != "" {
			targetURL += "?" + encoded
		}

	default: // openai / openai-responses pass-through
		var err error
		bodyOut, err = protocol.ReplaceModelField(rawBody, cand.UpstreamModel)
		if err != nil {
			bodyOut = rawBody
		}
		if isStream && inProto == "openai" {
			bodyOut = ensureOpenAIIncludeUsage(bodyOut)
		}
		targetURL = pc.BaseURL + pathSuffix
		if rawQuery != "" {
			targetURL += "?" + rawQuery
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(bodyOut))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if isStream {
		req.Header.Set("Accept", "text/event-stream")
	}

	switch pType {
	case "anthropic":
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		antVer := "2023-06-01"
		if inHeaders != nil {
			if v := strings.TrimSpace(inHeaders.Get("anthropic-version")); v != "" {
				antVer = v
			}
			if beta := strings.TrimSpace(inHeaders.Get("anthropic-beta")); beta != "" && translateMode == translateNone {
				req.Header.Set("anthropic-beta", beta)
			}
		}
		req.Header.Set("anthropic-version", antVer)
	case "gemini":
		// key already in query
	default:
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}
	for k, v := range pc.Headers {
		req.Header.Set(k, v)
	}
	return req, translateMode, nil
}

func buildResponsesFallbackRequest(ctx context.Context, cand router.Candidate, apiKey string, rawBody []byte, isStream bool) (*http.Request, string, error) {
	pc := cand.Provider
	bodyOut, _, err := protocol.ResponsesToChatCompletionsRequest(rawBody, cand.UpstreamModel)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pc.BaseURL+"/chat/completions", bytes.NewReader(bodyOut))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if isStream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if apiKey == "" {
		apiKey = config.ResolveSecret(pc.APIKey)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	for k, v := range pc.Headers {
		req.Header.Set(k, v)
	}
	return req, translateResponsesToChat, nil
}

func writeUpstreamResponse(
	w http.ResponseWriter,
	resp *http.Response,
	inProto, translateMode, requestedModel string,
	isStream, capturePreview bool,
) (protocol.Usage, string, error) {
	var usage protocol.Usage
	ct := resp.Header.Get("Content-Type")
	streaming := isStream || strings.Contains(ct, "text/event-stream")

	if streaming {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(resp.StatusCode)

		switch translateMode {
		case translateAnthropicToOAI:
			err := protocol.TranslateOpenAISSEToAnthropic(resp.Body, w, requestedModel, &usage)
			return usage, "", err
		case translateOAIToAnthropic:
			err := protocol.TranslateAnthropicSSEToOpenAI(resp.Body, w, requestedModel, &usage)
			return usage, "", err
		case translateResponsesToChat:
			err := protocol.TranslateChatSSEToResponses(resp.Body, w, requestedModel, &usage)
			return usage, "", err
		case translateResponsesToAnthropic:
			pr, pw := io.Pipe()
			go func() {
				var tmpUsage protocol.Usage
				_ = protocol.TranslateAnthropicSSEToOpenAI(resp.Body, &pipeResponseWriter{w: pw}, requestedModel, &tmpUsage)
				_ = pw.Close()
			}()
			err := protocol.TranslateChatSSEToResponses(pr, w, requestedModel, &usage)
			_ = pr.Close()
			return usage, "", err
		default:
			flusher, _ := w.(http.Flusher)
			scanner := bufio.NewScanner(resp.Body)
			scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
			var previewBuf strings.Builder
			for scanner.Scan() {
				line := scanner.Text()
				protocol.ParseSSEUsageLine(line, &usage)
				if capturePreview && previewBuf.Len() < 512 {
					previewBuf.WriteString(line)
					previewBuf.WriteByte('\n')
				}
				if _, werr := io.WriteString(w, line+"\n"); werr != nil {
					return usage, previewBuf.String(), werr
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			return usage, previewBuf.String(), scanner.Err()
		}
	}

	// Non-streaming
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return usage, "", err
	}

	switch translateMode {
	case translateAnthropicToOAI:
		converted, u, cerr := protocol.OpenAIToAnthropicResponse(body, requestedModel)
		if cerr != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(body)
			return u, string(body), cerr
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(converted)
		return u, string(converted), nil

	case translateOAIToAnthropic:
		converted, u, cerr := protocol.AnthropicToOpenAIResponse(body, requestedModel)
		if cerr != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(body)
			return u, string(body), cerr
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(converted)
		return u, string(converted), nil

	case translateResponsesToChat:
		converted, u, cerr := protocol.ChatCompletionsToResponsesResponse(body, requestedModel)
		if cerr != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(body)
			return u, string(body), cerr
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(converted)
		return u, string(converted), nil

	case translateResponsesToAnthropic:
		chatBody, _, cerr := protocol.AnthropicToOpenAIResponse(body, requestedModel)
		if cerr != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(body)
			return usage, string(body), cerr
		}
		converted, u, cerr := protocol.ChatCompletionsToResponsesResponse(chatBody, requestedModel)
		if cerr != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(chatBody)
			return u, string(chatBody), cerr
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(converted)
		return u, string(converted), nil

	default:
		usage = protocol.ExtractUsageFromJSON(inProto, body)
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return usage, string(body), nil
	}
}

func ensureOpenAIIncludeUsage(body []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	if _, ok := m["stream_options"]; !ok {
		m["stream_options"] = map[string]any{"include_usage": true}
		if b, err := json.Marshal(m); err == nil {
			return b
		}
	}
	return body
}

func extractRequestMeta(inProto, urlPath string, body []byte) (string, bool) {
	if inProto == "gemini" {
		// /v1beta/models/<model>:generateContent or :streamGenerateContent
		stream := strings.Contains(urlPath, "streamGenerateContent")
		if idx := strings.Index(urlPath, "/models/"); idx >= 0 {
			rest := urlPath[idx+len("/models/"):]
			if colon := strings.Index(rest, ":"); colon >= 0 {
				return rest[:colon], stream
			}
			return rest, stream
		}
		return "", stream
	}
	var meta struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(body, &meta)
	return meta.Model, meta.Stream
}

func extractAuthToken(r *http.Request) string {
	if v := r.Header.Get("x-api-key"); v != "" {
		return v
	}
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return r.URL.Query().Get("key")
}

func detectAgent(r *http.Request) string {
	if h := strings.TrimSpace(r.Header.Get("X-Reef-Agent")); h != "" {
		return strings.ToLower(h)
	}
	// Virtual key convention: rk-<agent>-...
	tok := extractAuthToken(r)
	if strings.HasPrefix(tok, "rk-") {
		parts := strings.SplitN(tok, "-", 3)
		if len(parts) >= 2 && parts[1] != "" {
			name := strings.ToLower(parts[1])
			if name == "claude" {
				return "claude-code"
			}
			return name
		}
	}
	ua := strings.ToLower(r.Header.Get("User-Agent"))
	switch {
	case strings.Contains(ua, "claude-cli"), strings.Contains(ua, "claude-code"), strings.Contains(ua, "anthropic"):
		return "claude-code"
	case strings.Contains(ua, "codex"):
		return "codex"
	case strings.Contains(ua, "pi-coding"), strings.Contains(ua, "pi-agent"):
		return "pi"
	case strings.Contains(ua, "opencode"):
		return "opencode"
	case strings.Contains(ua, "cursor"):
		return "cursor"
	case strings.Contains(ua, "antigravity"):
		return "antigravity"
	case strings.Contains(ua, "curl"):
		return "curl"
	case ua == "":
		return "unknown"
	default:
		if sp := strings.IndexAny(ua, "/ "); sp > 0 {
			return ua[:sp]
		}
		return ua
	}
}

func isRetryableStatus(code int) bool {
	return code == 429 || code == 402 || code == 401 || code == 403 || code >= 500
}

func writeProxyError(w http.ResponseWriter, proto string, status int, msg string) {
	if proto == "anthropic" {
		writeJSON(w, status, map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "api_error",
				"message": msg,
			},
		})
		return
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    "reef_gateway_error",
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func truncatePreview(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

type pipeResponseWriter struct {
	w      io.Writer
	header http.Header
}

func (p *pipeResponseWriter) Header() http.Header {
	if p.header == nil {
		p.header = make(http.Header)
	}
	return p.header
}

func (p *pipeResponseWriter) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeResponseWriter) WriteHeader(int)             {}
func (p *pipeResponseWriter) Flush()                      {}
