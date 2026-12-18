package my

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

type LLM struct{}

type llmChatEvent struct {
	Type      string  `json:"type"`
	Delta     string  `json:"delta,omitempty"`
	Revision  *uint64 `json:"revision,omitempty"`
	Truncated bool    `json:"truncated,omitempty"`
	Code      int     `json:"code,omitempty"`
	Message   string  `json:"message,omitempty"`
}

// @Tags 大模型
// @Summary 执行一轮智能体对话
// @Accept json
// @Param body body service.LLMAgentInput true "执行一轮智能体对话"
// @Success 200 {object} response.Response
// @Router /me/agent/turn [post]
// @Security token
func (co *LLM) AgentTurn(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 24<<20)
	var input service.LLMAgentInput
	if err := c.ShouldBindJSON(&input); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.Fail(c, http.StatusRequestEntityTooLarge, "Agent 请求过大")
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	user := service.AllService.UserService.CurUser(c)
	// Leading JSON whitespace keeps long tool turns open without exposing partial calls.
	c.Header("Content-Type", "application/json; charset=utf-8")
	ctx, _, stop := llmResponseWriter(c, "\n")
	result, err := service.AgentLLM(ctx, user.Id, input)
	stop()
	if err != nil {
		code := 101
		switch {
		case errors.Is(err, service.ErrLLMChatConflict), errors.Is(err, service.ErrLLMModelRemoved):
			code = http.StatusConflict
		case errors.Is(err, service.ErrLLMChatBusy):
			code = http.StatusTooManyRequests
		}
		response.Fail(c, code, err.Error())
		return
	}
	response.Success(c, result)
}

// @Tags 大模型
// @Summary 获取可用模型
// @Success 200 {object} response.Response
// @Router /me/llm/models [get]
// @Security token
func (co *LLM) Models(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	models, err := service.ListLLMModels(c.Request.Context())
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, gin.H{"models": models})
}

// @Tags 大模型
// @Summary 流式对话
// @Accept json
// @Param body body service.LLMChatInput true "流式对话"
// @Produce text/event-stream
// @Success 200 {string} string "对话事件流"
// @Router /me/llm/chat [post]
// @Security token
func (co *LLM) Chat(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 24<<20)
	var input service.LLMChatInput
	if err := c.ShouldBindJSON(&input); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.Fail(c, http.StatusRequestEntityTooLarge, "附件总大小不能超过 16 MiB")
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	user := service.AllService.UserService.CurUser(c)
	c.Header("Content-Type", "text/event-stream")
	ctx, write, stop := llmResponseWriter(c, ": keepalive\n\n")
	defer stop()
	writeEvent := func(event llmChatEvent) error {
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		return write("data: " + string(data) + "\n\n")
	}
	revision, err := service.ChatLLM(ctx, user.Id, input, func(kind, delta string) error {
		return writeEvent(llmChatEvent{Type: kind, Delta: delta})
	})
	if truncated := errors.Is(err, service.ErrLLMTruncated); err == nil || truncated {
		_ = writeEvent(llmChatEvent{Type: "done", Revision: &revision, Truncated: truncated})
		return
	}
	code := 101
	switch {
	case errors.Is(err, service.ErrLLMChatConflict), errors.Is(err, service.ErrLLMModelRemoved):
		code = http.StatusConflict
	case errors.Is(err, service.ErrLLMChatBusy):
		code = http.StatusTooManyRequests
	}
	_ = writeEvent(llmChatEvent{Type: "error", Code: code, Message: err.Error()})
}

func llmResponseWriter(c *gin.Context, heartbeat string) (context.Context, func(string) error, func()) {
	ctx, cancel := context.WithCancel(c.Request.Context())
	c.Header("Cache-Control", "no-store, no-transform")
	c.Header("X-Accel-Buffering", "no")
	c.Writer.Flush()

	var writeLock sync.Mutex
	write := func(frame string) error {
		writeLock.Lock()
		defer writeLock.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := c.Writer.WriteString(frame); err != nil {
			cancel()
			return err
		}
		c.Writer.Flush()
		return nil
	}
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if write(heartbeat) != nil {
					return
				}
			}
		}
	}()
	return ctx, write, func() {
		cancel()
		<-heartbeatDone
	}
}
