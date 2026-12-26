package service

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

var computerUseTestTarget = ComputerUseTarget{UserID: 1, DeviceID: "device", DeviceUUID: "uuid"}

func TestComputerUseQueueRoundTrip(t *testing.T) {
	queue := newComputerUseQueue()

	request := json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	response := json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{}}`)

	submitted := queue.changed
	result := make(chan json.RawMessage, 1)
	go func() {
		got, err := queue.submit(context.Background(), computerUseTestTarget, "caller", "token", request)
		if err != nil {
			t.Errorf("submit: %v", err)
			return
		}
		result <- got
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	select {
	case <-submitted:
	case <-ctx.Done():
		t.Fatal("request was not queued")
	}
	previous := computerUseTestTarget
	previous.UserID++
	stale, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if task, err := queue.poll(stale, previous, uuid.New()); task != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("previous account could claim the task")
	}
	workerID := uuid.New()
	pending, err := queue.poll(ctx, computerUseTestTarget, workerID)
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if pending == nil || pending.ID == "" || string(pending.Payload) != string(request) {
		t.Fatalf("unexpected pending request: %#v", pending)
	}
	if err := queue.complete(computerUseTestTarget, workerID, pending.ID, response); err != nil {
		t.Fatalf("complete: %v", err)
	}
	select {
	case got := <-result:
		if string(got) != string(response) {
			t.Fatalf("unexpected response: %s", got)
		}
	case <-time.After(time.Second):
		t.Fatal("submit did not receive response")
	}
}

func TestComputerUseQueueRejectsInvalidPayloadAndStaleResult(t *testing.T) {
	queue := newComputerUseQueue()
	if _, err := queue.submit(context.Background(), computerUseTestTarget, "caller", "token", json.RawMessage(`{}`)); err == nil {
		t.Fatal("invalid MCP request was accepted")
	}
	for _, request := range []string{
		`{"jsonrpc":"2.0","id":true,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":{},"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1.5,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":9007199254740992,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1.00000000000000001,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1e-400,"method":"ping"}`,
	} {
		if _, err := queue.submit(context.Background(), computerUseTestTarget, "caller", "token", json.RawMessage(request)); !errors.Is(err, ErrComputerUseInvalid) {
			t.Fatalf("invalid JSON-RPC id was accepted: %s, error=%v", request, err)
		}
	}
	if err := queue.complete(computerUseTestTarget, uuid.New(), "missing", json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{}}`)); err != ErrComputerUseNotFound {
		t.Fatalf("unexpected stale result error: %v", err)
	}
}

func TestComputerUseDesktopIsOnlineOnlyAfterRecentPoll(t *testing.T) {
	queue := newComputerUseQueue()
	now := time.Now()
	if queue.online(computerUseTestTarget, now) {
		t.Fatal("desktop was online without a poll")
	}
	queue.recordPoll(computerUseTestTarget, now)
	other := computerUseTestTarget
	other.UserID++
	if queue.online(other, now) {
		t.Fatal("poll leaked across accounts")
	}
	if !queue.online(computerUseTestTarget, now.Add(computerUsePollTimeout)) {
		t.Fatal("recent poll did not mark the desktop online")
	}
	if queue.online(computerUseTestTarget, now.Add(computerUseOnlineWindow)) {
		t.Fatal("expired poll still marked the desktop online")
	}
}

func TestComputerUseDispatchUsesCallerDeadline(t *testing.T) {
	queue := newComputerUseQueue()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := queue.submit(ctx, computerUseTestTarget, "caller", "token", json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		done <- err
	}()
	delivery, err := queue.poll(ctx, computerUseTestTarget, uuid.New())
	if err != nil || delivery == nil {
		t.Fatalf("poll: %v", err)
	}
	deadline, _ := ctx.Deadline()
	if got := queue.deliveryDeadline(computerUseTestTarget, delivery); !got.Equal(deadline) {
		t.Fatalf("dispatch deadline = %v, want caller deadline %v", got, deadline)
	}
	cancel()
	if got := queue.deliveryDeadline(computerUseTestTarget, delivery); !got.IsZero() {
		t.Fatalf("disconnected caller still dispatchable: %v", got)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("submit: %v", err)
	}
}

func TestComputerUseValidatesDesktopJSONAndExactNumericID(t *testing.T) {
	for _, params := range []string{
		strings.Repeat("[", 126) + "0" + strings.Repeat("]", 126),
		`{"text":"\ud800"}`,
		`{"value":1e400}`,
	} {
		payload := json.RawMessage(`{"jsonrpc":"2.0","id":"client\u002d1","method":"ping","params":` + params + `}`)
		var paramsError *ComputerUseParamsError
		if _, _, _, err := validateComputerUsePayload(payload); !errors.As(err, &paramsError) || string(paramsError.ID) != `"client\u002d1"` {
			t.Fatalf("expected an invalid payload error with the original ID, got %v for %s", err, params)
		}
	}
	params := strings.Repeat("[", 125) + `"\ufffd\ud83d\ude00"` + strings.Repeat("]", 125)
	payload := json.RawMessage(`{"jsonrpc":"2.0","id":9007199254740991.0,"method":"ping","params":` + params + `}`)
	normalized, _, id, err := validateComputerUsePayload(payload)
	if err != nil || !strings.Contains(string(normalized), `"id":9007199254740991,`) {
		t.Fatalf("expected an exact integer ID in the delivery, got %s (%v)", normalized, err)
	}
	for _, response := range []string{
		`{"jsonrpc":"2.0","id":9007199254740990,"result":{}}`,
		`{"jsonrpc":"2.0","id":"9007199254740991","result":{}}`,
	} {
		if err := validateComputerUseResponse(json.RawMessage(response), id); !errors.Is(err, ErrComputerUseInvalid) {
			t.Fatalf("response with a different ID accepted: %s (%v)", response, err)
		}
	}
	if err := validateComputerUseResponse(json.RawMessage(`{"jsonrpc":"2.0","id":9007199254740991,"result":{}}`), id); err != nil {
		t.Fatalf("response with the same ID rejected: %v", err)
	}
}

func TestComputerUseDeviceProofBindsOperationTokenAndBody(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	publicKey := key.Public().(ed25519.PublicKey)
	body := []byte(`{"device_id":"device","device_uuid":"uuid"}`)
	const timestamp = "1700000000"
	message := fmt.Sprintf("capylink-computer-use-v1\npoll\n%s\n%x\n%x", timestamp,
		sha256.Sum256([]byte("token")), sha256.Sum256(body))
	proof := base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(message)))
	const now = 1700000000
	if err := verifyComputerUseDeviceProof(publicKey, "token", "poll", timestamp, proof, body, now); err != nil {
		t.Fatal(err)
	}
	otherKey := ed25519.NewKeyFromSeed([]byte(strings.Repeat("1", ed25519.SeedSize))).Public().(ed25519.PublicKey)
	for _, err := range []error{
		verifyComputerUseDeviceProof(otherKey, "token", "poll", timestamp, proof, body, now),
		verifyComputerUseDeviceProof(publicKey, "other", "poll", timestamp, proof, body, now),
		verifyComputerUseDeviceProof(publicKey, "token", "result", timestamp, proof, body, now),
		verifyComputerUseDeviceProof(publicKey, "token", "poll", timestamp, proof, []byte(`{}`), now),
		verifyComputerUseDeviceProof(publicKey, "token", "poll", timestamp, proof, body, now+61),
	} {
		if !errors.Is(err, ErrComputerUseForbidden) {
			t.Fatalf("expected invalid device proof, got %v", err)
		}
	}
}

func TestComputerUseQueueMatchesEquivalentResponseID(t *testing.T) {
	queue := newComputerUseQueue()
	request := json.RawMessage(`{"jsonrpc":"2.0","id":"\u0061","method":"ping"}`)
	result := make(chan error, 1)
	go func() {
		_, err := queue.submit(context.Background(), computerUseTestTarget, "caller", "token", request)
		result <- err
	}()
	workerID := uuid.New()
	pending, err := queue.poll(context.Background(), computerUseTestTarget, workerID)
	if err != nil || pending == nil {
		t.Fatalf("poll: request=%#v error=%v", pending, err)
	}
	if err := queue.complete(computerUseTestTarget, workerID, pending.ID, json.RawMessage(`{"jsonrpc":"2.0","id":"a","result":{}}`)); err != nil {
		t.Fatalf("complete equivalent response: %v", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("submit: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("submit did not receive response")
	}
}

func TestComputerUseQueueRejectsMismatchedResponseID(t *testing.T) {
	queue := newComputerUseQueue()
	request := json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	result := make(chan error, 1)
	go func() {
		_, err := queue.submit(context.Background(), computerUseTestTarget, "caller", "token", request)
		result <- err
	}()
	workerID := uuid.New()
	pending, err := queue.poll(context.Background(), computerUseTestTarget, workerID)
	if err != nil || pending == nil {
		t.Fatalf("poll: request=%#v error=%v", pending, err)
	}
	if err := queue.complete(computerUseTestTarget, workerID, pending.ID, json.RawMessage(`{"jsonrpc":"2.0","id":2,"result":{}}`)); !errors.Is(err, ErrComputerUseInvalid) {
		t.Fatalf("unexpected mismatched response error: %v", err)
	}
	if err := queue.complete(computerUseTestTarget, workerID, pending.ID, json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{}}`)); err != nil {
		t.Fatalf("complete matching response: %v", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("submit: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("submit did not receive response")
	}
}

func TestComputerUseQueueKeepsDeliveryAvailableUntilCompletion(t *testing.T) {
	queue := newComputerUseQueue()
	request := json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	go func() {
		_, _ = queue.submit(context.Background(), computerUseTestTarget, "caller", "token", request)
	}()
	workerID := uuid.New()
	first, err := queue.poll(context.Background(), computerUseTestTarget, workerID)
	if err != nil || first == nil {
		t.Fatalf("first poll: request=%#v error=%v", first, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	second, err := queue.poll(ctx, computerUseTestTarget, workerID)
	if err != nil || second == nil || second.ID != first.ID {
		t.Fatalf("retry poll did not recover the request: request=%#v error=%v", second, err)
	}
	if err := queue.complete(computerUseTestTarget, workerID, first.ID, json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{}}`)); err != nil {
		t.Fatalf("complete recovered request: %v", err)
	}
}

func TestComputerUseQueueCanCancelARejectedDelivery(t *testing.T) {
	queue := newComputerUseQueue()
	request := json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	result := make(chan error, 1)
	go func() {
		_, err := queue.submit(context.Background(), computerUseTestTarget, "caller", "token", request)
		result <- err
	}()
	workerID := uuid.New()
	pending, err := queue.poll(context.Background(), computerUseTestTarget, workerID)
	if err != nil || pending == nil {
		t.Fatalf("poll: request=%#v error=%v", pending, err)
	}
	if err := queue.cancel(computerUseTestTarget, workerID, pending.ID, ErrComputerUseCanceled); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := queue.complete(computerUseTestTarget, workerID, pending.ID, json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{}}`)); err != ErrComputerUseNotFound {
		t.Fatalf("cancelled request was still completable: %v", err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, ErrComputerUseCanceled) {
			t.Fatalf("unexpected cancellation result: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not unblock submit")
	}
}
