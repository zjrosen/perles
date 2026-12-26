// Package proctree starts AI CLI processes in their own process tree and ends
// that whole tree, not only the direct child.
//
// On Unix the CLI is the leader of a new process group (Setpgid). Stop sends
// SIGTERM to the group, waits up to a grace period for the group to empty, and
// only then sends SIGKILL. On Windows the CLI is started suspended, assigned to
// a job object created with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, then resumed,
// so every descendant is in the job; Stop terminates the job. Windows has no
// SIGTERM for a console-less child, so the grace period does not apply there.
//
// A tree lives no longer than its CLI: Release, called once the CLI has been
// waited for, kills any descendant the CLI left running (on Windows, closing
// the kill-on-close job does the same), so nothing outlives a turn.
//
// Trees are registered from Attach until Release. KillPID only acts on a
// registered tree, never on a bare PID that may have been reused, and StopAll
// stops every registered tree: perles calls it on exit, and NotifyExit runs the
// exit path on SIGHUP or SIGTERM, because a CLI in its own process group no
// longer gets the terminal's SIGHUP. On Linux the CLI also gets SIGKILL if
// perles dies (Pdeathsig), as a backstop. Pdeathsig really fires when the
// forking OS thread exits, so non-Windows production code must never call
// runtime.LockOSThread on a goroutine and then let it exit (golang/go#27505);
// TestNoLockOSThreadInProductionCode enforces that.
//
// Every CLI also carries OwnerEnvKey=<perles pid> in its environment, which its
// descendants inherit. When perles dies its agents are orphaned; on Windows the
// kernel kills them when the job handle closes, and on Unix KillOrphans finds
// them by that marker so that an ownership reclaim can end them. DetachFromOwner
// keeps a perles started inside another perles's agent from carrying (and being
// killed for) the outer perles's marker.
package proctree

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// DefaultGracePeriod is how long Stop waits between SIGTERM and SIGKILL.
const DefaultGracePeriod = 5 * time.Second

// OwnerEnvKey is the environment variable that marks a process as started by
// (a descendant of a CLI started by) the perles process with the given PID.
const OwnerEnvKey = "PERLES_OWNER_PID"

// pollInterval is how often Stop checks whether the tree has exited.
const pollInterval = 20 * time.Millisecond

// OwnerEnv returns the OwnerEnvKey=<pid> entry for the current process.
func OwnerEnv() string {
	return ownerEnvFor(os.Getpid())
}

func ownerEnvFor(pid int) string {
	return OwnerEnvKey + "=" + strconv.Itoa(pid)
}

// signaler is the platform-specific part of a Tree.
type signaler interface {
	// terminate asks the tree to exit (SIGTERM to the group, or the job is
	// terminated). A tree that is already gone is not an error.
	terminate() error
	// kill forcibly ends the tree. A tree that is already gone is not an error.
	kill() error
	// alive reports whether any process of the tree is still running.
	alive() bool
}

// stop terminates the tree and escalates to kill only if the tree is still
// alive after grace. A tree that exits within grace is never killed.
func stop(s signaler, grace time.Duration) error {
	termErr := s.terminate()
	if termErr != nil {
		termErr = fmt.Errorf("terminate process tree: %w", termErr)
	}

	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		if !s.alive() {
			return termErr
		}
		select {
		case <-deadline.C:
			if err := s.kill(); err != nil {
				return errors.Join(termErr, fmt.Errorf("kill process tree: %w", err))
			}
			return termErr
		case <-ticker.C:
		}
	}
}

// liveTree is what the registry holds: a *Tree in production.
type liveTree interface {
	Stop(grace time.Duration) error
	kill() error
}

// live holds every attached, unreleased tree by CLI PID.
var live sync.Map // int -> liveTree

func register(pid int, t liveTree)   { live.Store(pid, t) }
func unregister(pid int, t liveTree) { live.CompareAndDelete(pid, t) }

// KillPID forcibly ends the whole tree of the CLI with the given PID, if this
// process started it through Attach and has not released it yet. Any other PID
// is left alone: once a CLI has been waited for, its PID may already belong to
// an unrelated process. A CLI that has already exited is not an error.
func KillPID(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("proctree: invalid pid %d", pid)
	}
	v, ok := live.Load(pid)
	if !ok {
		return nil
	}
	return v.(liveTree).kill()
}

// StopAll stops every registered tree at once (Stop with grace) and waits for
// them. Perles calls it on its way out so that no agent outlives it.
func StopAll(grace time.Duration) error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	live.Range(func(_, v any) bool {
		t := v.(liveTree)
		wg.Go(func() {
			if err := t.Stop(grace); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		})
		return true
	})
	wg.Wait()
	return errors.Join(errs...)
}

// exitSignals end perles. SIGHUP is the terminal closing: a CLI in its own
// process group no longer receives it, so perles must stop the trees itself.
var exitSignals = []os.Signal{syscall.SIGHUP, syscall.SIGTERM}

// NotifyExit calls quit, once, with the first SIGHUP, SIGTERM or extra signal,
// so the caller runs its normal shutdown (which ends with StopAll). A second
// signal does not wait for that: beforeForceExit runs (if not nil; the TUI
// restores the terminal there), every tree is killed at once, and the process
// exits with 128+signal. The returned function stops watching.
func NotifyExit(quit func(os.Signal), beforeForceExit func(), extra ...os.Signal) (stop func()) {
	return notifyExit(quit, beforeForceExit, os.Exit, append(append([]os.Signal{}, exitSignals...), extra...))
}

func notifyExit(quit func(os.Signal), beforeForceExit func(), exit func(int), sigList []os.Signal) func() {
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, sigList...)
	done := make(chan struct{})
	go func() {
		var first os.Signal
		select {
		case first = <-sigs:
		case <-done:
			return
		}
		go quit(first)
		select {
		case s := <-sigs:
			if beforeForceExit != nil {
				beforeForceExit()
			}
			if err := StopAll(0); err != nil {
				fmt.Fprintln(os.Stderr, "perles: stopping agent processes:", err)
			}
			exit(exitCode(s))
		case <-done:
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			signal.Stop(sigs)
			close(done)
		})
	}
}

// exitCode is the shell convention for death by signal: 128+signal.
func exitCode(s os.Signal) int {
	if sig, ok := s.(syscall.Signal); ok {
		return 128 + int(sig)
	}
	return 1
}

// scrubOwnerEnv unsets an inherited OwnerEnvKey and reports whether there was
// one. See DetachFromOwner.
func scrubOwnerEnv() (bool, error) {
	if _, ok := os.LookupEnv(OwnerEnvKey); !ok {
		return false, nil
	}
	if err := os.Unsetenv(OwnerEnvKey); err != nil {
		return true, fmt.Errorf("proctree: unset %s: %w", OwnerEnvKey, err)
	}
	return true, nil
}
