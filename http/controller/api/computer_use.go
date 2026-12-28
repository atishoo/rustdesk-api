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
	"github.com/lejianwen/rustdesk-api/v2/model"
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

func computerUseTarget(c *gin.Context, id, uuid model.DeviceIdentity) service.ComputerUseTarget {
	return service.ComputerUseTarget{UserID: service.AllService.UserService.CurUser(c).Id, DeviceID: id, DeviceUUID: uuid}
}

func authorizeComputerUseWorker(c *gin.Context, form requestform.ComputerUsePoll, operation string, body []byte) error {
	return service.ComputerUseDeviceProof(c.GetString("token"), form.DeviceID, form.DeviceUUID, operation, form.PublicKey,
		c.GetHeader("X-Computer-Use-Time"), c.GetHeader("X-Computer-Use-Signature"), body)
}

func (h *ComputerUse) Request(c *gin.Context) {
	var form requestform.ComputerUseRequest
	if _, err := bindComputerUseJSON(c, &form, computerUseRequestBodyLimit); err != nil || form.CallerSession == uuid.Nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid Computer Use request"})
		return
	}
	token := c.GetString("token")
	if err := service.CheckComputerUseCallerAccess(token, form.DeviceID, form.DeviceUUID); err != nil {
		computerUseError(c, err)
		return
	}
	target := computerUseTarget(c, form.DeviceID, form.DeviceUUID)
	response, err := service.SubmitComputerUse(c.Request.Context(), target,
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
	target := computerUseTarget(c, form.DeviceID, form.DeviceUUID)
	request, err := service.PollComputerUse(c.Request.Context(), target, form.WorkerID)
	if err != nil {
		computerUseError(c, err)
		return
	}
	if request == nil {
		c.Status(http.StatusNoContent)
		return
	}
	if err := service.CheckComputerUseWorker(c.GetString("token"), form.DeviceID, form.DeviceUUID, form.PublicKey); err != nil {
		if errors.Is(err, service.ErrComputerUseForbidden) {
			_ = service.CancelComputerUse(target, form.WorkerID, request.ID)
		}
		computerUseError(c, err)
		return
	}
	if err := request.CheckCallerAccess(form.DeviceID, form.DeviceUUID); err != nil {
		_ = service.RejectComputerUse(target, form.WorkerID, request.ID)
		c.Status(http.StatusNoContent)
		return
	}
	deadline := service.ComputerUseDeliveryDeadline(target, request)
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
	target := computerUseTarget(c, form.DeviceID, form.DeviceUUID)
	if err := service.CompleteComputerUse(target, form.WorkerID, form.RequestID, form.Response); err != nil {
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
	target := computerUseTarget(c, form.DeviceID, form.DeviceUUID)
	if err := service.CancelComputerUse(target, form.WorkerID, form.RequestID); err != nil {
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
	case errors.Is(err, service.ErrComputerUseOffline), errors.Is(err, service.ErrComputerUseBusy):
		// Only these conflicts are known to occur before the request enters the queue.
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "dispatched": false})
		return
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
