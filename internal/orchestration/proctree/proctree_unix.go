//go:build !windows

package proctree

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// Tree is a started CLI and its descendants: on Unix, the process group the
// CLI leads.
type Tree struct {
	pid int // the CLI's PID, which is also the group's PGID

	mu       sync.Mutex
	released bool
}

// Prepare configures cmd, before Start, to run in its own process tree.
func Prepare(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = 0
	setParentDeathSignal(cmd.SysProcAttr)
}

// Attach returns the Tree of a cmd that was prepared with Prepare and started,
// and registers it for KillPID and StopAll until Release.
func Attach(cmd *exec.Cmd) (*Tree, error) {
	if cmd.Process == nil {
		return nil, errors.New("proctree: command not started")
	}
	t := &Tree{pid: cmd.Process.Pid}
	register(t.pid, t)
	return t, nil
}

// Stop sends SIGTERM to the tree, then SIGKILL if it is still alive after
// grace. It is a no-op once the tree has been released.
func (t *Tree) Stop(grace time.Duration) error {
	return stop(t, grace)
}

// Release is called once the CLI itself has been waited for. It kills any
// descendant still running in the tree, so nothing outlives the turn, and
// unregisters the tree: from then on the PID may belong to another process,
// so nothing signals it again. It is safe to call more than once.
func (t *Tree) Release() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.released {
		return nil
	}
	t.released = true
	unregister(t.pid, t)
	if !groupHasLiveMember(t.pid) {
		return nil
	}
	return signalGroup(t.pid, syscall.SIGKILL)
}

func (t *Tree) terminate() error { return t.signal(syscall.SIGTERM) }
func (t *Tree) kill() error      { return t.signal(syscall.SIGKILL) }

func (t *Tree) signal(sig syscall.Signal) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.released {
		return nil
	}
	return signalGroup(t.pid, sig)
}

func (t *Tree) alive() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.released && groupHasLiveMember(t.pid)
}

// Alive reports whether a process with the given PID exists (a zombie that
// has not been reaped yet counts as alive).
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	// EPERM: the process exists but belongs to another user.
	return err == nil || errors.Is(err, syscall.EPERM)
}

// sysKill is kill(2); tests replace it to reach errors a real kill can't
// produce safely.
var sysKill = syscall.Kill

// signalGroup sends sig to process group pgid. A group that no longer exists,
// or holds only zombies (darwin answers EPERM for those), is not an error.
func signalGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 0 {
		return fmt.Errorf("proctree: invalid process group %d", pgid)
	}
	err := ignoreGone(sysKill(-pgid, sig))
	if errors.Is(err, syscall.EPERM) && !groupHasLiveMember(pgid) {
		return nil
	}
	return err
}

// groupSignalable reports whether kill(-pgid, 0) finds the group.
func groupSignalable(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func ignoreGone(err error) error {
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// KillOrphans SIGKILLs every process that carries ownerPID's OwnerEnv marker,
// with its process group. Call it only for an owner that is dead: those
// processes are agents (and their descendants) that a dead perles left
// behind. It returns how many marked processes it found.
func KillOrphans(ownerPID int) (int, error) {
	if ownerPID <= 0 {
		return 0, fmt.Errorf("proctree: invalid owner pid %d", ownerPID)
	}
	marker := []byte("\x00" + ownerEnvFor(ownerPID) + "\x00")
	self := syscall.Getpid()

	seen := make(map[int]bool)
	var errs []error
	// A marked process may fork while we scan; the SIGKILL stops that, so a
	// second pass picks up any process created during the first.
	for range 3 {
		pids, err := markedPIDs(marker, self)
		if err != nil {
			return len(seen), fmt.Errorf("proctree: list processes: %w", err)
		}
		fresh := 0
		for _, pid := range pids {
			if seen[pid] {
				continue // already SIGKILLed; it has not been reaped yet
			}
			seen[pid] = true
			fresh++
			if pgid, err := syscall.Getpgid(pid); err == nil && pgid != syscall.Getpgrp() {
				if err := signalGroup(pgid, syscall.SIGKILL); err != nil {
					errs = append(errs, fmt.Errorf("group %d: %w", pgid, err))
				}
			}
			if err := ignoreGone(syscall.Kill(pid, syscall.SIGKILL)); err != nil {
				errs = append(errs, fmt.Errorf("pid %d: %w", pid, err))
			}
		}
		if fresh == 0 {
			break
		}
	}
	return len(seen), errors.Join(errs...)
}

// DetachFromOwner makes sure this process does not carry an OwnerEnvKey marker
// it inherited, as a perles started from another perles's agent shell does.
// Otherwise the outer perles's reclaim would find and kill it as one of the
// outer perles's orphans. Unsetting the variable is not enough, since the scan
// reads the environment the process was started with, so when the marker is
// present the process re-executes itself without it. Call it first thing in
// main; it only returns if there was no marker or the re-exec failed.
func DetachFromOwner() error {
	inherited, err := scrubOwnerEnv()
	if err != nil || !inherited {
		return err
	}
	return reexecSelf()
}

// reexecSelf replaces this process with a fresh run of its own executable,
// with the same arguments and the current (scrubbed) environment.
func reexecSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("proctree: re-exec without %s: %w", OwnerEnvKey, err)
	}
	if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil { //nolint:gosec // re-executing ourselves
		return fmt.Errorf("proctree: re-exec without %s: %w", OwnerEnvKey, err)
	}
	return nil
}
