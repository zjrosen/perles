package handler

import "github.com/zjrosen/perles/internal/orchestration/proctree"

// killProcess forcefully terminates a CLI and its whole process tree: the
// process group it leads on Unix (SIGKILL), or its job object on Windows.
// Every CLI is started in its own tree by client.SpawnBuilder. Only a tree
// that is still attached is killed; a PID whose CLI has already been waited
// for (it may have been reused) is left alone, and that is not an error.
func killProcess(pid int) error {
	return proctree.KillPID(pid)
}
