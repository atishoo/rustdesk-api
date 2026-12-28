package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/lib/lock"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestLLMAgentUsageRecordsOutputTokens(t *testing.T) {
	usage := &llmTokenUsage{}
	usage.observe([]byte(`{"usage":{"prompt_tokens":120,"completion_tokens":37}}`))
	if usage.input == nil || *usage.input != 120 {
		t.Fatalf("input tokens = %#v, want 120", usage.input)
	}
	if usage.output == nil || *usage.output != 37 {
		t.Fatalf("output tokens = %#v, want 37", usage.output)
	}
	if !usage.sawOutput {
		t.Fatal("sawOutput = false, want true")
	}
	prices := llmPrices{input: big.NewRat(1, 1), output: big.NewRat(1, 1)}
	if got, want := prices.settledCost(usage, 999, 999), prices.cost(120, 37); got != want {
		t.Fatalf("settled cost = %d, want %d", got, want)
	}
}

func TestDecodeAgentArguments(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "object", raw: `{"app":"Calculator"}`, want: "Calculator"},
		{name: "encoded object", raw: `"{\"app\":\"Calculator\"}"`, want: "Calculator"},
	} {
		t.Run(test.name, func(t *testing.T) {
			value, err := decodeAgentArguments(json.RawMessage(test.raw))
			if err != nil {
				t.Fatal(err)
			}
			if value["app"] != test.want {
				t.Fatalf("app = %#v, want %q", value["app"], test.want)
			}
		})
	}
}

func TestAgentEmptyArgumentsRoundTrip(t *testing.T) {
	for _, tc := range []struct{ provider, endpoint, response, want string }{
		{"openai-compatible", "/chat/completions", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"1","type":"function","function":{"name":"list_connectable_devices","arguments":"{}"}}]}}]}`, `"arguments":"{}"`},
		{"openai", "/responses", `{"status":"completed","output":[{"type":"function_call","call_id":"1","name":"list_connectable_devices","arguments":"{}"}]}`, `"arguments":"{}"`},
		{"anthropic", "/messages", `{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"1","name":"list_connectable_devices","input":{}}]}`, `"input":{}`},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			message, _, err := parseLLMAgentResponse(tc.provider, tc.endpoint, []byte(tc.response))
			if err != nil {
				t.Fatal(err)
			}
			wire, err := json.Marshal(message)
			if err != nil || !strings.Contains(string(wire), `"parameters":{}`) {
				t.Fatalf("missing empty object on wire: %s, %v", wire, err)
			}
			var next LLMAgentMessage
			if err := json.Unmarshal(wire, &next); err != nil {
				t.Fatal(err)
			}
			payload, _, err := llmAgentPayload(tc.provider, LLMAgentInput{Model: "model", Messages: []LLMAgentMessage{next, {Role: "tool", ToolCallID: "1", Content: "ok"}}}, 100, false)
			if err != nil || !strings.Contains(string(payload), tc.want) {
				t.Fatalf("bad arguments: %s, %v", payload, err)
			}
		})
	}
}

func TestAgentRejectsIncompleteToolCalls(t *testing.T) {
	for _, tc := range []struct{ endpoint, response string }{
		{"/chat/completions", `{"choices":[{"finish_reason":"length","message":{"tool_calls":[{"id":"1","function":{"name":"click","arguments":"{}"}}]}}]}`},
		{"/chat/completions", `{"choices":[{"finish_reason":"content_filter","message":{"tool_calls":[{"id":"1","function":{"name":"click","arguments":"{}"}}]}}]}`},
		{"/chat/completions", `{"choices":[{"message":{"tool_calls":[{"id":"1","function":{"name":"click","arguments":"{}"}}]}}]}`},
		{"/responses", `{"status":"incomplete","output":[{"type":"function_call","call_id":"1","name":"click","arguments":"{}"}]}`},
		{"/responses", `{"status":"completed","output":[{"type":"function_call","status":"in_progress","call_id":"1","name":"click","arguments":"{}"}]}`},
		{"/responses", `{"status":"failed","output":[{"type":"function_call","call_id":"1","name":"click","arguments":"{}"}]}`},
		{"/messages", `{"stop_reason":"max_tokens","content":[{"type":"tool_use","id":"1","name":"click","input":{}}]}`},
		{"/messages", `{"stop_reason":"refusal","content":[{"type":"tool_use","id":"1","name":"click","input":{}}]}`},
		{"/messages", `{"stop_reason":"pause_turn","content":[{"type":"tool_use","id":"1","name":"click","input":{}}]}`},
	} {
		if message, _, err := parseLLMAgentResponse("", tc.endpoint, []byte(tc.response)); err == nil || len(message.ToolCalls) > 0 {
			t.Errorf("accepted incomplete response: %s", tc.response)
		}
	}
}

func TestAgentResponsesReasoningRoundTrip(t *testing.T) {
	db := setupAgentTestDB(t)
	setting := model.LLMSetting{Provider: "openai", Name: "test", BaseURL: "https://example.test", Revision: 1, Models: []model.LLMModel{{ID: "gpt-5"}}}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	input := LLMAgentInput{ConfigID: setting.Id, Model: setting.Models[0].ID, Revision: &setting.Revision,
		Messages: []LLMAgentMessage{{Role: "user", Content: "list"}},
		Tools:    []LLMTool{{Type: "function", Function: LLMToolFunction{Name: "list_apps", Parameters: map[string]any{"type": "object"}}}},
	}
	const first = `{"id":"rs_1","type":"reasoning","summary":[],"status":"completed","encrypted_content":"XyZ+/=="}`
	const second = `{"id":"rs_2","type":"reasoning","summary":[{"type":"summary_text","text":"summary"}],"content":[{"type":"reasoning_text","text":"opaque\n"}],"encrypted_content":"blob-2"}`
	const third = `{"id":"rs_3","type":"reasoning","summary":[],"encrypted_content":"blob-3"}`
	const out1 = `[` + first + `,{"type":"message","phase":"commentary","content":[{"type":"output_text","text":"one"}]},
		{"type":"function_call","name":"list_apps","call_id":"a","arguments":"{}"},` + second + `,
		{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"two"}]},
		{"type":"function_call","name":"list_apps","call_id":"b","arguments":"{}"}]`
	const out2 = `[` + third + `,{"type":"function_call","name":"list_apps","call_id":"c","arguments":"{}"}]`
	const final = `[` + third + `,{"type":"message","phase":"commentary","content":[{"type":"output_text","text":"请确认设备"}]},
		{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"done"}]}]`
	previous := llmCloudClient
	defer func() { llmCloudClient = previous }()
	var output string
	var sent []byte
	llmCloudClient = llmHTTPClient(agentTestTransport(func(r *http.Request) (*http.Response, error) {
		sent, _ = io.ReadAll(r.Body)
		if r.URL.Path != "/responses" || !strings.Contains(string(sent), `"store":false`) || !strings.Contains(string(sent), `"include":["reasoning.encrypted_content"]`) {
			t.Fatalf("expected stateless reasoning request: %s", sent)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":"completed","output":` + output + `}`))}, nil
	}))
	for i, items := range []string{out1, out2, final} {
		output = items
		reply, err := AgentLLM(context.Background(), 1, input)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(reply)
		if err != nil {
			t.Fatal(err)
		}
		var response LLMAgentResponse
		if err := json.Unmarshal(wire, &response); err != nil {
			t.Fatal(err)
		}
		message := response.Message
		if i == 2 {
			if message.Content != "done" || len(message.ReasoningItems) > 0 || len(message.BlockOrder) > 0 {
				t.Fatalf("unexpected final response: %s", wire)
			}
			break
		}
		if len(message.ReasoningItems) != 2-i || len(message.ToolCalls) != 2-i {
			t.Fatalf("lost response items: %s", wire)
		}
		without := message
		without.ReasoningItems = nil
		if llmAgentInputBudget([]LLMAgentMessage{message}, nil) <= llmAgentInputBudget([]LLMAgentMessage{without}, nil) {
			t.Fatal("missing reasoning budget")
		}
		input.Messages = append(input.Messages, message)
		for _, call := range message.ToolCalls {
			input.Messages = append(input.Messages, LLMAgentMessage{Role: "tool", ToolCallID: call.ID, Content: "ok"})
		}
	}
	var request struct {
		Input []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(sent, &request); err != nil || len(request.Input) != 12 {
		t.Fatalf("unexpected final input: %s (%v)", sent, err)
	}
	for index, raw := range map[int]string{1: first, 4: second, 9: third} {
		var want map[string]any
		if err := json.Unmarshal([]byte(raw), &want); err != nil || !reflect.DeepEqual(want, request.Input[index]) {
			t.Errorf("reasoning item changed at %d: %#v", index, request.Input[index])
		}
	}
	for index, text := range map[int]string{2: "one", 5: "two"} {
		phase := map[int]string{2: "commentary", 5: "final_answer"}[index]
		if item := request.Input[index]; item["role"] != "assistant" || item["content"] != text || item["phase"] != phase {
			t.Errorf("misplaced assistant text: %#v", item)
		}
	}
	for index, id := range map[int]string{3: "a", 6: "b", 7: "a", 8: "b", 10: "c", 11: "c"} {
		kind := "function_call"
		if index == 7 || index == 8 || index == 11 {
			kind = "function_call_output"
		}
		if item := request.Input[index]; item["type"] != kind || item["call_id"] != id {
			t.Errorf("misplaced tool call or output: %#v", item)
		}
	}
	for _, provider := range []string{"openai", llmOpenAIResponsesCompatible} {
		if err := validateAgentMessages(input.Messages, nil, provider, input.Model); err != nil {
			t.Fatal(err)
		}
		payload, _, err := llmAgentPayload(provider, input, 100, false)
		if err != nil || !strings.Contains(string(payload), `"include":["reasoning.encrypted_content"]`) {
			t.Fatalf("missing encrypted reasoning request for %s: %v", provider, err)
		}
	}
	for _, provider := range []string{"anthropic", "deepseek", "openai-compatible", "grok"} {
		if err := validateAgentMessages(input.Messages, nil, provider, input.Model); err == nil {
			t.Errorf("accepted Responses context for %s", provider)
		}
		payload, _, err := llmAgentPayload(provider, LLMAgentInput{Model: input.Model, Messages: input.Messages[:1], Tools: input.Tools}, 100, false)
		if err != nil || strings.Contains(string(payload), "encrypted_content") {
			t.Errorf("unexpected reasoning request for %s: %v", provider, err)
		}
	}
}

func TestAgentResponsesPhaseWithoutReasoning(t *testing.T) {
	const reply = `{"status":"completed","output":[{"type":"function_call","name":"list_apps","call_id":"a","arguments":"{}"},{"type":"message","phase":"commentary","content":[{"type":"output_text","text":"checking"}]}]}`
	message, _, err := parseLLMAgentResponse("openai", "/responses", []byte(reply))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(message)
	var next LLMAgentMessage
	if err := json.Unmarshal(data, &next); err != nil {
		t.Fatal(err)
	}
	messages := []LLMAgentMessage{next, {Role: "tool", ToolCallID: "a", Content: "ok"}}
	if err := validateAgentMessages(messages, nil, "openai", "gpt-5.5"); err != nil {
		t.Fatal(err)
	}
	items, err := agentResponsesMessages("openai", messages)
	if err != nil || len(items) != 3 || items[0].(map[string]any)["type"] != "function_call" || items[1].(map[string]any)["phase"] != "commentary" {
		t.Fatalf("phase or order was lost: %#v (%v)", items, err)
	}
	if _, _, err := parseLLMAgentResponse("openai", "/responses", []byte(strings.Replace(reply, "commentary", "unknown", 1))); err == nil {
		t.Fatal("accepted invalid response phase")
	}
	const interim = `{"status":"completed","output":[{"type":"message","phase":"commentary","content":[{"type":"output_text","text":"checking"}]}]}`
	if _, _, err := parseLLMAgentResponse("openai", "/responses", []byte(interim)); !errors.Is(err, errLLMEmptyReply) {
		t.Fatal("returned commentary as a final answer")
	}
	unphased := strings.Replace(interim, `"phase":"commentary",`, "", 1)
	if message, _, err := parseLLMAgentResponse("openai", "/responses", []byte(unphased)); err != nil || message.Content != "checking" {
		t.Fatalf("lost unphased response: %#v, %v", message.Content, err)
	}
	invalid := []LLMAgentMessage{{Role: "user", Content: []any{map[string]any{"type": "text", "text": "x", "phase": "commentary"}}}}
	if err := validateAgentMessages(invalid, nil, "openai", "gpt-5.5"); err == nil {
		t.Fatal("accepted user-provided phase")
	}
}

func TestAgentToolSchemaUsesNestedFunction(t *testing.T) {
	for _, raw := range []string{
		`{"type":"function","name":"click","parameters":{"type":"object"}}`,
		`{"type":"function","function":{"name":"click"},"parameters":{"type":"object"}}`,
		`{"type":"function","name":"click","function":{"parameters":{"type":"object"}}}`,
	} {
		var tool LLMTool
		if err := json.Unmarshal([]byte(raw), &tool); err != nil {
			t.Fatal(err)
		}
		if err := validateAgentTools([]LLMTool{tool}); err == nil {
			t.Fatalf("accepted noncanonical tool: %s", raw)
		}
	}
	const click = `{"type":"function","function":{"name":"click","description":"Click once.","parameters":{
		"type":"object","properties":{"element_index":{"type":"integer"},"x":{"type":"number"},"y":{"type":"number"}},
		"required":[],"additionalProperties":false,
		"oneOf":[{"required":["element_index"],"not":{"anyOf":[{"required":["x"]},{"required":["y"]}]}},{"required":["x","y"],"not":{"required":["element_index"]}}]
	}}}`
	var tool LLMTool
	if err := json.Unmarshal([]byte(click), &tool); err != nil {
		t.Fatal(err)
	}
	scroll := tool
	scroll.Function.Name = "scroll"
	scroll.Function.Description = "Scroll."
	tools := []LLMTool{tool, scroll}
	if err := validateAgentTools(tools); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"anthropic", llmAnthropicCompatible, "openai", "openai-compatible"} {
		data, endpoint, err := llmAgentPayload(provider, LLMAgentInput{Model: "model", Messages: []LLMAgentMessage{{Role: "user", Content: "observe"}}, Tools: tools}, 800, false)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), `"oneOf"`) != (endpoint != "/messages") || !strings.Contains(string(data), `"additionalProperties":false`) || !strings.Contains(string(data), `"x":{"type":"number"}`) {
			t.Fatalf("unexpected tool schema: %s", data)
		}
		if endpoint == "/messages" && strings.Count(string(data), "either element_index or both x and y") != len(tools) {
			t.Fatal("lost exclusive click or scroll argument guidance")
		}
		if endpoint == "/responses" && strings.Count(string(data), `"strict":false`) != len(tools) {
			t.Fatal("optional tool arguments must stay optional")
		}
	}
	if tool.Function.Parameters["oneOf"] == nil {
		t.Fatal("mutated source schema")
	}
}

func TestAgentQwenStreamAndReasoning(t *testing.T) {
	for _, modelID := range []string{"qwen3.5-27b", "qwen3.5-122b-a10b", "qwen3.8-omni-flash", "MiniMax/MiniMax-M4", "MiniMax/MiniMax-M3.1-Flash", "glm-5.2", "ZHIPU/GLM-5.1", "stepfun/step-3.7-flash", "stepfun/step-5", "stepfun/step-5-preview"} {
		t.Run(modelID, func(t *testing.T) {
			db := setupAgentTestDB(t)
			setting := model.LLMSetting{Provider: "qwen", Name: "test", BaseURL: "https://example.test", Revision: 1, Models: []model.LLMModel{{ID: modelID}}}
			if err := db.Create(&setting).Error; err != nil {
				t.Fatal(err)
			}
			input := LLMAgentInput{ConfigID: setting.Id, Model: modelID, Revision: &setting.Revision, Messages: []LLMAgentMessage{{Role: "user", Content: "list"}},
				Tools: []LLMTool{{Type: "function", Function: LLMToolFunction{Name: "list_apps", Parameters: map[string]any{"type": "object"}}}},
			}
			omni := modelID == "qwen3.8-omni-flash"
			miniMax := strings.HasPrefix(modelID, "MiniMax/")
			glm := strings.Contains(strings.ToLower(modelID), "glm-")
			keepReasoning := omni || miniMax
			previous := llmCloudClient
			defer func() { llmCloudClient = previous }()
			const stream = `data: {"choices":[{"delta":{"reasoning_content":" first","tool_calls":[{"id":"a","index":0,"type":"function","function":{"name":"list_","arguments":"{"}},{"id":"b","index":1,"type":"function","function":{"name":"li","arguments":"{"}}]}}]}

data: {"choices":[{"delta":{"reasoning_content":"\nsecond ","tool_calls":[{"index":1,"function":{"name":"st_apps","arguments":"}"}},{"index":0,"function":{"name":"apps","arguments":"}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`
			reply := stream
			var sent []byte
			llmCloudClient = llmHTTPClient(agentTestTransport(func(r *http.Request) (*http.Response, error) {
				sent, _ = io.ReadAll(r.Body)
				if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") || !strings.Contains(string(sent), `"stream":true`) || strings.Contains(string(sent), `"modalities"`) != omni {
					t.Fatalf("incorrect streaming request: %s", sent)
				}
				if !strings.Contains(string(sent), `"tools":`) || strings.Contains(string(sent), `"tool_choice"`) || strings.Contains(string(sent), `"tool_stream":true`) != glm || strings.Contains(string(sent), `"reasoning_split":true`) != miniMax {
					t.Fatalf("incorrect family options: %s", sent)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
			}))
			response, err := AgentLLM(context.Background(), 1, input)
			if err != nil {
				t.Fatal(err)
			}
			wire, _ := json.Marshal(response.Message)
			var next LLMAgentMessage
			if err := json.Unmarshal(wire, &next); err != nil {
				t.Fatal(err)
			}
			if len(next.ToolCalls) != 2 || next.ToolCalls[0].Function.Name != "list_apps" || next.ToolCalls[1].Function.Name != "list_apps" {
				t.Fatalf("incorrect tool assembly: %s", wire)
			}
			if (next.ReasoningContent != nil) != keepReasoning || keepReasoning && *next.ReasoningContent != " first\nsecond " {
				t.Fatalf("unexpected reasoning in %s", wire)
			}
			input.Messages = append(input.Messages, next, LLMAgentMessage{Role: "tool", ToolCallID: "a", Content: "ok"}, LLMAgentMessage{Role: "tool", ToolCallID: "b", Content: "ok"})
			reply = "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
			if _, err := AgentLLM(context.Background(), 1, input); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(sent), `"reasoning_content":" first\nsecond "`) != keepReasoning {
				t.Fatalf("unexpected follow-up: %s", sent)
			}
			reply = strings.Replace(stream, `"name":"apps"`, `"name":"files"`, 1)
			if _, err := AgentLLM(context.Background(), 1, input); err == nil {
				t.Fatal("accepted unregistered assembled tool")
			}
		})
	}
}

func TestAgentQwenOutputReservation(t *testing.T) {
	for _, tc := range []struct {
		modelID, field string
		points, limit  int64
	}{
		{"qwen-max", "max_tokens", 20000, 8192},
		{"qwen-max-2025-01-25", "max_tokens", 0, 8192},
		{"qwen3.7-plus", "max_completion_tokens", 1234, 1234},
		{"qwen3.8-max-0902", "max_completion_tokens", 0, 16384},
		{"qwen3.5-flash", "max_completion_tokens", 20000, 16384},
		{"qwen3.5-27b", "max_tokens", 0, 16384},
		{"qwen3.5-27b", "max_tokens", 99, 99},
		{"qwen3.6-35b-a3b", "max_tokens", 20000, 16384},
		{"qwen3.8-27b", "max_tokens", 1, 1},
		{"qwen3.8-2.4t-a95b", "max_tokens", 100, 100},
		{"kimi-k2.5", "max_completion_tokens", 100, 100},
		{"kimi/kimi-k2.5", "max_tokens", 100, 100},
		{"kimi/kimi-k3.1-pro", "max_tokens", 100, 100},
		{"ZHIPU/GLM-5.2", "max_completion_tokens", 100, 100},
		{"MiniMax/MiniMax-M4", "max_completion_tokens", 0, 16384},
	} {
		t.Run(tc.modelID, func(t *testing.T) {
			db := setupAgentTestDB(t)
			modelInfo := model.LLMModel{ID: tc.modelID}
			thinkingOnly := tc.modelID == "qwen3.8-2.4t-a95b"
			if thinkingOnly {
				modelInfo.ReasoningEfforts = []string{"low"}
			}
			if tc.points > 0 {
				modelInfo.OutputPrice = "1000000"
			}
			setting := model.LLMSetting{Provider: "qwen", Name: "test", BaseURL: "https://example.test", Revision: 1, Models: []model.LLMModel{modelInfo}}
			if err := db.Create(&setting).Error; err != nil {
				t.Fatal(err)
			}
			user := model.User{Email: "limit@example.com", Points: tc.points}
			if err := db.Create(&user).Error; err != nil {
				t.Fatal(err)
			}
			input := LLMAgentInput{ConfigID: setting.Id, Model: tc.modelID, Messages: []LLMAgentMessage{{Role: "user", Content: "list"}}}
			if thinkingOnly {
				input.ReasoningEffort = "low"
			}
			previous := llmCloudClient
			defer func() { llmCloudClient = previous }()
			llmCloudClient = llmHTTPClient(agentTestTransport(func(r *http.Request) (*http.Response, error) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				limit := tc.limit
				if tc.points > 0 && (tc.modelID == "qwen3.5-27b" || tc.modelID == "qwen3.6-35b-a3b" || thinkingOnly) {
					if body["thinking_budget"] != float64(limit/2) || body["enable_thinking"] == false || body["reasoning_effort"] != nil {
						t.Fatalf("missing thinking budget: %#v", body)
					}
					limit -= limit / 2
				} else if body["thinking_budget"] != nil || tc.points == 1 {
					t.Fatalf("unexpected thinking budget or upstream call: %#v", body)
				}
				if body[tc.field] != float64(limit) || (body["max_tokens"] != nil && body["max_completion_tokens"] != nil) || body["tool_stream"] != nil {
					t.Fatalf("invalid limit or tool option: %#v", body)
				}
				var pending model.User
				if err := db.First(&pending, user.Id).Error; err != nil {
					t.Fatal(err)
				}
				if pending.LLMReservedPoints != min(tc.points, tc.limit) {
					t.Fatalf("reserved %d, limit %d", pending.LLMReservedPoints, tc.limit)
				}
				const output = `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"completion_tokens":17,"completion_tokens_details":{"reasoning_tokens":15}}}

data: [DONE]

`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(output))}, nil
			}))
			_, err := AgentLLM(context.Background(), user.Id, input)
			balance := max(tc.points-17, 0)
			if tc.points == 1 {
				if !errors.Is(err, errLLMPoints) {
					t.Fatalf("expected insufficient balance, got %v", err)
				}
				balance = tc.points
			} else if err != nil {
				t.Fatal(err)
			}
			var saved model.User
			if err := db.First(&saved, user.Id).Error; err != nil {
				t.Fatal(err)
			}
			if saved.Points != balance || saved.LLMReservedPoints != 0 || saved.LLMReservationID != "" {
				t.Fatalf("settled points = %d, reserved = %d", saved.Points, saved.LLMReservedPoints)
			}
		})
	}
}

func TestQwenThinkingOnlyModelChoices(t *testing.T) {
	for _, id := range []string{"qwen3.8-2.4t-a95b", "qwen3-vl-235b-a22b-thinking", "qwen3-235b-a22b-thinking-2507"} {
		configured := model.LLMModel{ID: id}
		configured.ReasoningEfforts = []string{"none", "low"}
		if _, err := validateLLMModels("qwen", []model.LLMModel{configured}); err == nil {
			t.Errorf("%s accepted disabled thinking in configuration", id)
		}
		configured.ReasoningEfforts = []string{"low"}
		if _, err := validateLLMModels("qwen", []model.LLMModel{configured}); err != nil {
			t.Fatalf("%s rejected a supported option: %v", id, err)
		}
		for _, metered := range []bool{false, true} {
			if _, err := llmRequestPayload("qwen", id, llmRequestInput{endpoint: "/chat/completions"}, "none", 100, true, metered); err == nil {
				t.Errorf("%s accepted disabled thinking in chat", id)
			}
			if _, _, err := llmAgentPayload("qwen", LLMAgentInput{Model: id, ReasoningEffort: "none"}, 100, metered); err == nil {
				t.Errorf("%s accepted disabled thinking in Agent", id)
			}
		}
	}
	hybrid := model.LLMModel{ID: "qwen3.8-27b"}
	hybrid.ReasoningEfforts = []string{"none", "low"}
	if _, err := validateLLMModels("qwen", []model.LLMModel{hybrid}); err != nil {
		t.Fatalf("rejected disabled thinking for hybrid model: %v", err)
	}
}

func TestQwenChatAndAgentOutputLimits(t *testing.T) {
	for _, tc := range []struct {
		modelID, effort            string
		answer, thinking, combined int
	}{
		{"qwen3.8-omni-flash", "low", 12288, 4096, 0},
		{"qwen4-35b-a3b", "high", 8192, 8192, 0},
		{"qwen3.8-2.4t-a95b", "", 8192, 8192, 0},
		{"qwen3.5-27b", "none", 16384, 0, 0},
		{"qwen3.5-omni-plus", "", 16384, 0, 0},
		{"kimi/kimi-k2.5", "", 16384, 0, 0},
		{"kimi-k2.5", "", 0, 0, 16384},
		{"ZHIPU/GLM-5.1", "", 0, 0, 16384},
		{"MiniMax/MiniMax-M3.1-Flash", "", 0, 0, 16384},
	} {
		chat, err := llmRequestPayload("qwen", tc.modelID, llmRequestInput{endpoint: "/chat/completions"}, tc.effort, 16384, true, true)
		if err != nil {
			t.Fatal(err)
		}
		agent, _, err := llmAgentPayload("qwen", LLMAgentInput{Model: tc.modelID, ReasoningEffort: tc.effort}, 16384, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, data := range [][]byte{chat, agent} {
			var body map[string]any
			if err := json.Unmarshal(data, &body); err != nil {
				t.Fatal(err)
			}
			for field, expected := range map[string]int{"max_tokens": tc.answer, "thinking_budget": tc.thinking, "max_completion_tokens": tc.combined} {
				if expected == 0 && body[field] != nil || expected > 0 && body[field] != float64(expected) {
					t.Errorf("expected %s = %d in %s", field, expected, data)
				}
			}
			if body["reasoning_effort"] != nil || tc.effort == "none" && body["enable_thinking"] != false {
				t.Errorf("unexpected reasoning parameters in %s", data)
			}
		}
	}
}

func TestAgentRejectsUnsupportedToolType(t *testing.T) {
	tools := []LLMTool{{Type: "function", Function: LLMToolFunction{Name: "list_apps", Parameters: map[string]any{"type": "object"}}}}
	for _, kind := range []string{"custom", "computer_use", ""} {
		body := `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"a","type":"` + kind + `","function":{"name":"list_apps","arguments":"{}"}}]}}]}`
		reply, _, err := parseLLMAgentResponse("openai-compatible", "/chat/completions", []byte(body))
		if err == nil && validateAgentToolCalls(reply, tools) == nil {
			t.Fatalf("accepted unsupported type %q", kind)
		}
		if err == nil && validateAgentMessages([]LLMAgentMessage{reply}, nil, "openai-compatible", "test") == nil {
			t.Fatal("accepted invalid historical tool")
		}
	}
}

func TestAgentModelImageLimits(t *testing.T) {
	db := setupAgentTestDB(t)
	for _, provider := range []string{"anthropic", "qwen"} {
		ids := []string{"claude"}
		if provider == "qwen" {
			ids = []string{"qwen3.5-omni-plus", "qwen3-omni-flash", "qwen3.8-omni-flash"}
		}
		setting := model.LLMSetting{Provider: provider, Name: provider, Revision: 1}
		for _, id := range ids {
			setting.Models = append(setting.Models, model.LLMModel{ID: id, LLMModelDetails: model.LLMModelDetails{InputTypes: []string{"image"}}})
		}
		if err := db.Create(&setting).Error; err != nil {
			t.Fatal(err)
		}
	}
	options, err := ListLLMModels(context.Background())
	if err != nil || len(options) != 4 {
		t.Fatalf("invalid models: %#v, %v", options, err)
	}
	expected := map[string]int{"claude": 7500000, "qwen3.5-omni-plus": 7499997, "qwen3-omni-flash": 7499997, "qwen3.8-omni-flash": 0}
	for _, option := range options {
		if option.ImageByteLimit != expected[option.Model] {
			t.Fatalf("incorrect limit for %s: %d", option.Model, option.ImageByteLimit)
		}
		wire, _ := json.Marshal(option)
		if strings.Contains(string(wire), `"image_byte_limit"`) != (option.ImageByteLimit > 0) {
			t.Fatal("wrong image byte limit on wire")
		}
	}
	raw := make([]byte, 7_500_001)
	copy(raw, "\x89PNG\r\n\x1a\n")
	for _, tc := range []struct {
		provider, model string
		size            int
		ok              bool
	}{
		{"anthropic", "claude", 7_500_000, true},
		{"anthropic", "claude", 7_500_001, false},
		{"qwen", "qwen3.5-omni-plus", 7_499_997, true},
		{"qwen", "qwen3-omni-flash", 7_499_998, false},
		{"qwen", "qwen3.8-omni-flash", 7_500_001, true},
	} {
		data := base64.StdEncoding.EncodeToString(raw[:tc.size])
		parts := []any{map[string]any{"type": "image", "data": data, "mimeType": "image/png"}}
		if err := validateAgentMessages([]LLMAgentMessage{{Role: "tool", ToolCallID: "a", Content: parts}}, []string{"image"}, tc.provider, tc.model); (err == nil) != tc.ok {
			t.Errorf("tool screenshot for %s at %d bytes: %v", tc.model, tc.size, err)
		}
		chat := []LLMMessage{{Role: "user", Attachments: []LLMAttachment{{Name: "image.png", MIMEType: "image/png", Data: data}}}}
		if err := validateLLMChat(chat, []string{"image"}, tc.provider, tc.model); (err == nil) != tc.ok {
			t.Errorf("chat image for %s at %d bytes: %v", tc.model, tc.size, err)
		}
	}
}

func TestAgentRejectsInvalidResponsesReasoning(t *testing.T) {
	const history = `{"role":"assistant","reasoning_items":[{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque"}],"block_order":["reasoning","function_call"],"tool_calls":[{"type":"function","id":"a","function":{"name":"list_apps","parameters":{}}}]}`
	for _, invalid := range []string{
		strings.Replace(history, `"type":"reasoning"`, `"type":"function_call"`, 1),
		strings.Replace(history, `"type":"reasoning"`, `"type":"message","role":"system"`, 1),
		strings.Replace(history, `"summary":[]`, `"summary":[{"type":"output_text","text":"x"}]`, 1),
		strings.Replace(history, `"summary":[]`, `"summary":[],"content":[{"type":"input_image","text":"x"}]`, 1),
		strings.Replace(history, `"summary":[]`, `"summary":[],"status":"incomplete"`, 1),
		strings.Replace(history, `"role":"assistant"`, `"role":"user","content":"hi"`, 1),
		strings.Replace(history, `"rs_1"`, `""`, 1),
		strings.Replace(history, `"block_order"`, `"unused"`, 1),
		strings.Replace(history, `"tool_calls"`, `"content":"hi","unused"`, 1),
	} {
		var message LLMAgentMessage
		if err := json.Unmarshal([]byte(invalid), &message); err != nil {
			t.Fatal(err)
		}
		if err := validateAgentMessages([]LLMAgentMessage{message}, nil, "openai", "test"); err == nil {
			t.Errorf("accepted invalid context: %s", invalid)
		}
	}
	var message LLMAgentMessage
	if err := json.Unmarshal([]byte(strings.Replace(history, `"summary":[]`, `"summary":[],"role":"system","arguments":"inject"`, 1)), &message); err != nil {
		t.Fatal(err)
	}
	payload, _, err := llmAgentPayload("openai", LLMAgentInput{Model: "gpt-5", Messages: []LLMAgentMessage{message}}, 100, false)
	if err != nil || strings.Contains(string(payload), "system") || strings.Contains(string(payload), "inject") {
		t.Fatalf("leaked extra fields: %s (%v)", payload, err)
	}
	for _, order := range [][]string{{"reasoning"}, {"function_call", "function_call"}, {"message", "function_call"}} {
		message.BlockOrder = order
		if _, _, err := llmAgentPayload("openai", LLMAgentInput{Model: "gpt-5", Messages: []LLMAgentMessage{message}}, 100, false); err == nil {
			t.Errorf("accepted invalid ordering: %v", order)
		}
	}
}

func TestAgentAnthropicThinkingRoundTrip(t *testing.T) {
	const original = `[{"type":"thinking","thinking":"","signature":"abc+de/=="},{"type":"text","text":"observe"},{"type":"redacted_thinking","data":"def=="},{"type":"text","text":"now"},{"type":"tool_use","id":"1","name":"list_apps","input":{}}]`
	message, _, err := parseLLMAgentResponse("anthropic", "/messages", []byte(`{"stop_reason":"tool_use","content":`+original+`}`))
	if err != nil {
		t.Fatal(err)
	}
	wire, _ := json.Marshal(message)
	var next LLMAgentMessage
	if err := json.Unmarshal(wire, &next); err != nil {
		t.Fatal(err)
	}
	messages := []LLMAgentMessage{next, {Role: "tool", ToolCallID: "1", Content: "ok"}}
	if err := validateAgentMessages(messages, nil, "anthropic", "test"); err != nil {
		t.Fatal(err)
	}
	if err := validateAgentMessages(messages, nil, "openai", "test"); err == nil {
		t.Fatal("accepted thinking blocks for a different protocol")
	}
	roundTrip, _, err := agentAnthropicMessages(messages)
	if err != nil {
		t.Fatal(err)
	}
	var expected []map[string]any
	if err := json.Unmarshal([]byte(original), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(roundTrip[0]["content"], expected) {
		t.Fatal("assistant thinking blocks were modified")
	}

	unsigned := strings.Replace(original, `,"signature":"abc+de/=="`, "", 1)
	body := []byte(`{"stop_reason":"tool_use","content":` + unsigned + `}`)
	if _, _, err := parseLLMAgentResponse("anthropic", "/messages", body); err == nil {
		t.Fatal("accepted unsigned official thinking")
	}
	messages[0], _, err = parseLLMAgentResponse(llmAnthropicCompatible, "/messages", body)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateAgentMessages(messages, nil, llmAnthropicCompatible, "test"); err != nil {
		t.Fatal(err)
	}
	if err := validateAgentMessages(messages, nil, "anthropic", "test"); err == nil {
		t.Fatal("replayed unsigned thinking to the official endpoint")
	}
}

func TestAgentMessagesStream(t *testing.T) {
	const stream = `data: {"type":"message_start","message":{"usage":{"input_tokens":3}}}

data: {"type":"ping"}

data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"check"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"a","name":"list_apps","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"app\":"}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"B\"}"}}

data: {"type":"content_block_stop","index":1}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}

data: {"type":"message_delta","delta":{},"usage":{"output_tokens":5}}

data: {"type":"message_stop"}

`
	var progress int
	mark := func() error { progress++; return nil }
	usage := &llmTokenUsage{}
	msg, reason, err := readAgentMessagesStream(strings.NewReader(stream), llmAnthropicCompatible, usage, mark)
	if err != nil || reason != "tool_use" || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Function.Parameters["app"] != "B" ||
		len(msg.ThinkingBlocks) != 1 || msg.ThinkingBlocks[0]["thinking"] != "check" || !reflect.DeepEqual(msg.BlockOrder, []string{"thinking", "tool_use"}) {
		t.Fatalf("unexpected tool turn: %#v, %v", msg, err)
	}
	if progress != 4 || usage.input == nil || *usage.input != 3 || usage.output == nil || *usage.output != 5 {
		t.Fatal("incorrect progress or usage")
	}
	const stop = `data: {"type":"content_block_stop","index":0}`
	signed := strings.Replace(stream, stop, `data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"abc"}}

`+stop, 1)
	msg, _, err = readAgentMessagesStream(strings.NewReader(signed), "anthropic", nil, mark)
	if err != nil || len(msg.ThinkingBlocks) != 1 || msg.ThinkingBlocks[0]["signature"] != "abc" {
		t.Fatal("missing streamed signature", err)
	}
	partial := strings.Replace(stream, `\"B\"}`, `\"B\"`, 1)
	usage = &llmTokenUsage{}
	truncated := strings.Replace(partial, `"stop_reason":"tool_use"`, `"stop_reason":"max_tokens"`, 1)
	msg, _, err = readAgentMessagesStream(strings.NewReader(truncated), llmAnthropicCompatible, usage, mark)
	if !errors.Is(err, ErrLLMTruncated) || len(msg.ToolCalls) != 0 || usage.output == nil || *usage.output != 5 {
		t.Fatalf("lost truncation or usage: %#v, %v", usage, err)
	}
	for _, broken := range []string{
		partial,
		strings.Split(stream, `data: {"type":"message_stop"}`)[0],
		strings.Replace(stream, `"delta":{}`, `"delta":{"stop_reason":"max_tokens"}`, 1),
		strings.Replace(stream, stop, "", 1),
		strings.Replace(stream, `{"type":"ping"}`, `{"error":{"message":"failed"}}`, 1),
		strings.Replace(stream, `"partial_json"`, `"unrelated"`, 1),
		strings.Replace(stream, `"index":1`, `"index":2`, 1),
	} {
		if got, _, err := readAgentMessagesStream(strings.NewReader(broken), llmAnthropicCompatible, nil, mark); err == nil || len(got.ToolCalls) != 0 {
			t.Fatal("accepted incomplete tool stream")
		}
	}
}

func TestAgentInterleavedMessages(t *testing.T) {
	const stream = `data: {"type":"message_start"}

data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"list_apps","input":{}}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"app\":"}}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"b","name":"list_apps","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"app\":\"B\"}"}}

data: {"type":"content_block_stop","index":1}

data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"A\"}"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}

data: {"type":"message_stop"}

`
	msg, _, err := readAgentMessagesStream(strings.NewReader(stream), llmAnthropicCompatible, nil, func() error { return nil })
	calls := msg.ToolCalls
	if err != nil || len(calls) != 2 || calls[0].ID != "a" || calls[0].Function.Parameters["app"] != "A" ||
		calls[1].ID != "b" || calls[1].Function.Parameters["app"] != "B" {
		t.Fatalf("interleaved calls lost their order or parameters: %#v, %v", calls, err)
	}
}

func TestAgentValidatesImageCapabilitiesAndData(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/aT8AAAAASUVORK5CYII="
	image := map[string]any{"type": "image", "mimeType": "image/png", "data": png}
	check := func(provider string, inputs []string, parts ...any) error {
		return validateAgentMessages([]LLMAgentMessage{{Role: "tool", ToolCallID: "1", Content: parts}}, inputs, provider, "test")
	}
	vision := []string{"text", "image"}
	if err := check("openai", vision, image); err != nil {
		t.Fatal(err)
	}
	if err := check("openai", []string{"text"}, image); err == nil {
		t.Fatal("text-only model accepted a screenshot")
	}
	for _, part := range []any{
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com"}},
		map[string]any{"type": "image", "mimeType": "image/jpeg", "data": png},
		map[string]any{"type": "image", "mimeType": "image/gif", "data": "R0lGODlh"},
		map[string]any{"type": "image", "mimeType": "image/png", "data": "!"},
		map[string]any{"type": "text", "text": map[string]any{"data": png}},
	} {
		if err := check("glm", vision, part); err == nil {
			t.Errorf("accepted invalid input: %v", part)
		}
	}
	if err := check("openai", vision, image, image, image, image, image, image, image); err == nil {
		t.Fatal("accepted seven attachments")
	}
	var budget llmAttachmentBudget
	if err := budget.add(base64.StdEncoding.EncodeToString(make([]byte, (8<<20)+1)), 0); err == nil {
		t.Fatal("accepted oversized attachment")
	}
	budget = llmAttachmentBudget{bytes: 16 << 20}
	if err := budget.add(png, 0); err == nil {
		t.Fatal("accepted total over 16 MiB")
	}
}

type agentTestTransport func(*http.Request) (*http.Response, error)

func (f agentTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func setupAgentTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.User{}, &model.LLMSetting{}); err != nil {
		t.Fatal(err)
	}
	previousDB, previousLock := DB, Lock
	DB, Lock = db, lock.NewLocal()
	t.Cleanup(func() { DB, Lock = previousDB, previousLock })
	return db
}

func TestAgentPlaintextReasoningSettlement(t *testing.T) {
	const thinking = `{"type":"thinking","thinking":"12345678","signature":"ignore-signature"},{"type":"redacted_thinking","data":"ignore-redacted"},{"type":"thinking","thinking":"9012","signature":"ignore-signature"}`
	const reasoning = `{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"1234"}],"content":[{"type":"reasoning_text","text":"56789012"}],"encrypted_content":"ignore-encrypted"}`
	for _, tc := range []struct {
		provider, reply string
		tokens          int64
	}{
		{llmAnthropicCompatible, `{"stop_reason":"tool_use","content":[` + thinking + `,{"type":"tool_use","id":"a","name":"list_apps","input":{}}]}`, 6},
		{llmAnthropicCompatible, `{"stop_reason":"end_turn","content":[` + thinking + `,{"type":"text","text":"done"}]}`, 4},
		{llmAnthropicCompatible, `{"stop_reason":"end_turn","content":[` + thinking + `,{"type":"text","text":"done"}],"usage":{"output_tokens":2}}`, 2},
		{llmOpenAIResponsesCompatible, `{"status":"completed","output":[` + reasoning + `,{"type":"function_call","call_id":"a","name":"list_apps","arguments":"{}"}]}`, 6},
		{llmOpenAIResponsesCompatible, `{"status":"completed","output":[` + reasoning + `,{"type":"message","content":[{"type":"output_text","text":"done"}]}]}`, 4},
		{llmOpenAIResponsesCompatible, `{"status":"completed","output":[` + reasoning + `,{"type":"message","content":[{"type":"output_text","text":"done"}]}],"usage":{"output_tokens":0}}`, 0},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			db := setupAgentTestDB(t)
			previous := llmLocalClient
			defer func() { llmLocalClient = previous }()
			llmLocalClient = llmHTTPClient(agentTestTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.reply))}, nil
			}))
			setting := model.LLMSetting{Provider: tc.provider, Name: "test", BaseURL: "http://localhost", Revision: 1, Models: []model.LLMModel{{
				ID: "test", LLMModelDetails: model.LLMModelDetails{OutputPrice: "1000000"},
			}}}
			user := model.User{Email: "reasoning@example.com", Points: 100}
			if err := db.Create(&setting).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&user).Error; err != nil {
				t.Fatal(err)
			}
			reply, err := AgentLLM(context.Background(), user.Id, LLMAgentInput{ConfigID: setting.Id, Model: "test",
				Messages: []LLMAgentMessage{{Role: "user", Content: "list"}},
				Tools:    []LLMTool{{Type: "function", Function: LLMToolFunction{Name: "list_apps", Parameters: map[string]any{"type": "object"}}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(reply.Message.ToolCalls) == 0 && (len(reply.Message.ThinkingBlocks) != 0 || len(reply.Message.ReasoningItems) != 0) {
				t.Fatal("final answer exposed reasoning context")
			}
			var saved model.User
			if err := db.First(&saved, user.Id).Error; err != nil {
				t.Fatal(err)
			}
			if saved.Points != user.Points-tc.tokens || saved.LLMReservedPoints != 0 || saved.LLMReservationID != "" {
				t.Fatalf("charged %d tokens, want %d, reserved %d", user.Points-saved.Points, tc.tokens, saved.LLMReservedPoints)
			}
		})
	}
}

func TestAgentSettlementAndCancellation(t *testing.T) {
	db := setupAgentTestDB(t)
	previousClient := llmLocalClient
	llmLocalClient = llmHTTPClient(agentTestTransport(func(r *http.Request) (*http.Response, error) {
		if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > llmAgentUpstreamTimeout {
			t.Error("upstream request has no server-side deadline")
		}
		return previousClient.Transport.RoundTrip(r)
	}))
	defer func() { llmLocalClient = previousClient }()

	replies := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reply := <-replies:
			if reply == "stall" {
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
			_, _ = io.WriteString(w, reply)
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	setting := model.LLMSetting{Provider: "openai-compatible", Name: "test", BaseURL: srv.URL, Revision: 1, Models: []model.LLMModel{{
		ID: "test", LLMModelDetails: model.LLMModelDetails{InputTypes: []string{"text"}, OutputPrice: "1000000"},
	}}}
	user := model.User{Email: "agent@example.com", Points: 100}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	input := LLMAgentInput{ConfigID: setting.Id, Model: "test", Revision: &setting.Revision,
		Messages: []LLMAgentMessage{{Role: "user", Content: "list"}},
		Tools:    []LLMTool{{Type: "function", Function: LLMToolFunction{Name: "list_apps", Parameters: map[string]any{"type": "object"}}}},
	}
	for _, tc := range []struct {
		reply   string
		balance int64
		failed  bool
	}{
		{`{"choices":[{"finish_reason":"stop","message":{"content":"done"}}]}`, 99, false},
		{`{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"a","type":"function","function":{"name":"list_apps","arguments":"{}"}}]}}]}`, 96, false},
		{`{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"completion_tokens":7}}`, 89, false},
		{`{"choices":[{"finish_reason":"length","message":{"content":"partial"}}]}`, 89, true},
		{"stall", 89, true},
		{`{"choices":[{"finish_reason":"stop","message":{"content":"again"}}],"usage":{"completion_tokens":2}}`, 87, false},
		{`{"choices":[{"finish_reason":"stop","message":{"content":"done","reasoning_content":"123456789012"}}]}`, 83, false},
		{`{"choices":[{"finish_reason":"stop","message":{"content":"done","reasoning_content":"123456789012"}}],"usage":{"completion_tokens":3}}`, 80, false},
	} {
		replies <- tc.reply
		timeout := 3 * time.Minute
		if tc.reply == "stall" {
			timeout = 150 * time.Millisecond
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		if strings.Contains(tc.reply, "reasoning_content") {
			input.Tools = nil
		}
		reply, err := AgentLLM(ctx, user.Id, input)
		cancel()
		if (err != nil) != tc.failed || reply.Message.ReasoningContent != nil {
			t.Fatalf("unexpected result on %s: %v", tc.reply, err)
		}
		var saved model.User
		if err := db.First(&saved, user.Id).Error; err != nil {
			t.Fatal(err)
		}
		if saved.Points != tc.balance || saved.LLMReservationID != "" || saved.LLMReservedPoints != 0 || saved.LLMReservationExpiry != 0 {
			t.Fatalf("points = %d, want %d and no reservation, got reserved = %d", saved.Points, tc.balance, saved.LLMReservedPoints)
		}
	}
}

func TestAgentRechecksConfigBeforeReturningToolCalls(t *testing.T) {
	for _, change := range []string{"unchanged", "updated", "deleted", "model removed", "provider changed"} {
		t.Run(change, func(t *testing.T) {
			db := setupAgentTestDB(t)
			setting := model.LLMSetting{Provider: "kimi", Name: "test", BaseURL: "https://example.test", Revision: 1, Models: []model.LLMModel{{
				ID: "kimi-k3", LLMModelDetails: model.LLMModelDetails{InputPrice: "1000000", OutputPrice: "1000000"},
			}}}
			user := model.User{Email: "config-check@example.com", Points: 1000}
			if err := db.Create(&setting).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&user).Error; err != nil {
				t.Fatal(err)
			}
			input := LLMAgentInput{ConfigID: setting.Id, Model: setting.Models[0].ID, Revision: &setting.Revision,
				Messages: []LLMAgentMessage{{Role: "user", Content: "list"}},
				Tools:    []LLMTool{{Type: "function", Function: LLMToolFunction{Name: "list_apps", Parameters: map[string]any{"type": "object"}}}},
			}
			previous := llmCloudClient
			defer func() { llmCloudClient = previous }()
			llmCloudClient = llmHTTPClient(agentTestTransport(func(r *http.Request) (*http.Response, error) {
				var err error
				switch change {
				case "updated":
					err = db.Model(&model.LLMSetting{}).Where("id = ?", setting.Id).Update("revision", 2).Error
				case "deleted":
					err = DeleteLLMConfig(r.Context(), setting.Id, setting.Revision)
				case "model removed":
					err = db.Model(&model.LLMSetting{}).Where("id = ?", setting.Id).Update("models", `[{"id":"other"}]`).Error
				case "provider changed":
					err = db.Model(&model.LLMSetting{}).Where("id = ?", setting.Id).Update("provider", "qwen").Error
				}
				if err != nil {
					t.Fatal(err)
				}
				const reply = `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"a","type":"function","function":{"name":"list_apps","arguments":"{}"}}]}}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(reply))}, nil
			}))
			reply, err := AgentLLM(context.Background(), user.Id, input)
			if change == "unchanged" {
				if err != nil || reply.Revision != 1 || len(reply.Message.ToolCalls) != 1 {
					t.Fatalf("unexpected response for current config: %#v, %v", reply, err)
				}
			} else if !errors.Is(err, ErrLLMChatConflict) || len(reply.Message.ToolCalls) != 0 {
				t.Fatalf("expected conflict without stale tool calls, got %#v, %v", reply, err)
			}
			var saved model.User
			if err := db.First(&saved, user.Id).Error; err != nil {
				t.Fatal(err)
			}
			if saved.Points != 982 || saved.LLMReservationID != "" || saved.LLMReservedPoints != 0 || saved.LLMReservationExpiry != 0 {
				t.Fatalf("want actual usage charged once and reservation released, got points=%d, reserved=%d", saved.Points, saved.LLMReservedPoints)
			}
		})
	}
}

func TestAgentDeepSeekReasoningRoundTrip(t *testing.T) {
	testAgentReasoningRoundTrip(t, "deepseek", "deepseek-flash")
}

func TestAgentKimiReasoningRoundTrip(t *testing.T) {
	testAgentReasoningRoundTrip(t, "kimi", "kimi-k3")
}

func TestAgentMiniMaxReasoningRoundTrip(t *testing.T) {
	testAgentReasoningRoundTrip(t, "minimax", "MiniMax-M4")
}

func testAgentReasoningRoundTrip(t *testing.T, provider, modelID string) {
	t.Helper()
	db := setupAgentTestDB(t)
	setting := model.LLMSetting{Provider: provider, Name: "test", BaseURL: "https://example.test", Revision: 1, Models: []model.LLMModel{{
		ID: modelID, LLMModelDetails: model.LLMModelDetails{InputTypes: []string{"text"}, ReasoningEfforts: []string{"high"}},
	}}}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	input := LLMAgentInput{ConfigID: setting.Id, Model: modelID, Revision: &setting.Revision, ReasoningEffort: "high",
		Messages: []LLMAgentMessage{{Role: "user", Content: "list"}},
		Tools:    []LLMTool{{Type: "function", Function: LLMToolFunction{Name: "list_apps", Parameters: map[string]any{"type": "object"}}}},
	}
	previous := llmCloudClient
	defer func() { llmCloudClient = previous }()
	var sent []byte
	reply := ""
	llmCloudClient = llmHTTPClient(agentTestTransport(func(r *http.Request) (*http.Response, error) {
		sent, _ = io.ReadAll(r.Body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	}))
	for i, raw := range []string{
		`{"choices":[{"finish_reason":"tool_calls","message":{"content":null,"reasoning_content":" turn 1\n","tool_calls":[{"id":"a","type":"function","function":{"name":"list_apps","arguments":"{}"}}]}}]}`,
		`{"choices":[{"finish_reason":"tool_calls","message":{"content":"more","reasoning_content":"","tool_calls":[{"id":"b","type":"function","function":{"name":"list_apps","arguments":"{}"}}]}}]}`,
		`{"choices":[{"finish_reason":"stop","message":{"content":"done","reasoning_content":"final"}}]}`,
	} {
		reply = raw
		response, err := AgentLLM(context.Background(), 1, input)
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 && !strings.Contains(string(sent), `"reasoning_content":" turn 1\n"`) || i == 2 && !strings.Contains(string(sent), `"reasoning_content":""`) {
			t.Fatal("missing earlier reasoning in follow-up")
		}
		wire, _ := json.Marshal(response.Message)
		var assistant LLMAgentMessage
		if err := json.Unmarshal(wire, &assistant); err != nil || assistant.ReasoningContent == nil {
			t.Fatalf("lost reasoning during JSON round trip: %v", err)
		}
		if i == 0 {
			without := assistant
			without.ReasoningContent = nil
			if llmAgentInputBudget([]LLMAgentMessage{assistant}, nil)-llmAgentInputBudget([]LLMAgentMessage{without}, nil) != int64(len(*assistant.ReasoningContent)) {
				t.Fatal("reasoning missing from input estimate")
			}
		}
		input.Messages = append(input.Messages, assistant)
		if len(assistant.ToolCalls) > 0 {
			input.Messages = append(input.Messages, LLMAgentMessage{Role: "tool", ToolCallID: assistant.ToolCalls[0].ID, Content: "ok"})
		}
	}
	if err := validateAgentMessages(input.Messages, nil, "qwen", "test"); err == nil {
		t.Fatal("accepted another provider's reasoning")
	}
	if err := validateAgentMessages([]LLMAgentMessage{{Role: "user", Content: "hello", ReasoningContent: input.Messages[1].ReasoningContent}}, nil, provider, input.Model); err == nil {
		t.Fatal("accepted user-supplied reasoning")
	}
	for _, tc := range []struct {
		provider, effort string
		tools            []LLMTool
	}{{"glm", "", input.Tools}, {"deepseek", "none", input.Tools}, {provider, "high", nil}} {
		payload, _, err := llmAgentPayload(tc.provider, LLMAgentInput{Model: input.Model, Messages: input.Messages, Tools: tc.tools, ReasoningEffort: tc.effort}, 1000, false)
		if err != nil || strings.Contains(string(payload), "reasoning_content") {
			t.Errorf("unexpected reasoning for %s/%s: %v", tc.provider, tc.effort, err)
		}
	}
	input.Tools = nil
	input.Messages = input.Messages[:1]
	final, err := AgentLLM(context.Background(), 1, input)
	if err != nil || final.Message.ReasoningContent != nil {
		t.Fatalf("unexpected summary reasoning: %v", err)
	}
}

func TestAgentGeminiThoughtSignatureRoundTrip(t *testing.T) {
	db := setupAgentTestDB(t)
	setting := model.LLMSetting{Provider: "gemini", Name: "test", BaseURL: "https://example.test", Revision: 1, Models: []model.LLMModel{{
		ID: "gemini-3-flash-preview", LLMModelDetails: model.LLMModelDetails{InputTypes: []string{"text"}},
	}}}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	input := LLMAgentInput{ConfigID: setting.Id, Model: setting.Models[0].ID, Revision: &setting.Revision,
		Messages: []LLMAgentMessage{{Role: "user", Content: "list"}},
		Tools:    []LLMTool{{Type: "function", Function: LLMToolFunction{Name: "list_apps", Parameters: map[string]any{"type": "object"}}}},
	}
	const upstream = `{"choices":[{"finish_reason":"tool_calls","message":{"reasoning_content":"private","tool_calls":[
		{"id":"a","type":"function","function":{"name":"list_apps","arguments":"{}"},"extra_content":{"google":{"thought_signature":"a+b/c==","unknown":"ignored"},"other":"ignored"}},
		{"id":"b","type":"function","function":{"name":"list_apps","arguments":"{}"}}
	]}}]}`
	previous := llmCloudClient
	defer func() { llmCloudClient = previous }()
	var sent []byte
	reply := upstream
	llmCloudClient = llmHTTPClient(agentTestTransport(func(r *http.Request) (*http.Response, error) {
		sent, _ = io.ReadAll(r.Body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	}))
	response, err := AgentLLM(context.Background(), 1, input)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(response)
	if err != nil || strings.Contains(string(wire), "ignored") || strings.Contains(string(wire), "reasoning_content") || strings.Count(string(wire), "extra_content") != 1 {
		t.Fatalf("unexpected provider metadata on API wire: %s (%v)", wire, err)
	}
	var next LLMAgentResponse
	if err := json.Unmarshal(wire, &next); err != nil {
		t.Fatal(err)
	}
	input.Messages = append(input.Messages, next.Message, LLMAgentMessage{Role: "tool", ToolCallID: "a", Content: "ok"}, LLMAgentMessage{Role: "tool", ToolCallID: "b", Content: "ok"})
	wire, err = json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	var request LLMAgentInput
	if err := json.Unmarshal(wire, &request); err != nil {
		t.Fatal(err)
	}
	reply = `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}]}`
	if _, err := AgentLLM(context.Background(), 1, request); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Messages []struct {
			ToolCalls []agentChatCall `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(sent, &payload); err != nil || len(payload.Messages) != 4 {
		t.Fatalf("invalid follow-up: %s (%v)", sent, err)
	}
	calls := payload.Messages[1].ToolCalls
	if len(calls) != 2 || calls[0].ID != "a" || calls[0].ExtraContent == nil || calls[0].ExtraContent.Google.ThoughtSignature != "a+b/c==" ||
		calls[1].ID != "b" || calls[1].ExtraContent != nil || strings.Count(string(sent), "extra_content") != 1 || strings.Contains(string(sent), "ignored") {
		t.Fatalf("incorrect signature placement in %s", sent)
	}
	if err := validateAgentMessages(request.Messages, nil, "kimi", "test"); err == nil {
		t.Fatal("accepted Google signature in Kimi history")
	}
	other, _, err := llmAgentPayload("kimi", LLMAgentInput{Model: "kimi-k3", Messages: request.Messages, Tools: input.Tools}, 100, false)
	if err != nil || strings.Contains(string(other), "extra_content") {
		t.Fatal("leaked signature into non-Gemini payload")
	}
	request.Messages[1].ToolCalls[0].ExtraContent.Google.ThoughtSignature = "  "
	if err := validateAgentMessages(request.Messages, nil, "gemini", "test"); err == nil {
		t.Fatal("accepted blank signature")
	}
	if err := db.Model(&setting).Update("provider", "glm").Error; err != nil {
		t.Fatal(err)
	}
	reply = upstream
	input.Messages = input.Messages[:1]
	otherReply, err := AgentLLM(context.Background(), 1, input)
	if err != nil || len(otherReply.Message.ToolCalls) != 2 || otherReply.Message.ToolCalls[0].ExtraContent != nil || otherReply.Message.ReasoningContent != nil {
		t.Fatalf("other provider exposed private metadata: %v", err)
	}
}

func TestAgentOmniAndChatUsageSettlement(t *testing.T) {
	db := setupAgentTestDB(t)
	setting := model.LLMSetting{Provider: "qwen", Name: "test", BaseURL: "https://example.test", Revision: 1, Models: []model.LLMModel{{
		ID: "qwen3-omni-flash", LLMModelDetails: model.LLMModelDetails{InputTypes: []string{"text"}, InputPrice: "1000000", OutputPrice: "1000000"},
	}}}
	user := model.User{Email: "omni@example.com", Points: 1000}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	input := LLMAgentInput{ConfigID: setting.Id, Model: "qwen3-omni-flash", Revision: &setting.Revision,
		Messages: []LLMAgentMessage{{Role: "user", Content: "list"}},
		Tools:    []LLMTool{{Type: "function", Function: LLMToolFunction{Name: "list_apps", Parameters: map[string]any{"type": "object"}}}},
	}
	chat := LLMChatInput{ConfigID: setting.Id, Model: input.Model, Revision: &setting.Revision, Messages: []LLMMessage{{Role: "user", Content: "list"}}}
	previous := llmCloudClient
	defer func() { llmCloudClient = previous }()
	var stream string
	isAgent := true
	llmCloudClient = llmHTTPClient(agentTestTransport(func(r *http.Request) (*http.Response, error) {
		data, _ := io.ReadAll(r.Body)
		if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") || !strings.Contains(string(data), `"stream":true`) || !strings.Contains(string(data), `"include_usage":true`) {
			t.Errorf("expected a streaming request with usage, got %s", data)
		}
		if _, ok := r.Context().Deadline(); ok || r.Context().Done() == nil {
			t.Error("streams must be cancellable without a fixed deadline")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
	}))
	checkBalance := func(want int64) {
		t.Helper()
		var got model.User
		if err := db.First(&got, user.Id).Error; err != nil {
			t.Fatal(err)
		}
		if got.Points != want || got.LLMReservationID != "" || got.LLMReservedPoints != 0 || got.LLMReservationExpiry != 0 {
			t.Fatalf("points = %d, want %d, reservation = %d", got.Points, want, got.LLMReservedPoints)
		}
	}
	stream = `: ping

data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"查","tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"list_apps","arguments":"{\"app\":"}},{"index":1,"id":"b","type":"function","function":{"name":"list_apps","arguments":"{"}}]}}]}

data: {"choices":[{"index":0,"delta":{"content":"询","tool_calls":[{"index":1,"function":{"arguments":"}"}},{"index":0,"function":{"arguments":"\"B\"}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":3}}

data: [DONE]

`
	result, err := AgentLLM(context.Background(), user.Id, input)
	calls := result.Message.ToolCalls
	if err != nil || result.Message.Content != "查询" || result.FinishReason != "tool_calls" || len(calls) != 2 || calls[0].ID != "a" || calls[0].Function.Parameters["app"] != "B" || calls[1].ID != "b" || calls[1].Function.Parameters == nil || len(calls[1].Function.Parameters) != 0 {
		t.Fatalf("bad tool aggregation: %#v, %v", result, err)
	}
	checkBalance(988)
	for _, isAgent = range []bool{true, false} {
		for _, counts := range []string{`{"completion_tokens":0}`, `{"output_tokens":0}`} {
			stream = `data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":` + counts + "}\r\n\r\ndata: [DONE]\r\n\r\n"
			if isAgent {
				_, err = AgentLLM(context.Background(), user.Id, input)
			} else {
				_, err = ChatLLM(context.Background(), user.Id, chat, func(string, string) error { return nil })
			}
			if err == nil {
				t.Fatal("accepted empty response")
			}
			checkBalance(988)
		}
	}
	isAgent = true
	stream = `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":4}}

data: {"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}

data: [DONE]

`
	result, err = AgentLLM(context.Background(), user.Id, input)
	if err != nil || result.Message.Content != "ok" {
		t.Fatalf("bad text: %#v, %v", result, err)
	}
	checkBalance(982)
	stream = `data: {"choices":[{"delta":{},"finish_reason":"length"}],"usage":{"input_tokens":2,"output_tokens":0}}

data: [DONE]

`
	_, err = AgentLLM(context.Background(), user.Id, input)
	if err == nil {
		t.Fatal("accepted truncated response")
	}
	checkBalance(980)
}

func TestAgentRejectsBrokenOmniStreams(t *testing.T) {
	const tool = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"list_apps","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

`
	const done = "data: [DONE]\n\n"
	for _, stream := range []string{
		tool,
		done,
		strings.Replace(tool, `"finish_reason":"tool_calls"`, `"finish_reason":null`, 1) + done,
		strings.Replace(tool, `"finish_reason":"tool_calls"`, `"finish_reason":"content_filter"`, 1) + done,
		strings.Replace(tool, `"finish_reason":"tool_calls"`, `"finish_reason":"stop"`, 1) + done,
		strings.Replace(tool, `"arguments":"{}"`, `"arguments":"{"`, 1) + done,
		strings.Replace(tool, `"index":0`, `"index":1`, 1) + done,
		strings.Replace(tool, `"index":0`, `"index":-1`, 1) + done,
		strings.Replace(tool, `"index":0`, `"index":1000000`, 1) + done,
		tool + "event: error\ndata: {}\n\n" + done,
		tool + "event: error\n" + done,
		tool + "data: {\"code\":\"BadRequest\"}\n\n" + done,
		tool + "data: {\"error\":{\"message\":\"error\"}}\n\n" + done,
		tool + "data: invalid\n\n" + done,
		tool + tool + done,
	} {
		message, _, err := readLLMAgentStream(strings.NewReader(stream), nil, func() error { return nil })
		if err == nil || len(message.ToolCalls) != 0 {
			t.Fatalf("accepted broken stream: %s", stream)
		}
	}
}

func TestLLMAgentInputBudgetUsesDecodedImageSize(t *testing.T) {
	data := strings.Repeat("a", 400)
	budget := llmAgentInputBudget([]LLMAgentMessage{{
		Role:    "tool",
		Content: []any{map[string]any{"type": "image", "data": data, "mimeType": "image/png"}},
	}}, nil)
	if budget != 388 {
		t.Fatalf("input budget = %d, want 388", budget)
	}
}

func TestLLMAgentPayloadUsesProviderOutputLimit(t *testing.T) {
	for _, provider := range []string{"doubao", "kimi", "minimax"} {
		payload, endpoint, err := llmAgentPayload(provider, LLMAgentInput{Model: "model", Messages: []LLMAgentMessage{{Role: "user", Content: "run"}}}, 1234, false)
		if err != nil {
			t.Fatal(err)
		}
		if endpoint != "/chat/completions" {
			t.Fatalf("%s endpoint = %q", provider, endpoint)
		}
		var body map[string]any
		if err := json.Unmarshal(payload, &body); err != nil {
			t.Fatal(err)
		}
		if body["max_completion_tokens"] != float64(1234) {
			t.Fatalf("%s max_completion_tokens = %#v", provider, body["max_completion_tokens"])
		}
		if _, ok := body["max_tokens"]; ok {
			t.Fatalf("%s unexpectedly contains max_tokens", provider)
		}
		if provider == "minimax" && body["reasoning_split"] != true {
			t.Fatalf("%s reasoning_split = %#v", provider, body["reasoning_split"])
		}
	}
}

func TestLLMAgentPayloadUsesQwenOmniModalities(t *testing.T) {
	payload, endpoint, err := llmAgentPayload("qwen", LLMAgentInput{Model: "qwen-omni-test", Messages: []LLMAgentMessage{{Role: "user", Content: "run"}}}, 16384, false)
	if err != nil {
		t.Fatal(err)
	}
	if endpoint != "/chat/completions" {
		t.Fatalf("endpoint = %q", endpoint)
	}
	var body struct {
		Modalities    []string        `json:"modalities"`
		Stream        bool            `json:"stream"`
		StreamOptions map[string]bool `json:"stream_options"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatal(err)
	}
	if !body.Stream || !body.StreamOptions["include_usage"] || len(body.Modalities) != 1 || body.Modalities[0] != "text" {
		t.Fatalf("missing Omni streaming options in %s", payload)
	}
}

func TestAgentPayloadUsesCanonicalToolCalls(t *testing.T) {
	messages := []LLMAgentMessage{
		{Role: "system", Content: "Observe before acting."},
		{Role: "assistant", ToolCalls: []LLMToolCall{{
			ID: "call-1", Type: "function", Function: LLMToolFunction{
				Name: "get_app_state", Parameters: map[string]any{"app": "Calculator"},
			},
		}}},
		{Role: "tool", ToolCallID: "call-1", Content: "snapshot_id: 1"},
	}
	payload, endpoint, err := llmAgentPayload("openai-compatible", LLMAgentInput{Model: "model", Messages: messages, Tools: []LLMTool{{
		Type: "function", Function: LLMToolFunction{Name: "get_app_state", Parameters: map[string]any{"type": "object"}},
	}}}, 16384, false)
	if err != nil {
		t.Fatal(err)
	}
	if endpoint != "/chat/completions" {
		t.Fatalf("endpoint = %q", endpoint)
	}
	var body struct {
		Messages []struct {
			Role      string `json:"role"`
			ToolCalls []struct {
				Function struct {
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatal(err)
	}
	if got := body.Messages[1].ToolCalls[0].Function.Arguments; got != `{"app":"Calculator"}` {
		t.Fatalf("arguments = %q", got)
	}
}

func TestAgentPayloadOmitsToolsForSummaryTurn(t *testing.T) {
	payload, endpoint, err := llmAgentPayload("anthropic-compatible", LLMAgentInput{Model: "model", Messages: []LLMAgentMessage{{Role: "system", Content: "Summarize."}, {Role: "user", Content: "Done."}}}, 16384, false)
	if err != nil {
		t.Fatal(err)
	}
	if endpoint != "/messages" {
		t.Fatalf("endpoint = %q", endpoint)
	}
	var body map[string]any
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["tools"]; ok {
		t.Fatal("summary payload unexpectedly contains tools")
	}
	if body["system"] != "Summarize." {
		t.Fatalf("system = %#v", body["system"])
	}
}

func TestAgentPayloadConvertsComputerUseImage(t *testing.T) {
	image := map[string]any{"type": "image", "data": "cG5n", "mimeType": "image/png"}
	messages := []LLMAgentMessage{
		{Role: "assistant", ToolCalls: []LLMToolCall{
			{ID: "a", Type: "function", Function: LLMToolFunction{Name: "observe", Parameters: map[string]any{}}},
			{ID: "b", Type: "function", Function: LLMToolFunction{Name: "observe", Parameters: map[string]any{}}},
			{ID: "c", Type: "function", Function: LLMToolFunction{Name: "list_apps", Parameters: map[string]any{}}},
		}},
		{Role: "tool", ToolCallID: "a", Content: []any{map[string]any{"type": "text", "text": "当前窗口"}, image}},
		{Role: "tool", ToolCallID: "b", Content: []any{image}},
		{Role: "tool", ToolCallID: "c", Content: "完成"},
		{Role: "assistant", Content: "ok"},
	}
	for _, provider := range []string{"openai-compatible", "glm", "qwen"} {
		payload, endpoint, err := llmAgentPayload(provider, LLMAgentInput{Model: "model", Messages: messages}, 16384, false)
		if err != nil || endpoint != "/chat/completions" {
			t.Fatalf("%s: %s, %v", provider, endpoint, err)
		}
		var body struct {
			Messages []LLMAgentMessage `json:"messages"`
		}
		if err := json.Unmarshal(payload, &body); err != nil {
			t.Fatal(err)
		}
		parts := body.Messages
		if len(parts) != 6 || parts[4].Role != "user" || parts[5].Role != "assistant" || parts[1].Content != "当前窗口" || parts[3].Content != "完成" {
			t.Fatalf("unexpected message grouping: %s", payload)
		}
		for i, id := range []string{"a", "b", "c"} {
			item := parts[i+1]
			if text, ok := item.Content.(string); !ok || text == "" || item.Role != "tool" || item.ToolCallID != id {
				t.Fatalf("non-text or misplaced tool result: %#v", item)
			}
		}
		blocks, ok := agentContentParts(parts[4].Content)
		if !ok || len(blocks) != 4 {
			t.Fatalf("unexpected screenshot message: %#v", parts[4])
		}
		url := "data:image/png;base64,cG5n"
		if provider == "glm" {
			url = "cG5n"
		}
		for i, id := range []string{"a", "b"} {
			header, _ := blocks[2*i]["text"].(string)
			imageURL, _ := blocks[2*i+1]["image_url"].(map[string]any)
			if !strings.Contains(header, "tool_call_id="+id) || imageURL["url"] != url {
				t.Fatalf("incorrect image association: %#v", blocks)
			}
		}
	}
}

func TestAgentPayloadUsesGLMRawImageBase64(t *testing.T) {
	content := []any{map[string]any{"type": "image", "data": "cG5n", "mimeType": "image/png"}}
	payload, endpoint, err := llmAgentPayload("glm", LLMAgentInput{Model: "model", Messages: []LLMAgentMessage{{Role: "user", Content: content}}}, 16384, false)
	if err != nil {
		t.Fatal(err)
	}
	if endpoint != "/chat/completions" {
		t.Fatalf("endpoint = %q", endpoint)
	}
	var body struct {
		Messages []struct {
			Content []struct {
				ImageURL struct {
					URL string `json:"url"`
				} `json:"image_url"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatal(err)
	}
	if got := body.Messages[0].Content[0].ImageURL.URL; got != "cG5n" {
		t.Fatalf("image URL = %q, want raw Base64", got)
	}
}

func TestAgentPayloadConvertsImageForResponsesAndAnthropic(t *testing.T) {
	content := []any{map[string]any{"type": "image", "data": "cG5n", "mimeType": "image/png"}}
	for _, provider := range []string{"openai", "anthropic-compatible"} {
		payload, endpoint, err := llmAgentPayload(provider, LLMAgentInput{Model: "model", Messages: []LLMAgentMessage{{Role: "tool", ToolCallID: "call-1", Content: content}}}, 16384, false)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(payload, &body); err != nil {
			t.Fatal(err)
		}
		if endpoint == "/responses" {
			input, ok := body["input"].([]any)
			if !ok || len(input) != 1 {
				t.Fatalf("responses input = %#v", body)
			}
			item, ok := input[0].(map[string]any)
			if !ok {
				t.Fatalf("responses item = %#v", input[0])
			}
			if item["type"] != "function_call_output" {
				t.Fatalf("responses item type = %#v", item)
			}
			output, ok := item["output"].([]any)
			if !ok || len(output) != 1 {
				t.Fatalf("responses output = %#v", item)
			}
			parts := output[0].(map[string]any)
			if parts["type"] != "input_image" {
				t.Fatalf("responses content = %#v", parts)
			}
		} else {
			messages := body["messages"].([]any)
			toolResult := messages[0].(map[string]any)["content"].([]any)[0].(map[string]any)
			contentParts := toolResult["content"].([]any)
			if contentParts[0].(map[string]any)["type"] != "image" {
				t.Fatalf("anthropic content = %#v", contentParts)
			}
		}
	}
}
