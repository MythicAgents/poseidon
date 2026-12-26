//go:build linux || darwin

// Package execute runs a program for a task and reports its output and result to Mythic.
package execute

import (
	"bufio"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

// flushInterval is how often the output of a program that is still running is sent.
const flushInterval = 5 * time.Second

// Run starts command, sends its output while it runs, and ends the task with one completed response.
//
// Only that last response is marked completed, and it carries the error if there was one. Mythic sets a task to
// "success" at the first completed response without a status, and ignores an error that arrives later.
func Run(task structs.Task, command *exec.Cmd) {
	fail := func(output string, err error) {
		msg := task.NewResponse()
		msg.SetError(output + err.Error())
		task.Job.SendResponses <- msg
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		fail("", err)
		return
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		fail("", err)
		return
	}
	if err = command.Start(); err != nil {
		fail("", err)
		return
	}

	output := make(chan string)
	closed := make(chan bool)
	go readOutput(stdout, output, closed)
	go readOutput(stderr, output, closed)

	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	var exited chan error // stays nil until both pipes are read, because Wait closes them
	var buffered strings.Builder
	pipesClosed, sentOutput := 0, false
	for {
		select {
		case text := <-output:
			buffered.WriteString(text)
		case <-closed:
			pipesClosed++
			if pipesClosed == 2 {
				exited = make(chan error, 1)
				go func() { exited <- command.Wait() }()
			}
		case <-ticker.C:
			if buffered.Len() > 0 {
				msg := task.NewResponse()
				msg.UserOutput = buffered.String()
				task.Job.SendResponses <- msg
				buffered.Reset()
				sentOutput = true
			}
		case err = <-exited:
			if err != nil {
				fail(buffered.String(), err)
				return
			}
			msg := task.NewResponse()
			msg.Completed = true
			msg.UserOutput = buffered.String()
			if msg.UserOutput == "" && !sentOutput {
				msg.UserOutput = "No Output From Command"
			}
			task.Job.SendResponses <- msg
			return
		}
	}
}

// readOutput sends what a program writes to one pipe, line by line. A line longer than the buffer is sent in pieces, so
// that no output is lost and the program never waits on a full pipe.
func readOutput(pipe io.Reader, output chan<- string, closed chan<- bool) {
	reader := bufio.NewReaderSize(pipe, 64*1024)
	for {
		line, isPrefix, err := reader.ReadLine()
		if err != nil {
			break
		}
		text := string(line)
		if !isPrefix {
			text += "\n"
		}
		output <- text
	}
	closed <- true
}
