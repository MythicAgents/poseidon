package responses

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

// OutboundLimits bounds the JSON size of messages to Mythic for C2 profiles
// whose crypto provider has a fixed plaintext limit. The zero value means no
// limit, which keeps the existing behavior for profiles without a provider.
type OutboundLimits struct {
	// Carry is the largest complete message this agent can protect.
	Carry int
	// Origin bounds the content this agent produces itself in one message.
	// Delegates forwarded for P2P children count only against Carry.
	Origin int
	// CallbackUUID names this agent in the warning about items it could not send.
	CallbackUUID string
}

// p2pRelayHops is the number of parents whose wrapping a P2P agent's own
// message must survive. Each parent carries a child's frame base64-encoded
// inside its own message, which grows it by 4/3.
const p2pRelayHops = 4

// p2pHopAllowance is what one parent adds to a child's frame besides the
// base64 growth: its message envelope (outboundEnvelopeReserve), the delegate's
// JSON fields and route UUID, and about 8 KiB of the provider's framing around
// the child's plaintext.
const p2pHopAllowance = 16 << 10

// p2pMinimumOrigin keeps a usable budget under a provider limit too small for
// p2pRelayHops parents. Such a limit supports fewer hops.
const p2pMinimumOrigin = 2 * outboundEnvelopeReserve

// P2POriginBudget bounds the content a P2P agent produces in one message when
// its provider accepts at most carry bytes of plaintext. It is the largest
// message that still fits carry after p2pRelayHops parents with the same
// limit have wrapped it. Content from deeper relays may not fit; the parent
// that cannot carry it drops it and warns the operator.
func P2POriginBudget(carry int) int {
	budget := carry
	for hop := 0; hop < p2pRelayHops; hop++ {
		budget = base64.StdEncoding.DecodedLen(budget - p2pHopAllowance)
	}
	return max(budget, min(carry, p2pMinimumOrigin))
}

// outboundEnvelopeReserve covers a message's action, tasking size, list keys
// and brackets. Each item is charged its encoded size plus one separator.
const outboundEnvelopeReserve = 4 << 10

// NewOutboundLimits derives limits from a provider's plaintext limit. Zero or
// negative maxPlaintext means the provider has no limit.
func NewOutboundLimits(maxPlaintext int, p2p bool, callbackUUID string) OutboundLimits {
	if maxPlaintext <= 0 {
		return OutboundLimits{}
	}
	origin := maxPlaintext
	if p2p {
		origin = P2POriginBudget(maxPlaintext)
	}
	return OutboundLimits{Carry: maxPlaintext, Origin: origin, CallbackUUID: callbackUUID}
}

// SplitOutbound divides an assembled message into parts that each fit limits,
// preserving the order of every list. Every part keeps the original action and
// tasking size. An item that cannot fit even on its own is not sent: a task
// response becomes an error response for that task, and other items are
// dropped and reported to the operator in one warning alert per message.
func SplitOutbound(message structs.MythicMessage, limits OutboundLimits) []structs.MythicMessage {
	if limits.Carry <= 0 {
		return []structs.MythicMessage{message}
	}
	if limits.Origin <= 0 || limits.Origin > limits.Carry {
		limits.Origin = limits.Carry
	}
	s := &outboundSplitter{limits: limits, envelope: structs.MythicMessage{Action: message.Action, TaskingSize: message.TaskingSize}}
	// Small control messages first, so they never wait behind bulk data.
	alerts := func(m *structs.MythicMessage) **[]structs.Alert { return &m.Alerts }
	splitList(s, "P2P edge update", message.Edges, true, func(m *structs.MythicMessage) **[]structs.P2PConnectionMessage { return &m.Edges }, nil)
	splitList(s, "alert", message.Alerts, true, alerts, nil)
	splitList(s, "delegate message", message.Delegates, false, func(m *structs.MythicMessage) **[]structs.DelegateMessage { return &m.Delegates }, nil)
	splitList(s, "task response", message.Responses, true, func(m *structs.MythicMessage) **[]structs.Response { return &m.Responses }, oversizedResponse)
	splitList(s, "interactive task message", message.InteractiveTasks, true, func(m *structs.MythicMessage) **[]structs.InteractiveTaskMessage { return &m.InteractiveTasks }, nil)
	splitList(s, "SOCKS message", message.Socks, true, func(m *structs.MythicMessage) **[]structs.SocksMsg { return &m.Socks }, nil)
	splitList(s, "rpfwd message", message.Rpfwds, true, func(m *structs.MythicMessage) **[]structs.SocksMsg { return &m.Rpfwds }, nil)
	if warning, ok := s.dropWarning(); ok {
		splitList(s, "drop warning", &[]structs.Alert{warning}, true, alerts, nil)
	}
	if len(s.parts) == 0 {
		return []structs.MythicMessage{s.envelope}
	}
	return s.parts
}

type outboundSplitter struct {
	limits       OutboundLimits
	envelope     structs.MythicMessage
	parts        []structs.MythicMessage
	carry, owned int
	drops        []outboundDrop
}

// outboundDrop counts the items of one kind that were too large to send.
type outboundDrop struct {
	kind           string
	count, largest int
	limit          int
	children       []string
}

// maxReportedChildren bounds the P2P callback UUIDs named in a drop warning.
const maxReportedChildren = 8

// dropped records an item that is not sent. A delegate names the P2P child
// whose message was lost; nothing else about an item is reported.
func (s *outboundSplitter) dropped(kind string, item interface{}, size, limit int) {
	utils.PrintDebug(fmt.Sprintf("outbound %s of %d bytes exceeds the %d-byte crypto provider budget\n", kind, size, limit))
	index := 0
	for index < len(s.drops) && s.drops[index].kind != kind {
		index++
	}
	if index == len(s.drops) {
		s.drops = append(s.drops, outboundDrop{kind: kind, limit: limit})
	}
	drop := &s.drops[index]
	drop.count++
	drop.largest = max(drop.largest, size)
	if delegate, ok := item.(structs.DelegateMessage); ok && delegate.UUID != "" && len(drop.children) < maxReportedChildren {
		drop.children = append(drop.children, delegate.UUID)
	}
}

// dropWarning summarizes the dropped items as one operator warning. The source
// names this callback, so Mythic's event log collapses repeats into one entry.
func (s *outboundSplitter) dropWarning() (structs.Alert, bool) {
	if len(s.drops) == 0 {
		return structs.Alert{}, false
	}
	callback := s.limits.CallbackUUID
	if callback == "" {
		callback = "unknown"
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Poseidon callback %s could not send ", callback)
	for index, drop := range s.drops {
		if index > 0 {
			text.WriteString("; ")
		}
		fmt.Fprintf(&text, "%d %s(s) (largest %d bytes, limit %d bytes)", drop.count, drop.kind, drop.largest, drop.limit)
		if len(drop.children) > 0 {
			fmt.Fprintf(&text, " from P2P callback(s) %s", strings.Join(drop.children, ", "))
		}
	}
	text.WriteString(". Each was larger than the C2 profile's crypto provider accepts in one message and was dropped.")
	source := "poseidon_crypto_provider_limit_" + callback
	level := "warning"
	return structs.Alert{Source: &source, Alert: text.String(), Level: &level}, true
}

func (s *outboundSplitter) limit(own bool) int {
	if own {
		return s.limits.Origin
	}
	return s.limits.Carry
}

// fitsAlone reports whether an item fits an otherwise empty message.
func (s *outboundSplitter) fitsAlone(size int, own bool) bool {
	return outboundEnvelopeReserve+size <= s.limit(own)
}

// place charges an item to the current part, starting a new part when the
// item does not fit, and returns the part that receives it.
func (s *outboundSplitter) place(size int, own bool) *structs.MythicMessage {
	fits := len(s.parts) > 0 && s.carry+size <= s.limits.Carry && (!own || s.owned+size <= s.limits.Origin)
	if !fits {
		s.parts = append(s.parts, s.envelope)
		s.carry, s.owned = outboundEnvelopeReserve, outboundEnvelopeReserve
	}
	s.carry += size
	if own {
		s.owned += size
	}
	return &s.parts[len(s.parts)-1]
}

func splitList[T any](s *outboundSplitter, kind string, items *[]T, own bool, field func(*structs.MythicMessage) **[]T, replace func(T, int, int) (T, bool)) {
	if items == nil {
		return
	}
	for _, item := range *items {
		size, ok := outboundItemSize(item)
		if ok && !s.fitsAlone(size, own) {
			original, originalSize := item, size
			ok = false
			if replace != nil {
				if item, ok = replace(item, size, s.limit(own)); ok {
					size, ok = outboundItemSize(item)
					ok = ok && s.fitsAlone(size, own)
				}
			}
			if !ok {
				s.dropped(kind, original, originalSize, s.limit(own))
			}
		}
		if !ok {
			continue
		}
		part := s.place(size, own)
		list := field(part)
		if *list == nil {
			*list = &[]T{}
		}
		**list = append(**list, item)
	}
}

func outboundItemSize(item interface{}) (int, bool) {
	encoded, err := json.Marshal(item)
	if err != nil {
		utils.PrintDebug(fmt.Sprintf("failed to encode outbound %T: %v\n", item, err))
		return 0, false
	}
	return len(encoded) + 1, true
}

// oversizedResponse reports the lost output to the operator as a task error.
// It keeps the task's completion state, so a task that still runs can finish.
func oversizedResponse(response structs.Response, size, limit int) (structs.Response, bool) {
	replacement := response
	replacement.UserOutput = fmt.Sprintf("Poseidon could not send this task output: its %d-byte encoding exceeds the %d-byte limit of the C2 profile's crypto provider.", size, limit)
	replacement.Status = "error"
	replacement.FileBrowser, replacement.RemovedFiles, replacement.Processes = nil, nil, nil
	replacement.TrackingUUID, replacement.Upload, replacement.Download = "", nil, nil
	replacement.Keylogs, replacement.Artifacts, replacement.Alerts, replacement.CallbackUpdate = nil, nil, nil, nil
	replacement.ProcessResponse, replacement.Stdout, replacement.Stderr = nil, nil, nil
	return replacement, true
}
