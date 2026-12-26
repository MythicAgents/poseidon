//go:build (linux || darwin) && (shell || debug)

package shell

import (
	"strings"
	"testing"
	"time"

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

// responsesOf runs one task and returns every response it sends.
func responsesOf(t *testing.T, params string) []structs.Response {
	t.Helper()
	sent := make(chan structs.Response, 50)
	returned := make(chan struct{})
	go func() {
		Run(structs.Task{TaskID: "1", Params: params, Job: &structs.Job{SendResponses: sent}})
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(20 * time.Second):
		t.Fatal("the task never finished")
	}
	time.Sleep(50 * time.Millisecond) // a response sent after the last one would still reach Mythic
	close(sent)
	var responses []structs.Response
	for response := range sent {
		responses = append(responses, response)
	}
	return responses
}

// checkFinal requires exactly one completed response, the last one, with this status, and returns all output. Mythic
// marks a task "success" at the first completed response without a status, and ignores an error that comes later.
func checkFinal(t *testing.T, responses []structs.Response, status string) string {
	t.Helper()
	output := ""
	for i, response := range responses {
		output += response.UserOutput
		if response.Completed != (i == len(responses)-1) {
			t.Fatalf("only the last response may complete the task: %+v", responses)
		}
	}
	if len(responses) == 0 || responses[len(responses)-1].Status != status {
		t.Fatalf("expected a final status of %q: %+v", status, responses)
	}
	return output
}

func TestWorkingCommand(t *testing.T) {
	if output := checkFinal(t, responsesOf(t, "echo hi; echo there >&2"), ""); !strings.Contains(output, "hi\n") || !strings.Contains(output, "there\n") {
		t.Fatalf("output lost: %q", output)
	}
}

func TestFailingCommandIsAnError(t *testing.T) {
	if output := checkFinal(t, responsesOf(t, "echo hi; exit 3"), "error"); output != "hi\nexit status 3" {
		t.Fatalf("unexpected output: %q", output)
	}
}

func TestMissingShellIsAnError(t *testing.T) {
	defer func(previous string) { shellBin = previous }(shellBin)
	shellBin = "/no/such/shell"
	if output := checkFinal(t, responsesOf(t, "echo hi"), "error"); !strings.Contains(output, "no such file or directory") {
		t.Fatalf("unexpected output: %q", output)
	}
}

func TestLongLineIsKept(t *testing.T) {
	output := checkFinal(t, responsesOf(t, "head -c 300000 /dev/zero | tr '\\0' a; echo; echo end"), "")
	if strings.Count(output, "a") != 300000 || !strings.HasSuffix(output, "a\nend\n") {
		t.Fatalf("got %d characters", len(output))
	}
}

func TestSilentCommandSaysSo(t *testing.T) {
	if output := checkFinal(t, responsesOf(t, "true"), ""); output != "No Output From Command" {
		t.Fatalf("unexpected output: %q", output)
	}
}

func TestHostWithoutBashUsesSh(t *testing.T) {
	defer func(previous []string) { defaultShells = previous }(defaultShells)
	defaultShells = []string{"/no/such/bash", "/bin/sh"}
	if output := checkFinal(t, responsesOf(t, "echo $0"), ""); output != "/bin/sh\n" {
		t.Fatalf("unexpected output: %q", output)
	}
}

func TestShellConfigPicksTheShell(t *testing.T) {
	defer func(previous string) { shellBin = previous }(shellBin)
	configure := func(params string) {
		sent := make(chan structs.Response, 1)
		RunConfig(structs.Task{TaskID: "1", Params: params, Job: &structs.Job{SendResponses: sent}})
	}
	configure(`{"shell": "/bin/sh"}`)
	if shell := findShell(); shell != "/bin/sh" {
		t.Fatalf("shell_config was ignored: %q", shell)
	}
	configure(`{"shell": ""}`)
	if output := checkFinal(t, responsesOf(t, "echo hi"), ""); output != "hi\n" {
		t.Fatalf("an empty shell did not restore the default: %q", output)
	}
}
