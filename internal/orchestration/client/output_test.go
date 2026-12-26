package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/internal/fakecli/fakeclitest"
)

// jsonLine returns a {"type":"big","pad":"xx..."} line of exactly n bytes,
// without a terminator.
func jsonLine(n int) string {
	const head, tail = `{"type":"big","pad":"`, `"}`
	return head + strings.Repeat("x", n-len(head)-len(tail)) + tail
}

// rawParser parses every line into an event of type EventSystem, except a
// line starting with "skip", which it skips.
func rawParser(line []byte) (OutputEvent, error) {
	if strings.HasPrefix(string(line), "skip") {
		return OutputEvent{}, ErrSkipEvent
	}
	return OutputEvent{Type: EventSystem, SubType: "raw"}, nil
}

// newReaderProcess returns a BaseProcess reading stdout from r, with no CLI.
func newReaderProcess(r io.Reader) *BaseProcess {
	ctx, cancel := context.WithCancel(context.Background())
	return NewBaseProcess(ctx, cancel, nil, io.NopCloser(r), nil, "/tmp",
		WithParseEventFunc(rawParser), WithProviderName("test"))
}

// runParseOutput runs parseOutput to completion on r and returns the events
// and the output error it recorded.
func runParseOutput(t *testing.T, r io.Reader) (*BaseProcess, []OutputEvent, error) {
	t.Helper()
	bp := newReaderProcess(r)
	bp.wg.Add(1)
	go bp.parseOutput()
	var evs []OutputEvent
	for ev := range bp.Events() {
		evs = append(evs, ev)
	}
	bp.mu.RLock()
	defer bp.mu.RUnlock()
	return bp, evs, bp.outputErr
}

// D15: a line longer than MaxOutputLineBytes fails the turn with
// ErrOutputLineTooLarge and stops the CLI (the process context is cancelled);
// nothing after it is delivered as if the turn went on.
func TestParseOutput_OversizeLine_FailsTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		size int
		term string // "" for the last line, with no terminator
	}{
		// Max+1 bytes and "\n" fit the Max+2 scan buffer: the length check.
		"one byte over": {size: MaxOutputLineBytes + 1, term: "\n"},
		// Max+1 bytes, "\r" and "\n" do not fit: bufio.ErrTooLong.
		"one byte over at CRLF": {size: MaxOutputLineBytes + 1, term: "\r\n"},
		// Far over the scan buffer: bufio.ErrTooLong.
		"over the scan buffer": {size: 2 * MaxOutputLineBytes, term: "\n"},
		// The last line at EOF, no terminator: the length check.
		"one byte over final": {size: MaxOutputLineBytes + 1},
	} {
		t.Run(name, func(t *testing.T) {
			input := `{"type":"before"}` + "\n" + jsonLine(tc.size) + tc.term
			if tc.term != "" {
				input += `{"type":"after"}` + "\n"
			}
			bp, evs, err := runParseOutput(t, strings.NewReader(input))

			require.ErrorIs(t, err, ErrOutputLineTooLarge)
			require.Contains(t, err.Error(), "test: ")
			require.Len(t, evs, 1, "only the line before the oversize one is delivered")
			require.Equal(t, `{"type":"before"}`, string(evs[0].Raw))
			require.ErrorIs(t, bp.Context().Err(), context.Canceled, "the CLI is stopped")
		})
	}
}

// D15 boundary: the limit counts the line without its terminator. A line of
// exactly MaxOutputLineBytes (1MB) is accepted, with "\n", with "\r\n" and as
// the last line without a terminator; so is a line one byte shorter.
func TestParseOutput_LineAtLimit_IsParsed(t *testing.T) {
	for name, tc := range map[string]struct {
		size  int
		term  string
		final bool // the last line, with no terminator
	}{
		"just under":        {size: MaxOutputLineBytes - 1, term: "\n"},
		"exactly 1MB":       {size: MaxOutputLineBytes, term: "\n"},
		"exactly 1MB CRLF":  {size: MaxOutputLineBytes, term: "\r\n"},
		"exactly 1MB final": {size: MaxOutputLineBytes, final: true},
	} {
		t.Run(name, func(t *testing.T) {
			input, want := jsonLine(tc.size)+tc.term, 2
			if tc.final {
				want = 1
			} else {
				input += `{"type":"after"}` + "\n"
			}
			bp, evs, err := runParseOutput(t, strings.NewReader(input))
			require.NoError(t, err)
			require.Len(t, evs, want)
			require.Len(t, evs[0].Raw, tc.size)
			require.NoError(t, bp.Context().Err())
		})
	}
}

// The last-event time (the seam the idle watchdog consumes) is updated for
// every line read: parsed events, lines the parser skips and empty lines. It
// keeps its monotonic clock reading.
func TestParseOutput_UpdatesLastEventTimePerEvent(t *testing.T) {
	pr, pw := io.Pipe()
	bp := newReaderProcess(pr)
	require.True(t, bp.LastEventTime().IsZero(), "zero before any output")
	bp.wg.Add(1)
	go bp.parseOutput()

	prev := time.Time{}
	for i := range 3 {
		before := time.Now()
		_, err := fmt.Fprintf(pw, "{\"n\":%d}\n", i)
		require.NoError(t, err)
		ev := <-bp.Events()
		got := bp.LastEventTime()
		require.False(t, got.Before(before), "event %d: last-event time %v is before the write at %v", i, got, before)
		require.True(t, got.After(prev), "event %d: last-event time did not advance", i)
		require.False(t, got.After(ev.Timestamp), "recorded no later than the event's timestamp")
		prev = got
		time.Sleep(2 * time.Millisecond)
	}
	require.NotEqual(t, prev.String(), prev.Round(0).String(), "keeps the monotonic clock reading")

	// A skipped line and an empty line still count as output. They produce no
	// event, so a parsed line after each shows parseOutput has read them.
	for _, line := range []string{"skip me", ""} {
		before := time.Now()
		_, err := fmt.Fprintf(pw, "%s\n", line)
		require.NoError(t, err)
		require.Eventually(t, func() bool { return !bp.LastEventTime().Before(before) },
			time.Second, time.Millisecond, "line %q updates the last-event time", line)
		_, err = fmt.Fprintln(pw, `{"n":"after"}`)
		require.NoError(t, err)
		<-bp.Events()
	}
	require.NoError(t, pw.Close())
	for range bp.Events() { //nolint:revive // wait for parseOutput to finish
	}
}

// drainOutput closes pipes a process outside the tree still holds open, so
// waitForCompletion never hangs on them.
func TestDrainOutput_ClosesHeldPipesAfterTimeout(t *testing.T) {
	stdoutR, stdoutW := io.Pipe()
	stderrR, stderrW := io.Pipe()
	t.Cleanup(func() {
		require.NoError(t, stdoutW.Close())
		require.NoError(t, stderrW.Close())
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bp := NewBaseProcess(ctx, cancel, nil, stdoutR, stderrR, "/tmp", WithParseEventFunc(rawParser))
	bp.drainTimeout = 50 * time.Millisecond
	bp.wg.Add(2)
	go bp.parseOutput()
	go bp.parseStderr()
	go func() {
		for range bp.Events() { //nolint:revive // drain
		}
	}()

	done := make(chan struct{})
	go func() {
		bp.drainOutput()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("drainOutput did not close the held pipes")
	}
	_, err := stdoutW.Write([]byte("x\n"))
	require.ErrorIs(t, err, io.ErrClosedPipe, "the read end was closed")
}

// runFakeCLI spawns fakecli through SpawnBuilder with args, collects every
// event until the process ends, and returns the process, the events and the
// errors it reported.
func runFakeCLI(t *testing.T, timeout time.Duration, args ...string) (*BaseProcess, []OutputEvent, []error) {
	t.Helper()
	bp, err := NewSpawnBuilder(context.Background()).
		WithExecutable(fakeclitest.Build(t), args).
		WithParser(newMockParser()).
		WithProviderName("fakecli").
		Build()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, bp.Cancel()) })

	var evs []OutputEvent
	deadline := time.After(timeout)
	for events := bp.Events(); events != nil; {
		select {
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			evs = append(evs, ev)
		case <-deadline:
			t.Fatalf("fakecli %v still running after %s", args, timeout)
		}
	}
	waitProcess(t, bp, timeout)
	var errs []error
	for err := range bp.Errors() {
		errs = append(errs, err)
	}
	return bp, evs, errs
}

// D15, fake CLI: a CLI that writes a line over 1MB and then keeps running is
// stopped, and the turn fails with ErrOutputLineTooLarge (not as a kill or a
// crash). Runs on Linux, macOS and Windows.
func TestSpawn_OversizeLine_FailsTurnWithErrOutputLineTooLarge(t *testing.T) {
	bp, evs, errs := runFakeCLI(t, KillGracePeriod+10*time.Second,
		"-line-bytes", strconv.Itoa(MaxOutputLineBytes+1))

	require.Equal(t, StatusFailed, bp.Status())
	require.Len(t, errs, 1, "one error: the oversize line, not also the kill: %v", errs)
	require.ErrorIs(t, errs[0], ErrOutputLineTooLarge)
	require.NotEmpty(t, evs)
	var ready fakeclitest.ReadyLine
	require.NoError(t, json.Unmarshal(evs[0].Raw, &ready))
	require.Equal(t, "ready", ready.Type, "output before the oversize line is delivered")
	fakeclitest.RequireGone(t, 5*time.Second, ready.PID)
}

// A CLI writing a line of exactly 1MB completes normally, with the line delivered.
func TestSpawn_LineOfExactly1MB_IsDelivered(t *testing.T) {
	bp, evs, errs := runFakeCLI(t, 10*time.Second, "-line-bytes", strconv.Itoa(MaxOutputLineBytes), "-exit")

	require.Empty(t, errs)
	require.Equal(t, StatusCompleted, bp.Status())
	require.Len(t, evs, 2)
	require.Equal(t, jsonLine(MaxOutputLineBytes), string(evs[1].Raw))
}

// The output a CLI writes right before it exits is all delivered: the pipes
// are read to EOF before they are closed, not closed by cmd.Wait as soon as
// the CLI exits.
func TestSpawn_FinalLinesBeforeExit_AreDelivered(t *testing.T) {
	const lines = 5000 // well over a pipe buffer, so some are unread at exit
	for i := range 5 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			bp, evs, errs := runFakeCLI(t, 20*time.Second, "-lines", strconv.Itoa(lines), "-exit")
			require.Empty(t, errs)
			require.Equal(t, StatusCompleted, bp.Status())
			require.Equal(t, lines+1, len(evs), "ready line plus every numbered line")
			var last struct {
				N int `json:"n"`
			}
			require.NoError(t, json.Unmarshal(evs[len(evs)-1].Raw, &last))
			require.Equal(t, lines, last.N, "the final line is delivered")
		})
	}
}

// failOutput's precedence: a Cancel that arrives after an oversize line, while
// the tree is still stopping, wins. The turn ends StatusCancelled, the way every
// cancelled turn does, and the oversize error is not sent.
func TestSpawn_OversizeLine_CancelDuringStopWins(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Windows job is terminated at once: there is no grace period to cancel in")
	}
	bp, err := NewSpawnBuilder(context.Background()).
		WithExecutable(fakeclitest.Build(t), []string{"-ignore-term", "-line-bytes", strconv.Itoa(MaxOutputLineBytes + 1)}).
		WithParser(newMockParser()).
		WithProviderName("fakecli").
		Build()
	require.NoError(t, err)
	go func() {
		for range bp.Events() { //nolint:revive // drain so the parser never blocks
		}
	}()
	fakeclitest.KillOnCleanup(t, bp.PID())

	// failOutput cancels the context; the CLI ignores SIGTERM, so it is still
	// running for the grace period.
	require.Eventually(t, func() bool { return bp.Context().Err() != nil }, 10*time.Second, time.Millisecond)
	require.Equal(t, StatusRunning, bp.Status(), "still stopping")
	require.NoError(t, bp.Cancel())

	waitProcess(t, bp, KillGracePeriod+10*time.Second)
	require.Equal(t, StatusCancelled, bp.Status())
	var errs []error
	for err := range bp.Errors() {
		errs = append(errs, err)
	}
	require.Empty(t, errs)
}
