package config

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// ErrProviderNotFound lets callers map a missing provider to a 404.
var ErrProviderNotFound = errors.New("provider not found")

// FindProvider returns a pointer to the live provider entry in the config.
func (c *Config) FindProvider(providerID string) (*ProviderConfig, error) {
	if c == nil {
		return nil, fmt.Errorf("config is nil")
	}
	providerID = strings.TrimSpace(providerID)
	for i := range c.Providers {
		if c.Providers[i].ID == providerID {
			return &c.Providers[i], nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrProviderNotFound, providerID)
}

// ParseModelAliases parses "upstream=alias" entries separated by commas,
// semicolons, or newlines.
func ParseModelAliases(raw string) (map[string]string, error) {
	out := map[string]string{}
	seen := map[string]string{} // lower(alias) -> upstream
	for _, token := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	}) {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		upstream, alias, ok := strings.Cut(token, "=")
		if !ok {
			return nil, fmt.Errorf("invalid alias %q: use upstream=alias", token)
		}
		upstream = strings.TrimSpace(upstream)
		alias = strings.TrimSpace(alias)
		if upstream == "" || alias == "" {
			return nil, fmt.Errorf("invalid alias %q: both sides are required", token)
		}
		if strings.ContainsAny(alias, " \t") {
			return nil, fmt.Errorf("alias %q must not contain whitespace", alias)
		}
		if prev, ok := seen[strings.ToLower(alias)]; ok && !strings.EqualFold(prev, upstream) {
			return nil, fmt.Errorf("alias %q is used by both %q and %q", alias, prev, upstream)
		}
		seen[strings.ToLower(alias)] = upstream
		out[upstream] = alias
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// FormatModelAliases renders aliases as "upstream=alias, ..." sorted by upstream.
func FormatModelAliases(aliases map[string]string) string {
	if len(aliases) == 0 {
		return ""
	}
	keys := make([]string, 0, len(aliases))
	for upstream := range aliases {
		keys = append(keys, upstream)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, upstream := range keys {
		parts = append(parts, upstream+"="+aliases[upstream])
	}
	return strings.Join(parts, ", ")
}

// ValidateModelAliases checks a full alias map against a provider's models and
// the configured route names, which take precedence during resolution.
func (c *Config) ValidateModelAliases(providerID string, models []string, aliases map[string]string) error {
	if len(aliases) == 0 {
		return nil
	}
	keys := make([]string, 0, len(aliases))
	for upstream := range aliases {
		keys = append(keys, upstream)
	}
	sort.Strings(keys)

	seen := make(map[string]string, len(aliases)) // lower(alias) -> upstream
	for _, upstream := range keys {
		upstream = strings.TrimSpace(upstream)
		alias := strings.TrimSpace(aliases[upstream])
		if upstream == "" {
			return fmt.Errorf("alias map for provider %q has an empty upstream model", providerID)
		}
		if alias == "" {
			return fmt.Errorf("alias for %q on provider %q is empty", upstream, providerID)
		}
		if strings.ContainsAny(alias, " \t") {
			return fmt.Errorf("alias %q must not contain whitespace", alias)
		}
		if prev, ok := seen[strings.ToLower(alias)]; ok && !strings.EqualFold(prev, upstream) {
			return fmt.Errorf("alias %q is already used by %q on provider %q", alias, prev, providerID)
		}
		seen[strings.ToLower(alias)] = upstream
		for _, model := range models {
			if !strings.EqualFold(strings.TrimSpace(model), upstream) && strings.EqualFold(strings.TrimSpace(model), alias) {
				return fmt.Errorf("alias %q collides with existing model %q on provider %q", alias, model, providerID)
			}
		}
		if c != nil {
			if _, ok := c.Routes[alias]; ok {
				return fmt.Errorf("alias %q collides with route %q; routes take precedence in resolution", alias, alias)
			}
		}
	}
	return nil
}

// SetProviderModelAlias adds or replaces one alias after validating the whole map.
func (c *Config) SetProviderModelAlias(providerID, upstream, alias string) error {
	p, err := c.FindProvider(providerID)
	if err != nil {
		return err
	}
	upstream = strings.TrimSpace(upstream)
	alias = strings.TrimSpace(alias)
	if upstream == "" {
		return fmt.Errorf("upstream model name is required")
	}
	if alias == "" {
		return fmt.Errorf("alias name is required")
	}
	next := cloneStringMap(p.ModelAliases)
	if next == nil {
		next = map[string]string{}
	}
	next[upstream] = alias
	if err := c.ValidateModelAliases(providerID, p.Models, next); err != nil {
		return err
	}
	p.ModelAliases = next
	return nil
}

// RemoveProviderModelAlias deletes one upstream alias.
func (c *Config) RemoveProviderModelAlias(providerID, upstream string) error {
	p, err := c.FindProvider(providerID)
	if err != nil {
		return err
	}
	upstream = strings.TrimSpace(upstream)
	if _, ok := p.ModelAliases[upstream]; !ok {
		return fmt.Errorf("provider %q has no alias for upstream model %q", providerID, upstream)
	}
	delete(p.ModelAliases, upstream)
	if len(p.ModelAliases) == 0 {
		p.ModelAliases = nil
	}
	return nil
}
