package service

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/model"
)

var (
	ErrComputerUseBusy        = errors.New("computer use session is busy")
	ErrComputerUseOffline     = errors.New("device is offline")
	ErrComputerUseForbidden   = errors.New("computer use access denied")
	ErrComputerUseNotFound    = errors.New("computer use request not found")
	ErrComputerUseCanceled    = errors.New("computer use request canceled")
	ErrComputerUseUnavailable = errors.New("computer use request queue is unavailable")
	ErrComputerUseInvalid     = errors.New("invalid computer use payload")
)

type ComputerUseParamsError struct {
	ID    json.RawMessage
	cause error
}

func (e *ComputerUseParamsError) Error() string { return e.cause.Error() }

func (e *ComputerUseParamsError) Unwrap() error { return e.cause }

const (
	computerUseRequestTimeout = 35 * time.Second
	computerUsePollTimeout    = 15 * time.Second
	computerUseOnlineWindow   = 45 * time.Second
	computerUseProofWindow    = 60
	computerUseMaxJSONDepth   = 126 // serde_json allows 127 containers, including the poll envelope.
	computerUseMaxNumericID   = 1<<53 - 1
	computerUsePayloadLimit   = 128 * 1024
	computerUseResponseLimit  = 16 * 1024 * 1024
)

type ComputerUseRequest struct {
	ID            string
	CallerSession string
	Payload       json.RawMessage

	notification bool
	callerToken  string
	ctx          context.Context
	deadline     time.Time
	requestID    computerUseIDValue
	workerID     uuid.UUID
	done         chan computerUseCompletion
}

type computerUseCompletion struct {
	response json.RawMessage
	err      error
}

type computerUseQueue struct {
	mu      sync.Mutex
	pending map[[2]model.DeviceIdentity]*ComputerUseRequest
	polls   map[[2]model.DeviceIdentity]time.Time
	changed chan struct{}
}

func newComputerUseQueue() *computerUseQueue {
	return &computerUseQueue{
		pending: make(map[[2]model.DeviceIdentity]*ComputerUseRequest),
		polls:   make(map[[2]model.DeviceIdentity]time.Time),
		changed: make(chan struct{}),
	}
}

var computerUseRequests = newComputerUseQueue()

type computerUseIDValue struct {
	text     string
	number   int64
	isNumber bool
}

func parseComputerUseID(raw json.RawMessage) (computerUseIDValue, bool) {
	if len(raw) == 0 {
		return computerUseIDValue{}, false
	}
	if raw[0] == '"' {
		var text string
		err := json.Unmarshal(raw, &text)
		return computerUseIDValue{text: text}, err == nil
	}
	if raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return computerUseIDValue{}, false
	}
	number, ok := computerUseIntegerID(string(raw))
	return computerUseIDValue{number: number, isNumber: true}, ok
}

// The JSON scanner has already validated the number syntax. Strip fractional
// zeros and apply the exponent before converting to an exact integer.
func computerUseIntegerID(raw string) (int64, bool) {
	negative := strings.HasPrefix(raw, "-")
	mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(strings.TrimPrefix(raw, "-")), "e")
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return 0, true
	}
	shift := -len(fraction)
	if hasExponent {
		exp, err := strconv.Atoi(exponent)
		if err != nil || exp < -len(raw) || exp > len(raw)+16 {
			return 0, false
		}
		shift += exp
	}
	if shift < 0 {
		if -shift > len(digits)-len(strings.TrimRight(digits, "0")) {
			return 0, false
		}
		digits = digits[:len(digits)+shift]
		shift = 0
	}
	if len(digits)+shift > 16 {
		return 0, false
	}
	number, err := strconv.ParseInt(digits+strings.Repeat("0", shift), 10, 64)
	if err != nil || number > computerUseMaxNumericID {
		return 0, false
	}
	if negative {
		number = -number
	}
	return number, true
}

func validateComputerUseJSON(payload json.RawMessage) error {
	if !utf8.Valid(payload) {
		return ErrComputerUseInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	depth := 0
	for {
		start := decoder.InputOffset()
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return ErrComputerUseInvalid
		}
		switch value := token.(type) {
		case json.Delim:
			switch value {
			case '{', '[':
				depth++
				if depth > computerUseMaxJSONDepth {
					return fmt.Errorf("%w: MCP request is nested too deeply", ErrComputerUseInvalid)
				}
			case '}', ']':
				depth--
			}
		case json.Number:
			if _, err := strconv.ParseFloat(string(value), 64); err != nil {
				return fmt.Errorf("%w: unsupported JSON number", ErrComputerUseInvalid)
			}
		case string:
			if strings.ContainsRune(value, utf8.RuneError) &&
				!validComputerUseSurrogates(payload[start:decoder.InputOffset()]) {
				return fmt.Errorf("%w: invalid Unicode escape", ErrComputerUseInvalid)
			}
		}
	}
}

// encoding/json substitutes U+FFFD for unpaired UTF-16 surrogates. The desktop
// parser rejects them, so inspect escapes only when the decoded string contains U+FFFD.
func validComputerUseSurrogates(raw []byte) bool {
	for i := 0; i+1 < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		first, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		switch {
		case first >= 0xDC00 && first <= 0xDFFF:
			return false
		case first >= 0xD800 && first <= 0xDBFF:
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			second, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if second < 0xDC00 || second > 0xDFFF {
				return false
			}
			i += 6
		}
	}
	return true
}

func validateComputerUsePayload(payload json.RawMessage) (json.RawMessage, bool, computerUseIDValue, error) {
	var requestID computerUseIDValue
	if len(payload) == 0 || len(payload) > computerUsePayloadLimit {
		return nil, false, requestID, fmt.Errorf("%w: request must be between 1 and %d bytes", ErrComputerUseInvalid, computerUsePayloadLimit)
	}
	var request map[string]json.RawMessage
	var version, method string
	if err := json.Unmarshal(payload, &request); err != nil ||
		json.Unmarshal(request["jsonrpc"], &version) != nil || version != "2.0" ||
		json.Unmarshal(request["method"], &method) != nil || method == "" {
		return nil, false, requestID, fmt.Errorf("%w: invalid MCP request", ErrComputerUseInvalid)
	}
	rawID := request["id"]
	if len(rawID) > 0 {
		var ok bool
		requestID, ok = parseComputerUseID(rawID)
		if !ok || validateComputerUseJSON(rawID) != nil {
			return nil, false, requestID, fmt.Errorf("%w: invalid JSON-RPC id", ErrComputerUseInvalid)
		}
	}
	if err := validateComputerUseJSON(payload); err != nil {
		if len(rawID) > 0 {
			err = &ComputerUseParamsError{ID: rawID, cause: err}
		}
		return nil, false, requestID, err
	}
	if len(rawID) == 0 {
		return payload, true, requestID, nil
	}
	if requestID.isNumber {
		// Send an integer token to serde_json so it never rounds a decimal ID.
		if canonical := strconv.FormatInt(requestID.number, 10); canonical != string(rawID) {
			request["id"] = json.RawMessage(canonical)
			var err error
			payload, err = json.Marshal(request)
			if err != nil {
				return nil, false, requestID, err
			}
		}
	}
	return payload, false, requestID, nil
}

func validateComputerUseResponse(payload json.RawMessage, requestID computerUseIDValue) error {
	if len(payload) == 0 || len(payload) > computerUseResponseLimit {
		return fmt.Errorf("%w: response must be between 1 and %d bytes", ErrComputerUseInvalid, computerUseResponseLimit)
	}
	var response map[string]json.RawMessage
	if err := json.Unmarshal(payload, &response); err != nil {
		return fmt.Errorf("%w: invalid MCP response", ErrComputerUseInvalid)
	}
	var version string
	if err := json.Unmarshal(response["jsonrpc"], &version); err != nil || version != "2.0" {
		return fmt.Errorf("%w: invalid MCP response", ErrComputerUseInvalid)
	}
	responseID, valid := parseComputerUseID(response["id"])
	if !valid || requestID != responseID {
		return fmt.Errorf("%w: response id does not match request", ErrComputerUseInvalid)
	}
	if _, hasResult := response["result"]; !hasResult {
		if _, hasError := response["error"]; !hasError {
			return fmt.Errorf("%w: invalid MCP response", ErrComputerUseInvalid)
		}
	}
	return nil
}

func (q *computerUseQueue) submit(ctx context.Context, id, deviceUUID model.DeviceIdentity, callerSession, callerToken string, payload json.RawMessage) (json.RawMessage, error) {
	payload, notification, requestID, err := validateComputerUsePayload(payload)
	if err != nil {
		return nil, err
	}
	key := deviceKey(id, deviceUUID)
	ctx, stop := context.WithTimeout(ctx, computerUseRequestTimeout)
	defer stop()
	deadline, _ := ctx.Deadline()
	request := &ComputerUseRequest{
		ID: uuid.NewString(), CallerSession: callerSession, Payload: append(json.RawMessage(nil), payload...),
		notification: notification, callerToken: callerToken, ctx: ctx, deadline: deadline,
		requestID: requestID, done: make(chan computerUseCompletion, 1),
	}
	q.mu.Lock()
	if _, exists := q.pending[key]; exists {
		q.mu.Unlock()
		return nil, ErrComputerUseBusy
	}
	q.pending[key] = request
	close(q.changed)
	q.changed = make(chan struct{})
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		if q.pending[key] == request {
			delete(q.pending, key)
		}
		q.mu.Unlock()
	}()
	select {
	case completion := <-request.done:
		return completion.response, completion.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (q *computerUseQueue) recordPoll(id, deviceUUID model.DeviceIdentity, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.polls[deviceKey(id, deviceUUID)] = now
}

func (q *computerUseQueue) online(id, deviceUUID model.DeviceIdentity, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return now.Sub(q.polls[deviceKey(id, deviceUUID)]) < computerUseOnlineWindow
}

func (q *computerUseQueue) deliveryDeadline(id, deviceUUID model.DeviceIdentity, request *ComputerUseRequest) time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	key := deviceKey(id, deviceUUID)
	if q.pending[key] != request || request.ctx.Err() != nil {
		return time.Time{}
	}
	now := time.Now()
	if !request.deadline.After(now) {
		return time.Time{}
	}
	q.polls[key] = now
	return request.deadline
}

func (q *computerUseQueue) poll(ctx context.Context, id, deviceUUID model.DeviceIdentity, workerID uuid.UUID) (*ComputerUseRequest, error) {
	key := deviceKey(id, deviceUUID)
	deadline := time.NewTimer(computerUsePollTimeout)
	defer deadline.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q.mu.Lock()
		request := q.pending[key]
		if request != nil && (request.workerID == uuid.Nil || request.workerID == workerID) {
			// Keep the delivery available to this worker until completion. A
			// different worker cannot know whether a desktop action was sent.
			request.workerID = workerID
			q.mu.Unlock()
			return request, nil
		}
		changed := q.changed
		q.mu.Unlock()
		select {
		case <-changed:
		case <-deadline.C:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (q *computerUseQueue) complete(id, deviceUUID model.DeviceIdentity, workerID uuid.UUID, requestID string, payload json.RawMessage) error {
	key := deviceKey(id, deviceUUID)
	q.mu.Lock()
	request := q.pending[key]
	match := request != nil && request.ID == requestID && request.workerID == workerID
	q.mu.Unlock()
	if !match {
		return ErrComputerUseNotFound
	}
	if request.notification {
		if !bytes.Equal(bytes.TrimSpace(payload), []byte("null")) {
			return ErrComputerUseInvalid
		}
		payload = nil
	} else if err := validateComputerUseResponse(payload, request.requestID); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending[key] != request {
		return ErrComputerUseNotFound
	}
	delete(q.pending, key)
	request.done <- computerUseCompletion{response: payload}
	return nil
}

func (q *computerUseQueue) cancel(id, deviceUUID model.DeviceIdentity, workerID uuid.UUID, requestID string, reason error) error {
	key := deviceKey(id, deviceUUID)
	q.mu.Lock()
	defer q.mu.Unlock()
	request := q.pending[key]
	if request == nil || request.ID != requestID || request.workerID != workerID {
		return ErrComputerUseNotFound
	}
	delete(q.pending, key)
	request.done <- computerUseCompletion{err: reason}
	return nil
}

func deviceKey(id, uuid model.DeviceIdentity) [2]model.DeviceIdentity {
	return [2]model.DeviceIdentity{id, uuid}
}

func (ps *PeerService) ComputerUseAccess(user *model.User, id, uuid model.DeviceIdentity) error {
	if user == nil || user.Id == 0 || user.Status != model.COMMON_STATUS_ENABLE || id == "" || uuid == "" {
		return ErrComputerUseForbidden
	}
	var peer model.Peer
	device := registeredComputerUseDevice(id, uuid)
	if device == nil || (user.Id != device.OwnerID && (user.IsAdmin == nil || !*user.IsAdmin)) {
		return ErrComputerUseForbidden
	}
	query := DB.Where("id = ? AND uuid = ? AND user_id = ? AND identity_confirmed = TRUE", id, uuid, device.OwnerID)
	if err := query.First(&peer).Error; err != nil {
		return ErrComputerUseForbidden
	}
	return nil
}

func (r *ComputerUseRequest) CheckCallerAccess(id, deviceUUID model.DeviceIdentity) error {
	return CheckComputerUseCallerAccess(r.callerToken, id, deviceUUID)
}

func CheckComputerUseCallerAccess(token string, id, deviceUUID model.DeviceIdentity) error {
	user, _ := AllService.UserService.InfoByAccessToken(token)
	return AllService.PeerService.ComputerUseAccess(user, id, deviceUUID)
}

func registeredComputerUseDevice(id, deviceUUID model.DeviceIdentity) *config.ComputerUseDevice {
	for _, device := range Config.Capylink.ComputerUseDevices {
		if device.ID == string(id) && device.UUID == string(deviceUUID) {
			return &device
		}
	}
	return nil
}

func ComputerUseDeviceProof(token string, id, deviceUUID model.DeviceIdentity, operation, timestamp, proof string, body []byte) error {
	device := registeredComputerUseDevice(id, deviceUUID)
	if device == nil {
		return ErrComputerUseForbidden
	}
	publicKey, err := base64.StdEncoding.Strict().DecodeString(device.PublicKey)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		return ErrComputerUseForbidden
	}
	return verifyComputerUseDeviceProof(publicKey, token, operation, timestamp, proof, body, time.Now().Unix())
}

func verifyComputerUseDeviceProof(key ed25519.PublicKey, token, operation, timestamp, proof string, body []byte, now int64) error {
	when, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || when < now-computerUseProofWindow || when > now+computerUseProofWindow {
		return ErrComputerUseForbidden
	}
	signature, err := base64.StdEncoding.Strict().DecodeString(proof)
	if err != nil {
		return ErrComputerUseForbidden
	}
	message := fmt.Sprintf("capylink-computer-use-v1\n%s\n%s\n%x\n%x", operation, timestamp,
		sha256.Sum256([]byte(token)), sha256.Sum256(body))
	if !ed25519.Verify(key, []byte(message), signature) {
		return ErrComputerUseForbidden
	}
	return nil
}

func (us *UserService) ComputerUseDeviceSession(token string, id, uuid model.DeviceIdentity) error {
	device := registeredComputerUseDevice(id, uuid)
	if device == nil {
		return ErrComputerUseForbidden
	}
	user, session := us.InfoByAccessToken(token)
	if user.Id != device.OwnerID || !us.CheckUserEnable(user) || session.DeviceId != id || session.DeviceUuid != uuid {
		return ErrComputerUseForbidden
	}
	var count int64
	if err := DB.Model(&model.Peer{}).
		Where("id = ? AND uuid = ? AND user_id = ? AND identity_confirmed = TRUE", id, uuid, session.UserId).
		Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return ErrComputerUseForbidden
	}
	return nil
}

func SubmitComputerUse(ctx context.Context, id, deviceUUID model.DeviceIdentity, token string, callerSession uuid.UUID, payload json.RawMessage) (json.RawMessage, error) {
	if !computerUseRequests.online(id, deviceUUID, time.Now()) {
		return nil, ErrComputerUseOffline
	}
	session := sha256.Sum256(append(callerSession[:], token...))
	return computerUseRequests.submit(ctx, id, deviceUUID, fmt.Sprintf("%x", session), token, payload)
}

func PollComputerUse(ctx context.Context, id, deviceUUID model.DeviceIdentity, workerID uuid.UUID) (*ComputerUseRequest, error) {
	computerUseRequests.recordPoll(id, deviceUUID, time.Now())
	return computerUseRequests.poll(ctx, id, deviceUUID, workerID)
}

func ComputerUseDeliveryDeadline(id, deviceUUID model.DeviceIdentity, request *ComputerUseRequest) time.Time {
	return computerUseRequests.deliveryDeadline(id, deviceUUID, request)
}

func CompleteComputerUse(id, deviceUUID model.DeviceIdentity, workerID uuid.UUID, requestID string, payload json.RawMessage) error {
	return computerUseRequests.complete(id, deviceUUID, workerID, requestID, payload)
}

func CancelComputerUse(id, deviceUUID model.DeviceIdentity, workerID uuid.UUID, requestID string) error {
	return computerUseRequests.cancel(id, deviceUUID, workerID, requestID, ErrComputerUseCanceled)
}

func RejectComputerUse(id, deviceUUID model.DeviceIdentity, workerID uuid.UUID, requestID string) error {
	return computerUseRequests.cancel(id, deviceUUID, workerID, requestID, ErrComputerUseForbidden)
}
