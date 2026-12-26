// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// pidFile names the background instance's pid file in the state
// directory. It holds the pid, then the URL the instance serves.
const pidFile = "localaws.pid"

func writePidFile(path string, pid int, base string) error {
	return os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"+base+"\n"), 0o644) //nolint:gosec // not secret
}

// readPidFile returns the pid and URL a pid file records; files written
// before the URL was recorded hold only the pid.
func readPidFile(path string) (pid int, base string, err error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the state directory's own file
	if err != nil {
		return 0, "", err
	}
	first, rest, _ := strings.Cut(strings.TrimSpace(string(raw)), "\n")
	pid, err = strconv.Atoi(strings.TrimSpace(first))
	if err != nil || pid <= 0 {
		return 0, "", fmt.Errorf("bad pid file %s", path)
	}
	return pid, strings.TrimSpace(rest), nil
}

// alive reports whether a process with this pid exists.
func alive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = proc.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

// liveInstance is the pid and URL in the pid file at path, if the file is
// readable and names a live process.
func liveInstance(path string) (pid int, base string, ok bool) {
	pid, base, err := readPidFile(path)
	if err != nil {
		return 0, "", false // no file, or not ours to trust: no instance
	}
	return pid, base, alive(pid)
}

// checkNoBackground refuses to start a background instance while the pid
// file names a live one. A stale or unreadable file is no instance.
func checkNoBackground(path string) error {
	pid, base, ok := liveInstance(path)
	if !ok {
		return nil
	}
	where := ""
	if base != "" {
		where = " at " + base
	}
	return fmt.Errorf("localaws is already running in the background (pid %d%s); run `localaws stop` first", pid, where)
}
