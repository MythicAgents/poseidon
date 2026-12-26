package agentfunctions

import (
	"context"
	agentstructs "github.com/MythicMeta/MythicContainer/agent_structs"
	"github.com/MythicMeta/MythicContainer/logging"
	"github.com/MythicMeta/MythicContainer/mythicrpc"
)

var shell = agentstructs.Command{
	Name:                      "shell",
	Description:               "execute a single shell command via /bin/bash, or /bin/sh if the host has no bash. Use shell_config to pick another shell",
	MitreAttackMappings:       []string{"T1059"},
	TaskFunctionCreateTasking: shellCreateTasking,
	Version:                   1,
	CommandAttributes: agentstructs.CommandAttribute{
		SupportedOS:        []string{},
		CommandIsSuggested: true,
	},
}

func init() {
	agentstructs.AllPayloadData.Get("poseidon").AddCommand(shell)
}

func shellCreateTasking(ctx context.Context, taskData *agentstructs.PTTaskMessageAllData) agentstructs.PTTaskCreateTaskingMessageResponse {
	response := agentstructs.PTTaskCreateTaskingMessageResponse{
		Success: true,
		TaskID:  taskData.Task.ID,
	}
	if _, err := mythicrpc.SendMythicRPCArtifactCreate(ctx, mythicrpc.MythicRPCArtifactCreateMessage{
		BaseArtifactType: "ProcessCreate",
		ArtifactMessage:  "/bin/bash or /bin/sh, reading from stdin: " + taskData.Args.GetCommandLine(),
		TaskID:           taskData.Task.ID,
	}); err != nil {
		logging.LogError(err, "Failed to send mythicrpc artifact create")
	}
	return response
}
