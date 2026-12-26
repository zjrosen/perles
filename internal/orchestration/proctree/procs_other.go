//go:build !windows && !linux && !darwin

package proctree

import "syscall"

// markedPIDs has no process-environment reader on this platform, so orphans
// can't be found by their marker.
func markedPIDs(_ []byte, _ int) ([]int, error) {
	return nil, nil
}

// groupHasLiveMember falls back to kill(-pgid, 0), which also counts a
// zombie member as alive.
func groupHasLiveMember(pgid int) bool {
	return groupSignalable(pgid)
}

// setParentDeathSignal is a no-op on this platform.
func setParentDeathSignal(_ *syscall.SysProcAttr) {}
