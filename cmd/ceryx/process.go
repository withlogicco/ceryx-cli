package main

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// pidState is what a PID file says about the server.
type pidState struct {
	pid     int
	running bool
	stale   bool // the PID file exists but its process is gone
}

// readPIDFile checks the process named in a PID file with kill(pid, 0). A missing
// file means not running.
func readPIDFile(path string) (pidState, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return pidState{}, nil
	}
	if err != nil {
		return pidState{}, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return pidState{stale: true}, nil
	}
	return pidState{pid: pid, running: alive(pid), stale: !alive(pid)}, nil
}

// alive reports whether a process exists; EPERM means it exists but isn't ours. A
// zombie (exited, not yet reaped, common when PID 1 isn't an init) counts as gone.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return (err == nil || errors.Is(err, syscall.EPERM)) && !zombie(pid)
}

// zombie reads the process state from /proc on Linux; elsewhere it reports false.
func zombie(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// The state follows the parenthesised command name, which may contain spaces.
	i := bytes.LastIndexByte(stat, ')')
	return i >= 0 && i+2 < len(stat) && stat[i+2] == 'Z'
}
