package proctree

import (
	"bytes"
	"encoding/binary"
	"syscall"

	"golang.org/x/sys/unix"
)

// darwin's sys/proc.h values.
const (
	szomb  = 5      // p_stat of a zombie
	pWexit = 0x2000 // p_flag P_WEXIT: the process is exiting
)

// markedPIDs returns the PIDs, other than self, whose environment contains
// marker (a NUL-delimited KEY=VALUE entry). Processes whose arguments can't be
// read (another user's, zombies or exited) are skipped.
func markedPIDs(marker []byte, self int) ([]int, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	var pids []int
	for i := range procs {
		pid := int(procs[i].Proc.P_pid)
		if pid <= 0 || pid == self {
			continue
		}
		args, err := unix.SysctlRaw("kern.procargs2", pid)
		if err != nil {
			continue
		}
		if environHas(procargsEnv(args), marker) {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// procargsEnv returns the environment section of a kern.procargs2 buffer:
// a native-endian int32 argc, the NUL-terminated exec path, NUL padding, argc
// NUL-terminated argv strings, then the NUL-terminated environment strings.
// It returns nil for a malformed buffer.
func procargsEnv(buf []byte) []byte {
	if len(buf) < 4 {
		return nil
	}
	argc := int(int32(binary.NativeEndian.Uint32(buf[:4]))) //nolint:gosec // G115: argc is an int32
	if argc < 0 {
		return nil
	}
	rest := buf[4:]
	// The exec path.
	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		return nil
	}
	rest = rest[end:]
	// The padding after it.
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	// argv.
	for range argc {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			return nil
		}
		rest = rest[end+1:]
	}
	return rest
}

// groupHasLiveMember reports whether process group pgid has a member that is
// neither a zombie nor exiting. kill(-pgid, 0) can't tell: darwin answers
// EPERM for a group whose members have all exited or are exiting but have not
// been reaped yet.
func groupHasLiveMember(pgid int) bool {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return groupSignalable(pgid)
	}
	for i := range procs {
		p := &procs[i].Proc
		if p.P_stat != szomb && p.P_flag&pWexit == 0 {
			return true
		}
	}
	return false
}

// setParentDeathSignal is a no-op: darwin has no parent-death signal.
func setParentDeathSignal(_ *syscall.SysProcAttr) {}
