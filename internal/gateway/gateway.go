package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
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

func (g *Gateway) ConfigPath() string     { return g.cfgPath }
func (g *Gateway) Pool() *provider.Pool   { return g.pool }
func (g *Gateway) Router() *router.Router { return g.router }
func (g *Gateway) Store() *store.Store    { return g.store }
func (g *Gateway) Hub() *EventHub         { return g.hub }
func (g *Gateway) ActiveRequests() int64  { return g.activeReqs.Load() }
func (g *Gateway) StartedAt() time.Time   { return g.startedAt }

func (g *Gateway) UpdateConfig(next *config.Config, persist bool) error {
	if next == nil {
		return fmt.Errorf("config is nil")
	}
	next = next.Clone()
	next.Normalize()
	g.mu.Lock()
	defer g.mu.Unlock()
	if persist && g.cfgPath != "" {
		if err := config.Save(g.cfgPath, next); err != nil {
			return err
		}
	}
	g.cfg.Store(next)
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
	w.Header().Add("Vary", "Origin")
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		if !allowedCORSOrigin(origin) {
			writeProxyError(w, inProto, http.StatusForbidden, "cross-origin request blocked")
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, x-api-key, anthropic-version, anthropic-beta, X-Reef-Agent")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	}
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
	rawWant := strings.TrimSpace(cfg.Server.AuthToken)
	if rawWant != "" {
		want := config.ResolveSecret(rawWant)
		if want == "" {
			writeProxyError(w, inProto, http.StatusInternalServerError, "gateway auth_token is configured but could not be resolved")
			return
		}
		if extractAuthToken(r) != want {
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

	const maxRequestBytes = 32 << 20
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBytes+1))
	if err != nil {
		writeProxyError(w, inProto, http.StatusBadRequest, "failed to read request body")
		return
	}
	if len(rawBody) > maxRequestBytes {
		writeProxyError(w, inProto, http.StatusRequestEntityTooLarge, "request body is too large")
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
		msg := fmt.Sprintf("no enabled provider/route found for model %q", requestedModel)
		if avail := g.router.ListModels(); len(avail) > 0 {
			shown := avail
			extra := ""
			if len(shown) > 10 {
				shown = shown[:10]
				extra = fmt.Sprintf(" (+%d more)", len(avail)-10)
			}
			msg += fmt.Sprintf("; available models: %s%s (run `reef models` or `reef sync all`)", strings.Join(shown, ", "), extra)
		} else {
			msg += "; no active models configured (run `reef doctor`)"
		}
		writeProxyError(w, inProto, http.StatusServiceUnavailable, msg)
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
		attemptTimeout := g.attemptTimeout(cand.Provider)
		for keyTry := range maxKeyTries {
			apiKey, keyCount := g.pool.PickAPIKey(cand.Provider.ID)
			if keyCount > 0 && apiKey == "" {
				trace = append(trace, cand.Provider.ID+":all_keys_cooling")
				lastErr = "all API keys are in cooldown"
				lastStatus = http.StatusTooManyRequests
				g.pool.MarkFailure(cand.Provider.ID, http.StatusTooManyRequests, lastErr)
				break
			}
			attemptCtx, cancel := context.WithCancel(r.Context())
			if !isStream {
				attemptCtx, cancel = context.WithTimeout(r.Context(), attemptTimeout)
			}
			upReq, translateMode, err := buildUpstreamRequest(attemptCtx, r.Header, cand, apiKey, inProto, pathSuffix, r.URL.RawQuery, rawBody, isStream)
			if err != nil {
				cancel()
				trace = append(trace, fmt.Sprintf("%s:build_err(%v)", cand.Provider.ID, err))
				lastErr = err.Error()
				break
			}
			lastTranslateMode = translateMode

			attemptStart := time.Now()
			resp, err := g.pool.HTTPClient(cand.Provider.ID).Do(upReq)
			headerMs := time.Since(attemptStart).Milliseconds()
			if err != nil {
				cancel()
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
				resp.Body = newIdleTimeoutBody(resp.Body, attemptTimeout, isStream, cancel)
				fw := &firstByteWriter{ResponseWriter: w, started: attemptStart}
				usage, respPreview, streamErr := writeUpstreamResponse(fw, resp, inProto, translateMode, requestedModel, isStream, cfg.Defaults.LogPayloads)
				_ = resp.Body.Close()
				cancel()

				firstByteMs := headerMs
				if isStream {
					if v := fw.firstMs(); v > 0 {
						firstByteMs = v
					}
				}
				if streamErr != nil && r.Context().Err() == nil {
					g.pool.MarkFailure(cand.Provider.ID, http.StatusBadGateway, streamErr.Error())
					if !fw.wrote {
						writeProxyError(w, inProto, http.StatusBadGateway, streamErr.Error())
					}
				} else {
					g.pool.MarkSuccess(cand.Provider.ID, firstByteMs)
				}

				rec := g.newRequestRecord(reqStart, agent, inProto, requestedModel, cand,
					resp.StatusCode, isStream, firstByteMs, attempt+keyTry, trace, usage, streamErr,
					rawBody, respPreview, cfg.Defaults.LogPayloads)
				g.recordAndPublish(rec)
				return
			}

			// If an OpenAI-compat relay doesn't implement /v1/responses (404/405/501),
			// transparently fall back to /v1/chat/completions with Responses <-> Chat translation.
			if inProto == "openai-responses" && translateMode == translateNone &&
				(resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented) {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
				if fbReq, fbMode, fbErr := buildResponsesFallbackRequest(attemptCtx, cand, apiKey, rawBody, isStream); fbErr == nil {
					fbStart := time.Now()
					fbResp, fbDoErr := g.pool.HTTPClient(cand.Provider.ID).Do(fbReq)
					if fbDoErr == nil {
						fbHeaderMs := time.Since(fbStart).Milliseconds()
						if fbResp.StatusCode >= 200 && fbResp.StatusCode < 300 {
							fbResp.Body = newIdleTimeoutBody(fbResp.Body, attemptTimeout, isStream, cancel)
							fw := &firstByteWriter{ResponseWriter: w, started: fbStart}
							usage, respPreview, streamErr := writeUpstreamResponse(fw, fbResp, inProto, fbMode, requestedModel, isStream, cfg.Defaults.LogPayloads)
							_ = fbResp.Body.Close()
							cancel()
							firstByteMs := fbHeaderMs
							if isStream {
								if v := fw.firstMs(); v > 0 {
									firstByteMs = v
								}
							}
							if streamErr != nil && r.Context().Err() == nil {
								g.pool.MarkFailure(cand.Provider.ID, http.StatusBadGateway, streamErr.Error())
								if !fw.wrote {
									writeProxyError(w, inProto, http.StatusBadGateway, streamErr.Error())
								}
							} else {
								g.pool.MarkSuccess(cand.Provider.ID, firstByteMs)
							}
							rec := g.newRequestRecord(reqStart, agent, inProto, requestedModel, cand,
								fbResp.StatusCode, isStream, firstByteMs, attempt+keyTry,
								append(trace, cand.Provider.ID+":responses->chat"), usage, streamErr,
								rawBody, respPreview, cfg.Defaults.LogPayloads)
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
			cancel()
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
			// Always try the next candidate, including for 400/404/422: a different
			// provider may support a model, parameter, or endpoint that this one does not.
			break
		}
	}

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

func (g *Gateway) newRequestRecord(
	startedAt time.Time,
	agent, protocolName, requestedModel string,
	cand router.Candidate,
	statusCode int,
	stream bool,
	ttftMs int64,
	retries int,
	trace []string,
	usage protocol.Usage,
	responseErr error,
	requestBody []byte,
	responsePreview string,
	logPayloads bool,
) *store.RequestRecord {
	record := &store.RequestRecord{
		Timestamp:        startedAt,
		Agent:            agent,
		Protocol:         protocolName,
		RequestedModel:   requestedModel,
		ResolvedModel:    cand.UpstreamModel,
		ProviderID:       cand.Provider.ID,
		StatusCode:       statusCode,
		Stream:           stream,
		TTFTMs:           ttftMs,
		LatencyMs:        time.Since(startedAt).Milliseconds(),
		InputTokens:      usage.InputTokens,
		OutputTokens:     usage.OutputTokens,
		CacheReadTokens:  usage.CacheReadTokens,
		CacheWriteTokens: usage.CacheWriteTokens,
		CostUSD:          calcProviderCost(cand.UpstreamModel, requestedModel, cand.Provider.PriceMultiplier, usage),
		Retries:          retries,
		FailoverTrace:    strings.Join(trace, " -> "),
	}
	if responseErr != nil {
		record.ErrorMsg = responseErr.Error()
	}
	if logPayloads {
		record.RequestPreview = truncatePreview(string(requestBody), 500)
		record.ResponsePreview = truncatePreview(responsePreview, 500)
	}
	return record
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

func (g *Gateway) attemptTimeout(pc config.ProviderConfig) time.Duration {
	sec := g.ConfigSnapshot().Server.RequestTimeoutSec
	if pc.TimeoutSec > 0 {
		sec = pc.TimeoutSec
	}
	if sec <= 0 {
		sec = 180
	}
	return time.Duration(sec) * time.Second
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

// firstByteWriter records when the first response body byte reaches the client,
// which is the actual TTFT instead of upstream header latency.
type firstByteWriter struct {
	http.ResponseWriter
	started time.Time
	once    sync.Once
	first   time.Duration
	wrote   bool
}

func (w *firstByteWriter) WriteHeader(code int) {
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *firstByteWriter) Write(p []byte) (int, error) {
	w.wrote = true
	if len(p) > 0 {
		w.once.Do(func() { w.first = time.Since(w.started) })
	}
	return w.ResponseWriter.Write(p)
}

func (w *firstByteWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *firstByteWriter) firstMs() int64 {
	if w.first <= 0 {
		return 0
	}
	return w.first.Milliseconds()
}

// idleTimeoutBody cancels a streaming attempt when the upstream sends no bytes
// for the configured timeout. Non-streaming attempts rely on context deadlines.
type idleTimeoutBody struct {
	body    io.ReadCloser
	timeout time.Duration
	cancel  context.CancelFunc
	mu      sync.Mutex
	timer   *time.Timer
	closed  bool
}

func newIdleTimeoutBody(body io.ReadCloser, timeout time.Duration, stream bool, cancel context.CancelFunc) io.ReadCloser {
	if !stream || timeout <= 0 {
		return body
	}
	b := &idleTimeoutBody{body: body, timeout: timeout, cancel: cancel}
	b.timer = time.AfterFunc(timeout, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if !b.closed {
			b.cancel()
		}
	})
	return b
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 {
		b.mu.Lock()
		if !b.closed && b.timer != nil {
			b.timer.Reset(b.timeout)
		}
		b.mu.Unlock()
	}
	if err != nil {
		b.stopTimer()
	}
	return n, err
}

func (b *idleTimeoutBody) Close() error {
	b.stopTimer()
	return b.body.Close()
}

func (b *idleTimeoutBody) stopTimer() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	if b.timer != nil {
		b.timer.Stop()
	}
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
			sawFinish := false
			for scanner.Scan() {
				line := scanner.Text()
				protocol.ParseSSEUsageLine(line, &usage)
				if inProto == "openai" {
					line = normalizeOpenAISSELine(line, &sawFinish)
				}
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
	const maxResponseBytes = 32 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return usage, "", err
	}
	if len(body) > maxResponseBytes {
		return usage, "", fmt.Errorf("upstream response exceeds %d bytes", maxResponseBytes)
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

// allowedCORSOrigin permits loopback web UIs (including arbitrary local ports)
// while rejecting arbitrary internet origins. CORS does not protect loopback
// callers, so the gateway token remains the primary control.
func allowedCORSOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.Trim(u.Hostname(), "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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

// normalizeOpenAISSELine fixes a common OpenAI-compat upstream quirk where the
// trailing usage chunk sent after finish_reason still includes a dummy
// choices[0] entry with an empty delta and missing/null finish_reason instead
// of choices: []. Strict clients reject that as an inconsistent finish reason.
func normalizeOpenAISSELine(line string, sawFinish *bool) string {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "data:") {
		return line
	}
	payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if payload == "" || payload == "[DONE]" || !strings.HasPrefix(payload, "{") {
		return line
	}
	if !strings.Contains(payload, "finish_reason") && (!*sawFinish || !strings.Contains(payload, `"usage"`)) {
		return line
	}
	var chunk map[string]any
	if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
		return line
	}
	choices, _ := chunk["choices"].([]any)
	if len(choices) == 0 {
		return line
	}
	for _, raw := range choices {
		if c, ok := raw.(map[string]any); ok {
			if fr, _ := c["finish_reason"].(string); fr != "" {
				*sawFinish = true
			}
		}
	}
	if !*sawFinish || chunk["usage"] == nil || len(choices) != 1 {
		return line
	}
	c0, ok := choices[0].(map[string]any)
	if !ok {
		return line
	}
	if fr, _ := c0["finish_reason"].(string); fr != "" {
		return line
	}
	if delta, ok := c0["delta"].(map[string]any); ok && len(delta) > 0 {
		return line
	}
	chunk["choices"] = []any{}
	b, err := json.Marshal(chunk)
	if err != nil {
		return line
	}
	return "data: " + string(b)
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
