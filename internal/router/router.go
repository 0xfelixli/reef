package router

import (
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/provider"
)

type Candidate struct {
	Provider      config.ProviderConfig
	UpstreamModel string
	RouteName     string
}

type RouteInfo struct {
	Name         string               `json:"name"`
	Strategy     string               `json:"strategy"`
	ActiveTarget int                  `json:"active_target"`
	Targets      []config.RouteTarget `json:"targets"`
}

type Router struct {
	mu      sync.RWMutex
	cfg     *config.Config
	pool    *provider.Pool
	rrCount map[string]*atomic.Uint64
}

func New(cfg *config.Config, pool *provider.Pool) *Router {
	return &Router{
		cfg:     cfg.Clone(),
		pool:    pool,
		rrCount: make(map[string]*atomic.Uint64),
	}
}

func (r *Router) Reload(cfg *config.Config) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = cfg.Clone()
}

func (r *Router) Resolve(agent, requestedModel string) []Candidate {
	r.mu.RLock()
	cfg := r.cfg
	r.mu.RUnlock()

	model := strings.TrimSpace(requestedModel)
	if agent != "" {
		if overrides, ok := cfg.AgentOverrides[agent]; ok {
			if mapped, ok := overrides[model]; ok && mapped != "" {
				model = mapped
			}
		}
	}

	provMap := make(map[string]config.ProviderConfig, len(cfg.Providers))
	for _, p := range cfg.Providers {
		provMap[p.ID] = p
	}

	// 1. Explicit route match
	if route, ok := cfg.Routes[model]; ok && len(route.Targets) > 0 {
		return r.buildRouteCandidates(model, route, provMap, cfg.Defaults.RouteMode)
	}

	// 2. Explicit "providerID/model" syntax
	if slash := strings.Index(model, "/"); slash > 0 {
		pid := model[:slash]
		umodel := model[slash+1:]
		if pc, ok := provMap[pid]; ok && pc.Enabled {
			resolved := umodel
			for up, alias := range pc.ModelAliases {
				if strings.TrimSpace(alias) != "" && strings.EqualFold(strings.TrimSpace(alias), umodel) {
					resolved = up
					break
				}
			}
			return []Candidate{{
				Provider:      pc,
				UpstreamModel: resolved,
				RouteName:     "direct:" + pid,
			}}
		}
	}

	// 3. Implicit match by provider model alias, declared models, or type heuristics
	type matchedProv struct {
		pc       config.ProviderConfig
		upstream string
	}
	var matched []matchedProv
	for _, pc := range cfg.Providers {
		if !providerHasCreds(pc) {
			continue
		}
		hit := ""
		// Check alias match first (upstream -> alias)
		for up, alias := range pc.ModelAliases {
			if strings.TrimSpace(alias) != "" && strings.EqualFold(strings.TrimSpace(alias), model) {
				hit = up
				break
			}
		}
		if hit == "" {
			for _, m := range pc.Models {
				if strings.EqualFold(m, model) {
					hit = m
					break
				}
			}
		}
		if hit != "" {
			matched = append(matched, matchedProv{pc: pc, upstream: hit})
		}
	}
	if len(matched) == 0 {
		wantType := inferProviderType(model)
		for _, pc := range cfg.Providers {
			if !providerHasCreds(pc) {
				continue
			}
			if wantType != "" && strings.EqualFold(pc.Type, wantType) {
				matched = append(matched, matchedProv{pc: pc, upstream: model})
			}
		}
	}
	// Fallback to any enabled + credentialed openai-compat if still empty
	if len(matched) == 0 {
		for _, pc := range cfg.Providers {
			if providerHasCreds(pc) && (pc.Type == "openai-compat" || pc.Type == "openai") {
				matched = append(matched, matchedProv{pc: pc, upstream: model})
			}
		}
	}

	sort.SliceStable(matched, func(i, j int) bool {
		return matched[i].pc.Priority < matched[j].pc.Priority
	})
	var cands []Candidate
	for _, mp := range matched {
		cands = append(cands, Candidate{
			Provider:      mp.pc,
			UpstreamModel: mp.upstream,
			RouteName:     "auto",
		})
	}
	return r.orderByHealth(cands)
}

func (r *Router) buildRouteCandidates(routeName string, route config.RouteConfig, provMap map[string]config.ProviderConfig, globalMode string) []Candidate {
	targets := route.Targets
	if len(targets) == 0 {
		return nil
	}

	activeIdx := route.ActiveTarget
	if activeIdx < 0 || activeIdx >= len(targets) {
		activeIdx = 0
	}

	// Manual mode: stick to active target first
	if globalMode == config.RouteModeManual || route.Strategy == config.RouteStrategyManual {
		t := targets[activeIdx]
		if pc, ok := provMap[t.Provider]; ok && pc.Enabled {
			um := t.Model
			if um == "" {
				um = routeName
			}
			return []Candidate{{Provider: pc, UpstreamModel: um, RouteName: routeName}}
		}
		return nil
	}

	orderedTargets := make([]config.RouteTarget, 0, len(targets))
	if route.Strategy == config.RouteStrategyRoundRobin {
		r.mu.Lock()
		ctr, ok := r.rrCount[routeName]
		if !ok {
			ctr = &atomic.Uint64{}
			r.rrCount[routeName] = ctr
		}
		r.mu.Unlock()
		totalWeight := 0
		weights := make([]int, len(targets))
		for i, t := range targets {
			w := t.Weight
			if w <= 0 {
				if pc, ok := provMap[t.Provider]; ok && pc.Weight > 0 {
					w = pc.Weight
				} else {
					w = 1
				}
			}
			weights[i] = w
			totalWeight += w
		}
		slot := int((ctr.Add(1) - 1) % uint64(totalWeight))
		start := 0
		for i, w := range weights {
			if slot < w {
				start = i
				break
			}
			slot -= w
		}
		for i := 0; i < len(targets); i++ {
			orderedTargets = append(orderedTargets, targets[(start+i)%len(targets)])
		}
	} else {
		// Failover: start from ActiveTarget, then the rest in order
		orderedTargets = append(orderedTargets, targets[activeIdx])
		for i, t := range targets {
			if i != activeIdx {
				orderedTargets = append(orderedTargets, t)
			}
		}
	}

	var cands []Candidate
	for _, t := range orderedTargets {
		pc, ok := provMap[t.Provider]
		if !ok || !pc.Enabled {
			continue
		}
		um := t.Model
		if um == "" {
			um = routeName
		}
		cands = append(cands, Candidate{
			Provider:      pc,
			UpstreamModel: um,
			RouteName:     routeName,
		})
	}
	return r.orderByHealth(cands)
}

func (r *Router) orderByHealth(cands []Candidate) []Candidate {
	if len(cands) <= 1 || r.pool == nil {
		return cands
	}
	var healthy, cooling []Candidate
	for _, c := range cands {
		if r.pool.IsInCooldown(c.Provider.ID) {
			cooling = append(cooling, c)
		} else {
			healthy = append(healthy, c)
		}
	}
	sort.SliceStable(cooling, func(i, j int) bool {
		return r.pool.CooldownUntil(cooling[i].Provider.ID).Before(r.pool.CooldownUntil(cooling[j].Provider.ID))
	})
	return append(healthy, cooling...)
}

func inferProviderType(model string) string {
	m := strings.ToLower(model)
	switch {
	case strings.HasPrefix(m, "claude"):
		return "anthropic"
	case strings.HasPrefix(m, "gemini"):
		return "gemini"
	case strings.HasPrefix(m, "gpt"), strings.HasPrefix(m, "o1"), strings.HasPrefix(m, "o3"), strings.HasPrefix(m, "o4"):
		return "openai"
	default:
		return ""
	}
}

func (r *Router) ListRoutes() []RouteInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]RouteInfo, 0, len(r.cfg.Routes))
	for name, rc := range r.cfg.Routes {
		out = append(out, RouteInfo{
			Name:         name,
			Strategy:     rc.Strategy,
			ActiveTarget: rc.ActiveTarget,
			Targets:      rc.Targets,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

type ModelEntry struct {
	ID            string   `json:"id"`
	UpstreamModel string   `json:"upstream_model,omitempty"`
	ProviderID    string   `json:"provider_id"`
	ProviderName  string   `json:"provider_name"`
	ProviderType  string   `json:"provider_type"`
	IsAlias       bool     `json:"is_alias,omitempty"`
	IsRoute       bool     `json:"is_route,omitempty"`
	Providers     []string `json:"providers,omitempty"`
}

func appendUniqueString(slice []string, v string) []string {
	for _, s := range slice {
		if s == v {
			return slice
		}
	}
	return append(slice, v)
}

func providerHasCreds(p config.ProviderConfig) bool {
	if !p.Enabled {
		return false
	}
	if strings.EqualFold(p.Type, "ollama") {
		return true
	}
	return len(p.EffectiveAPIKeys()) > 0
}

// ListActiveModels returns only models backed by enabled, credentialed providers.
func (r *Router) ListActiveModels() []ModelEntry {
	r.mu.RLock()
	defer r.mu.RUnlock()

	provMap := make(map[string]config.ProviderConfig, len(r.cfg.Providers))
	for _, p := range r.cfg.Providers {
		provMap[p.ID] = p
	}

	byID := make(map[string]int)
	var out []ModelEntry

	// 1. Enabled + credentialed providers' explicitly configured models
	for _, p := range r.cfg.Providers {
		if !providerHasCreds(p) {
			continue
		}
		for _, m := range p.Models {
			m = strings.TrimSpace(m)
			if m == "" {
				continue
			}
			// Every provider model is exposed consistently as providerID/<name>,
			// where <name> is the explicit alias if configured, otherwise the upstream model.
			// Explicit routes remain prefix-less for cross-provider failover.
			displayName := m
			isAlias := false
			if alias := strings.TrimSpace(p.ModelAliases[m]); alias != "" {
				displayName = alias
				isAlias = true
			}
			entryID := p.ID + "/" + displayName
			if _, isRoute := r.cfg.Routes[entryID]; isRoute {
				continue // routes take precedence in Resolve
			}
			if idx, ok := byID[entryID]; ok {
				out[idx].Providers = appendUniqueString(out[idx].Providers, p.ID)
			} else {
				byID[entryID] = len(out)
				out = append(out, ModelEntry{
					ID:            entryID,
					UpstreamModel: m,
					ProviderID:    p.ID,
					ProviderName:  p.Name,
					ProviderType:  p.Type,
					IsAlias:       isAlias,
					Providers:     []string{p.ID},
				})
			}
		}
	}

	// 2. Explicit routes that have at least one enabled + credentialed target
	for name, rc := range r.cfg.Routes {
		if _, ok := byID[name]; ok {
			continue
		}
		var first *config.ProviderConfig
		var provs []string
		for _, t := range rc.Targets {
			if p, ok := provMap[t.Provider]; ok && providerHasCreds(p) {
				if first == nil {
					cp := p
					first = &cp
				}
				provs = appendUniqueString(provs, p.ID)
			}
		}
		if first != nil {
			byID[name] = len(out)
			out = append(out, ModelEntry{
				ID:           name,
				ProviderID:   first.ID,
				ProviderName: first.Name,
				ProviderType: first.Type,
				IsRoute:      true,
				Providers:    provs,
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].ProviderID != out[j].ProviderID {
			return out[i].ProviderID < out[j].ProviderID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (r *Router) ListModels() []string {
	active := r.ListActiveModels()
	out := make([]string, 0, len(active))
	for _, m := range active {
		out = append(out, m.ID)
	}
	return out
}
