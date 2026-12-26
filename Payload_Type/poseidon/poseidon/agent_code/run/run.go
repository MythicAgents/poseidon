//go:build (linux || darwin) && (run || debug)

package run

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	// Poseidon

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/tasks/taskRegistrar"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/execute"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

func init() {
	taskRegistrar.Register("run", Run)
}

type Arguments struct {
	Path        string
	Args        []string
	Environment []string
}

func (e *Arguments) parseStringArray(configArray []interface{}) []string {
	urls := make([]string, len(configArray))
	if configArray != nil {
		for l, p := range configArray {
			urls[l] = p.(string)
		}
	}
	return urls
}
func (e *Arguments) UnmarshalJSON(data []byte) error {
	alias := map[string]interface{}{}
	err := json.Unmarshal(data, &alias)
	if err != nil {
		return err
	}
	if v, ok := alias["path"]; ok {
		e.Path = v.(string)
	}
	if v, ok := alias["args"]; ok {
		e.Args = e.parseStringArray(v.([]interface{}))
	}
	if v, ok := alias["env"]; ok {
		e.Environment = e.parseStringArray(v.([]interface{}))
	}
	return nil
}

// Run - Function that executes the run command
func Run(task structs.Task) {
	msg := task.NewResponse()
	args := Arguments{}

	err := json.Unmarshal([]byte(task.Params), &args)
	if err != nil {
		msg.SetError(fmt.Sprintf("Failed to unmarshal parameters. Reason: %s", err.Error()))
		task.Job.SendResponses <- msg
		return
	}
	command := exec.Command(args.Path, args.Args...)
	command.Env = os.Environ()
	for _, val := range args.Environment {
		command.Env = append(command.Env, val)
	}
	execute.Run(task, command)
}
