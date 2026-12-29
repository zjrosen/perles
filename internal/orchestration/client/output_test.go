package client

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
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

// runParseOutput runs parseOutput to completion on r and returns the events.
func runParseOutput(t *testing.T, r io.Reader) (*BaseProcess, []OutputEvent) {
	t.Helper()
	bp := newReaderProcess(r)
	bp.wg.Add(1)
	go bp.parseOutput()
	var evs []OutputEvent
	for ev := range bp.Events() {
		evs = append(evs, ev)
	}
	return bp, evs
}

// A line longer than MaxOutputLineBytes is dropped: the lines around it are
// delivered intact, no error is reported and the CLI is not stopped.
func TestParseOutput_OversizeLine_IsDropped(t *testing.T) {
	for name, tc := range map[string]struct {
		size int
		term string // "" for the last line, with no terminator
	}{
		"one byte over":         {size: MaxOutputLineBytes + 1, term: "\n"},
		"one byte over at CRLF": {size: MaxOutputLineBytes + 1, term: "\r\n"},
		"far over":              {size: 3 * MaxOutputLineBytes, term: "\n"},
		"one byte over final":   {size: MaxOutputLineBytes + 1},
		"far over final":        {size: 3 * MaxOutputLineBytes},
	} {
		t.Run(name, func(t *testing.T) {
			want := []string{`{"type":"before"}`}
			input := want[0] + "\n" + jsonLine(tc.size) + tc.term
			if tc.term != "" {
				want = append(want, `{"type":"after"}`)
				input += want[1] + "\n"
			}
			bp, evs := runParseOutput(t, strings.NewReader(input))

			var got []string
			for _, ev := range evs {
				got = append(got, string(ev.Raw))
			}
			require.Equal(t, want, got)
			require.Empty(t, bp.Errors())
			require.NoError(t, bp.Context().Err(), "the CLI is not stopped")
		})
	}
}

// A terminator split across two reads of the buffer is still stripped.
func TestReadLine_TerminatorAcrossBuffers(t *testing.T) {
	for _, n := range []int{14, 15, 16, 17, 31, 32} { // around a 16-byte buffer
		want := strings.Repeat("x", n)
		r := bufio.NewReaderSize(strings.NewReader(want+"\r\n\r\nend"), 16)
		for _, line := range []string{want, ""} {
			got, size, err := readLine(r, nil)
			require.NoError(t, err)
			require.Equal(t, line, string(got))
			require.Equal(t, len(line), size)
		}
		got, size, err := readLine(r, nil)
		require.ErrorIs(t, err, io.EOF)
		require.Equal(t, "end", string(got))
		require.Equal(t, 3, size)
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
			bp, evs := runParseOutput(t, strings.NewReader(input))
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

// A CLI that writes a line over 1MB keeps running and its later output is
// delivered. Runs on Linux, macOS and Windows.
func TestSpawn_OversizeLine_KeepsRunning(t *testing.T) {
	bp, err := NewSpawnBuilder(context.Background()).
		WithExecutable(fakeclitest.Build(t), []string{
			"-line-bytes", strconv.Itoa(MaxOutputLineBytes + 1), "-tick", "10ms"}).
		WithParser(newMockParser()).
		WithProviderName("fakecli").
		Build()
	require.NoError(t, err)
	fakeclitest.KillOnCleanup(t, bp.PID())

	var types []string
	deadline := time.After(10 * time.Second)
	for len(types) < 3 {
		select {
		case ev, ok := <-bp.Events():
			require.True(t, ok, "the turn ended after %v", types)
			var line struct {
				Type string `json:"type"`
			}
			require.NoError(t, json.Unmarshal(ev.Raw, &line))
			types = append(types, line.Type)
		case <-deadline:
			t.Fatalf("no output after the oversize line; got %v", types)
		}
	}
	require.Equal(t, []string{"ready", "tick", "tick"}, types)
	require.Equal(t, StatusRunning, bp.Status())

	go func() {
		for range bp.Events() { //nolint:revive // drain so the parser never blocks
		}
	}()
	require.NoError(t, bp.Cancel())
	waitProcess(t, bp, KillGracePeriod+10*time.Second)
}

// A turn whose CLI wrote an oversize line and then exited cleanly completes.
func TestSpawn_OversizeLine_TurnCompletes(t *testing.T) {
	bp, evs, errs := runFakeCLI(t, 10*time.Second, "-line-bytes", strconv.Itoa(2*MaxOutputLineBytes), "-exit")

	require.Empty(t, errs)
	require.Equal(t, StatusCompleted, bp.Status())
	require.Len(t, evs, 1, "only the ready line")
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
