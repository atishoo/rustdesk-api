package service

import (
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func llmProviderInputTypes(provider string) []string {
	types := []string{"text"}
	switch provider {
	case "doubao", "openai-compatible":
		types = append(types, "image", "audio", "video", "pdf")
	case "qwen":
		types = append(types, "image", "audio", "video")
	case "openai", llmOpenAIResponsesCompatible, "anthropic", llmAnthropicCompatible, "glm":
		types = append(types, "image", "pdf")
	case "gemini":
		types = append(types, "image", "audio")
	case "minimax":
		types = append(types, "image", "video")
	case "grok", "kimi", "ollama", "deepseek":
		types = append(types, "image")
	}
	return append(types, "office", "opendocument")
}

func llmModelAttachmentFormats(provider string, inputTypes []string) map[string]string {
	formats := make(map[string]string)
	capabilities := llmProviderInputTypes(provider)
	for extension, format := range llmAttachmentFormats {
		inputType := format.kind
		if llmIsDocument(inputType) {
			inputType = "document"
		}
		if !slices.Contains(inputTypes, inputType) || !slices.Contains(capabilities, format.kind) {
			continue
		}
		switch format.kind {
		case "image":
			switch provider {
			case "grok", "glm":
				if format.mimeType != "image/jpeg" && format.mimeType != "image/png" {
					continue
				}
			case "gemini", "qwen":
				if extension == ".gif" {
					continue
				}
			}
		case "video":
			if (provider == "minimax" || provider == "doubao" || provider == "qwen") && extension != ".mp4" && extension != ".mov" {
				continue
			}
		case "audio":
			switch extension {
			case ".mp3", ".wav":
			case ".m4a", ".aac":
				if provider != "doubao" && provider != "qwen" {
					continue
				}
			case ".ogg":
				if provider != "qwen" {
					continue
				}
			default:
				continue
			}
		}
		formats[extension] = format.mimeType
	}
	return formats
}

func llmProviderReasoningEfforts(provider, modelID string) []string {
	family := llmSnapshotSuffix.ReplaceAllString(strings.ToLower(modelID), "")
	switch provider {
	case "anthropic":
		switch {
		case strings.HasPrefix(family, "claude-fable-"), strings.HasPrefix(family, "claude-mythos-"), strings.HasPrefix(family, "claude-opus-5-5"), strings.HasPrefix(family, "claude-sonnet-5-5"):
			return []string{"low", "medium", "high", "xhigh", "max"}
		case strings.HasPrefix(family, "claude-opus-4-6"), strings.HasPrefix(family, "claude-sonnet-4-6"):
			return []string{"none", "low", "medium", "high", "max"}
		case strings.HasPrefix(family, "claude-opus-4-5"):
			return []string{"none", "low", "medium", "high"}
		case strings.HasPrefix(family, "claude-3-7-sonnet"), strings.HasPrefix(family, "claude-4-"), strings.HasPrefix(family, "claude-sonnet-4-"), strings.HasPrefix(family, "claude-haiku-4-"):
			return []string{"none"}
		case strings.HasPrefix(family, "claude-3-"):
			return nil
		}
		return []string{"none", "low", "medium", "high", "xhigh", "max"}
	case llmAnthropicCompatible:
		return []string{"none", "low", "medium", "high", "xhigh", "max"}
	case "openai":
		if strings.HasPrefix(family, "gpt-6.2-") || strings.HasPrefix(family, "gpt-6.1-sol") {
			return []string{"low", "medium", "high", "xhigh", "max"}
		}
	case "grok":
		if family == "grok-4.3" {
			return []string{"low", "medium"}
		}
		return []string{"low", "medium", "high", "xhigh"}
	case "gemini":
		switch {
		case family == "gemini-4-neon" || family == "gemini-4-hydrogen":
			return []string{"low", "medium", "high", "xhigh"}
		case strings.HasPrefix(family, "gemini-2.5-flash"):
			return []string{"none", "minimal", "low", "medium", "high"}
		case strings.HasPrefix(family, "gemini-3-flash"), strings.HasPrefix(family, "gemini-3.1-flash-lite"):
			return []string{"minimal", "low", "medium", "high"}
		case strings.HasPrefix(family, "gemini-3") && strings.Contains(family, "pro"):
			return []string{"low", "high"}
		}
		return []string{"low", "medium", "high"}
	case "deepseek":
		return []string{"none", "low", "high", "max"}
	case "qwen":
		if family == "qwen3.8-2.4t-a95b" || llmQwenSeparateThinking.MatchString(family) && strings.Contains(family, "-thinking") {
			return []string{"minimal", "low", "medium", "high", "xhigh", "max"}
		}
	case "minimax":
		switch {
		case family == "minimax-m3":
			return []string{"none"}
		case strings.HasPrefix(family, "minimax-m4"), strings.HasPrefix(family, "minimax-m3.1-flash"):
			return []string{"low", "medium", "high", "xhigh", "max"}
		}
		return nil
	case "kimi":
		switch {
		case strings.HasPrefix(family, "kimi-k3"):
			return []string{"low", "high", "max"}
		case strings.HasPrefix(family, "kimi-k2.5"), strings.HasPrefix(family, "kimi-k2.6"):
			return []string{"none"}
		}
		return nil
	case "glm":
		switch {
		case strings.HasPrefix(family, "glm-5.3"), strings.HasPrefix(family, "glm-5.4"):
			return []string{"low", "high", "max"}
		case strings.HasPrefix(family, "glm-5.2"):
			return []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
		}
		return []string{"none"}
	case "ollama":
		if strings.HasPrefix(family, "gpt-oss") {
			return []string{"low", "medium", "high"}
		}
	}
	return []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
}

func setLLMReasoning(body map[string]any, provider, modelID, endpoint, effort string, maxOutput int) error {
	if effort == "" {
		return nil
	}
	if !slices.Contains(llmProviderReasoningEfforts(provider, modelID), effort) {
		return fmt.Errorf("当前服务商或模型不支持思考强度 %s", effort)
	}
	switch endpoint {
	case "/responses":
		body["reasoning"] = map[string]string{"effort": effort}
	case "/messages":
		if effort == "none" {
			body["thinking"] = map[string]string{"type": "disabled"}
			break
		}
		body["output_config"] = map[string]string{"effort": effort}
		if provider != "anthropic" {
			break
		}
		if !strings.HasPrefix(strings.ToLower(modelID), "claude-opus-4-5") {
			body["thinking"] = map[string]string{"type": "adaptive"}
			break
		}
		const minBudget = 1024
		if maxOutput <= minBudget {
			return fmt.Errorf("Claude Opus 4.5 开启思考至少需要 %d 个输出 Token，当前可用输出额度不足", minBudget+1)
		}
		budget := minBudget
		switch effort {
		case "medium":
			budget = 2048
		case "high":
			budget = 4096
		}
		body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": min(budget, maxOutput-1)}
	default:
		if effort == "none" && slices.Contains([]string{"deepseek", "minimax", "kimi", "glm"}, provider) {
			body["thinking"] = map[string]string{"type": "disabled"}
		} else {
			body["reasoning_effort"] = effort
		}
	}
	return nil
}

type llmRequestInput struct {
	endpoint    string
	messages    []map[string]any
	inputBudget int64
}

func llmRequestMessages(provider string, messages []LLMMessage) (llmRequestInput, error) {
	// Estimate input from what is sent upstream, plus the per-message overhead.
	input := llmRequestInput{
		endpoint: "/chat/completions", messages: make([]map[string]any, 0, len(messages)), inputBudget: 16,
	}
	textPartType := "text"
	switch provider {
	case "openai", "grok", llmOpenAIResponsesCompatible:
		input.endpoint = "/responses"
		textPartType = "input_text"
	case "anthropic", llmAnthropicCompatible:
		input.endpoint = "/messages"
	}
	for _, message := range messages {
		input.inputBudget += int64(8 + len(message.Content))
		item := map[string]any{"role": message.Role, "content": message.Content}
		if provider == "kimi" && message.ReasoningContent != "" {
			item["reasoning_content"] = message.ReasoningContent
			input.inputBudget += int64(len(message.ReasoningContent))
		}
		if len(message.Attachments) > 0 {
			parts := make([]map[string]any, 0, len(message.Attachments)+1)
			texts := make([]string, 0, len(message.Attachments)+1)
			var glmNativeInput string
			if message.Content != "" {
				parts = append(parts, map[string]any{"type": textPartType, "text": message.Content})
				texts = append(texts, message.Content)
			}
			for _, attachment := range message.Attachments {
				extension := llmAttachmentExtension(attachment.Name)
				kind := llmAttachmentFormats[extension].kind
				if provider == "glm" && (kind == "image" || kind == "pdf") {
					if glmNativeInput != "" && glmNativeInput != kind {
						return llmRequestInput{}, errors.New("智谱同一条消息只能选择图片附件或 PDF 附件")
					}
					glmNativeInput = kind
				}
				if kind == "office" || kind == "opendocument" {
					document, err := llmDocumentText(attachment)
					if err != nil {
						return llmRequestInput{}, fmt.Errorf("无法读取文档 %s：%w", attachment.Name, err)
					}
					text := "文档：" + attachment.Name + "\n" + document
					input.inputBudget += int64(len(text))
					texts = append(texts, text)
					parts = append(parts, map[string]any{"type": textPartType, "text": text})
					continue
				}
				part, err := llmAttachmentPart(provider, input.endpoint, kind, extension, attachment)
				if err != nil {
					return llmRequestInput{}, err
				}
				input.inputBudget += int64(64 + base64.StdEncoding.DecodedLen(len(attachment.Data)))
				parts = append(parts, part)
			}
			if len(texts) == len(parts) {
				item["content"] = strings.Join(texts, "\n\n")
				input.inputBudget += int64(2 * (len(texts) - 1))
			} else {
				item["content"] = parts
			}
		}
		input.messages = append(input.messages, item)
	}
	return input, nil
}

func llmAttachmentPart(provider, endpoint, kind, extension string, attachment LLMAttachment) (map[string]any, error) {
	dataURL := "data:" + attachment.MIMEType + ";base64," + attachment.Data
	switch endpoint {
	case "/responses":
		if kind == "image" {
			return map[string]any{"type": "input_image", "image_url": dataURL}, nil
		}
		if kind == "pdf" {
			return map[string]any{"type": "input_file", "file_data": dataURL, "filename": attachment.Name}, nil
		}
	case "/messages":
		if kind == "pdf" {
			kind = "document"
		}
		if kind == "image" || kind == "document" {
			return map[string]any{"type": kind, "source": map[string]string{"type": "base64", "media_type": attachment.MIMEType, "data": attachment.Data}}, nil
		}
	}
	switch kind {
	case "image":
		if provider == "glm" {
			dataURL = attachment.Data
		}
		return map[string]any{"type": "image_url", "image_url": map[string]string{"url": dataURL}}, nil
	case "video":
		return map[string]any{"type": "video_url", "video_url": map[string]string{"url": dataURL}}, nil
	case "audio":
		data := attachment.Data
		if provider == "qwen" {
			data = dataURL
		}
		return map[string]any{"type": "input_audio", "input_audio": map[string]string{"data": data, "format": extension[1:]}}, nil
	case "pdf":
		return map[string]any{"type": "file", "file": map[string]string{"file_data": dataURL, "filename": attachment.Name}}, nil
	}
	return nil, fmt.Errorf("无法处理附件 %s", attachment.Name)
}
