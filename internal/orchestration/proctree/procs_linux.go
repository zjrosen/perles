package proctree

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// markedPIDs returns the PIDs, other than self, whose environment contains
// marker (a NUL-delimited KEY=VALUE entry). Processes whose environment can't
// be read (another user's, or exited) are skipped.
func markedPIDs(marker []byte, self int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		env, err := os.ReadFile(filepath.Join("/proc", e.Name(), "environ"))
		if err != nil {
			continue
		}
		if environHas(env, marker) {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// groupHasLiveMember reports whether process group pgid has a member that is
// not a zombie. kill(-pgid, 0) can't tell: it succeeds while the group holds
// only an exited leader that has not been reaped yet.
func groupHasLiveMember(pgid int) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return groupSignalable(pgid)
	}
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		state, pgrp, ok := parseStat(stat)
		if ok && pgrp == pgid && state != 'Z' && state != 'X' {
			return true
		}
	}
	return false
}

// parseStat returns the state and process group from /proc/<pid>/stat:
// "pid (comm) state ppid pgrp ...", where comm may hold spaces and parens.
func parseStat(stat []byte) (byte, int, bool) {
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 || end+2 >= len(stat) {
		return 0, 0, false
	}
	fields := strings.Fields(string(stat[end+2:]))
	if len(fields) < 3 || len(fields[0]) != 1 {
		return 0, 0, false
	}
	pgrp, err := strconv.Atoi(fields[2])
	if err != nil {
		return 0, 0, false
	}
	return fields[0][0], pgrp, true
}

// setParentDeathSignal makes the kernel SIGKILL the CLI if perles dies first,
// as a backstop for a perles that is killed outright (SIGKILL, OOM).
//
// Pdeathsig fires when the OS *thread* that forked the CLI exits, not when the
// process does (golang/go#27505). The Go runtime only ends a thread when a
// goroutine that called runtime.LockOSThread exits without unlocking it, so this
// is safe only while no code that can spawn a CLI does that.
// TestNoLockOSThreadInProductionCode guards it.
func setParentDeathSignal(attr *syscall.SysProcAttr) {
	attr.Pdeathsig = syscall.SIGKILL
}
