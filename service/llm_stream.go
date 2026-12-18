package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"strings"
	"sync"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

const llmStreamIdleTimeout = 5 * time.Minute

var (
	ErrLLMTruncated     = errors.New("大模型回复已达到输出长度上限")
	errLLMStreamIdle    = errors.New("大模型连续 5 分钟没有输出，请重试")
	errLLMStreamInvalid = errors.New("大模型服务返回了无效的流式数据")
	errLLMEmptyReply    = errors.New("大模型服务未返回有效的文本回复，请检查 API 地址和模型类型")
)

type llmTokenUsage struct {
	input, output      *int64
	sawOutput          bool
	refreshReservation func(context.Context) error
}

type llmUsageCounts struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	PromptTokens             *int64 `json:"prompt_tokens"`
	CompletionTokens         *int64 `json:"completion_tokens"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
}

type llmUsageEnvelope struct {
	Usage   *llmUsageCounts `json:"usage"`
	Message struct {
		Usage *llmUsageCounts `json:"usage"`
	} `json:"message"`
	Response struct {
		Usage             *llmUsageCounts      `json:"usage"`
		IncompleteDetails llmIncompleteDetails `json:"incomplete_details"`
	} `json:"response"`
}

type llmIncompleteDetails struct {
	Reason string `json:"reason"`
}

func (usage *llmTokenUsage) observe(data []byte) {
	if usage == nil {
		return
	}
	var envelope llmUsageEnvelope
	if json.Unmarshal(data, &envelope) == nil {
		usage.record(envelope)
	}
}

func (usage *llmTokenUsage) record(envelope llmUsageEnvelope) {
	if usage == nil {
		return
	}
	for _, counts := range []*llmUsageCounts{envelope.Message.Usage, envelope.Usage, envelope.Response.Usage} {
		if counts == nil {
			continue
		}
		if in := counts.PromptTokens; in != nil && *in >= 0 {
			if *in > 0 || usage.input == nil {
				usage.input = in
			}
		} else if in := counts.InputTokens; in != nil && *in >= 0 {
			read, created := counts.CacheReadInputTokens, counts.CacheCreationInputTokens
			if read >= 0 && created >= 0 && read <= math.MaxInt64-*in && created <= math.MaxInt64-*in-read {
				total := *in + read + created
				if total > 0 || usage.input == nil {
					usage.input = &total
				}
			}
		}
		if counts == envelope.Message.Usage {
			// Anthropic message_start reports input usage and only a preliminary output count.
			continue
		}
		out := counts.CompletionTokens
		if out == nil || *out < 0 {
			out = counts.OutputTokens
		}
		if out != nil && *out >= 0 && (*out > 0 || usage.output == nil) {
			usage.output = out
			usage.sawOutput = usage.sawOutput || *out > 0
		}
	}
}

type llmStreamState struct {
	usage    *llmTokenUsage
	finished bool
	stopErr  error
}

func requestLLMStream(ctx context.Context, setting model.LLMSetting, modelID string, input llmRequestInput, reasoningEffort string, maxOutput int, usage *llmTokenUsage, emit func(kind, delta string) error) error {
	payload, err := llmRequestPayload(setting.Provider, modelID, input, reasoningEffort, maxOutput, true, usage != nil)
	if err != nil {
		return err
	}
	ctx, markOutput, stop := llmStreamIdleContext(ctx, llmStreamIdleTimeout, usage)
	defer stop()

	if usage != nil && usage.refreshReservation != nil {
		if err := usage.refreshReservation(ctx); err != nil {
			return err
		}
	}
	forward := func(kind, delta string) error {
		if usage != nil && strings.TrimSpace(delta) != "" {
			usage.sawOutput = true
		}
		if err := markOutput(); err != nil {
			return err
		}
		return emit(kind, delta)
	}
	err = requestLLMStreamAt(ctx, setting, input.endpoint, payload, usage, forward)
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}

func llmStreamIdleContext(parent context.Context, interval time.Duration, usage *llmTokenUsage) (context.Context, func() error, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	var lock sync.Mutex
	lastOutput := time.Now()
	timer := time.AfterFunc(interval, func() {
		lock.Lock()
		defer lock.Unlock()
		if time.Since(lastOutput) >= interval {
			cancel(errLLMStreamIdle)
		}
	})
	markOutput := func() error {
		lock.Lock()
		if err := context.Cause(ctx); err != nil {
			lock.Unlock()
			return err
		}
		lastOutput = time.Now()
		timer.Reset(interval)
		lock.Unlock()
		if usage != nil && usage.refreshReservation != nil {
			return usage.refreshReservation(ctx)
		}
		return nil
	}
	return ctx, markOutput, func() {
		cancel(nil)
		timer.Stop()
	}
}

func requestLLMStreamAt(ctx context.Context, setting model.LLMSetting, endpoint string, payload []byte, usage *llmTokenUsage, emit func(kind, delta string) error) error {
	resp, err := openLLMResponse(ctx, setting, endpoint, payload, true)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if contentType == "text/event-stream" {
		return readLLMStream(resp.Body, endpoint, usage, emit)
	}
	reply, stopErr := readLLMReply(resp.Body, endpoint, setting.Provider == "kimi", usage)
	if stopErr != nil && !errors.Is(stopErr, ErrLLMTruncated) {
		return stopErr
	}
	if reply.ReasoningContent != "" {
		if err := emit("reasoning", reply.ReasoningContent); err != nil {
			return err
		}
	}
	if err := emit("text", reply.Content); err != nil {
		return err
	}
	return stopErr
}

func readLLMStream(body io.Reader, endpoint string, usage *llmTokenUsage, emit func(kind, delta string) error) error {
	outputSize := 0
	hasText := false
	state := llmStreamState{usage: usage}
	finish := func() error {
		if state.stopErr != nil && !errors.Is(state.stopErr, ErrLLMTruncated) {
			return state.stopErr
		}
		if !hasText {
			return errLLMEmptyReply
		}
		return state.stopErr
	}
	forward := func(kind, delta string) error {
		if delta == "" {
			return nil
		}
		outputSize += len(delta)
		if outputSize > maxLLMResponseSize {
			return errors.New("大模型回复内容过长，请缩短问题后重试")
		}
		if kind == "text" && strings.TrimSpace(delta) != "" {
			hasText = true
		}
		return emit(kind, delta)
	}
	done, err := scanLLMStream(body, func(event, data string) (bool, error) {
		return readLLMStreamEvent(endpoint, event, data, &state, forward)
	})
	if err != nil {
		return err
	}
	if done || state.finished {
		return finish()
	}
	return errors.New("大模型流式连接提前结束，请重试")
}

func scanLLMStream(body io.Reader, onEvent func(event, data string) (bool, error)) (bool, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxLLMResponseSize)
	var event string
	var data strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if data.Len() > 0 {
				done, err := onEvent(event, data.String())
				if done || err != nil {
					return done, err
				}
				data.Reset()
			}
			event = ""
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(line[len("event:"):])
		case strings.HasPrefix(line, "data:"):
			line = strings.TrimPrefix(line[len("data:"):], " ")
			if data.Len()+len(line)+1 > maxLLMResponseSize {
				return false, errLLMStreamInvalid
			}
			data.WriteString(line)
			data.WriteByte('\n')
		}
	}
	if err := scanner.Err(); err != nil {
		return false, llmConnectionError(err)
	}
	if data.Len() > 0 {
		return onEvent(event, data.String())
	}
	return false, nil
}

func readLLMStreamEvent(endpoint, event, data string, state *llmStreamState, emit func(kind, delta string) error) (bool, error) {
	if endpoint == "/chat/completions" && strings.TrimSpace(data) == "[DONE]" {
		return true, nil
	}
	var chunk struct {
		llmUsageEnvelope
		Type         string          `json:"type"`
		Error        json.RawMessage `json:"error"`
		Delta        json.RawMessage `json:"delta"`
		ContentBlock struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"content_block"`
		Choices []struct {
			Index        int        `json:"index"`
			Delta        LLMMessage `json:"delta"`
			FinishReason string     `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return false, errLLMStreamInvalid
	}
	state.usage.record(chunk.llmUsageEnvelope)
	kind := chunk.Type
	if kind == "" {
		kind = event
	}
	if kind == "error" || (len(chunk.Error) > 0 && string(chunk.Error) != "null") {
		return false, errors.New("大模型服务中断了流式回复，请重试")
	}

	switch endpoint {
	case "/chat/completions":
		if state.finished {
			break
		}
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue
			}
			if err := emit("reasoning", choice.Delta.ReasoningContent); err != nil {
				return false, err
			}
			if err := emit("text", choice.Delta.Content); err != nil {
				return false, err
			}
			if choice.FinishReason != "" {
				state.stopErr = llmStopError(choice.FinishReason)
				if state.usage == nil {
					return true, nil
				}
				// Token statistics can follow the final choice before [DONE].
				state.finished = true
				break
			}
		}
	case "/messages":
		switch kind {
		case "content_block_start":
			if chunk.ContentBlock.Type == "text" {
				return false, emit("text", chunk.ContentBlock.Text)
			}
			if chunk.ContentBlock.Type == "thinking" {
				return false, emit("reasoning", chunk.ContentBlock.Thinking)
			}
		case "content_block_delta", "message_delta":
			var delta struct {
				Type       string `json:"type"`
				Text       string `json:"text"`
				Thinking   string `json:"thinking"`
				StopReason string `json:"stop_reason"`
			}
			if json.Unmarshal(chunk.Delta, &delta) != nil {
				return false, errLLMStreamInvalid
			}
			switch delta.Type {
			case "text_delta":
				return false, emit("text", delta.Text)
			case "thinking_delta":
				return false, emit("reasoning", delta.Thinking)
			}
			if delta.StopReason != "" {
				state.stopErr = llmStopError(delta.StopReason)
				state.finished = true
			}
			return false, nil
		case "message_stop":
			return true, nil
		}
	case "/responses":
		switch kind {
		case "response.output_text.delta", "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			var delta string
			if json.Unmarshal(chunk.Delta, &delta) != nil {
				return false, errLLMStreamInvalid
			}
			if kind == "response.output_text.delta" {
				return false, emit("text", delta)
			}
			return false, emit("reasoning", delta)
		case "response.completed":
			return true, nil
		case "response.incomplete":
			if chunk.Response.IncompleteDetails.Reason == "max_output_tokens" {
				state.stopErr = ErrLLMTruncated
				return true, nil
			}
			return false, errors.New("大模型服务未能完成流式回复，请重试")
		case "response.failed", "response.cancelled":
			return false, errors.New("大模型服务未能完成流式回复，请重试")
		}
	}
	return false, nil
}

func llmStopError(reason string) error {
	switch reason {
	case "", "stop", "end_turn", "stop_sequence":
		return nil
	case "length", "max_tokens":
		return ErrLLMTruncated
	case "content_filter", "refusal":
		return errors.New("大模型服务的内容限制中断了回复")
	default:
		return errors.New("大模型服务未能完成回复，请重试")
	}
}
