// Package fakeclitest builds the fakecli test binary and reads its output.
package fakeclitest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zjrosen/perles/internal/orchestration/proctree"
)

const pkg = "github.com/zjrosen/perles/internal/orchestration/internal/fakecli"

var (
	buildOnce sync.Once
	build     struct {
		path string
		err  error
		out  []byte
	}
)

// Run runs the tests and removes the fakecli build, for TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(fakeclitest.Run(m)) }
func Run(m *testing.M) int {
	code := m.Run()
	if build.path != "" {
		if err := os.RemoveAll(filepath.Dir(build.path)); err != nil {
			fmt.Fprintln(os.Stderr, "fakeclitest: remove build:", err)
		}
	}
	return code
}

// Build compiles fakecli once per test binary and returns its path. Use Run in
// TestMain to remove it afterwards.
func Build(tb testing.TB) string {
	tb.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "fakecli-")
		if err != nil {
			build.err = err
			return
		}
		name := "fakecli"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		build.path = filepath.Join(dir, name)
		//nolint:gosec // fixed package path and a temp output path, test-only build
		cmd := exec.CommandContext(context.Background(), "go", "build", "-o", build.path, pkg)
		build.out, build.err = cmd.CombinedOutput()
	})
	if build.err != nil {
		tb.Fatalf("build fakecli: %v\n%s", build.err, build.out)
	}
	return build.path
}

// ReadyLine is the line every fakecli process prints once it is set up.
type ReadyLine struct {
	Type string `json:"type"`
	Role string `json:"role"`
	PID  int    `json:"pid"`
}

// ReadReady reads ready lines from r until it has one per role in roles, and
// returns their PIDs by role. It fails the test after timeout.
func ReadReady(tb testing.TB, r io.Reader, timeout time.Duration, roles ...string) map[string]int {
	tb.Helper()
	got := make(chan map[string]int, 1)
	go func() {
		pids := make(map[string]int)
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			var line ReadyLine
			if json.Unmarshal(sc.Bytes(), &line) != nil || line.Type != "ready" {
				continue
			}
			pids[line.Role] = line.PID
			if hasAll(pids, roles) {
				break
			}
		}
		got <- pids
	}()
	select {
	case pids := <-got:
		if !hasAll(pids, roles) {
			tb.Fatalf("fakecli output ended before ready lines for %v (got %v)", roles, pids)
		}
		return pids
	case <-time.After(timeout):
		tb.Fatalf("timed out after %s waiting for fakecli ready lines for %v", timeout, roles)
		return nil
	}
}

// ReadPIDLog waits until the -pid-log file at path holds a ready (or forked)
// line for every role, and returns their PIDs by role. It fails the test after timeout.
func ReadPIDLog(tb testing.TB, path string, timeout time.Duration, roles ...string) map[string]int {
	tb.Helper()
	deadline := time.Now().Add(timeout)
	for {
		pids := make(map[string]int)
		if data, err := os.ReadFile(path); err == nil { //nolint:gosec // test-chosen temp file
			for raw := range strings.SplitSeq(string(data), "\n") {
				var line ReadyLine
				if json.Unmarshal([]byte(raw), &line) == nil && (line.Type == "ready" || line.Type == "forked") {
					pids[line.Role] = line.PID
				}
			}
		}
		if hasAll(pids, roles) {
			return pids
		}
		if time.Now().After(deadline) {
			tb.Fatalf("timed out after %s waiting for %v in %s (got %v)", timeout, roles, path, pids)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func hasAll(pids map[string]int, roles []string) bool {
	for _, r := range roles {
		if pids[r] == 0 {
			return false
		}
	}
	return true
}

// RequireGone fails the test unless every pid has exited (and been reaped)
// within timeout.
func RequireGone(tb testing.TB, timeout time.Duration, pids ...int) {
	tb.Helper()
	deadline := time.Now().Add(timeout)
	for _, pid := range pids {
		for proctree.Alive(pid) {
			if time.Now().After(deadline) {
				tb.Fatalf("process %d still running after %s", pid, timeout)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// KillOnCleanup makes sure pids do not outlive the test if it fails early.
// Call it as soon as the PIDs are known, while the processes are alive: it
// takes an *os.Process for each right away and kills through that handle
// later, not through the bare PID, which may have been reused by then. On
// Linux (pidfd) and Windows (process handle) the handle stays bound to the
// original process; on darwin it is a PID, so a process that has already
// exited is skipped.
func KillOnCleanup(tb testing.TB, pids ...int) {
	tb.Helper()
	procs := make([]*os.Process, 0, len(pids))
	for _, pid := range pids {
		p, err := os.FindProcess(pid)
		if err != nil {
			continue // already gone
		}
		procs = append(procs, p)
	}
	tb.Cleanup(func() {
		for _, p := range procs {
			if !proctree.Alive(p.Pid) {
				continue
			}
			if err := p.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				tb.Logf("cleanup: kill %d: %v", p.Pid, err)
			}
		}
	})
}
