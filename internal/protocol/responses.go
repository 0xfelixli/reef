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

// ResponsesToChatCompletionsRequest converts an OpenAI /v1/responses request into /v1/chat/completions.
func ResponsesToChatCompletionsRequest(body []byte, upstreamModel string) ([]byte, bool, error) {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, false, err
	}

	model := upstreamModel
	if model == "" {
		model, _ = req["model"].(string)
	}
	out := map[string]any{
		"model": model,
	}

	var messages []map[string]any
	if instr, _ := req["instructions"].(string); strings.TrimSpace(instr) != "" {
		messages = append(messages, map[string]any{
			"role":    "system",
			"content": instr,
		})
	}

	// Convert input (string or array of items)
	switch inp := req["input"].(type) {
	case string:
		if inp != "" {
			messages = append(messages, map[string]any{"role": "user", "content": inp})
		}
	case []any:
		for _, raw := range inp {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			itemType, _ := item["type"].(string)
			switch itemType {
			case "function_call":
				callID, _ := item["call_id"].(string)
				if callID == "" {
					callID, _ = item["id"].(string)
				}
				name, _ := item["name"].(string)
				args, _ := item["arguments"].(string)
				tc := map[string]any{
					"id":   callID,
					"type": "function",
					"function": map[string]any{
						"name":      name,
						"arguments": args,
					},
				}
				// Merge consecutive function_call items into the previous assistant message if possible
				if n := len(messages); n > 0 && messages[n-1]["role"] == "assistant" {
					if tcs, ok := messages[n-1]["tool_calls"].([]map[string]any); ok {
						messages[n-1]["tool_calls"] = append(tcs, tc)
						continue
					}
				}
				messages = append(messages, map[string]any{
					"role":       "assistant",
					"content":    "",
					"tool_calls": []map[string]any{tc},
				})
			case "function_call_output":
				callID, _ := item["call_id"].(string)
				output := ""
				switch ov := item["output"].(type) {
				case string:
					output = ov
				default:
					if b, err := json.Marshal(ov); err == nil {
						output = string(b)
					}
				}
				messages = append(messages, map[string]any{
					"role":         "tool",
					"tool_call_id": callID,
					"content":      output,
				})
			default:
				role, _ := item["role"].(string)
				if role == "" {
					role = "user"
				}
				if role == "developer" {
					role = "system"
				}
				content := convertResponsesContent(item["content"])
				messages = append(messages, map[string]any{
					"role":    role,
					"content": content,
				})
			}
		}
	}
	out["messages"] = messages

	if v, ok := req["max_output_tokens"]; ok {
		out["max_tokens"] = v
	}
	if v, ok := req["temperature"]; ok {
		out["temperature"] = v
	}
	if v, ok := req["top_p"]; ok {
		out["top_p"] = v
	}
	if reasoning, ok := req["reasoning"].(map[string]any); ok {
		if eff, _ := reasoning["effort"].(string); strings.TrimSpace(eff) != "" {
			out["reasoning_effort"] = strings.TrimSpace(eff)
		}
	}

	// Tools
	if rawTools, ok := req["tools"].([]any); ok && len(rawTools) > 0 {
		var oaiTools []map[string]any
		for _, tr := range rawTools {
			t, ok := tr.(map[string]any)
			if !ok {
				continue
			}
			if t["type"] == "function" {
				if fn, ok := t["function"].(map[string]any); ok {
					oaiTools = append(oaiTools, map[string]any{"type": "function", "function": fn})
				} else if name, _ := t["name"].(string); name != "" {
					fnObj := map[string]any{"name": name}
					if d, ok := t["description"]; ok {
						fnObj["description"] = d
					}
					if p, ok := t["parameters"]; ok {
						fnObj["parameters"] = p
					}
					oaiTools = append(oaiTools, map[string]any{"type": "function", "function": fnObj})
				}
			}
		}
		if len(oaiTools) > 0 {
			out["tools"] = oaiTools
		}
	}
	if tc, ok := req["tool_choice"]; ok {
		out["tool_choice"] = tc
	}

	stream, _ := req["stream"].(bool)
	if stream {
		out["stream"] = true
		out["stream_options"] = map[string]any{"include_usage": true}
	}

	b, err := json.Marshal(out)
	return b, stream, err
}

func convertResponsesContent(v any) any {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		hasImage := false
		for _, item := range c {
			if m, ok := item.(map[string]any); ok && m["type"] == "input_image" {
				hasImage = true
				break
			}
		}
		if !hasImage {
			var parts []string
			for _, item := range c {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if t, _ := m["text"].(string); t != "" {
					parts = append(parts, t)
				}
			}
			return strings.Join(parts, "\n")
		}
		var out []map[string]any
		for _, item := range c {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch m["type"] {
			case "input_image":
				imgURL, _ := m["image_url"].(string)
				if imgURL == "" {
					if nested, ok := m["image_url"].(map[string]any); ok {
						imgURL, _ = nested["url"].(string)
					}
				}
				if imgURL != "" {
					imgObj := map[string]any{"url": imgURL}
					if detail, _ := m["detail"].(string); detail != "" {
						imgObj["detail"] = detail
					}
					out = append(out, map[string]any{
						"type":      "image_url",
						"image_url": imgObj,
					})
				}
			default:
				if t, _ := m["text"].(string); t != "" {
					out = append(out, map[string]any{
						"type": "text",
						"text": t,
					})
				}
			}
		}
		if len(out) == 0 {
			return ""
		}
		return out
	default:
		return ""
	}
}

// ChatCompletionsToResponsesResponse converts a non-streaming /v1/chat/completions response to /v1/responses format.
func ChatCompletionsToResponsesResponse(body []byte, requestedModel string) ([]byte, Usage, error) {
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, Usage{}, err
	}
	usage := ExtractUsageFromJSON("openai", body)
	respID := fmt.Sprintf("resp_%d", time.Now().UnixNano())
	if id, _ := resp["id"].(string); id != "" {
		respID = "resp_" + strings.TrimPrefix(id, "chatcmpl-")
	}

	var outputItems []map[string]any
	var outputText string

	if choices, ok := resp["choices"].([]any); ok && len(choices) > 0 {
		if c0, ok := choices[0].(map[string]any); ok {
			if msg, ok := c0["message"].(map[string]any); ok {
				if txt, _ := msg["content"].(string); txt != "" {
					outputText = txt
					outputItems = append(outputItems, map[string]any{
						"id":     fmt.Sprintf("msg_%d", time.Now().UnixNano()),
						"type":   "message",
						"status": "completed",
						"role":   "assistant",
						"content": []map[string]any{{
							"type":        "output_text",
							"text":        txt,
							"annotations": []any{},
						}},
					})
				}
				if tcs, ok := msg["tool_calls"].([]any); ok {
					for i, tcRaw := range tcs {
						tc, ok := tcRaw.(map[string]any)
						if !ok {
							continue
						}
						fn, _ := tc["function"].(map[string]any)
						if fn == nil {
							continue
						}
						callID, _ := tc["id"].(string)
						if callID == "" {
							callID = fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), i)
						}
						outputItems = append(outputItems, map[string]any{
							"id":        "fc_" + callID,
							"type":      "function_call",
							"status":    "completed",
							"call_id":   callID,
							"name":      fn["name"],
							"arguments": fn["arguments"],
						})
					}
				}
			}
		}
	}

	out := map[string]any{
		"id":          respID,
		"object":      "response",
		"created_at":  time.Now().Unix(),
		"status":      "completed",
		"model":       requestedModel,
		"output":      outputItems,
		"output_text": outputText,
		"usage": map[string]any{
			"input_tokens":  usage.InputTokens,
			"output_tokens": usage.OutputTokens,
			"total_tokens":  usage.InputTokens + usage.OutputTokens,
		},
	}
	b, err := json.Marshal(out)
	return b, usage, err
}

// TranslateChatSSEToResponses streams OpenAI Chat Completions SSE chunks as OpenAI Responses API SSE events.
func TranslateChatSSEToResponses(r io.Reader, w http.ResponseWriter, requestedModel string, usage *Usage) error {
	flusher, _ := w.(http.Flusher)
	now := time.Now().Unix()
	respID := fmt.Sprintf("resp_%d", time.Now().UnixNano())
	msgItemID := fmt.Sprintf("msg_%d", time.Now().UnixNano())

	writeEvt := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, string(b))
		if flusher != nil {
			flusher.Flush()
		}
	}

	writeEvt("response.created", map[string]any{
		"type": "response.created",
		"response": map[string]any{
			"id":         respID,
			"object":     "response",
			"created_at": now,
			"status":     "in_progress",
			"model":      requestedModel,
			"output":     []any{},
		},
	})

	type toolState struct {
		outIdx int
		itemID string
		callID string
		name   string
		args   strings.Builder
	}

	nextOutIdx := 0
	msgOutIdx := -1
	var textBuf strings.Builder
	tools := map[int]*toolState{}
	var toolOrder []int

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
		delta, _ := c0["delta"].(map[string]any)
		if delta == nil {
			continue
		}

		if txt, _ := delta["content"].(string); txt != "" {
			if msgOutIdx < 0 {
				msgOutIdx = nextOutIdx
				nextOutIdx++
				writeEvt("response.output_item.added", map[string]any{
					"type":         "response.output_item.added",
					"output_index": msgOutIdx,
					"item": map[string]any{
						"id":      msgItemID,
						"type":    "message",
						"status":  "in_progress",
						"role":    "assistant",
						"content": []any{},
					},
				})
				writeEvt("response.content_part.added", map[string]any{
					"type":          "response.content_part.added",
					"item_id":       msgItemID,
					"output_index":  msgOutIdx,
					"content_index": 0,
					"part":          map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
				})
			}
			textBuf.WriteString(txt)
			writeEvt("response.output_text.delta", map[string]any{
				"type":          "response.output_text.delta",
				"item_id":       msgItemID,
				"output_index":  msgOutIdx,
				"content_index": 0,
				"delta":         txt,
			})
		}

		if tcs, ok := delta["tool_calls"].([]any); ok {
			for _, tcRaw := range tcs {
				tc, _ := tcRaw.(map[string]any)
				oaiIdx := int(firstInt64(tc, "index"))
				fn, _ := tc["function"].(map[string]any)
				ts, exists := tools[oaiIdx]
				if !exists {
					callID, _ := tc["id"].(string)
					if callID == "" {
						callID = fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), oaiIdx)
					}
					name, _ := fn["name"].(string)
					ts = &toolState{
						outIdx: nextOutIdx,
						itemID: "fc_" + callID,
						callID: callID,
						name:   name,
					}
					nextOutIdx++
					tools[oaiIdx] = ts
					toolOrder = append(toolOrder, oaiIdx)
					writeEvt("response.output_item.added", map[string]any{
						"type":         "response.output_item.added",
						"output_index": ts.outIdx,
						"item": map[string]any{
							"id":        ts.itemID,
							"type":      "function_call",
							"status":    "in_progress",
							"call_id":   ts.callID,
							"name":      ts.name,
							"arguments": "",
						},
					})
				}
				if args, _ := fn["arguments"].(string); args != "" {
					ts.args.WriteString(args)
					writeEvt("response.function_call_arguments.delta", map[string]any{
						"type":         "response.function_call_arguments.delta",
						"item_id":      ts.itemID,
						"output_index": ts.outIdx,
						"delta":        args,
					})
				}
			}
		}
	}

	var finalOutput []map[string]any
	if msgOutIdx >= 0 {
		fullText := textBuf.String()
		writeEvt("response.output_text.done", map[string]any{
			"type":          "response.output_text.done",
			"item_id":       msgItemID,
			"output_index":  msgOutIdx,
			"content_index": 0,
			"text":          fullText,
		})
		msgItem := map[string]any{
			"id":     msgItemID,
			"type":   "message",
			"status": "completed",
			"role":   "assistant",
			"content": []map[string]any{{
				"type":        "output_text",
				"text":        fullText,
				"annotations": []any{},
			}},
		}
		writeEvt("response.output_item.done", map[string]any{
			"type":         "response.output_item.done",
			"output_index": msgOutIdx,
			"item":         msgItem,
		})
		finalOutput = append(finalOutput, msgItem)
	}

	for _, oaiIdx := range toolOrder {
		ts := tools[oaiIdx]
		fullArgs := ts.args.String()
		writeEvt("response.function_call_arguments.done", map[string]any{
			"type":         "response.function_call_arguments.done",
			"item_id":      ts.itemID,
			"output_index": ts.outIdx,
			"arguments":    fullArgs,
		})
		fcItem := map[string]any{
			"id":        ts.itemID,
			"type":      "function_call",
			"status":    "completed",
			"call_id":   ts.callID,
			"name":      ts.name,
			"arguments": fullArgs,
		}
		writeEvt("response.output_item.done", map[string]any{
			"type":         "response.output_item.done",
			"output_index": ts.outIdx,
			"item":         fcItem,
		})
		finalOutput = append(finalOutput, fcItem)
	}

	writeEvt("response.completed", map[string]any{
		"type": "response.completed",
		"response": map[string]any{
			"id":         respID,
			"object":     "response",
			"created_at": now,
			"status":     "completed",
			"model":      requestedModel,
			"output":     finalOutput,
			"usage": map[string]any{
				"input_tokens":  usage.InputTokens,
				"output_tokens": usage.OutputTokens,
				"total_tokens":  usage.InputTokens + usage.OutputTokens,
			},
		},
	})
	return scanner.Err()
}
