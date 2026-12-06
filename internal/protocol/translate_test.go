package protocol

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAIToAnthropicRequestToolsAndMergedToolResults(t *testing.T) {
	in := `{
		"model": "claude-sonnet-4-6",
		"stream": true,
		"stop": ["DONE"],
		"tools": [{
			"type": "function",
			"function": {
				"name": "read_file",
				"description": "Read a file",
				"parameters": {"type": "object", "properties": {"path": {"type": "string"}}}
			}
		}],
		"tool_choice": "required",
		"messages": [
			{"role": "system", "content": "Be concise."},
			{"role": "user", "content": "Read a and b"},
			{
				"role": "assistant",
				"content": "",
				"tool_calls": [
					{"id": "call_1", "type": "function", "function": {"name": "read_file", "arguments": "{\"path\":\"a.txt\"}"}},
					{"id": "call_2", "type": "function", "function": {"name": "read_file", "arguments": "{\"path\":\"b.txt\"}"}}
				]
			},
			{"role": "tool", "tool_call_id": "call_1", "content": "alpha"},
			{"role": "tool", "tool_call_id": "call_2", "content": "beta"}
		]
	}`

	outBytes, stream, err := OpenAIToAnthropicRequest([]byte(in), "claude-sonnet-4-6")
	if err != nil {
		t.Fatalf("OpenAIToAnthropicRequest: %v", err)
	}
	if !stream {
		t.Fatalf("expected stream=true")
	}

	var out map[string]any
	if err := json.Unmarshal(outBytes, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	tools, _ := out["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(tools))
	}
	tc, _ := out["tool_choice"].(map[string]any)
	if tc["type"] != "any" {
		t.Fatalf("expected tool_choice.type=any, got %v", tc)
	}
	msgs, _ := out["messages"].([]any)
	// user, assistant(2 tool_use), user(2 merged tool_result)
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages (merged consecutive tool results), got %d: %s", len(msgs), string(outBytes))
	}
	asst := msgs[1].(map[string]any)
	asstBlocks := asst["content"].([]any)
	if len(asstBlocks) != 2 || asstBlocks[0].(map[string]any)["type"] != "tool_use" {
		t.Fatalf("expected 2 tool_use blocks in assistant message, got %+v", asstBlocks)
	}
	toolUser := msgs[2].(map[string]any)
	toolBlocks := toolUser["content"].([]any)
	if toolUser["role"] != "user" || len(toolBlocks) != 2 {
		t.Fatalf("expected merged user message with 2 tool_result blocks, got %+v", toolUser)
	}
}

func TestTranslateAnthropicSSEToOpenAIWithToolCalls(t *testing.T) {
	sseIn := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":50}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"ls","input":{}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"dir\":\".\"}"}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":18}}`,
		``,
	}, "\n")

	rec := httptest.NewRecorder()
	var usage Usage
	if err := TranslateAnthropicSSEToOpenAI(strings.NewReader(sseIn), rec, "claude-sonnet-4-6", &usage); err != nil {
		t.Fatalf("translate: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"tool_calls"`) || !strings.Contains(body, `"toolu_1"`) || !strings.Contains(body, `\"dir\"`) {
		t.Fatalf("expected translated OpenAI tool_calls SSE chunks, got:\n%s", body)
	}
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Fatalf("expected finish_reason tool_calls, got:\n%s", body)
	}
	if !strings.Contains(body, `"prompt_tokens":50`) || !strings.Contains(body, `"completion_tokens":18`) {
		t.Fatalf("expected usage chunk, got:\n%s", body)
	}
	if usage.InputTokens != 50 || usage.OutputTokens != 18 {
		t.Fatalf("unexpected usage: %+v", usage)
	}
}

func TestTranslateOpenAISSEToAnthropicTextAfterToolCall(t *testing.T) {
	sseIn := strings.Join([]string{
		`data: {"id":"1","choices":[{"index":0,"delta":{"content":"hi"}}]}`,
		`data: {"id":"1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"f","arguments":"{}"}}]}}]}`,
		`data: {"id":"1","choices":[{"index":0,"delta":{"content":"after"},"finish_reason":"tool_calls"}]}`,
		`data: [DONE]`,
	}, "\n")

	rec := httptest.NewRecorder()
	var usage Usage
	if err := TranslateOpenAISSEToAnthropic(strings.NewReader(sseIn), rec, "claude-sonnet-4-6", &usage); err != nil {
		t.Fatalf("translate: %v", err)
	}
	body := rec.Body.String()
	if strings.Contains(body, `"index":-1`) {
		t.Fatalf("found invalid index -1 in Anthropic SSE:\n%s", body)
	}
}

func TestResponsesAPITranslationAndSSE(t *testing.T) {
	in := `{
		"model": "deepseek-chat",
		"instructions": "You are Codex.",
		"stream": true,
		"input": [
			{"role": "user", "content": [{"type": "input_text", "text": "List files"}]},
			{"type": "function_call", "call_id": "call_1", "name": "shell", "arguments": "{\"cmd\":\"ls\"}"},
			{"type": "function_call_output", "call_id": "call_1", "output": "main.go"}
		],
		"tools": [{"type": "function", "name": "shell", "description": "run cmd", "parameters": {"type": "object"}}]
	}`
	chatBytes, stream, err := ResponsesToChatCompletionsRequest([]byte(in), "deepseek-chat")
	if err != nil || !stream {
		t.Fatalf("ResponsesToChatCompletionsRequest err=%v stream=%v", err, stream)
	}
	var chat map[string]any
	if err := json.Unmarshal(chatBytes, &chat); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	msgs := chat["messages"].([]any)
	// system + user + assistant(tool_calls) + tool
	if len(msgs) != 4 {
		t.Fatalf("expected 4 chat messages, got %d: %s", len(msgs), string(chatBytes))
	}

	sseIn := strings.Join([]string{
		`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"Found "}}]}`,
		`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"main.go","tool_calls":[{"index":0,"id":"call_2","function":{"name":"shell","arguments":"{\"cmd\":\"pwd\"}"}}]}}]}`,
		`data: {"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":20,"completion_tokens":8}}`,
		`data: [DONE]`,
	}, "\n")
	rec := httptest.NewRecorder()
	var u Usage
	if err := TranslateChatSSEToResponses(strings.NewReader(sseIn), rec, "deepseek-chat", &u); err != nil {
		t.Fatalf("TranslateChatSSEToResponses: %v", err)
	}
	out := rec.Body.String()
	for _, want := range []string{"event: response.created", "event: response.output_text.delta", "event: response.function_call_arguments.delta", "event: response.completed", "main.go", "call_2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in Responses SSE output:\n%s", want, out)
		}
	}
	if u.InputTokens != 20 || u.OutputTokens != 8 {
		t.Fatalf("unexpected usage: %+v", u)
	}
}

func TestAnthropicImageAndReasoningTranslation(t *testing.T) {
	in := `{
		"model": "claude-sonnet-4-6",
		"messages": [{
			"role": "user",
			"content": [
				{"type": "text", "text": "What is this?"},
				{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "AAAA"}}
			]
		}]
	}`
	outBytes, _, err := AnthropicToOpenAIRequest([]byte(in), "gpt-4o")
	if err != nil {
		t.Fatalf("AnthropicToOpenAIRequest: %v", err)
	}
	if !strings.Contains(string(outBytes), `"data:image/png;base64,AAAA"`) {
		t.Fatalf("expected data URL in OpenAI request, got: %s", string(outBytes))
	}

	oaiResp := `{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","reasoning_content":"Let me think.","content":"42"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":10}}`
	antBytes, _, err := OpenAIToAnthropicResponse([]byte(oaiResp), "claude-sonnet-4-6")
	if err != nil {
		t.Fatalf("OpenAIToAnthropicResponse: %v", err)
	}
	if !strings.Contains(string(antBytes), `"type":"thinking"`) || !strings.Contains(string(antBytes), `"Let me think."`) {
		t.Fatalf("expected thinking block in Anthropic response, got: %s", string(antBytes))
	}
}

func TestResponsesImageAndEffortFallbackTranslation(t *testing.T) {
	in := `{
		"model": "gpt-6.2-sol",
		"reasoning": {"effort": "high"},
		"input": [{
			"role": "user",
			"content": [
				{"type": "input_text", "text": "describe"},
				{"type": "input_image", "image_url": "data:image/png;base64,BBBB", "detail": "high"}
			]
		}]
	}`
	chatBytes, _, err := ResponsesToChatCompletionsRequest([]byte(in), "gpt-6.2-sol")
	if err != nil {
		t.Fatalf("ResponsesToChatCompletionsRequest: %v", err)
	}
	got := string(chatBytes)
	if !strings.Contains(got, `"reasoning_effort":"high"`) {
		t.Fatalf("expected reasoning_effort=high in translated chat request, got: %s", got)
	}
	if !strings.Contains(got, `"type":"image_url"`) || !strings.Contains(got, `"data:image/png;base64,BBBB"`) {
		t.Fatalf("expected image_url part in translated chat request, got: %s", got)
	}
}
