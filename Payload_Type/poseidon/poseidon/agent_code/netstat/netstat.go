//go:build linux && (netstat || debug)

package netstat

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/tasks/taskRegistrar"
	"github.com/MythicAgents/poseidon/Payload_Type/poseidon/agent_code/pkg/utils/structs"
)

type socketTable struct {
	path  string
	proto string
	ipv6  bool
}

type socketEntry struct {
	proto         string
	recvQueue     uint64
	sendQueue     uint64
	localAddress  string
	remoteAddress string
	state         string
	inode         string
}

var socketTables = []socketTable{
	{path: "/proc/net/tcp", proto: "tcp"},
	{path: "/proc/net/tcp6", proto: "tcp6", ipv6: true},
	{path: "/proc/net/udp", proto: "udp"},
	{path: "/proc/net/udp6", proto: "udp6", ipv6: true},
}

var tcpStates = map[string]string{
	"01": "ESTABLISHED",
	"02": "SYN_SENT",
	"03": "SYN_RECV",
	"04": "FIN_WAIT1",
	"05": "FIN_WAIT2",
	"06": "TIME_WAIT",
	"07": "CLOSE",
	"08": "CLOSE_WAIT",
	"09": "LAST_ACK",
	"0A": "LISTEN",
	"0B": "CLOSING",
	"0C": "NEW_SYN_RECV",
}

func init() {
	taskRegistrar.Register("netstat", Run)
}

// Run natively reads Linux procfs to provide the equivalent of netstat -antpu
// without requiring netstat, ss, or another utility on the target.
func Run(task structs.Task) {
	msg := task.NewResponse()
	entries, err := readSocketTables()
	if err != nil {
		msg.SetError(err.Error())
		task.Job.SendResponses <- msg
		return
	}

	owners := resolveSocketOwners(entries)
	msg.UserOutput = formatSocketEntries(entries, owners)
	msg.Completed = true
	task.Job.SendResponses <- msg
}

func readSocketTables() ([]socketEntry, error) {
	entries := make([]socketEntry, 0)
	readAtLeastOne := false
	errorsFound := make([]string, 0)

	for _, table := range socketTables {
		tableEntries, err := readSocketTable(table)
		if err != nil {
			if !os.IsNotExist(err) {
				errorsFound = append(errorsFound, err.Error())
			}
			continue
		}
		readAtLeastOne = true
		entries = append(entries, tableEntries...)
	}

	if !readAtLeastOne {
		if len(errorsFound) > 0 {
			return nil, fmt.Errorf("failed to read Linux socket tables: %s", strings.Join(errorsFound, "; "))
		}
		return nil, fmt.Errorf("Linux socket tables are unavailable under /proc/net")
	}
	return entries, nil
}

func readSocketTable(table socketTable) ([]socketEntry, error) {
	file, err := os.Open(table.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	entries := make([]socketEntry, 0)
	scanner := bufio.NewScanner(file)
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		if lineNumber == 1 {
			continue
		}
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 {
			return nil, fmt.Errorf("unexpected data in %s at line %d", table.path, lineNumber)
		}

		localAddress, err := parseProcEndpoint(fields[1], table.ipv6, false)
		if err != nil {
			return nil, fmt.Errorf("parse %s line %d local address: %w", table.path, lineNumber, err)
		}
		remoteAddress, err := parseProcEndpoint(fields[2], table.ipv6, true)
		if err != nil {
			return nil, fmt.Errorf("parse %s line %d remote address: %w", table.path, lineNumber, err)
		}

		queues := strings.SplitN(fields[4], ":", 2)
		if len(queues) != 2 {
			return nil, fmt.Errorf("unexpected queue data in %s at line %d", table.path, lineNumber)
		}
		sendQueue, err := strconv.ParseUint(queues[0], 16, 64)
		if err != nil {
			return nil, fmt.Errorf("parse %s line %d send queue: %w", table.path, lineNumber, err)
		}
		recvQueue, err := strconv.ParseUint(queues[1], 16, 64)
		if err != nil {
			return nil, fmt.Errorf("parse %s line %d receive queue: %w", table.path, lineNumber, err)
		}

		state := ""
		if strings.HasPrefix(table.proto, "tcp") {
			state = tcpStates[strings.ToUpper(fields[3])]
			if state == "" {
				state = fields[3]
			}
		}
		entries = append(entries, socketEntry{
			proto:         table.proto,
			recvQueue:     recvQueue,
			sendQueue:     sendQueue,
			localAddress:  localAddress,
			remoteAddress: remoteAddress,
			state:         state,
			inode:         fields[9],
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", table.path, err)
	}
	return entries, nil
}

func resolveSocketOwners(entries []socketEntry) map[string][]string {
	wantedInodes := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.inode != "" && entry.inode != "0" {
			wantedInodes[entry.inode] = struct{}{}
		}
	}

	owners := make(map[string][]string)
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return owners
	}
	for _, process := range processes {
		if !process.IsDir() {
			continue
		}
		pid := process.Name()
		if _, err := strconv.Atoi(pid); err != nil {
			continue
		}

		programBytes, err := os.ReadFile(filepath.Join("/proc", pid, "comm"))
		program := strings.TrimSpace(string(programBytes))
		if err != nil || program == "" {
			program = "?"
		}

		fds, err := os.ReadDir(filepath.Join("/proc", pid, "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join("/proc", pid, "fd", fd.Name()))
			if err != nil || !strings.HasPrefix(target, "socket:[") || !strings.HasSuffix(target, "]") {
				continue
			}
			inode := strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")
			if _, wanted := wantedInodes[inode]; !wanted {
				continue
			}
			owner := pid + "/" + program
			if !contains(owners[inode], owner) {
				owners[inode] = append(owners[inode], owner)
			}
		}
	}
	for inode := range owners {
		sort.Strings(owners[inode])
	}
	return owners
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func formatSocketEntries(entries []socketEntry, owners map[string][]string) string {
	var output strings.Builder
	writer := tabwriter.NewWriter(&output, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "Proto\tRecv-Q\tSend-Q\tLocal Address\tForeign Address\tState\tPID/Program name")
	for _, entry := range entries {
		owner := "-"
		if socketOwners := owners[entry.inode]; len(socketOwners) > 0 {
			owner = strings.Join(socketOwners, ",")
		}
		fmt.Fprintf(writer, "%s\t%d\t%d\t%s\t%s\t%s\t%s\n",
			entry.proto,
			entry.recvQueue,
			entry.sendQueue,
			entry.localAddress,
			entry.remoteAddress,
			entry.state,
			owner,
		)
	}
	writer.Flush()
	return strings.TrimRight(output.String(), "\n")
}
