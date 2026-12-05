//go:build (linux || darwin) && (http || tcp)

package profiles

import "github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/cryptoprovider"

// limitedSession reports a plaintext limit; the outbound hooks call nothing else.
type limitedSession struct {
	cryptoprovider.Session
	max int
}

func (s limitedSession) MaxPlaintext() int { return s.max }
