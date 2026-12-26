//go:build (linux || darwin) && (shell || shell_config || debug)

package shell

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	// Poseidon

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/tasks/taskRegistrar"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/execute"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

func init() {
	taskRegistrar.Register("shell", Run)
	taskRegistrar.Register("shell_config", RunConfig)
}

// defaultShells are the shells to look for, in order, when shell_config has not set one. Many containers and BSD systems
// have no /bin/bash, while nearly every Unix-like system has /bin/sh. $SHELL is the user's login shell, and is often unset
// for services and in containers.
var defaultShells = []string{"/bin/bash", "/bin/sh"}

// shellBin is the shell set with shell_config, or "" for the first of defaultShells that the host has.
var shellBin = ""

func findShell() string {
	if shellBin != "" {
		return shellBin
	}
	for _, path := range defaultShells {
		if _, err := exec.LookPath(path); err == nil {
			return path
		}
	}
	return defaultShells[0]
}

// Run - Function that executes the shell command
func Run(task structs.Task) {
	command := exec.Command(findShell())
	command.Stdin = strings.NewReader(task.Params)
	command.Env = os.Environ()
	execute.Run(task, command)
}

type Arguments struct {
	Shell string `json:"shell"`
}

func RunConfig(task structs.Task) {
	msg := task.NewResponse()
	args := Arguments{}
	err := json.Unmarshal([]byte(task.Params), &args)
	if err != nil {
		msg.SetError(err.Error())
		task.Job.SendResponses <- msg
		return
	}
	shellBin = args.Shell
	msg.Completed = true
	msg.UserOutput = fmt.Sprintf("Shell updated")

	task.Job.SendResponses <- msg
	return
}
