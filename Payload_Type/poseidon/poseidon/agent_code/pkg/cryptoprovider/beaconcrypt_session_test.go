//go:build beaconcrypt && (linux || darwin) && (amd64 || arm64)

package cryptoprovider

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	beaconcrypt "github.com/0xd6cb6d73/beaconcrypt/go"
	"github.com/google/uuid"
)

type fakeClient struct {
	claims                       []byte
	encrypts, decrypts, initials int
	closed                       bool
	decryptError                 error
	// initialError makes the staging response fail authentication.
	initialError error
	// encryptOutcome and encryptError override a successful send when set.
	encryptOutcome *beaconcrypt.SendResult
	encryptError   error
}

func (c *fakeClient) GenerateRegistration() ([]byte, error) { return []byte("registration"), nil }
func (c *fakeClient) ProcessInitialMessage([]byte) ([]byte, error) {
	c.initials++
	if c.initialError != nil {
		return nil, c.initialError
	}
	return c.claims, nil
}
func (c *fakeClient) EncryptToServerOutcome(body []byte) (*beaconcrypt.SendResult, error) {
	c.encrypts++
	if c.encryptOutcome != nil || c.encryptError != nil {
		return c.encryptOutcome, c.encryptError
	}
	// Like real ciphertexts, no two are the same.
	return &beaconcrypt.SendResult{Outcome: beaconcrypt.SendSent, Data: append([]byte(fmt.Sprintf("encrypted %d:", c.encrypts)), body...), Seq: uint64(c.encrypts)}, nil
}
func (c *fakeClient) DecryptServerMessage(body []byte) ([]byte, error) {
	c.decrypts++
	return body, c.decryptError
}
func (c *fakeClient) Close() { c.closed = true }

func fakeSession(t *testing.T) (*beaconcryptSession, *fakeClient) {
	t.Helper()
	native := &fakeClient{}
	session, err := newBeaconcryptSession(func() (beaconcryptClient, error) { return native, nil }, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	return session, native
}

func stagingReply(t *testing.T, s *beaconcryptSession, native *fakeClient, mutate func(map[string]interface{})) []byte {
	t.Helper()
	claims := map[string]interface{}{"action": "staging", "status": "success", "uuid": uuid.NewString(), "session_id": s.sessionID}
	native.claims, _ = json.Marshal(claims)
	if mutate != nil {
		mutate(claims)
	}
	claims["data"] = []byte("authenticated initial response")
	outer, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return encodeFrame(s.payload, outer)
}

func readySession(t *testing.T) (*beaconcryptSession, *fakeClient) {
	t.Helper()
	s, native := fakeSession(t)
	reply := stagingReply(t, s, native, nil)
	if err := s.Register(func([]byte) ([]byte, error) { return reply, nil }); err != nil {
		t.Fatal(err)
	}
	s.callback = uuid.NewString()
	return s, native
}

func TestRegistrationRetainsFrameAcrossLostResponse(t *testing.T) {
	s, native := fakeSession(t)
	reply := stagingReply(t, s, native, nil)
	var original []byte
	if err := s.Register(func(frame []byte) ([]byte, error) {
		original = append([]byte(nil), frame...)
		return nil, errors.New("lost response")
	}); err == nil {
		t.Fatal("transport failure was ignored")
	}
	if err := s.Register(func(frame []byte) ([]byte, error) {
		if !bytes.Equal(frame, original) {
			t.Fatal("registration request changed after transport failure")
		}
		return reply, nil
	}); err != nil {
		t.Fatal(err)
	}
	if native.initials != 1 || s.stage == "" {
		t.Fatal("registration did not authenticate exactly once")
	}
}

func TestRegistrationTakesStageFromAuthenticatedClaims(t *testing.T) {
	s, native := fakeSession(t)
	outerStage := uuid.NewString()
	reply := stagingReply(t, s, native, func(claims map[string]interface{}) { claims["uuid"] = outerStage })
	var authenticated struct {
		UUID string `json:"uuid"`
	}
	if err := json.Unmarshal(native.claims, &authenticated); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(func([]byte) ([]byte, error) { return reply, nil }); err != nil {
		t.Fatalf("a changed outer stage UUID ended registration: %v", err)
	}
	if s.stage != authenticated.UUID || s.stage == outerStage || s.Failed() {
		t.Fatal("the stage was not taken from the authenticated claims")
	}
}

func TestUnauthenticatedStagingResponseStartsANewRegistration(t *testing.T) {
	s, clients, _ := renewingSession(t)
	firstSession := s.sessionID
	var first []byte
	(*clients)[0].initialError = errors.New("cryptographic operation failed")
	reply := stagingReply(t, s, (*clients)[0], nil)
	if err := s.Register(func(frame []byte) ([]byte, error) {
		first = append([]byte(nil), frame...)
		return reply, nil
	}); err == nil {
		t.Fatal("a staging response that failed authentication was accepted")
	}
	if s.Failed() || s.stage != "" || len(*clients) != 2 || !(*clients)[0].closed || s.sessionID == firstSession {
		t.Fatal("a failed authentication did not start a fresh registration")
	}
	reply = stagingReply(t, s, (*clients)[1], nil)
	if err := s.Register(func(frame []byte) ([]byte, error) {
		if bytes.Equal(frame, first) {
			t.Fatal("the consumed registration was sent again")
		}
		return reply, nil
	}); err != nil || s.stage == "" {
		t.Fatalf("the fresh registration did not complete: %v", err)
	}
}

func TestExchangeRetriesCiphertextAndRejectsReplacement(t *testing.T) {
	s, native := readySession(t)
	var sent []byte
	plaintext := []byte("first application request")
	if _, err := s.Exchange(plaintext, func(frame []byte) ([]byte, error) {
		sent = append([]byte(nil), frame...)
		return nil, errors.New("HTTP reply lost")
	}); err == nil {
		t.Fatal("transport failure was ignored")
	}
	if _, err := s.Exchange([]byte("replacement"), func([]byte) ([]byte, error) {
		t.Fatal("replacement reached transport")
		return nil, nil
	}); err == nil {
		t.Fatal("outstanding ciphertext was replaced")
	}
	response := []byte("authenticated response")
	reply, err := s.Exchange(plaintext, func(frame []byte) ([]byte, error) {
		if !bytes.Equal(frame, sent) {
			t.Fatal("HTTP retry advanced the client ratchet")
		}
		return encodeFrame(s.callback, response), nil
	})
	if err != nil || !bytes.Equal(reply, response) || native.encrypts != 1 || native.decrypts != 1 {
		t.Fatalf("retry failed: encrypts=%d decrypts=%d err=%v", native.encrypts, native.decrypts, err)
	}
}

func TestCheckinRetainsOriginalSnapshotAndValidatesCallback(t *testing.T) {
	s, native := fakeSession(t)
	staging := stagingReply(t, s, native, nil)
	if err := s.Register(func([]byte) ([]byte, error) { return staging, nil }); err != nil {
		t.Fatal(err)
	}
	var original []byte
	if _, _, err := s.CheckIn([]byte("first host snapshot"), func(frame []byte) ([]byte, error) {
		original = append([]byte(nil), frame...)
		return nil, errors.New("lost checkin response")
	}); err == nil {
		t.Fatal("transport failure was ignored")
	}
	callback := uuid.NewString()
	body := []byte(`{"action":"checkin","status":"success","id":"` + callback + `"}`)
	if _, id, err := s.CheckIn([]byte("new host snapshot"), func(frame []byte) ([]byte, error) {
		if !bytes.Equal(frame, original) {
			t.Fatal("checkin retry encrypted a different host snapshot")
		}
		return encodeFrame(s.stage, body), nil
	}); err != nil || id != callback {
		t.Fatalf("checkin retry failed: id=%q err=%v", id, err)
	}
	if _, _, err := s.CheckIn(nil, func([]byte) ([]byte, error) {
		t.Fatal("cached checkin was transmitted again")
		return nil, nil
	}); err != nil || native.encrypts != 1 {
		t.Fatal("checkin was not cached")
	}
}

func TestFrameValidationPrecedesNativeDecrypt(t *testing.T) {
	s, native := readySession(t)
	message := []byte("request")
	var original []byte
	if _, err := s.Exchange(message, func(frame []byte) ([]byte, error) {
		original = append([]byte(nil), frame...)
		return encodeFrame(uuid.NewString(), []byte("ciphertext")), nil
	}); err == nil || native.decrypts != 0 {
		t.Fatal("wrong route reached the native decrypt operation")
	}
	native.decryptError = beaconcrypt.ErrCrypto
	if _, err := s.Exchange(message, func([]byte) ([]byte, error) {
		return encodeFrame(s.callback, []byte("ciphertext")), nil
	}); err == nil || s.Failed() || native.closed {
		t.Fatal("rejected ciphertext retired the session or was accepted")
	}
	native.decryptError = nil
	response := []byte("authenticated response")
	if reply, err := s.Exchange(message, func(frame []byte) ([]byte, error) {
		if !bytes.Equal(frame, original) {
			t.Fatal("rejected reply replaced the pending ciphertext")
		}
		return encodeFrame(s.callback, response), nil
	}); err != nil || !bytes.Equal(reply, response) || native.encrypts != 1 || native.decrypts != 2 {
		t.Fatalf("valid reply could not complete the retained exchange: %v", err)
	}
}

func TestCompleteExchangesAreSerialized(t *testing.T) {
	s, native := readySession(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Exchange([]byte("message"), func([]byte) ([]byte, error) {
				return encodeFrame(s.callback, []byte("response")), nil
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if native.encrypts != 20 || native.decrypts != 20 {
		t.Fatal("concurrent requests did not each complete a single exchange")
	}
}

func TestResumeCompletesInterruptedPollBeforeNewMessage(t *testing.T) {
	s, native := readySession(t)
	var original []byte
	if _, err := s.Exchange([]byte("poll with queued task output"), func(frame []byte) ([]byte, error) {
		original = append([]byte(nil), frame...)
		return nil, errors.New("profile stopped during HTTP request")
	}); err == nil {
		t.Fatal("interrupted transport was ignored")
	}
	response := []byte("pending tasking")
	reply, err := s.Resume(func(frame []byte) ([]byte, error) {
		if !bytes.Equal(frame, original) {
			t.Fatal("restarted profile replaced interrupted poll")
		}
		return encodeFrame(s.callback, response), nil
	})
	if err != nil || !bytes.Equal(reply, response) || native.encrypts != 1 || native.decrypts != 1 {
		t.Fatalf("resume failed: %v", err)
	}
	if reply, err := s.Resume(func([]byte) ([]byte, error) {
		t.Fatal("completed exchange was resumed again")
		return nil, nil
	}); err != nil || reply != nil {
		t.Fatalf("idle resume failed: %v", err)
	}
	if _, err := s.Exchange([]byte("next newly collected poll"), func([]byte) ([]byte, error) {
		return encodeFrame(s.callback, []byte("next reply")), nil
	}); err != nil || native.encrypts != 2 {
		t.Fatal("new messages could not follow resumed exchange")
	}
}

// fakeMythic answers application requests the way Mythic does. A new
// get_tasking request takes up to tasking_size queued tasks, or all of them
// when it is negative; every reply takes the next queued SOCKS message and
// echoes the request's responses. An identical retry gets the saved reply.
type fakeMythic struct {
	t        *testing.T
	s        *beaconcryptSession
	tasks    []string
	socks    []string
	requests []map[string]interface{}
	saved    map[string][]byte
	// lose drops the reply to these new requests, counted from 1, after
	// Mythic has processed them. down fails every request before it arrives.
	lose map[int]bool
	down bool
}

func newFakeMythic(t *testing.T, s *beaconcryptSession, tasks ...string) *fakeMythic {
	return &fakeMythic{t: t, s: s, tasks: tasks, saved: map[string][]byte{}, lose: map[int]bool{}}
}

func (m *fakeMythic) send(frame []byte) ([]byte, error) {
	if m.down {
		return nil, errors.New("connection refused")
	}
	if reply, ok := m.saved[string(frame)]; ok {
		return reply, nil
	}
	var request map[string]interface{}
	if err := json.Unmarshal(fakePlaintext(m.t, m.s, frame), &request); err != nil {
		m.t.Fatal(err)
	}
	m.requests = append(m.requests, request)
	reply := map[string]interface{}{"action": request["action"]}
	if request["action"] == "get_tasking" {
		size, _ := request["tasking_size"].(float64)
		count := len(m.tasks)
		if size >= 0 && int(size) < count {
			count = int(size)
		}
		tasks := []map[string]string{}
		for _, id := range m.tasks[:count] {
			tasks = append(tasks, map[string]string{"id": id, "command": "pwd", "parameters": ""})
		}
		m.tasks = m.tasks[count:]
		reply["tasks"] = tasks
	}
	if len(m.socks) > 0 {
		reply["socks"] = []string{m.socks[0]}
		m.socks = m.socks[1:]
	}
	if responses, ok := request["responses"]; ok {
		reply["responses"] = responses
	}
	plaintext, err := json.Marshal(reply)
	if err != nil {
		m.t.Fatal(err)
	}
	m.saved[string(frame)] = encodeFrame(m.s.callback, plaintext)
	if m.lose[len(m.requests)] {
		return nil, errors.New("HTTP reply lost")
	}
	return m.saved[string(frame)], nil
}

// fakePlaintext returns the plaintext inside a fake client's request frame.
func fakePlaintext(t *testing.T, s *beaconcryptSession, frame []byte) []byte {
	t.Helper()
	body, err := decodeFrame(frame, s.callback)
	if err != nil {
		t.Fatal(err)
	}
	_, plaintext, found := bytes.Cut(body, []byte(":"))
	if !found || !bytes.HasPrefix(body, []byte("encrypted ")) {
		t.Fatalf("not a fake ciphertext: %q", body)
	}
	return plaintext
}

// taskingSizes lists the tasking_size of each request Mythic processed.
func (m *fakeMythic) taskingSizes() []interface{} {
	sizes := []interface{}{}
	for _, request := range m.requests {
		sizes = append(sizes, request["tasking_size"])
	}
	return sizes
}

type mergedReply struct {
	Action string `json:"action"`
	Tasks  []struct {
		ID string `json:"id"`
	} `json:"tasks"`
	Socks     []string      `json:"socks"`
	Responses []interface{} `json:"responses"`
}

func parseReply(t *testing.T, reply []byte) (mergedReply, []string) {
	t.Helper()
	var parsed mergedReply
	if err := json.Unmarshal(reply, &parsed); err != nil {
		t.Fatalf("reply %q: %v", reply, err)
	}
	ids := []string{}
	for _, task := range parsed.Tasks {
		ids = append(ids, task.ID)
	}
	return parsed, ids
}

const poll = `{"action":"get_tasking","responses":[{"task_id":"done","user_output":"<b>&</b>"}],"tasking_size":-1}`

func TestPollFetchesEveryQueuedTaskOneAtATime(t *testing.T) {
	s, _ := readySession(t)
	mythic := newFakeMythic(t, s, "one", "two", "three")
	mythic.socks = []string{"socks-a", "socks-b"}
	reply, err := s.Exchange([]byte(poll), mythic.send)
	if err != nil {
		t.Fatal(err)
	}
	parsed, ids := parseReply(t, reply)
	if fmt.Sprint(ids) != "[one two three]" || fmt.Sprint(parsed.Socks) != "[socks-a socks-b]" || len(parsed.Responses) != 1 || parsed.Action != "get_tasking" {
		t.Fatalf("merged reply lost or reordered content: %s", reply)
	}
	if fmt.Sprint(mythic.taskingSizes()) != "[1 1 1 1]" {
		t.Fatalf("requests asked for %v tasks", mythic.taskingSizes())
	}
	if len(mythic.requests[0]["responses"].([]interface{})) != 1 {
		t.Fatal("the poll's own content was not sent")
	}
	for _, request := range mythic.requests[1:] {
		if request["get_delegate_tasks"] != false || request["responses"] != nil {
			t.Fatalf("a follow-up carried more than a task request: %v", request)
		}
	}
	if s.pending != nil || s.carried != nil {
		t.Fatal("a completed poll left state behind")
	}
}

func TestTaskingRequestChangesOnlyTheTaskingSize(t *testing.T) {
	request, more := taskingRequest([]byte(poll))
	want := `{"action":"get_tasking","responses":[{"task_id":"done","user_output":"<b>&</b>"}],"tasking_size":1}`
	if string(request) != want || more != -1 {
		t.Fatalf("rewritten poll %s, %d more", request, more)
	}
	for _, unchanged := range []string{
		`{"action":"get_tasking","tasking_size":1}`,
		`{"action":"get_tasking","tasking_size":0}`,
		`{"action":"get_tasking"}`,
		`{"action":"get_tasking","tasking_size":"all"}`,
		`{"action":"post_response","tasking_size":-1}`,
		`not json`,
	} {
		if request, more := taskingRequest([]byte(unchanged)); string(request) != unchanged || more != 0 {
			t.Fatalf("%s was changed to %s with %d more", unchanged, request, more)
		}
	}
	if _, more := taskingRequest([]byte(`{"action":"get_tasking","tasking_size":3}`)); more != 2 {
		t.Fatalf("a poll for three tasks fetches %d more", more)
	}
}

func TestPollHonorsItsTaskingSize(t *testing.T) {
	s, _ := readySession(t)
	mythic := newFakeMythic(t, s, "one", "two", "three")
	reply, err := s.Exchange([]byte(`{"action":"get_tasking","tasking_size":2}`), mythic.send)
	if _, ids := parseReply(t, reply); err != nil || fmt.Sprint(ids) != "[one two]" || len(mythic.requests) != 2 {
		t.Fatalf("a poll for two tasks got %v in %d requests: %v", ids, len(mythic.requests), err)
	}
	plaintext := []byte(`{"action":"get_tasking","tasking_size":1}`)
	reply, err = s.Exchange(plaintext, func(frame []byte) ([]byte, error) {
		if !bytes.Equal(fakePlaintext(t, s, frame), plaintext) {
			t.Fatal("a poll for one task was changed")
		}
		return mythic.send(frame)
	})
	if _, ids := parseReply(t, reply); err != nil || fmt.Sprint(ids) != "[three]" || len(mythic.requests) != 3 {
		t.Fatalf("a poll for one task fetched more: %v", err)
	}
}

func TestOtherMessagesFetchNothingMore(t *testing.T) {
	s, _ := readySession(t)
	mythic := newFakeMythic(t, s, "one")
	if _, err := s.Exchange([]byte(`{"action":"post_response","responses":[]}`), mythic.send); err != nil || len(mythic.requests) != 1 || len(mythic.tasks) != 1 {
		t.Fatalf("a post_response fetched tasks: %v", err)
	}
}

func TestPollStopsFetchingAfterAFrameOfReplies(t *testing.T) {
	s, _ := readySession(t)
	s.fetchLimit = 200
	mythic := newFakeMythic(t, s, "one", "two", "three", "four", "five")
	reply, err := s.Exchange([]byte(`{"action":"get_tasking","tasking_size":-1}`), mythic.send)
	_, ids := parseReply(t, reply)
	if err != nil || len(ids) < 2 || len(ids) == 5 || len(mythic.tasks) != 5-len(ids) {
		t.Fatalf("got %v, left %v: %v", ids, mythic.tasks, err)
	}
	reply, err = s.Exchange([]byte(`{"action":"get_tasking","tasking_size":-1}`), mythic.send)
	if _, rest := parseReply(t, reply); err != nil || fmt.Sprint(append(ids, rest...)) != "[one two three four five]" {
		t.Fatalf("the next poll did not fetch the rest: %v %v", rest, err)
	}
}

func TestInterruptedFollowUpDeliversTasksAndFinishesFirst(t *testing.T) {
	s, native := readySession(t)
	mythic := newFakeMythic(t, s, "one", "two", "three")
	mythic.lose[3] = true
	reply, err := s.Exchange([]byte(poll), mythic.send)
	if _, ids := parseReply(t, reply); err != nil || fmt.Sprint(ids) != "[one two]" {
		t.Fatalf("tasks already received were not delivered: %v %v", ids, err)
	}
	if s.pending == nil || !s.pending.followUp {
		t.Fatal("the interrupted follow-up was not kept")
	}
	lost := s.pending.frame
	mythic.tasks = append(mythic.tasks, "four")
	encrypts := native.encrypts
	mythic.down = true
	next := []byte(`{"action":"get_tasking","responses":[{"task_id":"one"}],"tasking_size":-1}`)
	if _, err := s.Exchange(next, mythic.send); err == nil || native.encrypts != encrypts {
		t.Fatal("the next poll was encrypted before the follow-up finished")
	}
	mythic.down = false
	var frames [][]byte
	reply, err = s.Exchange(next, func(frame []byte) ([]byte, error) {
		frames = append(frames, append([]byte(nil), frame...))
		return mythic.send(frame)
	})
	if _, ids := parseReply(t, reply); err != nil || fmt.Sprint(ids) != "[three four]" {
		t.Fatalf("got %v: %v", ids, err)
	}
	if !bytes.Equal(frames[0], lost) {
		t.Fatal("the follow-up was not finished with its own frame")
	}
}

func TestFollowUpTasksSurviveAFailedPoll(t *testing.T) {
	s, _ := readySession(t)
	mythic := newFakeMythic(t, s, "one", "two")
	mythic.lose[2] = true
	if _, err := s.Exchange([]byte(poll), mythic.send); err != nil {
		t.Fatal(err)
	}
	next := []byte(`{"action":"get_tasking","tasking_size":-1}`)
	mythic.lose[3] = true
	if _, err := s.Exchange(next, mythic.send); err == nil || len(s.carried) != 1 {
		t.Fatalf("a lost poll reply was accepted, or the finished follow-up was dropped: %v", err)
	}
	reply, err := s.Exchange(next, mythic.send)
	if _, ids := parseReply(t, reply); err != nil || fmt.Sprint(ids) != "[two]" || s.carried != nil {
		t.Fatalf("the follow-up's task did not arrive with the next reply: %v %v", ids, err)
	}
}

func TestResumeFinishesFollowUpsAndInterruptedPolls(t *testing.T) {
	s, _ := readySession(t)
	mythic := newFakeMythic(t, s, "one", "two", "three")
	mythic.lose[2] = true
	if _, err := s.Exchange([]byte(poll), mythic.send); err != nil {
		t.Fatal(err)
	}
	reply, err := s.Resume(mythic.send)
	if _, ids := parseReply(t, reply); err != nil || fmt.Sprint(ids) != "[two]" || s.pending != nil {
		t.Fatalf("resume did not finish the follow-up: %v %v", ids, err)
	}
	if reply, err := s.Resume(mythic.send); reply != nil || err != nil {
		t.Fatal("an idle resume returned something")
	}
	mythic.down = true
	if _, err := s.Exchange([]byte(poll), mythic.send); err == nil {
		t.Fatal("a failed poll was accepted")
	}
	mythic.down = false
	mythic.tasks = append(mythic.tasks, "four")
	reply, err = s.Resume(mythic.send)
	if _, ids := parseReply(t, reply); err != nil || fmt.Sprint(ids) != "[three four]" {
		t.Fatalf("a resumed poll did not fetch every task: %v %v", ids, err)
	}
}

func TestMergeKeepsOrderAndLaterScalars(t *testing.T) {
	merged := mergeReplies([][]byte{
		[]byte(`{"action":"get_tasking","tasks":[{"id":"a"}],"socks":[1],"status":"first"}`),
		[]byte(`not an object`),
		[]byte(`{"action":"get_tasking","tasks":[{"id":"b"}],"rpfwd":[2],"socks":null,"status":"second"}`),
		[]byte(`{"tasks":[],"socks":[3]}`),
	})
	var parsed map[string]interface{}
	if err := json.Unmarshal(merged, &parsed); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(parsed["tasks"]) != "[map[id:a] map[id:b]]" || fmt.Sprint(parsed["socks"]) != "[1 3]" || fmt.Sprint(parsed["rpfwd"]) != "[2]" || parsed["status"] != "second" {
		t.Fatalf("merged %s", merged)
	}
	single := []byte(`{"tasks" : [ ] }`)
	if !bytes.Equal(mergeReplies([][]byte{single}), single) {
		t.Fatal("a single reply was re-encoded")
	}
}

func TestPushWriteRetryRetainsCiphertextAndAcceptsUnsolicitedTasks(t *testing.T) {
	s, native := readySession(t)
	var firstFrame []byte
	plaintext := []byte("task output")
	if err := s.SendPush(plaintext, func(frame []byte) error {
		firstFrame = append([]byte(nil), frame...)
		return errors.New("partial TCP write")
	}); err == nil {
		t.Fatal("failed TCP write was ignored")
	}
	if err := s.SendPush([]byte("replacement"), func([]byte) error {
		t.Fatal("replacement reached transport")
		return nil
	}); err == nil {
		t.Fatal("outstanding push message was replaced")
	}
	// Incoming task pushes are independent of outbound transport delivery.
	unsolicited := []byte("unsolicited tasks")
	if body, err := s.ReceivePush(encodeFrame(s.callback, unsolicited)); err != nil || !bytes.Equal(body, unsolicited) {
		t.Fatalf("unsolicited task message rejected: %v", err)
	}
	if err := s.SendPush(plaintext, func(frame []byte) error {
		if !bytes.Equal(frame, firstFrame) {
			t.Fatal("TCP retry advanced the client ratchet")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SendPush([]byte("next output"), func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if native.encrypts != 2 || native.decrypts != 1 {
		t.Fatalf("push operations changed ratchets incorrectly: encrypts=%d decrypts=%d", native.encrypts, native.decrypts)
	}
}

func TestPushMessagesRequireCheckinAndAuthenticateRoutes(t *testing.T) {
	s, native := fakeSession(t)
	if err := s.SendPush([]byte("output"), func([]byte) error { return nil }); err == nil || native.encrypts != 0 {
		t.Fatal("push message encrypted before checkin")
	}
	if _, err := s.ReceivePush(encodeFrame(uuid.NewString(), []byte("tasks"))); err == nil || native.decrypts != 0 {
		t.Fatal("push message decrypted before checkin")
	}
	s, native = readySession(t)
	if _, err := s.ReceivePush(encodeFrame(uuid.NewString(), []byte("tasks"))); err == nil || native.decrypts != 0 {
		t.Fatal("wrong callback route reached native decryption")
	}
	native.decryptError = beaconcrypt.ErrCrypto
	if _, err := s.ReceivePush(encodeFrame(s.callback, []byte("tasks"))); err == nil || s.Failed() || native.closed {
		t.Fatal("rejected push ciphertext retired the session or was accepted")
	}
	native.decryptError = nil
	tasks := []byte("authenticated tasks")
	if body, err := s.ReceivePush(encodeFrame(s.callback, tasks)); err != nil || !bytes.Equal(body, tasks) || native.decrypts != 2 {
		t.Fatalf("valid task push could not follow rejected ciphertext: %v", err)
	}
}

func TestReceiveFaultsRetireSession(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "closed handle", err: beaconcrypt.ErrClosed},
		{name: "WASM runtime failure", err: fmt.Errorf("%w: WASM call failed", beaconcrypt.ErrCrypto)},
		{name: "unexpected failure", err: errors.New("unexpected receive failure")},
	} {
		for _, push := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/push=%t", test.name, push), func(t *testing.T) {
				s, native := readySession(t)
				native.decryptError = test.err
				frame := encodeFrame(s.callback, []byte("ciphertext"))
				var err error
				if push {
					_, err = s.ReceivePush(frame)
				} else {
					_, err = s.Exchange([]byte("request"), func([]byte) ([]byte, error) { return frame, nil })
				}
				if !errors.Is(err, test.err) || !s.Failed() || !native.closed {
					t.Fatalf("receive fault did not retire the session: %v", err)
				}
				decrypts := native.decrypts
				if _, err := s.ReceivePush(frame); err == nil || native.decrypts != decrypts {
					t.Fatal("terminal session attempted another receive")
				}
			})
		}
	}
}

func TestPushStartupRetriesItsOwnFrameWithoutReplacingPendingOutput(t *testing.T) {
	s, native := readySession(t)
	announcement := []byte("identify callback route")
	var initial []byte
	if err := s.StartPush(announcement, func(frame []byte) error {
		initial = append([]byte(nil), frame...)
		return errors.New("startup partial write")
	}); err == nil {
		t.Fatal("failed startup write was ignored")
	}
	if err := s.StartPush(announcement, func(frame []byte) error {
		if !bytes.Equal(frame, initial) {
			t.Fatal("startup retry replaced retained ciphertext")
		}
		return nil
	}); err != nil || native.encrypts != 1 {
		t.Fatalf("startup retry failed: encrypts=%d error=%v", native.encrypts, err)
	}
	output := []byte("queued task output")
	if err := s.SendPush(output, func([]byte) error { return errors.New("output partial write") }); err == nil {
		t.Fatal("failed output write was ignored")
	}
	if err := s.StartPush(announcement, func([]byte) error {
		t.Fatal("startup replaced retained task output")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SendPush(output, func([]byte) error { return nil }); err != nil || native.encrypts != 2 {
		t.Fatalf("original output sender could not resume: encrypts=%d error=%v", native.encrypts, err)
	}
}

func TestBeaconcryptFrameSizeLimitBeforeDecrypt(t *testing.T) {
	for _, test := range []struct {
		name      string
		size      int
		wantError bool
	}{
		{name: "maximum encoded CBOR", size: beaconcrypt.MaxMessageSize},
		{name: "one byte over with same base64 length", size: beaconcrypt.MaxMessageSize + 1, wantError: true},
		{name: "oversized base64 envelope", size: beaconcrypt.MaxMessageSize + 2, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			session, client := readySession(t)
			defer session.Close()
			body, err := session.ReceivePush(encodeFrame(session.callback, make([]byte, test.size)))
			if (err != nil) != test.wantError {
				t.Fatalf("CBOR size %d: err=%v", test.size, err)
			}
			if test.wantError {
				if client.decrypts != 0 || session.Failed() {
					t.Fatal("oversized frame reached decryption or retired the session")
				}
			} else if len(body) != test.size || client.decrypts != 1 {
				t.Fatalf("maximum frame was truncated or skipped: size=%d decrypts=%d", len(body), client.decrypts)
			}
		})
	}
}

func TestOversizedPlaintextIsRejectedWithoutEndingTheSession(t *testing.T) {
	s, native := readySession(t)
	if s.MaxPlaintext() != beaconcrypt.MaxMessageSize-106 {
		t.Fatalf("unexpected plaintext limit %d", s.MaxPlaintext())
	}
	oversized := make([]byte, s.MaxPlaintext()+1)
	sent := 0
	send := func([]byte) ([]byte, error) { sent++; return nil, errors.New("must not send") }
	if _, err := s.Exchange(oversized, send); !errors.Is(err, ErrMessageRejected) {
		t.Fatalf("oversized exchange error = %v", err)
	}
	if err := s.SendPush(oversized, func([]byte) error { sent++; return nil }); !errors.Is(err, ErrMessageRejected) {
		t.Fatalf("oversized push error = %v", err)
	}
	if err := s.StartPush(oversized, func([]byte) error { sent++; return nil }); !errors.Is(err, ErrMessageRejected) {
		t.Fatalf("oversized announcement error = %v", err)
	}
	if s.Failed() || native.closed || s.pending != nil || native.encrypts != 0 || sent != 0 {
		t.Fatalf("oversized plaintext changed the session: failed=%v closed=%v pending=%v encrypts=%d sent=%d", s.Failed(), native.closed, s.pending != nil, native.encrypts, sent)
	}
	response := []byte(`{"action":"get_tasking"}`)
	reply, err := s.Exchange([]byte("next message"), func(frame []byte) ([]byte, error) { return encodeFrame(s.callback, response), nil })
	if err != nil || !bytes.Equal(reply, response) {
		t.Fatalf("session unusable after rejection: %v", err)
	}
}

func TestLibraryRejectionIsNotTerminalButOtherSendFailuresAre(t *testing.T) {
	s, native := readySession(t)
	native.encryptOutcome = &beaconcrypt.SendResult{Outcome: beaconcrypt.SendRejected}
	if _, err := s.Exchange([]byte("refused"), func([]byte) ([]byte, error) { return nil, errors.New("must not send") }); !errors.Is(err, ErrMessageRejected) || s.Failed() || s.pending != nil {
		t.Fatalf("rejection: err=%v failed=%v pending=%v", err, s.Failed(), s.pending != nil)
	}
	for name, configure := range map[string]func(*fakeClient){
		"error": func(c *fakeClient) { c.encryptOutcome, c.encryptError = nil, beaconcrypt.ErrCrypto },
		"consumed": func(c *fakeClient) {
			c.encryptOutcome, c.encryptError = &beaconcrypt.SendResult{Outcome: beaconcrypt.SendConsumedWithoutOutput}, nil
		},
		"empty": func(c *fakeClient) {
			c.encryptOutcome, c.encryptError = &beaconcrypt.SendResult{Outcome: beaconcrypt.SendSent}, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, native := readySession(t)
			configure(native)
			if _, err := s.Exchange([]byte("message"), func([]byte) ([]byte, error) { return nil, errors.New("must not send") }); err == nil || errors.Is(err, ErrMessageRejected) || !s.Failed() || !native.closed {
				t.Fatalf("err=%v failed=%v closed=%v", err, s.Failed(), native.closed)
			}
		})
	}
}

// renewingSession hands out a new fake client for each fresh start and runs on
// a controlled clock.
func renewingSession(t *testing.T) (*beaconcryptSession, *[]*fakeClient, *time.Time) {
	t.Helper()
	clients := &[]*fakeClient{}
	clock := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	s, err := newBeaconcryptSession(func() (beaconcryptClient, error) {
		native := &fakeClient{}
		*clients = append(*clients, native)
		return native, nil
	}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return clock }
	return s, clients, &clock
}

func failRegistration(t *testing.T, s *beaconcryptSession) []byte {
	t.Helper()
	var sent []byte
	if err := s.Register(func(frame []byte) ([]byte, error) {
		sent = append([]byte(nil), frame...)
		return nil, errors.New("registration refused")
	}); err == nil {
		t.Fatal("failed registration was accepted")
	}
	return sent
}

func TestRegistrationRenewsAfterRepeatedFailuresOverTime(t *testing.T) {
	s, clients, clock := renewingSession(t)
	first, firstSession := failRegistration(t, s), s.sessionID
	// Retries within the window, or too few of them, resend the same frame.
	*clock = clock.Add(time.Minute)
	if again := failRegistration(t, s); !bytes.Equal(again, first) {
		t.Fatal("registration changed before the renewal window")
	}
	*clock = clock.Add(59 * time.Second)
	if again := failRegistration(t, s); !bytes.Equal(again, first) {
		t.Fatal("registration changed after too short a window")
	}
	if again := failRegistration(t, s); !bytes.Equal(again, first) || len(*clients) != 1 {
		t.Fatal("registration renewed before the window passed")
	}
	*clock = clock.Add(time.Second)
	renewed := failRegistration(t, s)
	if bytes.Equal(renewed, first) || s.sessionID == firstSession || len(*clients) != 2 || !(*clients)[0].closed || (*clients)[1].closed {
		t.Fatal("registration did not start again with a fresh client and session")
	}
	if s.Failed() {
		t.Fatal("renewal ended the session")
	}
	// The new registration has its own window.
	if again := failRegistration(t, s); !bytes.Equal(again, renewed) {
		t.Fatal("renewed registration changed at once")
	}
	reply := stagingReply(t, s, (*clients)[1], nil)
	if err := s.Register(func([]byte) ([]byte, error) { return reply, nil }); err != nil || s.stage == "" || s.failures != 0 {
		t.Fatalf("renewed registration did not complete: %v", err)
	}
}

func TestCheckinRenewsRegistrationAfterTenMinutesOfFailures(t *testing.T) {
	s, clients, clock := renewingSession(t)
	// Registration failures do not count toward the check-in window.
	failRegistration(t, s)
	failRegistration(t, s)
	reply := stagingReply(t, s, (*clients)[0], nil)
	if err := s.Register(func([]byte) ([]byte, error) { return reply, nil }); err != nil {
		t.Fatal(err)
	}
	failCheckin := func() {
		t.Helper()
		if _, _, err := s.CheckIn([]byte("host snapshot"), func([]byte) ([]byte, error) { return nil, errors.New("check-in refused") }); err == nil {
			t.Fatal("failed check-in was accepted")
		}
	}
	failCheckin()
	*clock = clock.Add(5 * time.Minute)
	failCheckin()
	*clock = clock.Add(4 * time.Minute)
	failCheckin()
	if s.stage == "" || len(*clients) != 1 {
		t.Fatal("check-in renewed before ten minutes")
	}
	*clock = clock.Add(time.Minute)
	if _, _, err := s.CheckIn([]byte("host snapshot"), func([]byte) ([]byte, error) {
		t.Fatal("check-in was sent after its renewal window")
		return nil, nil
	}); err == nil {
		t.Fatal("renewal was reported as a check-in")
	}
	if s.stage != "" || s.pending != nil || len(*clients) != 2 || !(*clients)[0].closed || s.Failed() {
		t.Fatal("check-in did not start again with a fresh registration")
	}
	if frame := failRegistration(t, s); len(frame) == 0 {
		t.Fatal("no new registration was sent")
	}
}

func TestTerminalFailuresAreNotRenewed(t *testing.T) {
	s, clients, clock := renewingSession(t)
	failRegistration(t, s)
	failRegistration(t, s)
	reply := stagingReply(t, s, (*clients)[0], nil)
	// Authenticated claims for another session are a protocol violation by Mythic.
	(*clients)[0].claims, _ = json.Marshal(map[string]interface{}{"action": "staging", "status": "success", "uuid": uuid.NewString(), "session_id": uuid.NewString()})
	if err := s.Register(func([]byte) ([]byte, error) { return reply, nil }); err == nil || !s.Failed() {
		t.Fatal("invalid authenticated staging claims did not end the session")
	}
	*clock = clock.Add(time.Hour)
	if err := s.Register(func([]byte) ([]byte, error) {
		t.Fatal("a failed session sent a registration")
		return nil, nil
	}); err == nil || len(*clients) != 1 {
		t.Fatal("a failed session started again")
	}
}
