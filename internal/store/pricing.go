package store

import "strings"

// ModelPrice holds USD cost per 1,000,000 tokens.
type ModelPrice struct {
	Input      float64
	Output     float64
	CacheRead  float64
	CacheWrite float64
}

var priceTable = []struct {
	prefix string
	price  ModelPrice
}{
	// Anthropic
	{"claude-opus-4", ModelPrice{Input: 15.0, Output: 75.0, CacheRead: 1.5, CacheWrite: 18.75}},
	{"claude-sonnet-4", ModelPrice{Input: 3.0, Output: 15.0, CacheRead: 0.3, CacheWrite: 3.75}},
	{"claude-3-7-sonnet", ModelPrice{Input: 3.0, Output: 15.0, CacheRead: 0.3, CacheWrite: 3.75}},
	{"claude-3-5-sonnet", ModelPrice{Input: 3.0, Output: 15.0, CacheRead: 0.3, CacheWrite: 3.75}},
	{"claude-haiku-4", ModelPrice{Input: 0.8, Output: 4.0, CacheRead: 0.08, CacheWrite: 1.0}},
	{"claude-3-5-haiku", ModelPrice{Input: 0.8, Output: 4.0, CacheRead: 0.08, CacheWrite: 1.0}},
	// OpenAI
	{"gpt-5", ModelPrice{Input: 2.5, Output: 10.0, CacheRead: 0.625}},
	{"gpt-4.1-mini", ModelPrice{Input: 0.4, Output: 1.6, CacheRead: 0.1}},
	{"gpt-4.1-nano", ModelPrice{Input: 0.1, Output: 0.4, CacheRead: 0.025}},
	{"gpt-4.1", ModelPrice{Input: 2.0, Output: 8.0, CacheRead: 0.5}},
	{"gpt-4o-mini", ModelPrice{Input: 0.15, Output: 0.6, CacheRead: 0.075}},
	{"gpt-4o", ModelPrice{Input: 2.5, Output: 10.0, CacheRead: 1.25}},
	{"o4-mini", ModelPrice{Input: 1.1, Output: 4.4, CacheRead: 0.275}},
	{"o3-mini", ModelPrice{Input: 1.1, Output: 4.4, CacheRead: 0.55}},
	{"o3", ModelPrice{Input: 10.0, Output: 40.0, CacheRead: 2.5}},
	// Gemini
	{"gemini-2.5-pro", ModelPrice{Input: 1.25, Output: 10.0, CacheRead: 0.31}},
	{"gemini-2.5-flash", ModelPrice{Input: 0.15, Output: 0.6, CacheRead: 0.0375}},
	{"gemini-2.0-flash", ModelPrice{Input: 0.1, Output: 0.4, CacheRead: 0.025}},
	// DeepSeek
	{"deepseek-reasoner", ModelPrice{Input: 0.55, Output: 2.19, CacheRead: 0.14}},
	{"deepseek-r1", ModelPrice{Input: 0.55, Output: 2.19, CacheRead: 0.14}},
	{"deepseek-chat", ModelPrice{Input: 0.27, Output: 1.10, CacheRead: 0.07}},
	{"deepseek-v3", ModelPrice{Input: 0.27, Output: 1.10, CacheRead: 0.07}},
	{"deepseek", ModelPrice{Input: 0.27, Output: 1.10, CacheRead: 0.07}},
	// Local / Free
	{"ollama", ModelPrice{}},
	{"qwen", ModelPrice{}},
	{"llama", ModelPrice{}},
}

// LookupPrice resolves approximate USD per 1M token pricing for a model name.
func LookupPrice(model string) ModelPrice {
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}
	for _, entry := range priceTable {
		if strings.HasPrefix(m, entry.prefix) {
			return entry.price
		}
	}
	return ModelPrice{}
}

// EstimateCost computes estimated USD cost for token usage.
func EstimateCost(model string, inputTokens, outputTokens, cacheReadTokens, cacheWriteTokens int64) float64 {
	p := LookupPrice(model)
	const perMillion = 1_000_000.0
	return (float64(inputTokens)*p.Input +
		float64(outputTokens)*p.Output +
		float64(cacheReadTokens)*p.CacheRead +
		float64(cacheWriteTokens)*p.CacheWrite) / perMillion
}
