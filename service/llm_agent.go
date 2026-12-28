package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

const llmAgentUpstreamTimeout = 110 * time.Second

type LLMTool struct {
	Type     string          `json:"type"`
	Function LLMToolFunction `json:"function"`
}

type LLMToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

type LLMToolCall struct {
	ID           string                `json:"id"`
	Type         string                `json:"type"`
	Function     LLMToolFunction       `json:"function"`
	ExtraContent *llmGeminiToolContent `json:"extra_content,omitempty"`
}

type llmGeminiToolContent struct {
	Google struct {
		ThoughtSignature string `json:"thought_signature"`
	} `json:"google"`
}

func (extra *llmGeminiToolContent) valid(provider string) bool {
	return provider == "gemini" && extra != nil && strings.TrimSpace(extra.Google.ThoughtSignature) != ""
}

type agentResponseText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Only the reasoning item schema may be replayed alongside normalized tool calls.
type agentReasoningItem struct {
	Type             string              `json:"type"`
	ID               string              `json:"id"`
	Status           string              `json:"status,omitempty"`
	Summary          []agentResponseText `json:"summary"`
	Content          []agentResponseText `json:"content,omitempty"`
	EncryptedContent *string             `json:"encrypted_content,omitempty"`
}

func (item agentReasoningItem) valid() bool {
	if item.Type != "reasoning" || strings.TrimSpace(item.ID) == "" || item.Summary == nil ||
		(item.Status != "" && item.Status != "completed") {
		return false
	}
	for _, block := range item.Summary {
		if block.Type != "summary_text" {
			return false
		}
	}
	for _, block := range item.Content {
		if block.Type != "reasoning_text" {
			return false
		}
	}
	return true
}

type LLMAgentMessage struct {
	Role             string               `json:"role"`
	Content          any                  `json:"content,omitempty"`
	Name             string               `json:"name,omitempty"`
	ToolCallID       string               `json:"tool_call_id,omitempty"`
	ToolCalls        []LLMToolCall        `json:"tool_calls,omitempty"`
	ReasoningContent *string              `json:"reasoning_content,omitempty"`
	ReasoningItems   []agentReasoningItem `json:"reasoning_items,omitempty"`
	ThinkingBlocks   []map[string]any     `json:"thinking_blocks,omitempty"`
	BlockOrder       []string             `json:"block_order,omitempty"`
}

type LLMAgentInput struct {
	ConfigID        uint              `json:"config_id"`
	Model           string            `json:"model"`
	Messages        []LLMAgentMessage `json:"messages"`
	Tools           []LLMTool         `json:"tools"`
	Revision        *uint64           `json:"revision"`
	ReasoningEffort string            `json:"reasoning_effort"`
}

type LLMAgentResponse struct {
	Revision     uint64          `json:"revision"`
	Message      LLMAgentMessage `json:"message"`
	FinishReason string          `json:"finish_reason,omitempty"`
}

func AgentLLM(ctx context.Context, userID uint, input LLMAgentInput) (LLMAgentResponse, error) {
	if input.ConfigID == 0 || !validLLMModel(input.Model) {
		return LLMAgentResponse{}, errors.New("请选择已配置的模型")
	}
	if len(input.Messages) == 0 || len(input.Messages) > 64 {
		return LLMAgentResponse{}, errors.New("请发送有效的 Agent 消息")
	}
	if len(input.Tools) > 64 {
		return LLMAgentResponse{}, errors.New("请提供有效的 Agent 工具")
	}
	setting, err := loadLLMSetting(ctx, input.ConfigID)
	if err != nil {
		return LLMAgentResponse{}, err
	}
	matchesModel := func(m model.LLMModel) bool { return m.ID == input.Model }
	modelIndex := slices.IndexFunc(setting.Models, matchesModel)
	if setting.Id == 0 || modelIndex < 0 {
		return LLMAgentResponse{}, ErrLLMModelRemoved
	}
	if input.Revision != nil && *input.Revision != setting.Revision {
		return LLMAgentResponse{}, ErrLLMChatConflict
	}
	if input.Revision == nil && len(input.Messages) > 1 {
		return LLMAgentResponse{}, ErrLLMChatConflict
	}
	configured := setting.Models[modelIndex]
	if input.ReasoningEffort != "" && !slices.Contains(configured.ReasoningEfforts, input.ReasoningEffort) {
		return LLMAgentResponse{}, errors.New("当前模型不支持所选思考强度")
	}
	if err := validateAgentMessages(input.Messages, configured.InputTypes, setting.Provider, input.Model); err != nil {
		return LLMAgentResponse{}, err
	}
	if err := validateAgentTools(input.Tools); err != nil {
		return LLMAgentResponse{}, err
	}
	lock := Lock.GetLock(fmt.Sprintf("llmChat:%d", userID))
	if !lock.TryLock() {
		return LLMAgentResponse{}, ErrLLMChatBusy
	}
	defer lock.Unlock()
	prices, err := parseLLMPrices(configured.InputPrice, configured.OutputPrice)
	if err != nil {
		return LLMAgentResponse{}, err
	}
	inputBudget := llmAgentInputBudget(input.Messages, input.Tools)
	maxOutput := llmOutputLimit(setting.Provider, input.Model, 16384)
	var reservation llmPointReservation
	var usage *llmTokenUsage
	settled := true
	if prices.input.Sign() > 0 || prices.output.Sign() > 0 {
		reservation, maxOutput, err = reserveLLMPoints(ctx, userID, prices, inputBudget, maxOutput)
		if err != nil {
			return LLMAgentResponse{}, err
		}
		usage = &llmTokenUsage{refreshReservation: reservation.renew}
		settled = false
	}
	settle := func(amount int64) error {
		settlement, cancel := context.WithTimeout(context.WithoutCancel(ctx), llmSettlementTimeout)
		defer cancel()
		return reservation.settle(settlement, amount)
	}
	defer func() {
		if !settled {
			_ = settle(0)
		}
	}()
	payload, endpoint, err := llmAgentPayload(setting.Provider, input, maxOutput, usage != nil)
	if err != nil {
		return LLMAgentResponse{}, err
	}
	stream := agentUsesStream(setting.Provider)
	var upstream context.Context
	var markOutput func() error
	var cancel func()
	if stream {
		upstream, markOutput, cancel = llmStreamIdleContext(ctx, llmStreamIdleTimeout, usage)
	} else {
		upstream, cancel = context.WithTimeout(ctx, llmAgentUpstreamTimeout)
	}
	defer cancel()
	response, err := openLLMResponse(upstream, setting, endpoint, payload, stream)
	if err != nil {
		if cause := context.Cause(upstream); stream && cause != nil {
			return LLMAgentResponse{}, cause
		}
		return LLMAgentResponse{}, err
	}
	defer response.Body.Close()
	var message LLMAgentMessage
	var finishReason string
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	switch {
	case stream && endpoint == "/chat/completions":
		message, finishReason, err = readLLMAgentStream(response.Body, usage, markOutput)
	case endpoint == "/messages" && contentType == "text/event-stream":
		message, finishReason, err = readAgentMessagesStream(response.Body, setting.Provider, usage, markOutput)
	default:
		body, readErr := io.ReadAll(io.LimitReader(response.Body, maxLLMResponseSize+1))
		if readErr != nil {
			err = llmConnectionError(readErr)
			break
		}
		if len(body) > maxLLMResponseSize {
			return LLMAgentResponse{}, errors.New("大模型 Agent 响应过大")
		}
		usage.observe(body)
		message, finishReason, err = parseLLMAgentResponse(setting.Provider, endpoint, body)
		if endpoint == "/responses" && len(message.BlockOrder) > 0 && agentSupportsReasoningItems(setting.Provider) && !message.validReasoningItems(setting.Provider) {
			err = errors.New("大模型返回了无效的 Agent 推理项")
		}
		for i, call := range message.ToolCalls {
			if !call.ExtraContent.valid(setting.Provider) {
				message.ToolCalls[i].ExtraContent = nil
			}
		}
	}
	if cause := context.Cause(upstream); stream && cause != nil {
		err = cause
	}
	if err == nil {
		err = validateAgentToolCalls(message, input.Tools)
	}
	if usage != nil {
		usage.sawOutput = usage.sawOutput || err == nil
		var estimatedOutput int64
		if err == nil && usage.output == nil {
			estimatedOutput = message.estimatedOutput(maxOutput)
		}
		amount := prices.settledCost(usage, inputBudget, estimatedOutput)
		if err := settle(amount); err != nil {
			return LLMAgentResponse{}, err
		}
		settled = true
	}
	if err != nil {
		return LLMAgentResponse{}, err
	}
	// Keep replayable reasoning only for tool turns, after accounting for the generated text.
	if len(message.ToolCalls) == 0 || endpoint == "/responses" && !agentSupportsReasoningItems(setting.Provider) {
		message.ThinkingBlocks, message.ReasoningItems, message.BlockOrder = nil, nil, nil
	}
	if !agentSupportsReasoningContent(setting.Provider, input.Model) || len(input.Tools) == 0 || input.ReasoningEffort == "none" {
		message.ReasoningContent = nil
	}
	// Settle the completed inference before deciding whether its tools may still run.
	if len(message.ToolCalls) > 0 {
		current, err := loadLLMSetting(ctx, input.ConfigID)
		if err != nil {
			return LLMAgentResponse{}, err
		}
		if current.Id != setting.Id || current.Revision != setting.Revision || current.Provider != setting.Provider ||
			!slices.ContainsFunc(current.Models, matchesModel) {
			return LLMAgentResponse{}, ErrLLMChatConflict
		}
	}
	return LLMAgentResponse{Revision: setting.Revision, Message: message, FinishReason: finishReason}, nil
}

func agentUsesStream(provider string) bool {
	return provider == "qwen" || provider == "anthropic" || provider == llmAnthropicCompatible
}

func agentSupportsReasoningContent(provider, modelID string) bool {
	family := llmSnapshotSuffix.ReplaceAllString(strings.ToLower(path.Base(modelID)), "")
	if provider == "qwen" && strings.HasPrefix(family, "minimax-") {
		provider = "minimax"
	}
	switch provider {
	case "deepseek", "kimi":
		return true
	case "minimax":
		switch family {
		case "minimax-m4", "minimax-m4-highspeed", "minimax-m3.1-flash", "deepseek-flash":
			return true
		}
	case "qwen":
		switch family {
		case "qwen4-max", "qwen3.8-max", "qwen3.8-max-0902", "qwen3.8-flash", "qwen3.8-omni-flash",
			"qwen3.7-max", "qwen3.7-plus", "qwen3.7-flash", "qwen3.6-plus", "qwen3.6-flash",
			"kimi-k3", "kimi-k3.1-pro", "kimi-k3.1-pro-highspeed", "kimi-k2.7-code", "kimi-k2.7-code-highspeed", "kimi-k2.6", "kimi-k2.5":
			return true
		}
	}
	return false
}

func agentSupportsReasoningItems(provider string) bool {
	return provider == "openai" || provider == llmOpenAIResponsesCompatible
}

func (message LLMAgentMessage) validReasoningItems(provider string) bool {
	if !agentSupportsReasoningItems(provider) || message.Role != "assistant" || len(message.ToolCalls) == 0 ||
		len(message.ThinkingBlocks) > 0 || len(message.BlockOrder) == 0 {
		return false
	}
	for _, item := range message.ReasoningItems {
		if !item.valid() {
			return false
		}
	}
	return true
}

func validateAgentMessages(messages []LLMAgentMessage, inputTypes []string, provider, modelID string) error {
	allowedImages := make(map[string]bool)
	for _, mime := range llmModelAttachmentFormats(provider, inputTypes) {
		if strings.HasPrefix(mime, "image/") {
			allowedImages[mime] = true
		}
	}
	var attachments llmAttachmentBudget
	for _, message := range messages {
		switch message.Role {
		case "system", "user":
			if agentContentEmpty(message.Content) {
				return fmt.Errorf("Agent %s 消息不能为空", message.Role)
			}
		case "assistant":
			if agentContentEmpty(message.Content) && len(message.ToolCalls) == 0 {
				return errors.New("Agent 助手消息不能为空")
			}
		case "tool":
			if message.ToolCallID == "" || agentContentEmpty(message.Content) {
				return errors.New("Agent 工具结果无效")
			}
		default:
			return fmt.Errorf("Agent 消息角色无效: %s", message.Role)
		}
		if message.ReasoningContent != nil && (message.Role != "assistant" || !agentSupportsReasoningContent(provider, modelID)) {
			return errors.New("Agent 推理上下文无效")
		}
		if len(message.ReasoningItems) > 0 || (len(message.BlockOrder) > 0 && agentSupportsReasoningItems(provider)) {
			if !message.validReasoningItems(provider) {
				return errors.New("Agent 推理项无效")
			}
		} else if len(message.ThinkingBlocks) > 0 || len(message.BlockOrder) > 0 {
			if message.Role != "assistant" || len(message.ToolCalls) == 0 || (provider != "anthropic" && provider != llmAnthropicCompatible) {
				return errors.New("Agent 推理上下文无效")
			}
			for _, block := range message.ThinkingBlocks {
				if !validAgentThinkingBlock(provider, block) {
					return errors.New("Agent 推理块无效")
				}
			}
		}
		for _, call := range message.ToolCalls {
			if message.Role != "assistant" || call.Type != "function" || call.ID == "" || call.Function.Name == "" || call.Function.Parameters == nil {
				return errors.New("Agent 历史工具调用无效")
			}
			if call.ExtraContent != nil && !call.ExtraContent.valid(provider) {
				return errors.New("Agent 工具调用的思考签名无效")
			}
		}
		if _, ok := message.Content.(string); ok || message.Content == nil {
			continue
		}
		parts, ok := agentContentParts(message.Content)
		if !ok {
			return errors.New("Agent 消息内容无效")
		}
		hasContent := false
		for _, part := range parts {
			if phase, ok := part["phase"]; ok && (message.Role != "assistant" || !agentSupportsReasoningItems(provider) || part["type"] != "text" || (phase != "commentary" && phase != "final_answer")) {
				return errors.New("Agent 回复阶段无效")
			}
			switch part["type"] {
			case "text":
				text, ok := part["text"].(string)
				if !ok {
					return errors.New("Agent 文本内容无效")
				}
				hasContent = hasContent || strings.TrimSpace(text) != ""
			case "image":
				mime, _ := part["mimeType"].(string)
				if (message.Role != "user" && message.Role != "tool") || !allowedImages[mime] {
					return errors.New("图片格式无效，或当前模型不支持该格式")
				}
				data, _ := part["data"].(string)
				if err := attachments.add(data, llmImageByteLimit(provider, modelID)); err != nil {
					return err
				}
				header, _ := io.ReadAll(io.LimitReader(base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(data)), 512))
				if http.DetectContentType(header) != mime {
					return errors.New("图片数据与声明的格式不一致")
				}
				hasContent = true
			default:
				return errors.New("Agent 只支持文本和图片内容")
			}
		}
		if !hasContent && len(message.ToolCalls) == 0 {
			return errors.New("Agent 消息内容不能为空")
		}
	}
	return nil
}

func validAgentThinkingBlock(provider string, block map[string]any) bool {
	switch block["type"] {
	case "thinking":
		_, textOK := block["thinking"].(string)
		signature, ok := block["signature"].(string)
		if provider == llmAnthropicCompatible {
			_, present := block["signature"]
			return textOK && (!present || ok)
		}
		return textOK && signature != ""
	case "redacted_thinking":
		data, _ := block["data"].(string)
		return data != ""
	}
	return false
}

func agentContentEmpty(content any) bool {
	if content == nil {
		return true
	}
	switch value := content.(type) {
	case string:
		return strings.TrimSpace(value) == ""
	case []any:
		return len(value) == 0
	case []map[string]any:
		return len(value) == 0
	default:
		return false
	}
}

func validateAgentTools(tools []LLMTool) error {
	seen := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		name := tool.Function.Name
		if tool.Type != "function" {
			return errors.New("Agent 工具类型无效")
		}
		if name == "" || len(name) > 128 {
			return errors.New("Agent 工具名称无效")
		}
		if _, ok := seen[name]; ok {
			return errors.New("Agent 工具名称重复")
		}
		seen[name] = struct{}{}
		if tool.Function.Parameters == nil {
			return fmt.Errorf("Agent 工具 %s 缺少参数定义", name)
		}
	}
	return nil
}

func validateAgentToolCalls(message LLMAgentMessage, tools []LLMTool) error {
	if len(message.ToolCalls) == 0 {
		return nil
	}
	allowed := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		allowed[tool.Function.Name] = struct{}{}
	}
	seen := make(map[string]struct{}, len(message.ToolCalls))
	for _, call := range message.ToolCalls {
		if call.Type != "function" || call.ID == "" || call.Function.Name == "" || call.Function.Parameters == nil {
			return errors.New("大模型返回了无效的 Agent 工具调用")
		}
		if _, ok := allowed[call.Function.Name]; !ok {
			return fmt.Errorf("大模型调用了未注册的 Agent 工具 %s", call.Function.Name)
		}
		if _, ok := seen[call.ID]; ok {
			return errors.New("大模型返回了重复的 Agent 工具调用")
		}
		seen[call.ID] = struct{}{}
	}
	return nil
}

// Estimate only generated plaintext and tool calls, never signatures or encrypted context.
func (message LLMAgentMessage) estimatedOutput(maxOutput int) int64 {
	size := len(agentContentText(message.Content))
	if message.ReasoningContent != nil {
		size += len(*message.ReasoningContent)
	}
	for _, block := range message.ThinkingBlocks {
		if block["type"] == "thinking" {
			text, _ := block["thinking"].(string)
			size += len(text)
		}
	}
	for _, item := range message.ReasoningItems {
		for _, block := range item.Content {
			if block.Type == "reasoning_text" {
				size += len(block.Text)
			}
		}
		for _, block := range item.Summary {
			if block.Type == "summary_text" {
				size += len(block.Text)
			}
		}
	}
	for _, call := range message.ToolCalls {
		args, _ := json.Marshal(call.Function.Parameters)
		size += len(call.Function.Name) + len(args)
	}
	return int64(min(maxOutput, (size+3)/4))
}

func llmAgentInputBudget(messages []LLMAgentMessage, tools []LLMTool) int64 {
	budget := int64(16)
	for _, message := range messages {
		budget += int64(8 + len(message.Name) + len(message.ToolCallID))
		budget += agentContentInputBudget(message.Content)
		if message.ReasoningContent != nil {
			budget += int64(len(*message.ReasoningContent))
		}
		if len(message.ToolCalls) > 0 {
			if data, err := json.Marshal(message.ToolCalls); err == nil {
				budget += int64(len(data))
			}
		}
		if len(message.ThinkingBlocks) > 0 {
			data, _ := json.Marshal(message.ThinkingBlocks)
			budget += int64(len(data))
		}
		if len(message.ReasoningItems) > 0 {
			data, _ := json.Marshal(message.ReasoningItems)
			budget += int64(len(data))
		}
	}
	for _, tool := range tools {
		if data, err := json.Marshal(tool); err == nil {
			budget += int64(len(data))
		}
	}
	return budget
}

func agentContentInputBudget(content any) int64 {
	if text, ok := content.(string); ok {
		return int64(len(text))
	}
	parts, ok := agentContentParts(content)
	if !ok {
		data, err := json.Marshal(content)
		if err != nil {
			return 0
		}
		return int64(len(data))
	}
	budget := int64(0)
	for _, part := range parts {
		typeName, _ := part["type"].(string)
		switch typeName {
		case "text":
			if text, ok := part["text"].(string); ok {
				budget += int64(len(text))
			}
		case "image":
			data, _ := part["data"].(string)
			budget += 64 + int64(base64.StdEncoding.DecodedLen(len(data)))
		}
	}
	if len(parts) > 1 {
		budget += int64(2 * (len(parts) - 1))
	}
	return budget
}

func llmAgentPayload(provider string, input LLMAgentInput, maxOutput int, metered bool) ([]byte, string, error) {
	modelID, messages, tools, reasoning := input.Model, input.Messages, input.Tools, input.ReasoningEffort
	endpoint := "/chat/completions"
	switch provider {
	case "openai", "grok", llmOpenAIResponsesCompatible:
		endpoint = "/responses"
	case "anthropic", llmAnthropicCompatible:
		endpoint = "/messages"
	}
	body := map[string]any{"model": modelID}
	if llmQwenOmni(provider, modelID) {
		body["modalities"] = []string{"text"}
	}
	if agentUsesStream(provider) {
		body["stream"] = true
		if endpoint == "/chat/completions" {
			body["stream_options"] = map[string]bool{"include_usage": true}
		}
	}
	if err := setLLMReasoning(body, provider, modelID, endpoint, reasoning, maxOutput); err != nil {
		return nil, "", err
	}
	switch endpoint {
	case "/responses":
		input, err := agentResponsesMessages(provider, messages)
		if err != nil {
			return nil, "", err
		}
		body["input"] = input
		body["store"] = false
		body["max_output_tokens"] = maxOutput
		if len(tools) > 0 {
			body["tools"] = agentResponsesTools(tools)
			if agentSupportsReasoningItems(provider) {
				body["include"] = []string{"reasoning.encrypted_content"}
			}
		}
	case "/messages":
		anthropicMessages, system, err := agentAnthropicMessages(messages)
		if err != nil {
			return nil, "", err
		}
		body["messages"] = anthropicMessages
		if system != "" {
			body["system"] = system
		}
		body["max_tokens"] = maxOutput
		if len(tools) > 0 {
			body["tools"] = agentAnthropicTools(tools)
		}
	default:
		preserveReasoning := agentSupportsReasoningContent(provider, modelID) && len(tools) > 0 && reasoning != "none"
		body["messages"] = agentChatMessages(provider, messages, preserveReasoning)
		if err := setLLMChatOutput(body, provider, modelID, maxOutput, metered); err != nil {
			return nil, "", err
		}
		if len(tools) > 0 {
			body["tools"] = tools
			if provider == "qwen" && strings.HasPrefix(strings.ToLower(path.Base(modelID)), "glm-") {
				body["tool_stream"] = true
			}
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, "", errors.New("无法构造 Agent 模型请求")
	}
	return payload, endpoint, nil
}

func agentChatMessages(provider string, messages []LLMAgentMessage, preserveReasoning bool) []map[string]any {
	result := make([]map[string]any, 0, len(messages))
	var screenshots []map[string]any
	for i, message := range messages {
		item := map[string]any{"role": message.Role}
		if message.Role == "tool" {
			text := agentContentText(message.Content)
			// Chat Completions accepts only text for tool results. Keep parallel results together.
			for _, block := range agentContentBlocks(provider, "/chat/completions", message.Content) {
				if block["type"] == "image_url" {
					screenshots = append(screenshots, map[string]any{"type": "text", "text": "工具截图，tool_call_id=" + message.ToolCallID}, block)
					if strings.TrimSpace(text) == "" {
						text = "截图见后续消息。"
					}
				}
			}
			item["content"] = text
		} else {
			item["content"] = agentProviderContent(provider, "/chat/completions", message.Content)
		}
		if preserveReasoning && message.Role == "assistant" && message.ReasoningContent != nil {
			item["reasoning_content"] = *message.ReasoningContent
		}
		if message.Name != "" {
			item["name"] = message.Name
		}
		if message.ToolCallID != "" {
			item["tool_call_id"] = message.ToolCallID
		}
		if len(message.ToolCalls) > 0 {
			item["tool_calls"] = agentChatToolCalls(provider, message.ToolCalls)
		}
		result = append(result, item)
		if len(screenshots) > 0 && (i+1 == len(messages) || messages[i+1].Role != "tool") {
			result = append(result, map[string]any{"role": "user", "content": screenshots})
			screenshots = nil
		}
	}
	return result
}

func agentChatToolCalls(provider string, calls []LLMToolCall) []map[string]any {
	result := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		arguments, _ := json.Marshal(call.Function.Parameters)
		item := map[string]any{
			"id":   call.ID,
			"type": "function",
			"function": map[string]any{
				"name":      call.Function.Name,
				"arguments": string(arguments),
			},
		}
		if call.ExtraContent.valid(provider) {
			item["extra_content"] = call.ExtraContent
		}
		result = append(result, item)
	}
	return result
}

func agentContentBlocks(provider, endpoint string, content any) []map[string]any {
	if text, ok := content.(string); ok {
		return []map[string]any{{"type": "text", "text": text}}
	}
	parts, _ := agentContentParts(content)
	result := make([]map[string]any, 0, len(parts))
	for _, part := range parts {
		switch part["type"] {
		case "image":
			data, _ := part["data"].(string)
			mime, _ := part["mimeType"].(string)
			// Image support and the data have been checked before building the request.
			image, _ := llmAttachmentPart(provider, endpoint, "image", "", LLMAttachment{Data: data, MIMEType: mime})
			result = append(result, image)
		case "text":
			text, _ := part["text"].(string)
			if strings.TrimSpace(text) != "" {
				kind := "text"
				if endpoint == "/responses" {
					kind = "input_text"
				}
				block := map[string]any{"type": kind, "text": text}
				if endpoint == "/responses" && part["phase"] != nil {
					block["phase"] = part["phase"]
				}
				result = append(result, block)
			}
		}
	}
	return result
}

func agentProviderContent(provider, endpoint string, content any) any {
	if _, ok := content.(string); ok || content == nil {
		return content
	}
	return agentContentBlocks(provider, endpoint, content)
}

func agentResponsesMessages(provider string, messages []LLMAgentMessage) ([]any, error) {
	result := make([]any, 0, len(messages))
	for _, message := range messages {
		switch message.Role {
		case "tool":
			result = append(result, map[string]any{"type": "function_call_output", "call_id": message.ToolCallID, "output": agentProviderContent("", "/responses", message.Content)})
		case "assistant":
			var items []any
			if len(message.ReasoningItems) > 0 && !message.validReasoningItems(provider) {
				return nil, errors.New("Agent 推理项无效")
			}
			for _, item := range message.ReasoningItems {
				items = append(items, item)
			}
			if !agentContentEmpty(message.Content) {
				for _, block := range agentContentBlocks("", "/responses", message.Content) {
					item := map[string]any{"type": "message", "role": "assistant", "content": block["text"]}
					if phase := block["phase"]; phase != nil && agentSupportsReasoningItems(provider) {
						item["phase"] = phase
					}
					items = append(items, item)
				}
			}
			for _, call := range message.ToolCalls {
				args, _ := json.Marshal(call.Function.Parameters)
				items = append(items, map[string]any{"type": "function_call", "call_id": call.ID, "name": call.Function.Name, "arguments": string(args)})
			}
			if len(message.ReasoningItems) > 0 || len(message.BlockOrder) > 0 {
				if err := orderAgentBlocks(items, message.BlockOrder); err != nil {
					return nil, err
				}
			}
			result = append(result, items...)
		default:
			result = append(result, map[string]any{"role": message.Role, "content": agentProviderContent("", "/responses", message.Content)})
		}
	}
	return result, nil
}

// Restore the provider's interleaving without carrying duplicate text or tool inputs.
func orderAgentBlocks[T any](items []T, order []string) error {
	if len(items) != len(order) {
		return errors.New("Agent 消息块数量不匹配")
	}
	blocks := make(map[string][]T)
	for _, item := range items {
		var kind string
		switch value := any(item).(type) {
		case agentReasoningItem:
			kind = value.Type
		case map[string]any:
			kind, _ = value["type"].(string)
		}
		blocks[kind] = append(blocks[kind], item)
	}
	for i, kind := range order {
		if len(blocks[kind]) == 0 {
			return errors.New("Agent 消息块顺序无效")
		}
		items[i], blocks[kind] = blocks[kind][0], blocks[kind][1:]
	}
	return nil
}

func agentContentParts(content any) ([]map[string]any, bool) {
	switch parts := content.(type) {
	case []map[string]any:
		return parts, true
	case []any:
		result := make([]map[string]any, 0, len(parts))
		for _, part := range parts {
			value, ok := part.(map[string]any)
			if !ok {
				return nil, false
			}
			result = append(result, value)
		}
		return result, true
	default:
		return nil, false
	}
}

func agentResponsesTools(tools []LLMTool) []map[string]any {
	result := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		function := tool.Function
		// Keep optional arguments such as display_id optional when Responses normalizes schemas.
		result = append(result, map[string]any{"type": "function", "name": function.Name, "description": function.Description, "parameters": function.Parameters, "strict": false})
	}
	return result
}

func agentAnthropicMessages(messages []LLMAgentMessage) ([]map[string]any, string, error) {
	result := make([]map[string]any, 0, len(messages))
	var system strings.Builder
	for _, message := range messages {
		switch message.Role {
		case "assistant":
			content := slices.Clone(message.ThinkingBlocks)
			if !agentContentEmpty(message.Content) {
				content = append(content, agentContentBlocks("", "/messages", message.Content)...)
			}
			for _, call := range message.ToolCalls {
				content = append(content, map[string]any{"type": "tool_use", "id": call.ID, "name": call.Function.Name, "input": call.Function.Parameters})
			}
			if len(message.BlockOrder) > 0 {
				if err := orderAgentBlocks(content, message.BlockOrder); err != nil {
					return nil, "", err
				}
			}
			result = append(result, map[string]any{"role": "assistant", "content": content})
		case "tool":
			toolResult := map[string]any{
				"type":        "tool_result",
				"tool_use_id": message.ToolCallID,
				"content":     agentContentBlocks("", "/messages", message.Content),
			}
			if len(result) > 0 && result[len(result)-1]["role"] == "user" {
				previous := result[len(result)-1]
				previous["content"] = append(previous["content"].([]map[string]any), toolResult)
			} else {
				result = append(result, map[string]any{"role": "user", "content": []map[string]any{toolResult}})
			}
		case "system":
			if value := agentContentText(message.Content); value != "" {
				if system.Len() > 0 {
					system.WriteString("\n\n")
				}
				system.WriteString(value)
			}
		default:
			result = append(result, map[string]any{"role": message.Role, "content": agentContentBlocks("", "/messages", message.Content)})
		}
	}
	return result, system.String(), nil
}

func agentContentText(content any) string {
	if text, ok := content.(string); ok {
		return text
	}
	parts, ok := agentContentParts(content)
	if !ok {
		return ""
	}
	var result strings.Builder
	for _, part := range parts {
		if text, ok := part["text"].(string); ok {
			result.WriteString(text)
		}
	}
	return result.String()
}

func agentAnthropicTools(tools []LLMTool) []map[string]any {
	result := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		function := tool.Function
		parameters := function.Parameters
		if (function.Name == "click" || function.Name == "scroll") && parameters["oneOf"] != nil {
			// Claude rejects a top-level oneOf. The device still validates these alternatives.
			parameters = maps.Clone(parameters)
			delete(parameters, "oneOf")
			function.Description += " Provide either element_index or both x and y, never both forms."
		}
		result = append(result, map[string]any{"name": function.Name, "description": function.Description, "input_schema": parameters})
	}
	return result
}

type agentModelReply struct {
	Error             json.RawMessage      `json:"error"`
	StopReason        string               `json:"stop_reason"`
	IncompleteDetails llmIncompleteDetails `json:"incomplete_details"`
	Choices           []agentChatChoice    `json:"choices"`
	Content           []map[string]any     `json:"content"`
	Output            []struct {
		agentReasoningItem
		Phase     string          `json:"phase"`
		CallID    string          `json:"call_id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"output"`
	Status string `json:"status"`
}

func parseLLMAgentResponse(provider, endpoint string, body []byte) (LLMAgentMessage, string, error) {
	var value agentModelReply
	if err := json.Unmarshal(body, &value); err != nil || (value.Error != nil && string(value.Error) != "null") {
		return LLMAgentMessage{}, "", errors.New("大模型返回了无效的 Agent 响应")
	}
	return value.parse(provider, endpoint)
}

func (value agentModelReply) parse(provider, endpoint string) (LLMAgentMessage, string, error) {
	incomplete := errors.New("大模型未完整返回 Agent 响应，已停止工具调用")
	switch endpoint {
	case "/messages":
		if value.StopReason != "tool_use" {
			if err := llmStopError(value.StopReason); err != nil {
				return LLMAgentMessage{}, value.StopReason, err
			}
		}
		message := LLMAgentMessage{Role: "assistant"}
		var content strings.Builder
		var textBlocks []map[string]any
		for _, block := range value.Content {
			kind, _ := block["type"].(string)
			switch kind {
			case "thinking", "redacted_thinking":
				if value.StopReason == "tool_use" && !validAgentThinkingBlock(provider, block) {
					return LLMAgentMessage{}, value.StopReason, errors.New("大模型返回了无效的推理块")
				}
				message.ThinkingBlocks = append(message.ThinkingBlocks, block)
			case "text":
				text, _ := block["text"].(string)
				if strings.TrimSpace(text) == "" {
					continue
				}
				content.WriteString(text)
				textBlocks = append(textBlocks, map[string]any{"type": "text", "text": text})
			case "tool_use":
				id, _ := block["id"].(string)
				name, _ := block["name"].(string)
				input, _ := block["input"].(map[string]any)
				if input == nil {
					return LLMAgentMessage{}, value.StopReason, errors.New("大模型工具参数无效")
				}
				message.ToolCalls = append(message.ToolCalls, LLMToolCall{ID: id, Type: "function", Function: LLMToolFunction{Name: name, Parameters: input}})
			default:
				continue
			}
			if value.StopReason == "tool_use" {
				message.BlockOrder = append(message.BlockOrder, kind)
			}
		}
		if (len(message.ToolCalls) > 0) != (value.StopReason == "tool_use") {
			return LLMAgentMessage{}, value.StopReason, incomplete
		}
		message.Content = content.String()
		if len(message.ToolCalls) > 0 && len(textBlocks) > 1 {
			message.Content = textBlocks
		}
		if agentContentEmpty(message.Content) && len(message.ToolCalls) == 0 {
			return LLMAgentMessage{}, "", errLLMEmptyReply
		}
		return message, value.StopReason, nil
	case "/responses":
		if value.Status != "completed" || value.IncompleteDetails.Reason != "" {
			if value.IncompleteDetails.Reason == "max_output_tokens" {
				return LLMAgentMessage{}, value.Status, ErrLLMTruncated
			}
			return LLMAgentMessage{}, value.Status, incomplete
		}
		message := LLMAgentMessage{Role: "assistant"}
		var content strings.Builder
		var textBlocks []map[string]any
		for _, item := range value.Output {
			if item.Status != "" && item.Status != "completed" {
				return LLMAgentMessage{}, item.Status, incomplete
			}
			switch item.Type {
			case "reasoning":
				message.ReasoningItems = append(message.ReasoningItems, item.agentReasoningItem)
			case "message":
				var text strings.Builder
				for _, block := range item.Content {
					if block.Type == "refusal" {
						return LLMAgentMessage{}, value.Status, llmStopError("refusal")
					}
					if block.Type == "output_text" {
						text.WriteString(block.Text)
					}
				}
				if item.Phase != "commentary" {
					content.WriteString(text.String())
				}
				if strings.TrimSpace(text.String()) == "" {
					continue
				}
				block := map[string]any{"type": "text", "text": text.String()}
				if item.Phase != "" {
					if item.Phase != "commentary" && item.Phase != "final_answer" {
						return LLMAgentMessage{}, value.Status, errors.New("大模型返回了无效的 Agent 回复阶段")
					}
					block["phase"] = item.Phase
				}
				textBlocks = append(textBlocks, block)
			case "function_call":
				parameters, err := decodeAgentArguments(item.Arguments)
				if err != nil {
					return LLMAgentMessage{}, "", err
				}
				message.ToolCalls = append(message.ToolCalls, LLMToolCall{ID: item.CallID, Type: "function", Function: LLMToolFunction{Name: item.Name, Parameters: parameters}})
			default:
				continue
			}
			message.BlockOrder = append(message.BlockOrder, item.Type)
		}
		message.Content = content.String()
		if len(message.ToolCalls) == 0 || len(message.ReasoningItems) == 0 && len(textBlocks) == 0 {
			message.BlockOrder = nil
		}
		if len(message.ToolCalls) > 0 && (len(textBlocks) > 1 || len(textBlocks) == 1 && textBlocks[0]["phase"] != nil) {
			message.Content = textBlocks
		}
		if agentContentEmpty(message.Content) && len(message.ToolCalls) == 0 {
			return LLMAgentMessage{}, "", errLLMEmptyReply
		}
		return message, value.Status, nil
	default:
		if len(value.Choices) == 0 {
			return LLMAgentMessage{}, "", errLLMEmptyReply
		}
		return value.Choices[0].parse()
	}
}

type agentChatCall struct {
	ID           string                `json:"id"`
	Type         string                `json:"type"`
	ExtraContent *llmGeminiToolContent `json:"extra_content"`
	Function     struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type agentChatChoice struct {
	Message struct {
		Content          string          `json:"content"`
		ReasoningContent *string         `json:"reasoning_content"`
		Refusal          string          `json:"refusal"`
		ToolCalls        []agentChatCall `json:"tool_calls"`
	} `json:"message"`
	FinishReason string `json:"finish_reason"`
}

func (choice agentChatChoice) parse() (LLMAgentMessage, string, error) {
	if choice.Message.Refusal != "" {
		return LLMAgentMessage{}, choice.FinishReason, llmStopError("refusal")
	}
	if choice.FinishReason != "tool_calls" {
		if err := llmStopError(choice.FinishReason); err != nil {
			return LLMAgentMessage{}, choice.FinishReason, err
		}
	}
	if (len(choice.Message.ToolCalls) > 0) != (choice.FinishReason == "tool_calls") {
		return LLMAgentMessage{}, choice.FinishReason, errors.New("大模型未完整返回 Agent 响应，已停止工具调用")
	}
	message := LLMAgentMessage{Role: "assistant", Content: choice.Message.Content, ReasoningContent: choice.Message.ReasoningContent}
	for _, call := range choice.Message.ToolCalls {
		parameters, err := decodeAgentArguments(call.Function.Arguments)
		if err != nil {
			return LLMAgentMessage{}, choice.FinishReason, err
		}
		message.ToolCalls = append(message.ToolCalls, LLMToolCall{ID: call.ID, Type: call.Type, ExtraContent: call.ExtraContent, Function: LLMToolFunction{Name: call.Function.Name, Parameters: parameters}})
	}
	if agentContentEmpty(message.Content) && len(message.ToolCalls) == 0 {
		return LLMAgentMessage{}, choice.FinishReason, errLLMEmptyReply
	}
	return message, choice.FinishReason, nil
}

// Assemble complete Messages blocks before applying the same checks as a JSON reply.
func readAgentMessagesStream(body io.Reader, provider string, usage *llmTokenUsage, markOutput func() error) (LLMAgentMessage, string, error) {
	var reply agentModelReply
	// Blocks start in order, but their fragments and stop events may interleave.
	type fragments struct{ content, signature strings.Builder }
	open := make(map[int]*fragments)
	started, size := false, 0
	done, err := scanLLMStream(body, func(event, data string) (bool, error) {
		var chunk struct {
			llmUsageEnvelope
			Type         string          `json:"type"`
			Error        json.RawMessage `json:"error"`
			Index        *int            `json:"index"`
			ContentBlock json.RawMessage `json:"content_block"`
			Delta        struct {
				Type        string  `json:"type"`
				Text        string  `json:"text"`
				Thinking    string  `json:"thinking"`
				Signature   string  `json:"signature"`
				PartialJSON *string `json:"partial_json"`
				StopReason  string  `json:"stop_reason"`
			} `json:"delta"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil || event == "error" || chunk.Type == "error" ||
			(len(chunk.Error) != 0 && string(chunk.Error) != "null") {
			return false, errLLMStreamInvalid
		}
		usage.record(chunk.llmUsageEnvelope)
		if chunk.Type == "" {
			chunk.Type = event
		}
		index := -1
		if chunk.Index != nil {
			index = *chunk.Index
		}
		progress := false
		switch chunk.Type {
		case "message_start":
			if started {
				return false, errLLMStreamInvalid
			}
			started = true
		case "content_block_start":
			var block map[string]any
			if !started || reply.StopReason != "" || index != len(reply.Content) ||
				json.Unmarshal(chunk.ContentBlock, &block) != nil || block == nil {
				return false, errLLMStreamInvalid
			}
			reply.Content = append(reply.Content, block)
			open[index] = &fragments{}
			size += len(chunk.ContentBlock)
			kind, _ := block["type"].(string)
			initial, _ := block[kind].(string)
			progress = initial != "" || kind == "tool_use" || kind == "redacted_thinking"
		case "content_block_delta":
			part := open[index]
			if part == nil {
				return false, errLLMStreamInvalid
			}
			kind, d := reply.Content[index]["type"], chunk.Delta
			var delta string
			switch {
			case kind == "text" && d.Type == "text_delta":
				delta = d.Text
			case kind == "text" && d.Type == "citations_delta":
				return false, nil
			case kind == "thinking" && d.Type == "thinking_delta":
				delta = d.Thinking
			case kind == "thinking" && d.Type == "signature_delta":
				delta = d.Signature
			case kind == "tool_use" && d.Type == "input_json_delta" && d.PartialJSON != nil:
				delta = *d.PartialJSON
			default:
				return false, errLLMStreamInvalid
			}
			if d.Type == "signature_delta" {
				part.signature.WriteString(delta)
			} else {
				part.content.WriteString(delta)
			}
			size += len(delta)
			progress = delta != ""
		case "content_block_stop":
			part := open[index]
			if part == nil {
				return false, errLLMStreamInvalid
			}
			delete(open, index)
			block := reply.Content[index]
			kind, _ := block["type"].(string)
			if part.content.Len() > 0 {
				if kind == "tool_use" {
					initial, _ := block["input"].(map[string]any)
					var input map[string]any
					if len(initial) != 0 || json.Unmarshal([]byte(part.content.String()), &input) != nil {
						// A truncated call can still be followed by max_tokens and billable usage.
						input = nil
					}
					block["input"] = input
				} else {
					initial, _ := block[kind].(string)
					block[kind] = initial + part.content.String()
				}
			}
			if part.signature.Len() > 0 {
				initial, _ := block["signature"].(string)
				block["signature"] = initial + part.signature.String()
			}
		case "message_delta":
			if !started || len(open) != 0 {
				return false, errLLMStreamInvalid
			}
			// Usage may arrive in a separate delta after the stop reason.
			if reason := chunk.Delta.StopReason; reason != "" {
				if reply.StopReason != "" && reply.StopReason != reason {
					return false, errLLMStreamInvalid
				}
				reply.StopReason = reason
			}
		case "message_stop":
			if len(open) != 0 || reply.StopReason == "" {
				return false, errLLMStreamInvalid
			}
			return true, nil
		}
		if size > maxLLMResponseSize {
			return false, errLLMStreamInvalid
		}
		if progress {
			return false, markOutput()
		}
		return false, nil
	})
	if err != nil {
		return LLMAgentMessage{}, "", err
	}
	if !done {
		return LLMAgentMessage{}, "", errors.New("大模型流式连接提前结束，请重试")
	}
	return reply.parse(provider, "/messages")
}

func readLLMAgentStream(body io.Reader, usage *llmTokenUsage, markOutput func() error) (LLMAgentMessage, string, error) {
	var choice agentChatChoice
	var content, reasoning strings.Builder
	hasReasoning := false
	size := 0
	done, err := scanLLMStream(body, func(event, data string) (bool, error) {
		if event == "error" {
			return false, errLLMStreamInvalid
		}
		if strings.TrimSpace(data) == "[DONE]" {
			return true, nil
		}
		var chunk struct {
			llmUsageEnvelope
			Error   json.RawMessage `json:"error"`
			Type    string          `json:"type"`
			Choices []struct {
				Index        int    `json:"index"`
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content          string  `json:"content"`
					ReasoningContent *string `json:"reasoning_content"`
					Refusal          string  `json:"refusal"`
					ToolCalls        []struct {
						Index    *int   `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			return false, errLLMStreamInvalid
		}
		usage.record(chunk.llmUsageEnvelope)
		if chunk.Type == "error" || (len(chunk.Error) > 0 && string(chunk.Error) != "null") ||
			(len(chunk.Choices) == 0 && chunk.Usage == nil) {
			return false, errLLMStreamInvalid
		}
		before := size
		for _, part := range chunk.Choices {
			if part.Index != 0 || choice.FinishReason != "" {
				return false, errLLMStreamInvalid
			}
			choice.FinishReason = part.FinishReason
			if part.Delta.Refusal != "" {
				choice.Message.Refusal = part.Delta.Refusal
			}
			size += len(part.Delta.Content)
			content.WriteString(part.Delta.Content)
			if part.Delta.ReasoningContent != nil {
				hasReasoning = true
				size += len(*part.Delta.ReasoningContent)
				reasoning.WriteString(*part.Delta.ReasoningContent)
			}
			for _, delta := range part.Delta.ToolCalls {
				if delta.Index == nil || *delta.Index < 0 || *delta.Index >= 64 || (delta.Type != "" && delta.Type != "function") {
					return false, errLLMStreamInvalid
				}
				for len(choice.Message.ToolCalls) <= *delta.Index {
					choice.Message.ToolCalls = append(choice.Message.ToolCalls, agentChatCall{Type: "function"})
				}
				call := &choice.Message.ToolCalls[*delta.Index]
				if delta.ID != "" {
					if call.ID != "" && call.ID != delta.ID {
						return false, errLLMStreamInvalid
					}
					call.ID = delta.ID
				}
				if len(call.Function.Name)+len(delta.Function.Name) > 128 {
					return false, errLLMStreamInvalid
				}
				call.Function.Name += delta.Function.Name
				call.Function.Arguments = append(call.Function.Arguments, delta.Function.Arguments...)
				size += len(delta.ID) + len(delta.Function.Name) + len(delta.Function.Arguments)
			}
			if size > maxLLMResponseSize {
				return false, errLLMStreamInvalid
			}
		}
		if size > before {
			return false, markOutput()
		}
		// The usage-only event can follow the finish reason. Do not dispatch tools before [DONE].
		return false, nil
	})
	if err != nil {
		return LLMAgentMessage{}, "", err
	}
	if !done || choice.FinishReason == "" {
		return LLMAgentMessage{}, "", errors.New("大模型流式连接提前结束，请重试")
	}
	choice.Message.Content = content.String()
	if hasReasoning {
		text := reasoning.String()
		choice.Message.ReasoningContent = &text
	}
	return choice.parse()
}

func decodeAgentArguments(raw json.RawMessage) (map[string]any, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, errors.New("大模型工具参数无效")
	}
	var value string
	if raw[0] == '"' {
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, errors.New("大模型工具参数无效")
		}
		raw = json.RawMessage(value)
	}
	var parameters map[string]any
	if err := json.Unmarshal(raw, &parameters); err != nil || parameters == nil {
		return nil, errors.New("大模型工具参数无效")
	}
	return parameters, nil
}
