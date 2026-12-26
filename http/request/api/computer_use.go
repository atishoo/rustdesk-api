package api

import (
	"encoding/json"

	"github.com/google/uuid"
	"github.com/lejianwen/rustdesk-api/v2/model"
)

type ComputerUseRequest struct {
	DeviceID      model.DeviceIdentity `json:"device_id"`
	DeviceUUID    model.DeviceIdentity `json:"device_uuid"`
	CallerSession uuid.UUID            `json:"caller_session"`
	Request       json.RawMessage      `json:"request"`
}

type ComputerUsePoll struct {
	PublicKey  string               `json:"public_key"`
	DeviceID   model.DeviceIdentity `json:"device_id"`
	DeviceUUID model.DeviceIdentity `json:"device_uuid"`
	WorkerID   uuid.UUID            `json:"worker_id"`
}

type ComputerUseResult struct {
	ComputerUsePoll
	RequestID string          `json:"request_id"`
	Response  json.RawMessage `json:"response"`
}

type ComputerUseCancel struct {
	ComputerUsePoll
	RequestID string `json:"request_id"`
}
