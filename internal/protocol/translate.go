package protocol

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// ExtractUsageFromJSON extracts token usage from non-streaming OpenAI, Anthropic, or Gemini responses.
func ExtractUsageFromJSON(proto string, body []byte) Usage {
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		return Usage{}
	}
	var u Usage
	if usageObj, ok := root["usage"].(map[string]any); ok {
		u.InputTokens = firstInt64(usageObj, "input_tokens", "prompt_tokens")
		u.OutputTokens = firstInt64(usageObj, "output_tokens", "completion_tokens")
		u.CacheReadTokens = firstInt64(usageObj, "cache_read_input_tokens")
		u.CacheWriteTokens = firstInt64(usageObj, "cache_creation_input_tokens")
		if details, ok := usageObj["prompt_tokens_details"].(map[string]any); ok && u.CacheReadTokens == 0 {
			u.CacheReadTokens = firstInt64(details, "cached_tokens")
		}
		if details, ok := usageObj["input_tokens_details"].(map[string]any); ok && u.CacheReadTokens == 0 {
			u.CacheReadTokens = firstInt64(details, "cached_tokens")
		}
		return u
	}
	if meta, ok := root["usageMetadata"].(map[string]any); ok {
		u.InputTokens = firstInt64(meta, "promptTokenCount")
		u.OutputTokens = firstInt64(meta, "candidatesTokenCount")
		u.CacheReadTokens = firstInt64(meta, "cachedContentTokenCount")
	}
	return u
}

// ParseSSEUsageLine updates usage from a single SSE `data: ...` line.
func ParseSSEUsageLine(line string, u *Usage) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "data:") {
		return
	}
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if payload == "" || payload == "[DONE]" {
		return
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(payload), &obj); err != nil {
		return
	}
	// OpenAI / Anthropic message_delta usage
	if usageObj, ok := obj["usage"].(map[string]any); ok {
		if v := firstInt64(usageObj, "input_tokens", "prompt_tokens"); v > 0 {
			u.InputTokens = v
		}
		if v := firstInt64(usageObj, "output_tokens", "completion_tokens"); v > 0 {
			u.OutputTokens = v
		}
		if v := firstInt64(usageObj, "cache_read_input_tokens"); v > 0 {
			u.CacheReadTokens = v
		}
		if v := firstInt64(usageObj, "cache_creation_input_tokens"); v > 0 {
			u.CacheWriteTokens = v
		}
		if details, ok := usageObj["prompt_tokens_details"].(map[string]any); ok {
			if v := firstInt64(details, "cached_tokens"); v > 0 {
				u.CacheReadTokens = v
			}
		}
	}
	// Anthropic message_start carries nested message.usage
	if msgObj, ok := obj["message"].(map[string]any); ok {
		if usageObj, ok := msgObj["usage"].(map[string]any); ok {
			if v := firstInt64(usageObj, "input_tokens"); v > 0 {
				u.InputTokens = v
			}
			if v := firstInt64(usageObj, "cache_read_input_tokens"); v > 0 {
				u.CacheReadTokens = v
			}
			if v := firstInt64(usageObj, "cache_creation_input_tokens"); v > 0 {
				u.CacheWriteTokens = v
			}
		}
	}
	// OpenAI Responses API response.completed carries response.usage
	if respObj, ok := obj["response"].(map[string]any); ok {
		if usageObj, ok := respObj["usage"].(map[string]any); ok {
			if v := firstInt64(usageObj, "input_tokens"); v > 0 {
				u.InputTokens = v
			}
			if v := firstInt64(usageObj, "output_tokens"); v > 0 {
				u.OutputTokens = v
			}
		}
	}
	// Gemini usageMetadata
	if meta, ok := obj["usageMetadata"].(map[string]any); ok {
		if v := firstInt64(meta, "promptTokenCount"); v > 0 {
			u.InputTokens = v
		}
		if v := firstInt64(meta, "candidatesTokenCount"); v > 0 {
			u.OutputTokens = v
		}
		if v := firstInt64(meta, "cachedContentTokenCount"); v > 0 {
			u.CacheReadTokens = v
		}
	}
}

func firstInt64(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch n := v.(type) {
			case float64:
				return int64(n)
			case int64:
				return n
			case int:
				return int64(n)
			}
		}
	}
	return 0
}

// ReplaceModelField replaces top-level "model" in JSON request payload.
func ReplaceModelField(body []byte, upstreamModel string) ([]byte, error) {
	if upstreamModel == "" {
		return body, nil
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body, err
	}
	m["model"] = upstreamModel
	return json.Marshal(m)
}

// AnthropicToOpenAIRequest converts an Anthropic /v1/messages request into an OpenAI /v1/chat/completions request.
func AnthropicToOpenAIRequest(body []byte, upstreamModel string) ([]byte, bool, error) {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, false, err
	}
	out := map[string]any{
		"model": upstreamModel,
	}
	var messages []map[string]any

	// System prompt
	if sys, ok := req["system"]; ok {
		if sysText := extractTextContent(sys); sysText != "" {
			messages = append(messages, map[string]any{
				"role":    "system",
				"content": sysText,
			})
		}
	}

	// Messages
	if rawMsgs, ok := req["messages"].([]any); ok {
		for _, item := range rawMsgs {
			msg, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := msg["role"].(string)
			content := msg["content"]

			switch c := content.(type) {
			case string:
				messages = append(messages, map[string]any{"role": role, "content": c})
			case []any:
				var textParts []string
				var multiParts []map[string]any
				hasImage := false
				var toolCalls []map[string]any
				var toolResults []map[string]any

				for _, blkRaw := range c {
					blk, ok := blkRaw.(map[string]any)
					if !ok {
						continue
					}
					btype, _ := blk["type"].(string)
					switch btype {
					case "text":
						if t, _ := blk["text"].(string); t != "" {
							textParts = append(textParts, t)
							multiParts = append(multiParts, map[string]any{"type": "text", "text": t})
						}
					case "image":
						if src, ok := blk["source"].(map[string]any); ok {
							srcType, _ := src["type"].(string)
							if srcType == "base64" {
								mt, _ := src["media_type"].(string)
								if mt == "" {
									mt = "image/png"
								}
								data, _ := src["data"].(string)
								if data != "" {
									hasImage = true
									multiParts = append(multiParts, map[string]any{
										"type": "image_url",
										"image_url": map[string]any{
											"url": fmt.Sprintf("data:%s;base64,%s", mt, data),
										},
									})
								}
							} else if srcType == "url" {
								if u, _ := src["url"].(string); u != "" {
									hasImage = true
									multiParts = append(multiParts, map[string]any{
										"type":      "image_url",
										"image_url": map[string]any{"url": u},
									})
								}
							}
						}
					case "tool_use":
						argsBytes, _ := json.Marshal(blk["input"])
						toolCalls = append(toolCalls, map[string]any{
							"id":   blk["id"],
							"type": "function",
							"function": map[string]any{
								"name":      blk["name"],
								"arguments": string(argsBytes),
							},
						})
					case "tool_result":
						toolResults = append(toolResults, map[string]any{
							"role":         "tool",
							"tool_call_id": blk["tool_use_id"],
							"content":      extractTextContent(blk["content"]),
						})
					}
				}
				if len(toolResults) > 0 {
					messages = append(messages, toolResults...)
				}
				if hasImage || len(textParts) > 0 || len(toolCalls) > 0 {
					m := map[string]any{"role": role}
					if hasImage {
						m["content"] = multiParts
					} else if len(textParts) > 0 {
						m["content"] = strings.Join(textParts, "\n")
					} else {
						m["content"] = ""
					}
					if len(toolCalls) > 0 {
						m["tool_calls"] = toolCalls
					}
					messages = append(messages, m)
				}
			}
		}
	}
	out["messages"] = messages

	if v, ok := req["max_tokens"]; ok {
		out["max_tokens"] = v
	}
	if v, ok := req["temperature"]; ok {
		out["temperature"] = v
	}
	if v, ok := req["top_p"]; ok {
		out["top_p"] = v
	}
	if v, ok := req["stop_sequences"]; ok {
		out["stop"] = v
	}
	stream, _ := req["stream"].(bool)
	if stream {
		out["stream"] = true
		out["stream_options"] = map[string]any{"include_usage": true}
	}

	// Tools
	if rawTools, ok := req["tools"].([]any); ok && len(rawTools) > 0 {
		var oaiTools []map[string]any
		for _, tr := range rawTools {
			t, ok := tr.(map[string]any)
			if !ok {
				continue
			}
			oaiTools = append(oaiTools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t["name"],
					"description": t["description"],
					"parameters":  t["input_schema"],
				},
			})
		}
		if len(oaiTools) > 0 {
			out["tools"] = oaiTools
		}
	}
	if tc, ok := req["tool_choice"].(map[string]any); ok {
		switch tc["type"] {
		case "auto":
			out["tool_choice"] = "auto"
		case "any":
			out["tool_choice"] = "required"
		case "none":
			out["tool_choice"] = "none"
		case "tool":
			if name, _ := tc["name"].(string); name != "" {
				out["tool_choice"] = map[string]any{
					"type":     "function",
					"function": map[string]any{"name": name},
				}
			}
		}
	}

	b, err := json.Marshal(out)
	return b, stream, err
}

// OpenAIToAnthropicResponse converts a non-streaming OpenAI response to Anthropic Messages JSON.
func OpenAIToAnthropicResponse(body []byte, requestedModel string) ([]byte, Usage, error) {
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, Usage{}, err
	}
	usage := ExtractUsageFromJSON("openai", body)

	var content []map[string]any
	stopReason := "end_turn"

	if choices, ok := resp["choices"].([]any); ok && len(choices) > 0 {
		if c0, ok := choices[0].(map[string]any); ok {
			if fr, _ := c0["finish_reason"].(string); fr != "" {
				switch fr {
				case "tool_calls":
					stopReason = "tool_use"
				case "length":
					stopReason = "max_tokens"
				default:
					stopReason = "end_turn"
				}
			}
			if msg, ok := c0["message"].(map[string]any); ok {
				if rc, _ := msg["reasoning_content"].(string); rc != "" {
					content = append(content, map[string]any{"type": "thinking", "thinking": rc})
				}
				if txt, _ := msg["content"].(string); txt != "" {
					content = append(content, map[string]any{"type": "text", "text": txt})
				}
				if tcs, ok := msg["tool_calls"].([]any); ok {
					for _, tcRaw := range tcs {
						tc, ok := tcRaw.(map[string]any)
						if !ok {
							continue
						}
						fn, _ := tc["function"].(map[string]any)
						var inputObj any = map[string]any{}
						if argsStr, _ := fn["arguments"].(string); argsStr != "" {
							_ = json.Unmarshal([]byte(argsStr), &inputObj)
						}
						content = append(content, map[string]any{
							"type":  "tool_use",
							"id":    tc["id"],
							"name":  fn["name"],
							"input": inputObj,
						})
					}
				}
			}
		}
	}
	if len(content) == 0 {
		content = append(content, map[string]any{"type": "text", "text": ""})
	}

	id, _ := resp["id"].(string)
	if id == "" {
		id = fmt.Sprintf("msg_%d", time.Now().UnixNano())
	}
	out := map[string]any{
		"id":            id,
		"type":          "message",
		"role":          "assistant",
		"model":         requestedModel,
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage": map[string]any{
			"input_tokens":  usage.InputTokens,
			"output_tokens": usage.OutputTokens,
		},
	}
	b, err := json.Marshal(out)
	return b, usage, err
}

// TranslateOpenAISSEToAnthropic streams OpenAI SSE chunks as Anthropic SSE events.
func TranslateOpenAISSEToAnthropic(r io.Reader, w http.ResponseWriter, requestedModel string, usage *Usage) error {
	flusher, _ := w.(http.Flusher)
	msgID := fmt.Sprintf("msg_%d", time.Now().UnixNano())

	writeEvent := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, string(b))
		if flusher != nil {
			flusher.Flush()
		}
	}

	writeEvent("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            msgID,
			"type":          "message",
			"role":          "assistant",
			"model":         requestedModel,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage": map[string]any{
				"input_tokens":  0,
				"output_tokens": 0,
			},
		},
	})

	textBlockStarted := false
	nextBlockIdx := 0
	thinkingBlockIdx := -1
	textBlockIdx := -1
	toolBlockIdx := map[int]int{}
	stopReason := "end_turn"

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		ParseSSEUsageLine(line, usage)
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		c0, _ := choices[0].(map[string]any)
		if fr, _ := c0["finish_reason"].(string); fr != "" {
			switch fr {
			case "tool_calls":
				stopReason = "tool_use"
			case "length":
				stopReason = "max_tokens"
			default:
				stopReason = "end_turn"
			}
		}
		delta, _ := c0["delta"].(map[string]any)
		if delta == nil {
			continue
		}
		if rc, _ := delta["reasoning_content"].(string); rc != "" {
			if thinkingBlockIdx < 0 {
				thinkingBlockIdx = nextBlockIdx
				nextBlockIdx++
				writeEvent("content_block_start", map[string]any{
					"type":          "content_block_start",
					"index":         thinkingBlockIdx,
					"content_block": map[string]any{"type": "thinking", "thinking": ""},
				})
			}
			writeEvent("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": thinkingBlockIdx,
				"delta": map[string]any{"type": "thinking_delta", "thinking": rc},
			})
		}
		if txt, _ := delta["content"].(string); txt != "" {
			if thinkingBlockIdx >= 0 {
				writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": thinkingBlockIdx})
				thinkingBlockIdx = -1
			}
			if !textBlockStarted || textBlockIdx < 0 {
				textBlockIdx = nextBlockIdx
				nextBlockIdx++
				textBlockStarted = true
				writeEvent("content_block_start", map[string]any{
					"type":          "content_block_start",
					"index":         textBlockIdx,
					"content_block": map[string]any{"type": "text", "text": ""},
				})
			}
			writeEvent("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": textBlockIdx,
				"delta": map[string]any{"type": "text_delta", "text": txt},
			})
		}
		if tcs, ok := delta["tool_calls"].([]any); ok {
			for _, tcRaw := range tcs {
				tc, _ := tcRaw.(map[string]any)
				oaiIdx := int(firstInt64(tc, "index"))
				blkIdx, exists := toolBlockIdx[oaiIdx]
				fn, _ := tc["function"].(map[string]any)
				if !exists {
					if thinkingBlockIdx >= 0 {
						writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": thinkingBlockIdx})
						thinkingBlockIdx = -1
					}
					if textBlockStarted && textBlockIdx >= 0 {
						writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": textBlockIdx})
						textBlockIdx = -1
					}
					blkIdx = nextBlockIdx
					nextBlockIdx++
					toolBlockIdx[oaiIdx] = blkIdx
					id, _ := tc["id"].(string)
					if id == "" {
						id = fmt.Sprintf("toolu_%d_%d", time.Now().UnixNano(), blkIdx)
					}
					name, _ := fn["name"].(string)
					writeEvent("content_block_start", map[string]any{
						"type":  "content_block_start",
						"index": blkIdx,
						"content_block": map[string]any{
							"type":  "tool_use",
							"id":    id,
							"name":  name,
							"input": map[string]any{},
						},
					})
				}
				if args, _ := fn["arguments"].(string); args != "" {
					writeEvent("content_block_delta", map[string]any{
						"type":  "content_block_delta",
						"index": blkIdx,
						"delta": map[string]any{"type": "input_json_delta", "partial_json": args},
					})
				}
			}
		}
	}

	if thinkingBlockIdx >= 0 {
		writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": thinkingBlockIdx})
	}
	if textBlockStarted && textBlockIdx >= 0 {
		writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": textBlockIdx})
	}
	if len(toolBlockIdx) > 0 {
		indices := make([]int, 0, len(toolBlockIdx))
		for _, blkIdx := range toolBlockIdx {
			indices = append(indices, blkIdx)
		}
		for i := 0; i < len(indices); i++ {
			for j := i + 1; j < len(indices); j++ {
				if indices[j] < indices[i] {
					indices[i], indices[j] = indices[j], indices[i]
				}
			}
		}
		for _, blkIdx := range indices {
			writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": blkIdx})
		}
	}
	writeEvent("message_delta", map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   stopReason,
			"stop_sequence": nil,
		},
		"usage": map[string]any{
			"output_tokens": usage.OutputTokens,
		},
	})
	writeEvent("message_stop", map[string]any{"type": "message_stop"})
	return scanner.Err()
}

// OpenAIToAnthropicRequest converts an OpenAI /v1/chat/completions request to Anthropic /v1/messages.
func OpenAIToAnthropicRequest(body []byte, upstreamModel string) ([]byte, bool, error) {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, false, err
	}
	out := map[string]any{
		"model":      upstreamModel,
		"max_tokens": 4096,
	}
	if v, ok := req["max_tokens"]; ok {
		out["max_tokens"] = v
	} else if v, ok := req["max_completion_tokens"]; ok {
		out["max_tokens"] = v
	}
	if v, ok := req["temperature"]; ok {
		out["temperature"] = v
	}
	if v, ok := req["top_p"]; ok {
		out["top_p"] = v
	}
	if v, ok := req["stop"]; ok {
		switch s := v.(type) {
		case string:
			if s != "" {
				out["stop_sequences"] = []string{s}
			}
		case []any:
			if len(s) > 0 {
				out["stop_sequences"] = s
			}
		}
	}
	stream, _ := req["stream"].(bool)
	if stream {
		out["stream"] = true
	}

	// Tools (OpenAI function tools -> Anthropic tools)
	if rawTools, ok := req["tools"].([]any); ok && len(rawTools) > 0 {
		var antTools []map[string]any
		for _, tr := range rawTools {
			t, ok := tr.(map[string]any)
			if !ok {
				continue
			}
			fn, _ := t["function"].(map[string]any)
			if fn == nil {
				continue
			}
			schema := fn["parameters"]
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			toolDef := map[string]any{
				"name":         fn["name"],
				"input_schema": schema,
			}
			if desc, _ := fn["description"].(string); desc != "" {
				toolDef["description"] = desc
			}
			antTools = append(antTools, toolDef)
		}
		if len(antTools) > 0 {
			out["tools"] = antTools
		}
	}
	if tc, ok := req["tool_choice"]; ok {
		switch v := tc.(type) {
		case string:
			switch v {
			case "auto":
				out["tool_choice"] = map[string]any{"type": "auto"}
			case "required":
				out["tool_choice"] = map[string]any{"type": "any"}
			case "none":
				out["tool_choice"] = map[string]any{"type": "none"}
			}
		case map[string]any:
			if fn, ok := v["function"].(map[string]any); ok {
				if name, _ := fn["name"].(string); name != "" {
					out["tool_choice"] = map[string]any{"type": "tool", "name": name}
				}
			}
		}
	}

	var sysParts []string
	var antMsgs []map[string]any
	if rawMsgs, ok := req["messages"].([]any); ok {
		for _, item := range rawMsgs {
			msg, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := msg["role"].(string)
			txt := extractTextContent(msg["content"])
			if role == "system" || role == "developer" {
				if txt != "" {
					sysParts = append(sysParts, txt)
				}
				continue
			}
			if role == "tool" {
				trBlock := map[string]any{
					"type":        "tool_result",
					"tool_use_id": msg["tool_call_id"],
					"content":     txt,
				}
				// Merge consecutive tool results into a single user message (Anthropic requires alternating roles)
				if n := len(antMsgs); n > 0 && antMsgs[n-1]["role"] == "user" {
					if blocks, ok := antMsgs[n-1]["content"].([]map[string]any); ok {
						antMsgs[n-1]["content"] = append(blocks, trBlock)
						continue
					}
				}
				antMsgs = append(antMsgs, map[string]any{
					"role":    "user",
					"content": []map[string]any{trBlock},
				})
				continue
			}
			if role == "assistant" {
				if tcs, ok := msg["tool_calls"].([]any); ok && len(tcs) > 0 {
					var blocks []map[string]any
					if txt != "" {
						blocks = append(blocks, map[string]any{"type": "text", "text": txt})
					}
					for _, tcRaw := range tcs {
						tc, ok := tcRaw.(map[string]any)
						if !ok {
							continue
						}
						fn, _ := tc["function"].(map[string]any)
						if fn == nil {
							continue
						}
						var inputObj any = map[string]any{}
						if argsStr, _ := fn["arguments"].(string); argsStr != "" {
							_ = json.Unmarshal([]byte(argsStr), &inputObj)
						}
						blocks = append(blocks, map[string]any{
							"type":  "tool_use",
							"id":    tc["id"],
							"name":  fn["name"],
							"input": inputObj,
						})
					}
					antMsgs = append(antMsgs, map[string]any{
						"role":    "assistant",
						"content": blocks,
					})
					continue
				}
			}
			antMsgs = append(antMsgs, map[string]any{
				"role":    role,
				"content": txt,
			})
		}
	}
	if len(sysParts) > 0 {
		out["system"] = strings.Join(sysParts, "\n")
	}
	out["messages"] = antMsgs
	b, err := json.Marshal(out)
	return b, stream, err
}

// AnthropicToOpenAIResponse converts a non-streaming Anthropic Messages response to OpenAI format.
func AnthropicToOpenAIResponse(body []byte, requestedModel string) ([]byte, Usage, error) {
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, Usage{}, err
	}
	usage := ExtractUsageFromJSON("anthropic", body)
	var textParts []string
	var toolCalls []map[string]any
	if blocks, ok := resp["content"].([]any); ok {
		for _, blkRaw := range blocks {
			blk, ok := blkRaw.(map[string]any)
			if !ok {
				continue
			}
			switch blk["type"] {
			case "text":
				if t, _ := blk["text"].(string); t != "" {
					textParts = append(textParts, t)
				}
			case "tool_use":
				argsBytes, _ := json.Marshal(blk["input"])
				toolCalls = append(toolCalls, map[string]any{
					"id":   blk["id"],
					"type": "function",
					"function": map[string]any{
						"name":      blk["name"],
						"arguments": string(argsBytes),
					},
				})
			}
		}
	}
	msg := map[string]any{
		"role":    "assistant",
		"content": strings.Join(textParts, ""),
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	finishReason := "stop"
	if sr, _ := resp["stop_reason"].(string); sr == "tool_use" {
		finishReason = "tool_calls"
	} else if sr == "max_tokens" {
		finishReason = "length"
	}
	out := map[string]any{
		"id":      resp["id"],
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   requestedModel,
		"choices": []map[string]any{{
			"index":         0,
			"message":       msg,
			"finish_reason": finishReason,
		}},
		"usage": map[string]any{
			"prompt_tokens":     usage.InputTokens,
			"completion_tokens": usage.OutputTokens,
			"total_tokens":      usage.InputTokens + usage.OutputTokens,
		},
	}
	b, err := json.Marshal(out)
	return b, usage, err
}

// TranslateAnthropicSSEToOpenAI streams Anthropic SSE events as OpenAI Chat Completions SSE chunks.
func TranslateAnthropicSSEToOpenAI(r io.Reader, w http.ResponseWriter, requestedModel string, usage *Usage) error {
	flusher, _ := w.(http.Flusher)
	id := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	created := time.Now().Unix()

	writeChunk := func(delta map[string]any, finish any) {
		chunk := map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   requestedModel,
			"choices": []map[string]any{{
				"index":         0,
				"delta":         delta,
				"finish_reason": finish,
			}},
		}
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", string(b))
		if flusher != nil {
			flusher.Flush()
		}
	}

	sentRole := false
	nextToolIdx := 0
	blockToToolIdx := map[int]int{}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		ParseSSEUsageLine(line, usage)
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if payload == "" {
			continue
		}
		var evt map[string]any
		if err := json.Unmarshal([]byte(payload), &evt); err != nil {
			continue
		}
		switch evt["type"] {
		case "content_block_start":
			cb, _ := evt["content_block"].(map[string]any)
			if cb != nil && cb["type"] == "tool_use" {
				blkIdx := int(firstInt64(evt, "index"))
				tcIdx := nextToolIdx
				nextToolIdx++
				blockToToolIdx[blkIdx] = tcIdx
				delta := map[string]any{
					"tool_calls": []map[string]any{{
						"index": tcIdx,
						"id":    cb["id"],
						"type":  "function",
						"function": map[string]any{
							"name":      cb["name"],
							"arguments": "",
						},
					}},
				}
				if !sentRole {
					delta["role"] = "assistant"
					sentRole = true
				}
				writeChunk(delta, nil)
			}
		case "content_block_delta":
			d, ok := evt["delta"].(map[string]any)
			if !ok {
				continue
			}
			switch d["type"] {
			case "text_delta":
				if txt, _ := d["text"].(string); txt != "" {
					delta := map[string]any{"content": txt}
					if !sentRole {
						delta["role"] = "assistant"
						sentRole = true
					}
					writeChunk(delta, nil)
				}
			case "input_json_delta":
				if pj, _ := d["partial_json"].(string); pj != "" {
					blkIdx := int(firstInt64(evt, "index"))
					tcIdx := blockToToolIdx[blkIdx]
					writeChunk(map[string]any{
						"tool_calls": []map[string]any{{
							"index": tcIdx,
							"function": map[string]any{
								"arguments": pj,
							},
						}},
					}, nil)
				}
			}
		case "message_delta":
			finish := "stop"
			if d, ok := evt["delta"].(map[string]any); ok {
				if sr, _ := d["stop_reason"].(string); sr == "max_tokens" {
					finish = "length"
				} else if sr == "tool_use" {
					finish = "tool_calls"
				}
			}
			writeChunk(map[string]any{}, finish)
		}
	}
	if usage.InputTokens > 0 || usage.OutputTokens > 0 {
		usageChunk := map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   requestedModel,
			"choices": []any{},
			"usage": map[string]any{
				"prompt_tokens":     usage.InputTokens,
				"completion_tokens": usage.OutputTokens,
				"total_tokens":      usage.InputTokens + usage.OutputTokens,
			},
		}
		b, _ := json.Marshal(usageChunk)
		fmt.Fprintf(w, "data: %s\n\n", string(b))
		if flusher != nil {
			flusher.Flush()
		}
	}
	fmt.Fprintf(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
	return scanner.Err()
}

func extractTextContent(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				if t, _ := m["text"].(string); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}
