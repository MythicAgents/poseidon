package agentfunctions

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/MythicMeta/MythicContainer/logging"

	agentstructs "github.com/MythicMeta/MythicContainer/agent_structs"
)

func init() {
	agentstructs.AllPayloadData.Get("poseidon").AddCommand(agentstructs.Command{
		Name:                "link_tcp",
		Description:         "Link to another agent over tcp.",
		HelpString:          "link_tcp {IP | Host} {port}",
		Version:             1,
		Author:              "@its_a_feature_",
		MitreAttackMappings: []string{},
		SupportedUIFeatures: []string{},
		CommandAttributes: agentstructs.CommandAttribute{
			SupportedOS:        []string{},
			CommandIsSuggested: true,
		},
		CommandParameters: []agentstructs.CommandParameter{
			{
				Name:          "address",
				ParameterType: agentstructs.COMMAND_PARAMETER_TYPE_STRING,
				ParameterGroupInformation: []agentstructs.ParameterGroupInfo{
					{
						ParameterIsRequired: true,
						UIModalPosition:     1,
						GroupName:           "Default",
					},
				},
				Description: "Address of the computer to connect to (IP or Hostname)",
			},
			{
				Name:          "port",
				ParameterType: agentstructs.COMMAND_PARAMETER_TYPE_NUMBER,
				ParameterGroupInformation: []agentstructs.ParameterGroupInfo{
					{
						ParameterIsRequired: true,
						UIModalPosition:     2,
						GroupName:           "Default",
					},
				},
				Description: "Port to connect to that the remote agent is listening on",
			},
			{
				Name:          "connection",
				CLIName:       "connection",
				ParameterType: agentstructs.COMMAND_PARAMETER_TYPE_CONNECTION_INFO,
				ParameterGroupInformation: []agentstructs.ParameterGroupInfo{
					{
						ParameterIsRequired: true,
						UIModalPosition:     1,
						GroupName:           "Mythic Modal",
					},
				},
				Description: "Mythic's detailed connection information",
			},
		},
		TaskFunctionCreateTasking: func(ctx context.Context, taskData *agentstructs.PTTaskMessageAllData) agentstructs.PTTaskCreateTaskingMessageResponse {
			response := agentstructs.PTTaskCreateTaskingMessageResponse{
				Success: true,
				TaskID:  taskData.Task.ID,
			}
			groupName, err := taskData.Args.GetParameterGroupName()
			if err != nil {
				logging.LogError(err, "Failed to get parameter group name")
				response.Success = false
				response.Error = err.Error()
				return response
			}
			if groupName == "Default" {
				address, err := taskData.Args.GetStringArg("address")
				if err != nil {
					response.Error = err.Error()
					response.Success = false
					return response
				}
				port, err := taskData.Args.GetNumberArg("port")
				if err != nil {
					response.Error = err.Error()
					response.Success = false
					return response
				}
				displayString := fmt.Sprintf("-address %s -port %.0f", address, port)
				response.DisplayParams = &displayString

			} else {
				connectionInfo, err := taskData.Args.GetConnectionInfoArg("connection")
				if err != nil {
					logging.LogError(err, "Failed to get connection information")
					response.Success = false
					response.Error = err.Error()
					return response
				}
				displayString := fmt.Sprintf("-connection %s", taskData.Task.RevertKeywords(connectionInfo, "connection"))
				err = taskData.Args.RemoveArg("connection")
				if err != nil {
					logging.LogError(err, "Failed to remove connection data")
					response.Success = false
					response.Error = err.Error()
					return response
				}
				err = taskData.Args.SetArgValue("address", connectionInfo.Host)
				if err != nil {
					logging.LogError(err, "Failed to get address information")
					response.Success = false
					response.Error = err.Error()
					return response
				}
				portRaw, ok := connectionInfo.C2ProfileInfo.Parameters["port"]
				if !ok {
					logging.LogError(nil, "Failed to convert port to integer")
					response.Success = false
					response.Error = fmt.Sprintf("failed to find port")
					return response
				}
				portString, ok := portRaw.(string)
				if !ok {
					logging.LogError(nil, "Failed to convert port to integer")
					response.Success = false
					response.Error = fmt.Sprintf("port was not a string")
					return response
				}
				port, err := strconv.Atoi(portString)
				if err != nil {
					logging.LogError(err, "Failed to convert port to integer")
					response.Success = false
					response.Error = err.Error()
					return response
				}
				err = taskData.Args.SetArgValue("port", port)
				if err != nil {
					logging.LogError(err, "Failed to set port information")
					response.Success = false
					response.Error = err.Error()
					return response
				}
				response.DisplayParams = &displayString
			}

			return response
		},
		TaskFunctionParseArgDictionary: func(ctx context.Context, args *agentstructs.PTTaskMessageArgsData, input map[string]interface{}) error {
			return args.LoadArgsFromDictionary(input)
		},
		TaskFunctionParseArgString: func(ctx context.Context, args *agentstructs.PTTaskMessageArgsData, input string) error {
			if len(input) > 0 {
				return args.LoadArgsFromJSONString(input)
			}
			return errors.New("Must supply arguments")
		},
	})
}
