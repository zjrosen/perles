//go:build windows

package proctree

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// stillActive is the exit code GetExitCodeProcess reports for a running process.
const stillActive = 259

// Tree is a started CLI and its descendants: on Windows, a job object that
// holds the CLI from before its first instruction ran.
type Tree struct {
	pid int

	mu  sync.Mutex
	job windows.Handle // 0 once released
}

// Prepare configures cmd, before Start, to start suspended so that Attach can
// put it in a job object before it can create any child process.
func Prepare(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
}

// Attach puts a cmd that was prepared with Prepare and started into a new job
// object that kills every process in it when its last handle closes, then
// resumes the cmd. On error the cmd is left suspended; the caller must kill it.
func Attach(cmd *exec.Cmd) (*Tree, error) {
	if cmd.Process == nil {
		return nil, errors.New("proctree: command not started")
	}
	pid := cmd.Process.Pid

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("proctree: create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil { //nolint:gosec // G103: Win32 struct pointer
		return nil, errors.Join(fmt.Errorf("proctree: configure job object: %w", err), windows.CloseHandle(job))
	}
	if err := assign(job, pid); err != nil {
		return nil, errors.Join(err, windows.CloseHandle(job))
	}

	t := &Tree{pid: pid, job: job}
	register(pid, t)
	if err := resume(pid); err != nil {
		// The job still holds the suspended process; closing it kills it.
		if relErr := t.Release(); relErr != nil {
			err = errors.Join(err, relErr)
		}
		return nil, err
	}
	return t, nil
}

func assign(job windows.Handle, pid int) error {
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid)) //nolint:gosec // G115: Windows PIDs are DWORDs
	if err != nil {
		return fmt.Errorf("proctree: open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(proc) //nolint:errcheck // read-only handle cleanup
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		return fmt.Errorf("proctree: assign process %d to job: %w", pid, err)
	}
	return nil
}

// resume resumes every thread of a process started with CREATE_SUSPENDED.
func resume(pid int) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("proctree: snapshot threads: %w", err)
	}
	defer windows.CloseHandle(snap) //nolint:errcheck // snapshot handle cleanup

	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	resumed := 0
	for err = windows.Thread32First(snap, &entry); err == nil; err = windows.Thread32Next(snap, &entry) {
		if entry.OwnerProcessID != uint32(pid) { //nolint:gosec // G115: Windows PIDs are DWORDs
			continue
		}
		thread, openErr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if openErr != nil {
			return fmt.Errorf("proctree: open thread %d: %w", entry.ThreadID, openErr)
		}
		_, resumeErr := windows.ResumeThread(thread)
		closeErr := windows.CloseHandle(thread)
		if resumeErr != nil {
			return fmt.Errorf("proctree: resume thread %d: %w", entry.ThreadID, resumeErr)
		}
		if closeErr != nil {
			return fmt.Errorf("proctree: close thread %d: %w", entry.ThreadID, closeErr)
		}
		resumed++
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return fmt.Errorf("proctree: list threads: %w", err)
	}
	if resumed == 0 {
		return fmt.Errorf("proctree: no thread found for process %d", pid)
	}
	return nil
}

// Stop terminates the job. Windows has no SIGTERM for a console-less child, so
// the job is ended at once; grace only bounds the wait for it to empty.
func (t *Tree) Stop(grace time.Duration) error {
	return stop(t, grace)
}

// Release closes the job handle. The job is created with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, so any descendant still running ends too.
// It is safe to call more than once.
func (t *Tree) Release() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job == 0 {
		return nil
	}
	unregister(t.pid, t)
	err := windows.CloseHandle(t.job)
	t.job = 0
	if err != nil {
		return fmt.Errorf("proctree: close job object: %w", err)
	}
	return nil
}

func (t *Tree) terminate() error { return t.terminateJob() }
func (t *Tree) kill() error      { return t.terminateJob() }

func (t *Tree) terminateJob() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job == 0 {
		return nil
	}
	if err := windows.TerminateJobObject(t.job, 1); err != nil {
		return fmt.Errorf("proctree: terminate job object: %w", err)
	}
	return nil
}

// jobBasicAccounting mirrors JOBOBJECT_BASIC_ACCOUNTING_INFORMATION.
type jobBasicAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

func (t *Tree) alive() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job == 0 {
		return false
	}
	var info jobBasicAccounting
	if err := windows.QueryInformationJobObject(t.job, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil { //nolint:gosec // G103: Win32 struct pointer
		return false
	}
	return info.ActiveProcesses > 0
}

// Alive reports whether a process with the given PID is still running.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)) //nolint:gosec // G115: Windows PIDs are DWORDs
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h) //nolint:errcheck // query handle cleanup
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}

// KillOrphans ends what a dead owner left running. On Windows there is
// nothing left to find: every CLI's job is created with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE and only its owner holds the job handle,
// so the kernel killed the owner's whole tree when the owner died.
func KillOrphans(ownerPID int) (int, error) {
	if ownerPID <= 0 {
		return 0, fmt.Errorf("proctree: invalid owner pid %d", ownerPID)
	}
	return 0, nil
}

// DetachFromOwner drops an OwnerEnvKey marker this process inherited (a perles
// started from another perles's agent shell), so its own children never carry
// the outer perles's marker. Windows has no marker scan to hide from: a dead
// owner's tree ends with its kill-on-close job.
func DetachFromOwner() error {
	_, err := scrubOwnerEnv()
	return err
}
