// Command fakecli is a stand-in AI CLI for process-lifecycle tests. Tests build
// it with fakeclitest.Build. Every process it starts prints one JSON line
//
//	{"type":"ready","role":"<role>","pid":<pid>}
//
// to stdout once it is set up, then blocks until it is signalled, writing
// nothing more: by default it is a hung, silent CLI (the idle-watchdog case).
// Modes:
//
//	-fork         start a child (role "child") that shares and holds stdout
//	-ignore-term  ignore SIGTERM (the child too); only SIGKILL ends it
//	-signal-log F append "TERM <role>" to F for every SIGTERM received
//	-pid-log F    also append the ready line to F (the child too), and a
//	              {"type":"forked","role":"child",...} line as soon as the
//	              child is started
//	-lines N      after the ready line, print N lines {"type":"line","n":<i>}
//	              (i from 1 to N)
//	-line-bytes N after those, print one {"type":"big","pad":"xx..."} line of
//	              exactly N bytes, not counting its "\n"
//	-tick D       after that output, print a {"type":"tick","n":<i>} line
//	              every D until signalled: a chatty CLI that never finishes
//	-exit         exit 0 right after the ready line (a forked child stays),
//	              or after the -lines/-line-bytes output
//	-owner        act as a perles owner: start "fakecli -fork" (role "agent")
//	              in its own process tree, marked with the owner's PID, the
//	              way client.SpawnBuilder starts a CLI; on SIGHUP or SIGTERM
//	              stop every tree (proctree.NotifyExit, StopAll) and exit, the
//	              way perles shuts down
//	-detach       call proctree.DetachFromOwner first, as perles's main does
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/zjrosen/perles/internal/orchestration/proctree"
)

type options struct {
	role       string
	fork       bool
	ignoreTerm bool
	signalLog  string
	owner      bool
	exit       bool
	pidLog     string
	detach     bool
	lines      int
	lineBytes  int
	tick       time.Duration
}

func main() {
	var o options
	flag.StringVar(&o.role, "role", "cli", "role printed in the ready line")
	flag.BoolVar(&o.fork, "fork", false, "start a child that holds stdout open")
	flag.BoolVar(&o.ignoreTerm, "ignore-term", false, "ignore SIGTERM")
	flag.StringVar(&o.signalLog, "signal-log", "", "file to append received SIGTERMs to")
	flag.BoolVar(&o.owner, "owner", false, "start a forking agent in its own process tree")
	flag.StringVar(&o.pidLog, "pid-log", "", "file to append the ready line to")
	flag.BoolVar(&o.exit, "exit", false, "exit right after the ready line")
	flag.BoolVar(&o.detach, "detach", false, "drop an inherited owner marker first")
	flag.IntVar(&o.lines, "lines", 0, "number of numbered lines to print after the ready line")
	flag.IntVar(&o.lineBytes, "line-bytes", 0, "print one line of exactly this many bytes")
	flag.DurationVar(&o.tick, "tick", 0, "print a tick line at this interval until signalled")
	flag.Parse()

	if o.detach {
		if err := proctree.DetachFromOwner(); err != nil {
			fmt.Fprintln(os.Stderr, "fakecli:", err)
			os.Exit(2)
		}
	}
	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, "fakecli:", err)
		os.Exit(2)
	}
}

func run(o options) error {
	terms := make(chan os.Signal, 1)
	if o.owner {
		// Shut down like perles: stop every agent tree, then exit.
		proctree.NotifyExit(func(os.Signal) {
			code := 0
			if err := proctree.StopAll(time.Second); err != nil {
				fmt.Fprintln(os.Stderr, "fakecli: stop agents:", err)
				code = 3
			}
			os.Exit(code)
		}, nil)
		if err := startAgent(); err != nil {
			return err
		}
	} else {
		signal.Notify(terms, syscall.SIGTERM)
	}
	if o.fork {
		pid, err := startChild(o)
		if err != nil {
			return err
		}
		forked, err := json.Marshal(map[string]any{"type": "forked", "role": "child", "pid": pid})
		if err != nil {
			return err
		}
		if err := appendLine(o.pidLog, string(forked)); err != nil {
			return err
		}
	}
	ready, err := json.Marshal(map[string]any{"type": "ready", "role": o.role, "pid": os.Getpid()})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(os.Stdout, "%s\n", ready); err != nil {
		return err
	}
	if err := appendLine(o.pidLog, string(ready)); err != nil {
		return err
	}
	if err := writeOutput(o); err != nil {
		return err
	}
	if o.exit {
		return nil
	}

	var ticks <-chan time.Time
	if o.tick > 0 {
		ticker := time.NewTicker(o.tick)
		defer ticker.Stop()
		ticks = ticker.C
	}
	n := 1
	for {
		select {
		case <-ticks:
			if _, err := fmt.Fprintf(os.Stdout, "{\"type\":\"tick\",\"n\":%d}\n", n); err != nil {
				return err
			}
			n++
		case <-terms:
			if err := logSignal(o); err != nil {
				return err
			}
			if !o.ignoreTerm {
				os.Exit(0)
			}
		case <-time.After(time.Hour):
		}
	}
}

// writeOutput prints the -lines and -line-bytes output.
func writeOutput(o options) error {
	w := bufio.NewWriter(os.Stdout)
	for i := 1; i <= o.lines; i++ {
		if _, err := fmt.Fprintf(w, "{\"type\":\"line\",\"n\":%d}\n", i); err != nil {
			return err
		}
	}
	if o.lineBytes > 0 {
		const head, tail = `{"type":"big","pad":"`, `"}`
		pad := o.lineBytes - len(head) - len(tail)
		if pad < 0 {
			return fmt.Errorf("-line-bytes %d is shorter than an empty big line", o.lineBytes)
		}
		if _, err := fmt.Fprintf(w, "%s%s%s\n", head, strings.Repeat("x", pad), tail); err != nil {
			return err
		}
	}
	return w.Flush()
}

func startChild(o options) (int, error) {
	args := []string{"-role", "child"}
	if o.ignoreTerm {
		args = append(args, "-ignore-term")
	}
	if o.signalLog != "" {
		args = append(args, "-signal-log", o.signalLog)
	}
	if o.pidLog != "" {
		args = append(args, "-pid-log", o.pidLog)
	}
	child := exec.Command(os.Args[0], args...) //nolint:gosec,noctx // test helper re-executing itself
	child.Stdout = os.Stdout                   // holds the CLI's stdout open
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		return 0, err
	}
	return child.Process.Pid, nil
}

func startAgent() error {
	agent := exec.Command(os.Args[0], "-role", "agent", "-fork") //nolint:gosec,noctx // test helper re-executing itself
	agent.Stdout = os.Stdout
	agent.Stderr = os.Stderr
	agent.Env = append(os.Environ(), proctree.OwnerEnv())
	proctree.Prepare(agent)
	if err := agent.Start(); err != nil {
		return err
	}
	if _, err := proctree.Attach(agent); err != nil {
		return err
	}
	return nil
}

func logSignal(o options) error {
	return appendLine(o.signalLog, "TERM "+o.role)
}

// appendLine appends line to path; an empty path is a no-op.
func appendLine(path, line string) error {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // test-chosen log file
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(f, line); err != nil {
		return errors.Join(err, f.Close())
	}
	return f.Close()
}
