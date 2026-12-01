package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	requestform "github.com/lejianwen/rustdesk-api/v2/http/request/api"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

type ComputerUse struct{}

const (
	computerUseRequestBodyLimit = 128*1024 + 4096
	computerUseResultBodyLimit  = 16*1024*1024 + 4096
)

func bindComputerUseJSON(c *gin.Context, target any, limit int64) ([]byte, error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, err
	}
	return body, json.Unmarshal(body, target)
}

func authorizeComputerUseWorker(c *gin.Context, form requestform.ComputerUsePoll, operation string, body []byte) error {
	token := c.GetString("token")
	if err := service.ComputerUseDeviceProof(token, form.DeviceID, form.DeviceUUID, operation,
		c.GetHeader("X-Computer-Use-Time"), c.GetHeader("X-Computer-Use-Signature"), body); err != nil {
		return err
	}
	return service.AllService.UserService.ComputerUseDeviceSession(token, form.DeviceID, form.DeviceUUID)
}

func (h *ComputerUse) Request(c *gin.Context) {
	var form requestform.ComputerUseRequest
	if _, err := bindComputerUseJSON(c, &form, computerUseRequestBodyLimit); err != nil || form.CallerSession == uuid.Nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid Computer Use request"})
		return
	}
	user := service.AllService.UserService.CurUser(c)
	if err := service.AllService.PeerService.ComputerUseAccess(user, form.DeviceID, form.DeviceUUID); err != nil {
		computerUseError(c, err)
		return
	}
	token := c.GetString("token")
	response, err := service.SubmitComputerUse(c.Request.Context(), form.DeviceID, form.DeviceUUID,
		token, form.CallerSession, form.Request)
	if err != nil {
		computerUseError(c, err)
		return
	}
	if response == nil {
		c.Status(http.StatusNoContent)
		return
	}
	if err := service.CheckComputerUseCallerAccess(token, form.DeviceID, form.DeviceUUID); err != nil {
		computerUseError(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json", response)
}

func (h *ComputerUse) Poll(c *gin.Context) {
	pollStarted := time.Now()
	var form requestform.ComputerUsePoll
	body, err := bindComputerUseJSON(c, &form, computerUseRequestBodyLimit)
	if err != nil || form.WorkerID == uuid.Nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid Computer Use poll request"})
		return
	}
	if err := authorizeComputerUseWorker(c, form, "poll", body); err != nil {
		computerUseError(c, err)
		return
	}
	request, err := service.PollComputerUse(c.Request.Context(), form.DeviceID, form.DeviceUUID, form.WorkerID)
	if err != nil {
		computerUseError(c, err)
		return
	}
	if request == nil {
		c.Status(http.StatusNoContent)
		return
	}
	if err := service.AllService.UserService.ComputerUseDeviceSession(c.GetString("token"), form.DeviceID, form.DeviceUUID); err != nil {
		if errors.Is(err, service.ErrComputerUseForbidden) {
			_ = service.CancelComputerUse(form.DeviceID, form.DeviceUUID, form.WorkerID, request.ID)
		}
		computerUseError(c, err)
		return
	}
	if err := request.CheckCallerAccess(form.DeviceID, form.DeviceUUID); err != nil {
		_ = service.RejectComputerUse(form.DeviceID, form.DeviceUUID, form.WorkerID, request.ID)
		c.Status(http.StatusNoContent)
		return
	}
	deadline := service.ComputerUseDeliveryDeadline(form.DeviceID, form.DeviceUUID, request)
	if deadline.IsZero() {
		c.Status(http.StatusNoContent)
		return
	}
	c.JSON(http.StatusOK, gin.H{"request_id": request.ID, "caller_session": request.CallerSession,
		"deadline_from_poll_start_ms": deadline.Sub(pollStarted).Milliseconds(), "request": request.Payload})
}

func (h *ComputerUse) Result(c *gin.Context) {
	var form requestform.ComputerUseResult
	body, err := bindComputerUseJSON(c, &form, computerUseResultBodyLimit)
	if err != nil || form.WorkerID == uuid.Nil || form.RequestID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid Computer Use result"})
		return
	}
	if err := authorizeComputerUseWorker(c, form.ComputerUsePoll, "result", body); err != nil {
		computerUseError(c, err)
		return
	}
	if err := service.CompleteComputerUse(form.DeviceID, form.DeviceUUID, form.WorkerID, form.RequestID, form.Response); err != nil {
		computerUseError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *ComputerUse) Cancel(c *gin.Context) {
	var form requestform.ComputerUseCancel
	body, err := bindComputerUseJSON(c, &form, computerUseRequestBodyLimit)
	if err != nil || form.WorkerID == uuid.Nil || form.RequestID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid Computer Use cancellation"})
		return
	}
	if err := authorizeComputerUseWorker(c, form.ComputerUsePoll, "cancel", body); err != nil {
		computerUseError(c, err)
		return
	}
	if err := service.CancelComputerUse(form.DeviceID, form.DeviceUUID, form.WorkerID, form.RequestID); err != nil {
		computerUseError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func computerUseError(c *gin.Context, err error) {
	var params *service.ComputerUseParamsError
	if errors.As(err, &params) {
		c.JSON(http.StatusBadRequest, gin.H{"jsonrpc": "2.0", "id": params.ID,
			"error": gin.H{"code": -32602, "message": params.Error()}})
		return
	}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, service.ErrComputerUseInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, service.ErrComputerUseForbidden):
		status = http.StatusForbidden
	case errors.Is(err, service.ErrComputerUseOffline):
		status = http.StatusConflict
	case errors.Is(err, service.ErrComputerUseBusy):
		status = http.StatusConflict
	case errors.Is(err, service.ErrComputerUseCanceled):
		status = http.StatusConflict
	case errors.Is(err, service.ErrComputerUseNotFound):
		status = http.StatusGone
	case errors.Is(err, service.ErrComputerUseUnavailable):
		status = http.StatusServiceUnavailable
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	case errors.Is(err, context.Canceled):
		status = http.StatusRequestTimeout
	}
	c.JSON(status, gin.H{"error": err.Error()})
}
