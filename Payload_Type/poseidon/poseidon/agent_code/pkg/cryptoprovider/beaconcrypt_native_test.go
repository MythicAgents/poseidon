//go:build beaconcrypt && (linux || darwin) && (amd64 || arm64)

package cryptoprovider

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	beaconcrypt "github.com/0xd6cb6d73/beaconcrypt/go"
	"github.com/google/uuid"
)

// Provider configuration is checked before a native client is constructed.
func TestNativeClientRejectsInvalidProviderConfiguration(t *testing.T) {
	server, err := beaconcrypt.NewServer(5)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	publicKey, err := server.IdentityPK()
	if err != nil {
		t.Fatal(err)
	}
	mldsaKey, err := server.MLDSAPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	valid := beaconcryptMaterial{Version: 2, ServerKID: "5", ServerPublicKey: publicKey, ServerMLDSAPublicKey: mldsaKey}
	encode := func(material any) string {
		raw, err := json.Marshal(material)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(raw)
	}
	payload := uuid.NewString()
	session, err := New("beaconcrypt", encode(valid), payload)
	if err != nil {
		t.Fatalf("valid version 2 configuration rejected: %v", err)
	}
	session.Close()
	for _, test := range []struct {
		name   string
		change func(*beaconcryptMaterial)
	}{
		{"missing version", func(m *beaconcryptMaterial) { m.Version = 0 }},
		{"unknown version", func(m *beaconcryptMaterial) { m.Version = 3 }},
		{"missing ML-DSA key", func(m *beaconcryptMaterial) { m.ServerMLDSAPublicKey = nil }},
		{"short ML-DSA key", func(m *beaconcryptMaterial) {
			m.ServerMLDSAPublicKey = m.ServerMLDSAPublicKey[:len(m.ServerMLDSAPublicKey)-1]
		}},
		{"long ML-DSA key", func(m *beaconcryptMaterial) { m.ServerMLDSAPublicKey = append(bytes.Clone(m.ServerMLDSAPublicKey), 0) }},
		{"short identity key", func(m *beaconcryptMaterial) { m.ServerPublicKey = m.ServerPublicKey[:31] }},
		{"noncanonical key ID", func(m *beaconcryptMaterial) { m.ServerKID = "05" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			material := valid
			test.change(&material)
			if session, err := New("beaconcrypt", encode(material), payload); err == nil {
				session.Close()
				t.Fatal("invalid configuration accepted")
			}
		})
	}
	// A configuration that omits the ML-DSA field entirely is rejected too.
	withoutMLDSA := encode(map[string]any{"version": 2, "server_kid": "5", "server_public_key": publicKey})
	if session, err := New("beaconcrypt", withoutMLDSA, payload); err == nil {
		session.Close()
		t.Fatal("configuration without an ML-DSA key accepted")
	}
}

// This is a native-library component test. The separate integration harness
// exercises the same agent in a real Mythic/provider deployment.
func TestNativeClientRegistrationAndLostResponseRetry(t *testing.T) {
	server, err := beaconcrypt.NewServer(77)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	publicKey, err := server.IdentityPK()
	if err != nil {
		t.Fatal(err)
	}
	mldsaKey, err := server.MLDSAPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(beaconcryptMaterial{Version: 2, ServerKID: "77", ServerPublicKey: publicKey, ServerMLDSAPublicKey: mldsaKey})
	if err != nil {
		t.Fatal(err)
	}
	payload, stage, callback := uuid.NewString(), uuid.NewString(), uuid.NewString()
	session, err := New("beaconcrypt", base64.StdEncoding.EncodeToString(config), payload)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	cache := make(map[string][]byte)
	var registered bool
	var keyID uint64
	decryptions := 0
	serverRoundTrip := func(frame []byte) ([]byte, error) {
		if reply, ok := cache[string(frame)]; ok {
			return reply, nil
		}
		raw, err := base64.StdEncoding.DecodeString(string(frame))
		if err != nil || len(raw) <= 36 {
			t.Fatalf("invalid client frame: %v", err)
		}
		route, body := string(raw[:36]), raw[36:]
		var response []byte
		if !registered {
			if route != payload {
				t.Fatal("registration was not routed to payload")
			}
			var request struct {
				Action, SessionID string
				Data              []byte
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			_ = json.Unmarshal(fields["action"], &request.Action)
			_ = json.Unmarshal(fields["session_id"], &request.SessionID)
			_ = json.Unmarshal(fields["data"], &request.Data)
			if request.Action != "staging" || request.SessionID == "" {
				t.Fatal("invalid staging message")
			}
			claims, _ := json.Marshal(map[string]string{"action": "staging", "status": "success", "uuid": stage, "session_id": request.SessionID})
			registration, err := server.RegisterBeacon(request.Data, claims)
			if err != nil {
				t.Fatal(err)
			}
			outer, _ := json.Marshal(map[string]interface{}{"action": "staging", "uuid": stage, "session_id": request.SessionID, "data": registration.Serialized})
			response = encodeFrame(payload, outer)
			registered = true
			keyID = registration.KeyID
		} else {
			opened, err := server.DecryptAndUpdate(body)
			if err != nil {
				t.Fatal(err)
			}
			decryptions++
			plaintext := opened.Data
			if route == stage {
				plaintext = []byte(`{"action":"checkin","status":"success","id":"` + callback + `"}`)
			} else if route != callback {
				t.Fatal("application message used unauthenticated callback UUID")
			}
			sealed, err := server.EncryptAndUpdate(opened.KeyID, plaintext)
			if err != nil {
				t.Fatal(err)
			}
			response = encodeFrame(route, sealed.Data)
		}
		cache[string(frame)] = response
		return response, nil
	}
	if err := session.Register(serverRoundTrip); err != nil {
		t.Fatal(err)
	}
	checkin := []byte(`{"action":"checkin"}`)
	var checkinFrame []byte
	if _, _, err := session.CheckIn(checkin, func(frame []byte) ([]byte, error) {
		checkinFrame = bytes.Clone(frame)
		if _, err := serverRoundTrip(frame); err != nil {
			return nil, err
		}
		return encodeFrame(stage, []byte("malformed ciphertext")), nil
	}); err == nil || session.Failed() {
		t.Fatalf("malformed check-in reply retired the session or was accepted: %v", err)
	}
	if _, id, err := session.CheckIn(checkin, func(frame []byte) ([]byte, error) {
		if !bytes.Equal(frame, checkinFrame) {
			t.Fatal("native check-in ciphertext changed after a rejected reply")
		}
		return serverRoundTrip(frame)
	}); err != nil || id != callback {
		t.Fatalf("native checkin failed: %v", err)
	}
	tamperFrame := func(frame []byte) []byte {
		t.Helper()
		raw, err := base64.StdEncoding.DecodeString(string(frame))
		if err != nil || len(raw) <= 36 {
			t.Fatalf("invalid server frame: %v", err)
		}
		raw[len(raw)-1] ^= 1
		return []byte(base64.StdEncoding.EncodeToString(raw))
	}
	plaintext := bytes.Repeat([]byte{0, 255, 128, '\n', '{', '}'}, 12000)
	var lostFrame []byte
	if _, err := session.Exchange(plaintext, func(frame []byte) ([]byte, error) {
		lostFrame = append([]byte(nil), frame...)
		if _, err := serverRoundTrip(frame); err != nil {
			return nil, err
		}
		return nil, errors.New("reply dropped after server committed")
	}); err == nil {
		t.Fatal("lost response was ignored")
	}
	if _, err := session.Exchange(plaintext, func(frame []byte) ([]byte, error) {
		if !bytes.Equal(frame, lostFrame) {
			t.Fatal("native ciphertext changed after lost response")
		}
		reply, err := serverRoundTrip(frame)
		if err != nil {
			return nil, err
		}
		return tamperFrame(reply), nil
	}); err == nil || session.Failed() {
		t.Fatalf("tampered response retired the session or was accepted: %v", err)
	}
	reply, err := session.Exchange(plaintext, func(frame []byte) ([]byte, error) {
		if !bytes.Equal(frame, lostFrame) {
			t.Fatal("native ciphertext changed after lost response")
		}
		return serverRoundTrip(frame)
	})
	if err != nil || !bytes.Equal(reply, plaintext) || decryptions != 2 {
		t.Fatalf("native retry lost bytes or replayed decrypt: count=%d err=%v", decryptions, err)
	}
	if _, err := session.Exchange([]byte("subsequent live message"), serverRoundTrip); err != nil {
		t.Fatalf("native ratchets diverged after retry: %v", err)
	}
	// TCP children receive task pushes independently of outbound messages.
	for round := range 3 {
		tasks := []byte(fmt.Sprintf("unsolicited task %d", round))
		sealed, err := server.EncryptAndUpdate(keyID, tasks)
		if err != nil {
			t.Fatal(err)
		}
		frame := encodeFrame(callback, sealed.Data)
		for _, rejected := range [][]byte{
			encodeFrame(callback, []byte("malformed ciphertext")),
			tamperFrame(frame),
		} {
			if _, err := session.ReceivePush(rejected); err == nil || session.Failed() {
				t.Fatalf("invalid task push retired the session or was accepted: %v", err)
			}
		}
		body, err := session.ReceivePush(frame)
		if err != nil || !bytes.Equal(body, tasks) {
			t.Fatalf("native task push failed: %v", err)
		}
		if _, err := session.ReceivePush(frame); err == nil || session.Failed() {
			t.Fatalf("replayed task push retired the session or was accepted: %v", err)
		}
		output := []byte(fmt.Sprintf("task output %d", round))
		var reply []byte
		if err := session.SendPush(output, func(frame []byte) error {
			var err error
			reply, err = serverRoundTrip(frame)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		body, err = session.ReceivePush(reply)
		if err != nil || !bytes.Equal(body, output) {
			t.Fatalf("native push output reply failed: %v", err)
		}
	}

}

// The agent's plaintext limit must produce frames the provider admits, and the
// library must report a larger plaintext as an effect-free rejection.
func TestNativeClientPlaintextLimitMatchesLibraryFrameLimit(t *testing.T) {
	server, err := beaconcrypt.NewServer(9)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	publicKey, err := server.IdentityPK()
	if err != nil {
		t.Fatal(err)
	}
	mldsaKey, err := server.MLDSAPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	beacon, err := beaconcrypt.NewBeacon(9, publicKey, mldsaKey)
	if err != nil {
		t.Fatal(err)
	}
	defer beacon.Close()
	registration, err := beacon.GenerateRegistration()
	if err != nil {
		t.Fatal(err)
	}
	registered, err := server.RegisterBeacon(registration, []byte(`{"action":"staging"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := beacon.ProcessInitialMessage(registered.Serialized); err != nil {
		t.Fatal(err)
	}
	rejected, err := beacon.EncryptToServerOutcome(make([]byte, beaconcrypt.MaxMessageSize))
	if err != nil || rejected == nil || rejected.Outcome != beaconcrypt.SendRejected {
		t.Fatalf("oversized plaintext: result=%+v error=%v", rejected, err)
	}
	maximum := bytes.Repeat([]byte{'m'}, beaconcryptMaxPlaintext)
	sent, err := beacon.EncryptToServerOutcome(maximum)
	if err != nil || sent == nil || sent.Outcome != beaconcrypt.SendSent || len(sent.Data) > beaconcrypt.MaxMessageSize {
		t.Fatalf("maximum plaintext: error=%v", err)
	}
	opened, err := server.DecryptAndUpdate(sent.Data)
	if err != nil || !bytes.Equal(opened.Data, maximum) {
		t.Fatalf("server could not open the maximum frame after a rejection: %v", err)
	}
}
