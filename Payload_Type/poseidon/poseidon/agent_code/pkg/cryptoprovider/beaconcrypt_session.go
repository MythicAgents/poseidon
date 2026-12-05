//go:build beaconcrypt && (linux || darwin) && (amd64 || arm64)

package cryptoprovider

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	beaconcrypt "github.com/0xd6cb6d73/beaconcrypt/go"
	"github.com/google/uuid"
)

// beaconcryptMaxPlaintext is the largest plaintext whose encoded frame fits
// beaconcrypt.MaxMessageSize at any sequence number. The frame adds 80 bytes of
// authentication, 3 for its array/version/type header, 5 for the ciphertext's
// CBOR byte-string header, and at most 9 each for the sequence and sender.
// Mythic's provider admits exactly that frame size, so this agent-side limit
// is the complete outbound contract.
const beaconcryptMaxPlaintext = beaconcrypt.MaxMessageSize - 80 - 3 - 5 - 9 - 9

// Mythic answers an identical retry from its saved result but cannot tell the
// agent why an establishment request failed, and a provider that rejected a
// registration rejects the same bytes on every retry. After at least
// renewalAttempts failed attempts spread over at least the phase's window, the
// session starts again with a fresh client, registration and session ID.
// Check-in waits longer than Mythic's 5-minute exchange lease, so Mythic's own
// recovery of an abandoned check-in is tried first.
const (
	renewalAttempts     = 3
	registrationRenewal = 2 * time.Minute
	checkinRenewal      = 10 * time.Minute
)

type beaconcryptClient interface {
	GenerateRegistration() ([]byte, error)
	ProcessInitialMessage([]byte) ([]byte, error)
	EncryptToServerOutcome([]byte) (*beaconcrypt.SendResult, error)
	DecryptServerMessage([]byte) ([]byte, error)
	Close()
}

// Mythic puts every task a poll asks for into one reply, and a reply that does
// not fit one Beaconcrypt frame never reaches the agent. The session therefore
// asks for one task per request. While tasks keep arriving it requests the
// next one at once with beaconcryptFollowUp, and returns all the replies merged
// into one. A follow-up carries no delegate or proxy traffic of its own; the
// agent's next poll does. Once a poll's replies reach fetchLimit bytes, the
// remaining tasks wait for the next poll, which bounds the merged reply.
var beaconcryptFollowUp = []byte(`{"action":"get_tasking","tasking_size":1,"get_delegate_tasks":false}`)

type beaconcryptPendingExchange struct {
	plaintext, frame []byte
	route            string
	push             bool
	announcement     bool
	// followUp marks a request the session sent itself to fetch another task.
	followUp bool
}

// beaconcryptSession owns a native client and serializes complete exchanges,
// including transport retries, rather than just individual FFI calls.
// Rejected established receives preserve state; runtime failures and
// authenticated protocol violations are terminal.
type beaconcryptSession struct {
	mu                         sync.Mutex
	newClient                  func() (beaconcryptClient, error)
	now                        func() time.Time
	client                     beaconcryptClient
	payload, sessionID, stage  string
	callback                   string
	registration, checkinReply []byte
	pending                    *beaconcryptPendingExchange
	// carried holds authenticated follow-up replies that reach the caller with
	// the next reply.
	carried    [][]byte
	fetchLimit int
	failed     error
	// failures counts the failed attempts of the current establishment phase
	// since firstFailure.
	failures     int
	firstFailure time.Time
}

var _ Session = (*beaconcryptSession)(nil)

func newBeaconcryptSession(newClient func() (beaconcryptClient, error), payloadUUID string) (*beaconcryptSession, error) {
	s := &beaconcryptSession{newClient: newClient, now: time.Now, payload: payloadUUID, fetchLimit: beaconcryptMaxPlaintext}
	if err := s.start(); err != nil {
		return nil, err
	}
	return s, nil
}

// start replaces the native client with a fresh one and prepares its
// registration under a new session ID.
func (s *beaconcryptSession) start() error {
	native, err := s.newClient()
	if err != nil {
		return err
	}
	registration, err := native.GenerateRegistration()
	if err != nil {
		native.Close()
		return fmt.Errorf("generate registration: %w", err)
	}
	sessionID := uuid.NewString()
	body, err := json.Marshal(struct {
		Action    string `json:"action"`
		SessionID string `json:"session_id"`
		Data      []byte `json:"data"`
	}{"staging", sessionID, registration})
	if err != nil {
		native.Close()
		return err
	}
	if s.client != nil {
		s.client.Close()
	}
	s.client, s.sessionID, s.registration = native, sessionID, encodeFrame(s.payload, body)
	s.stage, s.pending, s.failures = "", nil, 0
	return nil
}

// attemptFailed records a failed establishment attempt and returns err.
func (s *beaconcryptSession) attemptFailed(err error) error {
	if s.failed == nil {
		if s.failures == 0 {
			s.firstFailure = s.now()
		}
		s.failures++
	}
	return err
}

// renewalDue reports whether the current phase has failed long enough to start
// again with a fresh registration.
func (s *beaconcryptSession) renewalDue(window time.Duration) bool {
	return s.failures >= renewalAttempts && s.now().Sub(s.firstFailure) >= window
}

// Register authenticates Mythic's proposed staging UUID and session identity
// using the library's authenticated initial message before accepting either.
func (s *beaconcryptSession) Register(send RoundTrip) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed != nil {
		return s.failed
	}
	if s.stage != "" {
		return nil
	}
	if s.renewalDue(registrationRenewal) {
		if err := s.start(); err != nil {
			return s.fail(fmt.Errorf("start a new registration: %w", err))
		}
	}
	reply, err := send(s.registration)
	if err != nil {
		return s.attemptFailed(err)
	}
	body, err := decodeFrame(reply, s.payload)
	if err != nil {
		return s.attemptFailed(err)
	}
	var outer struct {
		Action    string `json:"action"`
		SessionID string `json:"session_id"`
		Data      []byte `json:"data"`
	}
	if err = json.Unmarshal(body, &outer); err != nil || outer.Action != "staging" || outer.SessionID != s.sessionID || len(outer.Data) == 0 {
		return s.attemptFailed(errors.New("invalid staging response"))
	}
	authenticated, err := s.client.ProcessInitialMessage(outer.Data)
	if err != nil {
		// Only Mythic can produce a reply that authenticates, so this one was
		// damaged or forged on the way. Since v0.7.5 a reply rejected before its
		// signature verifies leaves the client pending, but one rejected after
		// verification aborts it, and both return the same error. Register again
		// with a fresh client, which is correct in either case.
		if startErr := s.start(); startErr != nil {
			return s.fail(fmt.Errorf("start a new registration: %w", startErr))
		}
		return fmt.Errorf("authenticate staging response: %w", err)
	}
	// The staging UUID comes from the authenticated claims alone: the outer
	// response's fields are not authenticated.
	var claims struct {
		Action    string `json:"action"`
		Status    string `json:"status"`
		UUID      string `json:"uuid"`
		SessionID string `json:"session_id"`
	}
	if err = json.Unmarshal(authenticated, &claims); err != nil || claims.Action != "staging" || claims.Status != "success" || !canonicalUUID(claims.UUID) || claims.SessionID != s.sessionID {
		return s.fail(errors.New("invalid authenticated staging claims"))
	}
	s.stage = claims.UUID
	s.registration = nil
	s.failures = 0
	return nil
}

// CheckIn caches the first authenticated check-in result. Transport failures
// retain the original ciphertext and original check-in rather than encrypting
// a new host snapshot with an advanced client ratchet.
func (s *beaconcryptSession) CheckIn(plaintext []byte, send RoundTrip) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed != nil {
		return nil, "", s.failed
	}
	if s.callback != "" {
		return append([]byte(nil), s.checkinReply...), s.callback, nil
	}
	if s.stage == "" {
		return nil, "", errors.New("registration is incomplete")
	}
	if s.renewalDue(checkinRenewal) {
		if err := s.start(); err != nil {
			return nil, "", s.fail(fmt.Errorf("start a new registration: %w", err))
		}
		return nil, "", errors.New("check-in kept failing; registering again")
	}
	if s.pending != nil {
		plaintext = s.pending.plaintext
	}
	reply, err := s.exchange(plaintext, plaintext, s.stage, false, send)
	if err != nil {
		return nil, "", s.attemptFailed(err)
	}
	var claims struct {
		Action string `json:"action"`
		Status string `json:"status"`
		ID     string `json:"id"`
	}
	if err = json.Unmarshal(reply, &claims); err != nil || claims.Action != "checkin" || claims.Status != "success" || !canonicalUUID(claims.ID) {
		return nil, "", s.fail(errors.New("invalid authenticated check-in response"))
	}
	s.callback, s.checkinReply = claims.ID, append([]byte(nil), reply...)
	return reply, s.callback, nil
}

// Exchange encrypts an application message once and authenticates its reply.
// If transport returns an error, retry with the same plaintext. A different
// message cannot replace an outstanding request whose server outcome is unknown.
func (s *beaconcryptSession) Exchange(plaintext []byte, send RoundTrip) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed != nil {
		return nil, s.failed
	}
	if s.callback == "" {
		return nil, errors.New("check-in is incomplete")
	}
	if err := s.finishFollowUp(send); err != nil {
		return nil, err
	}
	return s.exchangeTasking(plaintext, send)
}

// finishFollowUp completes an interrupted follow-up before anything else is
// sent, and keeps its reply for the caller's next reply.
func (s *beaconcryptSession) finishFollowUp(send RoundTrip) error {
	if s.pending == nil || !s.pending.followUp {
		return nil
	}
	body, err := s.exchange(beaconcryptFollowUp, beaconcryptFollowUp, s.callback, true, send)
	if err != nil {
		return err
	}
	s.carried = append(s.carried, body)
	return nil
}

// exchangeTasking exchanges the caller's message, then fetches the remaining
// tasks of a poll that asked for more than one. A follow-up that fails does
// not fail the exchange: the tasks already received are returned, and the
// follow-up is finished before the next message is sent.
func (s *beaconcryptSession) exchangeTasking(plaintext []byte, send RoundTrip) ([]byte, error) {
	request, more := taskingRequest(plaintext)
	body, err := s.exchange(plaintext, request, s.callback, false, send)
	if err != nil {
		return nil, err
	}
	replies := append(s.carried, body)
	s.carried = nil
	received := len(body)
	for more != 0 && replyTasks(body) > 0 && received < s.fetchLimit {
		if body, err = s.exchange(beaconcryptFollowUp, beaconcryptFollowUp, s.callback, true, send); err != nil {
			break
		}
		replies = append(replies, body)
		received += len(body)
		if more > 0 {
			more--
		}
	}
	return mergeReplies(replies), nil
}

// exchange encrypts request on behalf of plaintext, the message its caller
// retries with, and authenticates the reply.
func (s *beaconcryptSession) exchange(plaintext, request []byte, route string, followUp bool, send RoundTrip) ([]byte, error) {
	if s.pending == nil {
		ciphertext, err := s.encrypt(request, "encrypt request")
		if err != nil {
			return nil, err
		}
		s.pending = &beaconcryptPendingExchange{plaintext: append([]byte(nil), plaintext...), frame: encodeFrame(route, ciphertext), route: route, followUp: followUp}
	} else if s.pending.push || s.pending.followUp != followUp || s.pending.route != route || !bytes.Equal(s.pending.plaintext, plaintext) {
		return nil, errors.New("a different message is still awaiting its authenticated response")
	}
	reply, err := send(s.pending.frame)
	if err != nil {
		return nil, err
	}
	ciphertext, err := decodeFrame(reply, route)
	if err != nil {
		return nil, err
	}
	body, err := s.client.DecryptServerMessage(ciphertext)
	if err != nil {
		return nil, s.receiveError("authenticate response", err)
	}
	s.pending = nil
	return body, nil
}

// SendPush sends an application message on an ordered push transport. The
// transport must finish writing this frame before sending another and close the
// connection on a partial write. A failed write retains the exact ciphertext for
// retry after reconnection; a successful write does not wait for an application
// reply, because Mythic can also deliver unsolicited task messages.
func (s *beaconcryptSession) SendPush(plaintext []byte, send func([]byte) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sendPush(plaintext, send, false)
}

// StartPush announces the callback on a newly connected push stream when no
// earlier write is awaiting delivery. The caller must resume that earlier write
// instead when one exists, so the relay learns the route from its exact frame.
func (s *beaconcryptSession) StartPush(plaintext []byte, send func([]byte) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil && s.pending.push && !s.pending.announcement {
		return s.failed
	}
	return s.sendPush(plaintext, send, true)
}

func (s *beaconcryptSession) sendPush(plaintext []byte, send func([]byte) error, announcement bool) error {
	if s.failed != nil {
		return s.failed
	}
	if s.callback == "" {
		return errors.New("check-in is incomplete")
	}
	if s.pending == nil {
		ciphertext, err := s.encrypt(plaintext, "encrypt push message")
		if err != nil {
			return err
		}
		s.pending = &beaconcryptPendingExchange{plaintext: append([]byte(nil), plaintext...), frame: encodeFrame(s.callback, ciphertext), route: s.callback, push: true, announcement: announcement}
	} else if !s.pending.push || s.pending.announcement != announcement || s.pending.route != s.callback || !bytes.Equal(s.pending.plaintext, plaintext) {
		return errors.New("a different message is still awaiting transport delivery")
	}
	if err := send(s.pending.frame); err != nil {
		return err
	}
	s.pending = nil
	return nil
}

// ReceivePush authenticates one ordered server message, including unsolicited
// task messages. The frame's route is checked before native state is touched.
func (s *beaconcryptSession) ReceivePush(frame []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed != nil {
		return nil, s.failed
	}
	if s.callback == "" {
		return nil, errors.New("check-in is incomplete")
	}
	ciphertext, err := decodeFrame(frame, s.callback)
	if err != nil {
		return nil, err
	}
	body, err := s.client.DecryptServerMessage(ciphertext)
	if err != nil {
		return nil, s.receiveError("authenticate push message", err)
	}
	return body, nil
}

// Resume finishes an outstanding application exchange before the caller removes
// another message from its outbound queue, and returns any follow-up replies
// not yet delivered. It returns nil when there is neither.
// This permits an explicitly stopped profile to restart without replacing an
// ambiguously delivered request or dropping newly collected task responses.
func (s *beaconcryptSession) Resume(send RoundTrip) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed != nil {
		return nil, s.failed
	}
	if s.pending != nil && (s.callback == "" || s.pending.route != s.callback || s.pending.push) {
		return nil, errors.New("check-in is incomplete")
	}
	if err := s.finishFollowUp(send); err != nil {
		return nil, err
	}
	if s.pending != nil {
		return s.exchangeTasking(s.pending.plaintext, send)
	}
	if len(s.carried) == 0 {
		return nil, nil
	}
	reply := mergeReplies(s.carried)
	s.carried = nil
	return reply, nil
}

// encrypt refuses oversized plaintext before native work. The library reports
// any other effect-free refusal as SendRejected. Neither creates a pending
// exchange or ends the session, so the caller can drop that message and
// continue. Errors and sends that consume a key without output are terminal.
func (s *beaconcryptSession) encrypt(plaintext []byte, operation string) ([]byte, error) {
	if len(plaintext) > beaconcryptMaxPlaintext {
		return nil, fmt.Errorf("%s: %w: %d-byte plaintext exceeds the %d-byte Beaconcrypt limit", operation, ErrMessageRejected, len(plaintext), beaconcryptMaxPlaintext)
	}
	result, err := s.client.EncryptToServerOutcome(plaintext)
	if err != nil {
		return nil, s.fail(fmt.Errorf("%s: %w", operation, err))
	}
	switch {
	case result == nil:
		return nil, s.fail(fmt.Errorf("%s: missing send outcome", operation))
	case result.Outcome == beaconcrypt.SendSent && len(result.Data) > 0:
		return result.Data, nil
	case result.Outcome == beaconcrypt.SendRejected:
		return nil, fmt.Errorf("%s: %w without a state change", operation, ErrMessageRejected)
	default:
		return nil, s.fail(fmt.Errorf("%s: send consumed a key without output", operation))
	}
}

// MaxPlaintext reports the fixed Beaconcrypt plaintext limit.
func (s *beaconcryptSession) MaxPlaintext() int { return beaconcryptMaxPlaintext }

// Failed reports a terminal cryptographic/protocol failure.
func (s *beaconcryptSession) Failed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed != nil
}

func (s *beaconcryptSession) receiveError(operation string, err error) error {
	failure := fmt.Errorf("%s: %w", operation, err)
	// Both v0.7.6 backends return these exact errors for rejected input,
	// leaving an established receive ratchet unchanged. Wrapped ErrCrypto
	// can report a terminal WASM runtime fault, so do not use errors.Is here.
	if err == beaconcrypt.ErrCrypto || err == beaconcrypt.ErrEmptyData {
		return failure
	}
	return s.fail(failure)
}

func (s *beaconcryptSession) fail(err error) error {
	s.failed = err
	s.client.Close()
	return err
}

func (s *beaconcryptSession) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed == nil {
		s.fail(errors.New("provider session is closed"))
	}
}

// taskingRequest returns what to encrypt for plaintext and how many more tasks
// follow-ups may fetch: -1 for all of them. A get_tasking poll for more than
// one task asks for one; other messages are sent unchanged with none to fetch.
func taskingRequest(plaintext []byte) ([]byte, int) {
	var fields map[string]json.RawMessage
	var action string
	var size int
	if json.Unmarshal(plaintext, &fields) != nil || json.Unmarshal(fields["action"], &action) != nil || action != "get_tasking" ||
		json.Unmarshal(fields["tasking_size"], &size) != nil || size == 0 || size == 1 {
		return plaintext, 0
	}
	fields["tasking_size"] = json.RawMessage("1")
	request, err := encodeJSON(fields)
	// Never make a message that fits too large to send.
	if err != nil || len(request) > len(plaintext) {
		return plaintext, 0
	}
	if size < 0 {
		return request, -1
	}
	return request, size - 1
}

// replyTasks counts the tasks in an authenticated reply.
func replyTasks(body []byte) int {
	var reply struct {
		Tasks []json.RawMessage `json:"tasks"`
	}
	if json.Unmarshal(body, &reply) != nil {
		return 0
	}
	return len(reply.Tasks)
}

// mergeReplies combines replies into one, in order. Arrays present in more
// than one reply, such as tasks and SOCKS data, are concatenated; for any
// other field the later reply's value wins. A reply that is not a JSON object
// carries nothing to merge.
func mergeReplies(replies [][]byte) []byte {
	if len(replies) == 1 {
		return replies[0]
	}
	type field struct {
		value json.RawMessage
		items []json.RawMessage
		array bool
	}
	merged := map[string]*field{}
	var objects [][]byte
	for _, reply := range replies {
		var fields map[string]json.RawMessage
		if json.Unmarshal(reply, &fields) != nil || fields == nil {
			continue
		}
		objects = append(objects, reply)
		for key, value := range fields {
			if string(value) == "null" {
				continue
			}
			var items []json.RawMessage
			array := value[0] == '[' && json.Unmarshal(value, &items) == nil
			if previous, ok := merged[key]; ok && previous.array && array {
				previous.items = append(previous.items, items...)
			} else {
				merged[key] = &field{value: value, items: items, array: array}
			}
		}
	}
	if len(objects) < 2 {
		if len(objects) == 1 {
			return objects[0]
		}
		return replies[len(replies)-1]
	}
	fields := make(map[string]json.RawMessage, len(merged))
	for key, f := range merged {
		fields[key] = f.value
		if f.array {
			items, err := encodeJSON(f.items)
			if err != nil {
				return replies[len(replies)-1]
			}
			fields[key] = items
		}
	}
	reply, err := encodeJSON(fields)
	if err != nil {
		return replies[len(replies)-1]
	}
	return reply
}

// encodeJSON encodes value compactly and without escaping HTML characters, so
// re-encoding a message never makes it longer.
func encodeJSON(value interface{}) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

func encodeFrame(route string, body []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(append([]byte(route), body...)))
}

func decodeFrame(frame []byte, route string) ([]byte, error) {
	// The library limit covers the encoded CBOR message, before Mythic adds
	// its UUID and base64 envelope. Bound allocation before decoding, then
	// check the exact decoded size because base64 padding rounds up.
	if len(frame) > base64.StdEncoding.EncodedLen(beaconcrypt.MaxMessageSize+36) {
		return nil, errors.New("response exceeds Beaconcrypt message limit")
	}
	body, err := base64.StdEncoding.DecodeString(string(frame))
	if err != nil || len(body) <= 36 || len(body)-36 > beaconcrypt.MaxMessageSize || string(body[:36]) != route {
		return nil, errors.New("invalid response frame or route UUID")
	}
	return body[36:], nil
}

func canonicalUUID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed.String() == value
}
