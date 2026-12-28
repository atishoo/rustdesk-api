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
	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
)

var (
	ErrComputerUseBusy        = errors.New("computer use session is busy")
	ErrComputerUseOffline     = errors.New("目标电脑的自动化功能尚未就绪，请确认客户端已启动并登录同一账号")
	ErrComputerUseForbidden   = errors.New("computer use access denied")
	ErrComputerUseNotFound    = errors.New("computer use request not found")
	ErrComputerUseCanceled    = errors.New("computer use request canceled")
	ErrComputerUseUnavailable = errors.New("暂时无法验证设备授权，请稍后重试或联系管理员")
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

type ComputerUseTarget struct {
	UserID               uint
	DeviceID, DeviceUUID model.DeviceIdentity
}

type computerUseQueue struct {
	nextSweep time.Time
	mu        sync.Mutex
	pending   map[ComputerUseTarget]*ComputerUseRequest
	polls     map[ComputerUseTarget]time.Time
	changed   chan struct{}
}

func newComputerUseQueue() *computerUseQueue {
	return &computerUseQueue{
		pending: make(map[ComputerUseTarget]*ComputerUseRequest),
		polls:   make(map[ComputerUseTarget]time.Time),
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

func (q *computerUseQueue) submit(ctx context.Context, key ComputerUseTarget, callerSession, callerToken string, payload json.RawMessage) (json.RawMessage, error) {
	payload, notification, requestID, err := validateComputerUsePayload(payload)
	if err != nil {
		return nil, err
	}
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

func (q *computerUseQueue) recordPoll(key ComputerUseTarget, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !now.Before(q.nextSweep) {
		for target, last := range q.polls {
			if now.Sub(last) >= computerUseOnlineWindow {
				delete(q.polls, target)
			}
		}
		q.nextSweep = now.Add(computerUseOnlineWindow)
	}
	q.polls[key] = now
}

func (q *computerUseQueue) online(key ComputerUseTarget, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return now.Sub(q.polls[key]) < computerUseOnlineWindow
}

func (q *computerUseQueue) deliveryDeadline(key ComputerUseTarget, request *ComputerUseRequest) time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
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

func (q *computerUseQueue) poll(ctx context.Context, key ComputerUseTarget, workerID uuid.UUID) (*ComputerUseRequest, error) {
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

func (q *computerUseQueue) complete(key ComputerUseTarget, workerID uuid.UUID, requestID string, payload json.RawMessage) error {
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

func (q *computerUseQueue) cancel(key ComputerUseTarget, workerID uuid.UUID, requestID string, reason error) error {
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

func computerUsePeer(user *model.User, id, uuid model.DeviceIdentity) (*model.Peer, error) {
	if user == nil || user.Id == 0 || user.Status != model.COMMON_STATUS_ENABLE || id == "" || uuid == "" {
		return nil, ErrComputerUseForbidden
	}
	var peer model.Peer
	err := DB.Select("row_id", "user_id", "computer_use_public_key").
		Where("id = ? AND uuid = ? AND user_id = ? AND identity_confirmed = TRUE", id, uuid, user.Id).
		Take(&peer).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrComputerUseForbidden
	}
	if err != nil {
		return nil, ErrComputerUseUnavailable
	}
	return &peer, nil
}

func (r *ComputerUseRequest) CheckCallerAccess(id, deviceUUID model.DeviceIdentity) error {
	return CheckComputerUseCallerAccess(r.callerToken, id, deviceUUID)
}

func CheckComputerUseCallerAccess(token string, id, deviceUUID model.DeviceIdentity) error {
	user, _ := AllService.UserService.InfoByAccessToken(token)
	_, err := computerUsePeer(user, id, deviceUUID)
	return err
}

func computerUseWorker(token string, id, uuid model.DeviceIdentity) (*model.Peer, error) {
	user, session := AllService.UserService.InfoByAccessToken(token)
	if session.DeviceId != id || session.DeviceUuid != uuid {
		return nil, ErrComputerUseForbidden
	}
	return computerUsePeer(user, id, uuid)
}

func ComputerUseDeviceProof(token string, id, uuid model.DeviceIdentity, operation, offeredKey, timestamp, proof string, body []byte) error {
	peer, err := computerUseWorker(token, id, uuid)
	if err != nil {
		return err
	}
	key := peer.ComputerUsePublicKey
	if operation == "poll" {
		if key != "" && key != offeredKey {
			return ErrComputerUseForbidden
		}
		key = offeredKey
	}
	publicKey, err := base64.StdEncoding.Strict().DecodeString(key)
	if err != nil || len(publicKey) != ed25519.PublicKeySize || base64.StdEncoding.EncodeToString(publicKey) != key {
		return ErrComputerUseForbidden
	}
	if err := verifyComputerUseDeviceProof(publicKey, token, operation, timestamp, proof, body, time.Now().Unix()); err != nil {
		return err
	}
	if peer.ComputerUsePublicKey == "" {
		// 只有已登录该设备的会话首次签名成功后才能绑定，后续轮询不得覆盖。
		result := DB.Model(&model.Peer{}).Where("row_id = ? AND user_id = ? AND identity_confirmed = TRUE AND computer_use_public_key = ''", peer.RowId, peer.UserId).
			UpdateColumn("computer_use_public_key", key)
		if result.Error != nil {
			return ErrComputerUseUnavailable
		}
		if result.RowsAffected == 0 {
			return CheckComputerUseWorker(token, id, uuid, key)
		}
	}
	return nil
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

func CheckComputerUseWorker(token string, id, uuid model.DeviceIdentity, key string) error {
	peer, err := computerUseWorker(token, id, uuid)
	if err != nil {
		return err
	}
	if key == "" || peer.ComputerUsePublicKey != key {
		return ErrComputerUseForbidden
	}
	return nil
}

func SubmitComputerUse(ctx context.Context, key ComputerUseTarget, token string, callerSession uuid.UUID, payload json.RawMessage) (json.RawMessage, error) {
	if !computerUseRequests.online(key, time.Now()) {
		return nil, ErrComputerUseOffline
	}
	session := sha256.Sum256(append(callerSession[:], token...))
	return computerUseRequests.submit(ctx, key, fmt.Sprintf("%x", session), token, payload)
}

func PollComputerUse(ctx context.Context, key ComputerUseTarget, workerID uuid.UUID) (*ComputerUseRequest, error) {
	computerUseRequests.recordPoll(key, time.Now())
	return computerUseRequests.poll(ctx, key, workerID)
}

func ComputerUseDeliveryDeadline(key ComputerUseTarget, request *ComputerUseRequest) time.Time {
	return computerUseRequests.deliveryDeadline(key, request)
}

func CompleteComputerUse(key ComputerUseTarget, workerID uuid.UUID, requestID string, payload json.RawMessage) error {
	return computerUseRequests.complete(key, workerID, requestID, payload)
}

func CancelComputerUse(key ComputerUseTarget, workerID uuid.UUID, requestID string) error {
	return computerUseRequests.cancel(key, workerID, requestID, ErrComputerUseCanceled)
}

func RejectComputerUse(key ComputerUseTarget, workerID uuid.UUID, requestID string) error {
	return computerUseRequests.cancel(key, workerID, requestID, ErrComputerUseForbidden)
}
