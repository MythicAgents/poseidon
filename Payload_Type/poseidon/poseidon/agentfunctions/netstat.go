package agentfunctions

import (
	"errors"
	"strings"

	agentstructs "github.com/MythicMeta/MythicContainer/agent_structs"
)

func init() {
	agentstructs.AllPayloadData.Get("poseidon").AddCommand(agentstructs.Command{
		Name:                "netstat",
		Description:         "List all TCP and UDP network connections and listening sockets with owning processes",
		HelpString:          "netstat",
		Version:             1,
		Author:              "@ice-wzl",
		MitreAttackMappings: []string{"T1049"},
		CommandAttributes: agentstructs.CommandAttribute{
			SupportedOS:        []string{agentstructs.SUPPORTED_OS_LINUX},
			CommandIsSuggested: true,
		},
		CommandParameters: []agentstructs.CommandParameter{},
		TaskFunctionParseArgString: func(args *agentstructs.PTTaskMessageArgsData, input string) error {
			if strings.TrimSpace(input) != "" {
				return errors.New("netstat takes no arguments")
			}
			return nil
		},
		TaskFunctionParseArgDictionary: func(args *agentstructs.PTTaskMessageArgsData, input map[string]interface{}) error {
			if len(input) != 0 {
				return errors.New("netstat takes no arguments")
			}
			return nil
		},
		TaskFunctionCreateTasking: func(task *agentstructs.PTTaskMessageAllData) agentstructs.PTTaskCreateTaskingMessageResponse {
			return agentstructs.PTTaskCreateTaskingMessageResponse{
				Success: true,
				TaskID:  task.Task.ID,
			}
		},
	})
}
