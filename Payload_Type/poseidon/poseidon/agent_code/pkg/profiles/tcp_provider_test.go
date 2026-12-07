//go:build (linux || darwin) && tcp

package profiles

import (
	"bytes"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/responses"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

func TestTCPFramingPreservesMultiChunkProviderFrames(t *testing.T) {
	writer, reader := net.Pipe()
	defer writer.Close()
	defer reader.Close()
	_ = writer.SetDeadline(time.Now().Add(5 * time.Second))
	_ = reader.SetDeadline(time.Now().Add(5 * time.Second))
	profile := &C2PoseidonTCP{chunkSize: 30000}
	frame := bytes.Repeat([]byte("base64-provider-frame"), 4000)
	written := make(chan error, 1)
	go func() { written <- profile.ChunkAndWriteData(writer, frame) }()
	actual, err := profile.ReadAndChunkData(reader)
	if err != nil || !bytes.Equal(actual, frame) {
		t.Fatalf("TCP frame changed across chunks: got=%d want=%d error=%v", len(actual), len(frame), err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
}

// A P2P child's own output is bounded by the P2P origin budget so its frame
// survives being carried by parents, while delegates it relays use the full limit.
func TestTCPProviderPushUsesP2POriginBudget(t *testing.T) {
	profile := &C2PoseidonTCP{provider: &tcpProvider{session: limitedSession{max: 32 << 20}}}
	own := []structs.Response{{TaskID: "own", UserOutput: strings.Repeat("o", responses.P2POriginBudget(32<<20))}}
	parts := profile.outboundParts(structs.MythicMessage{Action: "post_response", Responses: &own})
	if len(parts) != 1 || parts[0].Responses == nil || (*parts[0].Responses)[0].Status != "error" {
		t.Fatal("own output above the P2P origin budget was sent")
	}
	relayed := []structs.DelegateMessage{{Message: strings.Repeat("d", 12<<20), UUID: "grandchild", C2ProfileName: "tcp"}}
	parts = profile.outboundParts(structs.MythicMessage{Action: "post_response", Delegates: &relayed})
	if len(parts) != 1 || parts[0].Delegates == nil || len(*parts[0].Delegates) != 1 {
		t.Fatal("relayed delegate within the provider limit was dropped")
	}
}
