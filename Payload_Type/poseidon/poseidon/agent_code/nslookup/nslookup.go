//go:build (linux || darwin) && (nslookup || debug)

package nslookup

import (
	"encoding/json"
	"errors"
	"net"

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/tasks/taskRegistrar"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

func init() {
	taskRegistrar.Register("nslookup", Run)
}

type Arguments struct {
	Type    string
	Address string
}

func (e *Arguments) UnmarshalJSON(data []byte) error {
	alias := map[string]interface{}{}
	err := json.Unmarshal(data, &alias)
	if err != nil {
		return err
	}
	if v, ok := alias["type"]; ok {
		e.Type = v.(string)
	}
	if v, ok := alias["address"]; ok {
		e.Address = v.(string)
	}
	return nil
}

func Run(task structs.Task) {
	msg := task.NewResponse()
	var args Arguments

	err := json.Unmarshal([]byte(task.Params), &args)
	if err != nil {
		msg.SetError(err.Error())
		task.Job.SendResponses <- msg
		return
	}

	var result any
	switch args.Type {
	case "A":
		result, err = net.LookupHost(args.Address)
	case "PTR":
		result, err = net.LookupAddr(args.Address)
	case "TXT":
		result, err = net.LookupTXT(args.Address)
	case "MX":
		result, err = net.LookupMX(args.Address)
	case "CNAME":
		result, err = net.LookupCNAME(args.Address)
	case "NS":
		result, err = net.LookupNS(args.Address)
	default:
		err = errors.New("invalid request type")
	}

	if err != nil {
		msg.SetError(err.Error())
	} else {
		data, _ := json.Marshal(result)
		msg.UserOutput = string(data)
		msg.Completed = true
	}
	task.Job.SendResponses <- msg
}
