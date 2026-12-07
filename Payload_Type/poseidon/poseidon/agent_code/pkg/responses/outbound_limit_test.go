package responses

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

func encodedSize(t *testing.T, message structs.MythicMessage) int {
	t.Helper()
	encoded, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	return len(encoded)
}

func taskResponse(id string, outputBytes int) structs.Response {
	return structs.Response{TaskID: id, UserOutput: strings.Repeat("o", outputBytes)}
}

func TestNewOutboundLimits(t *testing.T) {
	if limits := NewOutboundLimits(0, true, "self"); limits != (OutboundLimits{}) {
		t.Fatalf("unlimited provider produced limits %+v", limits)
	}
	if limits := NewOutboundLimits(32<<20, false, "self"); limits != (OutboundLimits{Carry: 32 << 20, Origin: 32 << 20, CallbackUUID: "self"}) {
		t.Fatalf("egress limits %+v", limits)
	}
	if limits := NewOutboundLimits(32<<20, true, "self"); limits != (OutboundLimits{Carry: 32 << 20, Origin: P2POriginBudget(32 << 20), CallbackUUID: "self"}) {
		t.Fatalf("P2P limits %+v", limits)
	}
}

// relayedSize is the plaintext a parent produces when it carries a frame of
// frameBytes as its only delegate.
func relayedSize(t *testing.T, frameBytes int) int {
	t.Helper()
	frame := make([]byte, 36+frameBytes)
	delegates := []structs.DelegateMessage{{Message: base64.StdEncoding.EncodeToString(frame), UUID: strings.Repeat("u", 36), C2ProfileName: "poseidon_tcp"}}
	return encodedSize(t, structs.MythicMessage{Action: "post_response", TaskingSize: -1, Delegates: &delegates})
}

// The budget follows the provider's limit, and a message of that size still
// fits every parent's limit after four hops of wrapping with up to 8 KiB of
// provider framing per hop.
func TestP2POriginBudgetSurvivesFourRelayHops(t *testing.T) {
	const framing = 8 << 10
	for _, carry := range []int{(32 << 20) - 106, 1 << 20, 256 << 10} {
		budget := P2POriginBudget(carry)
		if budget <= 0 || budget >= carry {
			t.Fatalf("carry %d: budget %d", carry, budget)
		}
		size := budget
		for hop := 1; hop <= p2pRelayHops; hop++ {
			size = relayedSize(t, size+framing)
			if size > carry {
				t.Fatalf("carry %d: hop %d needs %d bytes", carry, hop, size)
			}
		}
	}
	if P2POriginBudget(64<<20) <= P2POriginBudget(32<<20) {
		t.Fatal("budget does not grow with the provider limit")
	}
	if budget := P2POriginBudget(20 << 10); budget != p2pMinimumOrigin {
		t.Fatalf("small limit produced budget %d", budget)
	}
	if budget := P2POriginBudget(4 << 10); budget != 4<<10 {
		t.Fatalf("tiny limit produced budget %d", budget)
	}
}

func TestSplitOutboundWithoutLimitReturnsMessageUnchanged(t *testing.T) {
	responses := []structs.Response{taskResponse("a", 1<<20)}
	message := structs.MythicMessage{Action: "get_tasking", TaskingSize: -1, Responses: &responses}
	parts := SplitOutbound(message, OutboundLimits{})
	if len(parts) != 1 || !reflect.DeepEqual(parts[0], message) {
		t.Fatalf("unlimited split changed the message: %+v", parts)
	}
	empty := structs.MythicMessage{Action: "get_tasking", TaskingSize: -1}
	if parts := SplitOutbound(empty, OutboundLimits{Carry: 64 << 10, Origin: 64 << 10}); len(parts) != 1 || !reflect.DeepEqual(parts[0], empty) {
		t.Fatalf("empty poll was not preserved: %+v", parts)
	}
}

func TestSplitOutboundKeepsOrderAndFitsEveryPart(t *testing.T) {
	limits := OutboundLimits{Carry: 64 << 10, Origin: 64 << 10}
	var responses []structs.Response
	for i := 0; i < 20; i++ {
		responses = append(responses, taskResponse(fmt.Sprintf("task-%02d", i), 10<<10))
	}
	socks := []structs.SocksMsg{{ServerId: 1, Data: strings.Repeat("s", 30<<10)}, {ServerId: 1, Data: "tail"}}
	edges := []structs.P2PConnectionMessage{{Source: "a", Destination: "b", Action: "add", C2ProfileName: "tcp"}}
	message := structs.MythicMessage{Action: "get_tasking", TaskingSize: -1, Responses: &responses, Socks: &socks, Edges: &edges}
	parts := SplitOutbound(message, limits)
	if len(parts) < 4 {
		t.Fatalf("expected the poll to be split, got %d parts", len(parts))
	}
	var gotResponses []string
	var gotSocks []string
	for i, part := range parts {
		if size := encodedSize(t, part); size > limits.Carry {
			t.Fatalf("part %d is %d bytes, over %d", i, size, limits.Carry)
		}
		if part.Action != "get_tasking" || part.TaskingSize != -1 {
			t.Fatalf("part %d lost its envelope: %+v", i, part)
		}
		if part.Responses != nil {
			for _, response := range *part.Responses {
				gotResponses = append(gotResponses, response.TaskID)
			}
		}
		if part.Socks != nil {
			for _, sock := range *part.Socks {
				gotSocks = append(gotSocks, sock.Data[:4])
			}
		}
	}
	if parts[0].Edges == nil || len(*parts[0].Edges) != 1 {
		t.Fatal("edge announcement did not go first")
	}
	for i, id := range gotResponses {
		if id != fmt.Sprintf("task-%02d", i) {
			t.Fatalf("responses reordered or lost: %v", gotResponses)
		}
	}
	if len(gotResponses) != 20 || !reflect.DeepEqual(gotSocks, []string{"ssss", "tail"}) {
		t.Fatalf("responses=%d socks=%v", len(gotResponses), gotSocks)
	}
}

func TestSplitOutboundReplacesOversizedResponseWithTaskError(t *testing.T) {
	limits := OutboundLimits{Carry: 64 << 10, Origin: 64 << 10}
	download := structs.FileDownloadMessage{}
	oversized := taskResponse("big", 100<<10)
	oversized.Completed = true
	oversized.Download = &download
	responses := []structs.Response{taskResponse("before", 10), oversized, taskResponse("after", 10)}
	parts := SplitOutbound(structs.MythicMessage{Action: "get_tasking", TaskingSize: -1, Responses: &responses}, limits)
	if len(parts) != 1 || parts[0].Responses == nil || len(*parts[0].Responses) != 3 {
		t.Fatalf("unexpected parts: %+v", parts)
	}
	replaced := (*parts[0].Responses)[1]
	if replaced.TaskID != "big" || replaced.Status != "error" || !replaced.Completed || replaced.Download != nil || !strings.Contains(replaced.UserOutput, "exceeds the 65536-byte limit") {
		t.Fatalf("oversized response was not replaced by a task error: %+v", replaced)
	}
	if (*parts[0].Responses)[0].TaskID != "before" || (*parts[0].Responses)[2].TaskID != "after" {
		t.Fatal("neighboring responses were lost")
	}
	if responses[1].Status != "" || responses[1].Download == nil {
		t.Fatal("caller's response was modified")
	}
}

func TestSplitOutboundCarriesDelegatesBeyondTheOriginBudget(t *testing.T) {
	limits := OutboundLimits{Carry: 64 << 10, Origin: 16 << 10}
	delegates := []structs.DelegateMessage{{Message: strings.Repeat("d", 40<<10), UUID: "child", C2ProfileName: "tcp"}}
	responses := []structs.Response{taskResponse("own", 20<<10)}
	parts := SplitOutbound(structs.MythicMessage{Action: "post_response", Delegates: &delegates, Responses: &responses}, limits)
	if len(parts) != 1 || parts[0].Delegates == nil || len(*parts[0].Delegates) != 1 {
		t.Fatalf("delegate within the carry limit was not forwarded: %+v", parts)
	}
	if own := (*parts[0].Responses)[0]; own.Status != "error" {
		t.Fatalf("own response above the origin budget was sent: %d bytes", len(own.UserOutput))
	}
	tooLarge := []structs.DelegateMessage{{Message: strings.Repeat("d", 70<<10), UUID: "child", C2ProfileName: "tcp"}, {Message: "small", UUID: "other", C2ProfileName: "tcp"}}
	parts = SplitOutbound(structs.MythicMessage{Action: "post_response", Delegates: &tooLarge}, limits)
	if len(parts) != 1 || parts[0].Delegates == nil || len(*parts[0].Delegates) != 1 || (*parts[0].Delegates)[0].UUID != "other" {
		t.Fatalf("delegate this agent cannot carry was not dropped: %+v", parts)
	}
}

// A child without a crypto provider has no size budget, so its parent may
// receive a delegate it cannot carry. The parent drops it and tells the
// operator which child lost a message, without repeating its contents.
func TestSplitOutboundWarnsOperatorAboutDroppedItems(t *testing.T) {
	limits := OutboundLimits{Carry: 64 << 10, Origin: 16 << 10, CallbackUUID: "parent-uuid"}
	delegates := []structs.DelegateMessage{
		{Message: strings.Repeat("d", 70<<10), UUID: "unbudgeted-child", C2ProfileName: "tcp"},
		{Message: strings.Repeat("e", 80<<10), UUID: "second-child", C2ProfileName: "tcp"},
		{Message: "small", UUID: "other", C2ProfileName: "tcp"},
	}
	socks := []structs.SocksMsg{{ServerId: 7, Data: strings.Repeat("s", 20<<10)}}
	parts := SplitOutbound(structs.MythicMessage{Action: "get_tasking", TaskingSize: -1, Delegates: &delegates, Socks: &socks}, limits)
	var warnings []structs.Alert
	for _, part := range parts {
		if encodedSize(t, part) > limits.Carry {
			t.Fatalf("part of %d bytes exceeds the carry limit", encodedSize(t, part))
		}
		if part.Alerts != nil {
			warnings = append(warnings, *part.Alerts...)
		}
		if part.Socks != nil {
			t.Fatal("SOCKS data above the origin budget was sent")
		}
	}
	if len(warnings) != 1 {
		t.Fatalf("got %d warnings, want one", len(warnings))
	}
	warning := warnings[0]
	if warning.Level == nil || *warning.Level != "warning" || warning.Source == nil || *warning.Source != "poseidon_crypto_provider_limit_parent-uuid" {
		t.Fatalf("warning metadata %+v", warning)
	}
	for _, want := range []string{"parent-uuid", "2 delegate message(s)", "unbudgeted-child, second-child", "1 SOCKS message(s)", fmt.Sprint(limits.Carry), fmt.Sprint(limits.Origin)} {
		if !strings.Contains(warning.Alert, want) {
			t.Fatalf("warning %q does not mention %q", warning.Alert, want)
		}
	}
	if strings.Contains(warning.Alert, "ddd") || strings.Contains(warning.Alert, "sss") {
		t.Fatal("warning repeats dropped contents")
	}
	if parts := SplitOutbound(structs.MythicMessage{Action: "get_tasking", Socks: &[]structs.SocksMsg{{ServerId: 1, Data: "x"}}}, limits); parts[0].Alerts != nil {
		t.Fatal("warning sent without a dropped item")
	}
}
