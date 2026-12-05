//go:build (linux || darwin) && tcp

package profiles

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/cryptoprovider"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/responses"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

// tcpProvider is the TCP profile's crypto provider state. The profile keeps
// one ordered upstream connection; provider state belongs to this callback,
// while the relay forwards its frames unchanged.
type tcpProvider struct {
	session      cryptoprovider.Session
	connectionMu sync.Mutex
	runMu        sync.Mutex
	writeMu      sync.Mutex
	connection   net.Conn
	ready        bool
}

// startCryptoProvider replaces the AES key and key exchange with the crypto
// provider that the initial configuration selects, if any.
func (c *C2PoseidonTCP) startCryptoProvider(initialConfig []byte) {
	if session := newProfileCryptoProvider(initialConfig, "TCP"); session != nil {
		c.provider = &tcpProvider{session: session}
		c.Key = ""
		c.ExchangingKeys = false
	}
}

func (c *C2PoseidonTCP) handleProviderConnection(conn net.Conn) {
	p := c.provider
	p.connectionMu.Lock()
	old := p.connection
	p.connection = conn
	p.ready = false
	p.connectionMu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	// Replacing a connection closes its reader before a new handshake starts.
	p.runMu.Lock()
	defer p.runMu.Unlock()
	defer func() {
		_ = conn.Close()
		p.connectionMu.Lock()
		if p.connection == conn {
			p.connection = nil
			p.ready = false
		}
		p.connectionMu.Unlock()
	}()
	p.connectionMu.Lock()
	current := p.connection == conn
	p.connectionMu.Unlock()
	if !current || c.ShouldStop || p.session.Failed() {
		return
	}
	// The reply comes back on the parent's next poll, which may be a full
	// sleep interval away, so the read has no deadline. Closing or replacing
	// the connection ends it.
	roundTrip := func(frame []byte) ([]byte, error) {
		p.writeMu.Lock()
		err := c.ChunkAndWriteData(conn, frame)
		p.writeMu.Unlock()
		if err != nil {
			return nil, err
		}
		return c.ReadAndChunkData(conn)
	}
	if err := p.session.Register(roundTrip); err != nil {
		utils.PrintDebug(fmt.Sprintf("TCP provider registration failed: %v\n", err))
		return
	}
	body, err := json.Marshal(CreateCheckinMessage())
	if err != nil {
		return
	}
	_, callback, err := p.session.CheckIn(body, roundTrip)
	if err != nil {
		utils.PrintDebug(fmt.Sprintf("TCP provider check-in failed: %v\n", err))
		return
	}
	SetMythicID(callback)
	// Cached registration/check-in produce no frames on a reconnect. Announce
	// the authenticated callback route, unless a retained output frame will do
	// so first. The single sender retains ownership of that pending output.
	if err := p.session.StartPush([]byte(`{"action":"get_tasking","tasking_size":0}`), func(frame []byte) error {
		p.writeMu.Lock()
		defer p.writeMu.Unlock()
		return c.ChunkAndWriteData(conn, frame)
	}); err != nil {
		utils.PrintDebug(fmt.Sprintf("TCP provider route announcement failed: %v\n", err))
		return
	}
	p.connectionMu.Lock()
	if p.connection == conn {
		p.ready = true
	}
	p.connectionMu.Unlock()
	for !c.ShouldStop {
		frame, err := c.ReadAndChunkData(conn)
		if err != nil {
			utils.PrintDebug(fmt.Sprintf("TCP provider connection closed: %v\n", err))
			return
		}
		body, err := p.session.ReceivePush(frame)
		if err != nil {
			utils.PrintDebug(fmt.Sprintf("TCP provider message rejected: %v\n", err))
			if p.session.Failed() {
				return
			}
			continue
		}
		var message structs.MythicMessageResponse
		if err := json.Unmarshal(body, &message); err != nil {
			utils.PrintDebug(fmt.Sprintf("TCP provider response is invalid: %v\n", err))
			return
		}
		responses.HandleInboundMythicMessageFromEgressChannel <- message
	}
}

// outboundParts splits a push message that exceeds the provider's plaintext
// limit. This TCP profile is always a P2P child, so content it produces itself
// uses the P2P origin budget while forwarded delegates may use the full limit.
func (c *C2PoseidonTCP) outboundParts(message structs.MythicMessage) []structs.MythicMessage {
	return responses.SplitOutbound(message, responses.NewOutboundLimits(c.provider.session.MaxPlaintext(), true, GetMythicID()))
}

// sendProviderParts sends one message from the push channel as one or more
// provider frames.
func (c *C2PoseidonTCP) sendProviderParts(message structs.MythicMessage) {
	for _, part := range c.outboundParts(message) {
		raw, err := json.Marshal(part)
		if err != nil {
			utils.PrintDebug(fmt.Sprintf("Failed to marshal message to Mythic: %v\n", err))
			continue
		}
		c.sendProviderMessage(raw)
	}
}

func (c *C2PoseidonTCP) sendProviderMessage(plaintext []byte) {
	p := c.provider
	// Keep this queue item's owner alive across stop/start so its retained frame
	// cannot be replaced or delivered twice by another sender.
	for {
		if p.session.Failed() {
			return
		}
		if c.ShouldStop {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		p.connectionMu.Lock()
		conn, ready := p.connection, p.ready
		p.connectionMu.Unlock()
		if conn == nil || !ready {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		err := p.session.SendPush(plaintext, func(frame []byte) error {
			p.writeMu.Lock()
			defer p.writeMu.Unlock()
			p.connectionMu.Lock()
			current := p.connection == conn && p.ready
			p.connectionMu.Unlock()
			if !current {
				return errors.New("TCP provider connection was replaced")
			}
			return c.ChunkAndWriteData(conn, frame)
		})
		if err == nil {
			return
		}
		if errors.Is(err, cryptoprovider.ErrMessageRejected) {
			// Retrying cannot succeed and nothing was written; keep the connection.
			utils.PrintDebug(fmt.Sprintf("TCP provider dropped a rejected message: %v\n", err))
			return
		}
		utils.PrintDebug(fmt.Sprintf("TCP provider write failed: %v\n", err))
		// A partial frame cannot share a connection with a retry.
		_ = conn.Close()
		time.Sleep(200 * time.Millisecond)
	}
}

func (c *C2PoseidonTCP) closeProviderConnection() {
	if c.provider == nil {
		return
	}
	p := c.provider
	p.connectionMu.Lock()
	conn := p.connection
	p.ready = false
	p.connectionMu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}
