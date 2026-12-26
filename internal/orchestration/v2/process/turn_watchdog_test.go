package process

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// stoppableProcess is a HeadlessProcess whose Cancel ends the turn, the way a
// real CLI's channels close once its process tree is stopped. Like
// client.BaseProcess, Cancel is a no-op once the process is terminal. The
// channels are only closed by end, under mu, and send never writes to a closed
// channel, so test goroutines can produce events while the loop cancels.
type stoppableProcess struct {
	events  chan client.OutputEvent
	errors  chan error
	hold    bool // Cancel marks the process cancelled but leaves the channels open; the test calls end
	cancels atomic.Int32
	mu      sync.Mutex
	status  client.ProcessStatus
	closed  bool
	// eventsClosed: closeEvents closed events ahead of end.
	eventsClosed bool
}

func newStoppableProcess(buffer int) *stoppableProcess {
	return &stoppableProcess{
		events: make(chan client.OutputEvent, buffer),
		errors: make(chan error, 10),
		status: client.StatusRunning,
	}
}

func (s *stoppableProcess) Events() <-chan client.OutputEvent { return s.events }
func (s *stoppableProcess) Errors() <-chan error              { return s.errors }
func (s *stoppableProcess) SessionRef() string                { return "" }
func (s *stoppableProcess) IsRunning() bool                   { return s.Status() == client.StatusRunning }
func (s *stoppableProcess) WorkDir() string                   { return "/tmp" }
func (s *stoppableProcess) PID() int                          { return 1 }
func (s *stoppableProcess) Wait() error                       { return nil }

func (s *stoppableProcess) Status() client.ProcessStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *stoppableProcess) Cancel() error {
	s.cancels.Add(1)
	s.mu.Lock()
	if s.status.IsTerminal() {
		s.mu.Unlock()
		return nil
	}
	s.status = client.StatusCancelled
	s.mu.Unlock()
	if !s.hold {
		s.end(client.StatusCancelled)
	}
	return nil
}

// exit records that the CLI exited with status, as waitForCompletion does,
// before the channels close (call end for that).
func (s *stoppableProcess) exit(status client.ProcessStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status == client.StatusRunning {
		s.status = status
	}
}

// end closes both channels once. A process that is still running gets status;
// a cancelled one stays cancelled, as in BaseProcess.
func (s *stoppableProcess) end(status client.ProcessStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.status == client.StatusRunning {
		s.status = status
	}
	s.closed = true
	if !s.eventsClosed {
		s.eventsClosed = true
		close(s.events)
	}
	close(s.errors)
}

// send delivers ev unless the channels are closed or the buffer is full, and
// reports whether it did.
func (s *stoppableProcess) send(ev client.OutputEvent) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.eventsClosed {
		return false
	}
	select {
	case s.events <- ev:
		return true
	default:
		return false
	}
}

// sendErr delivers err unless the channels are closed or the buffer is full.
func (s *stoppableProcess) sendErr(err error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	select {
	case s.errors <- err:
		return true
	default:
		return false
	}
}

// closeEvents closes only the events channel, as parseOutput does at stdout EOF
// while the CLI is still exiting; end closes the errors channel later.
func (s *stoppableProcess) closeEvents() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.eventsClosed {
		s.eventsClosed = true
		close(s.events)
	}
}

// eventSourceProcess also reports stdout activity through LastEventTime, as
// client.BaseProcess does, including lines that never become events.
type eventSourceProcess struct {
	*stoppableProcess
	last atomic.Int64 // nanoseconds after base of the last stdout line
	base time.Time
}

func (e *eventSourceProcess) touch() { e.last.Store(int64(time.Since(e.base))) }

func (e *eventSourceProcess) LastEventTime() time.Time {
	return e.base.Add(time.Duration(e.last.Load()))
}

// turnResult waits for the single ProcessTurnCompleteCommand of a turn.
func turnResult(t *testing.T, sub *mockCommandSubmitter, timeout time.Duration) *command.ProcessTurnCompleteCommand {
	t.Helper()
	require.Eventually(t, func() bool { return len(sub.getSubmitted()) > 0 }, timeout, 5*time.Millisecond,
		"the turn never completed")
	cmds := sub.getSubmitted()
	require.Len(t, cmds, 1)
	cmd, ok := cmds[0].(*command.ProcessTurnCompleteCommand)
	require.True(t, ok)
	return cmd
}

func assistantEvent(text string) client.OutputEvent {
	return client.OutputEvent{
		Type:    client.EventAssistant,
		Message: &client.MessageContent{Content: []client.ContentBlock{{Type: "text", Text: text}}},
	}
}

// D14: a CLI that goes silent is cancelled once turn_idle_timeout passes, and
// the turn fails with ErrTurnIdleTimeout ("timed out"), not as a crash.
func TestWatchdog_SilentTurn_FailsWithErrTurnIdleTimeout(t *testing.T) {
	mp := newStoppableProcess(10)
	sub := &mockCommandSubmitter{}
	p := New("worker-1", repository.RoleWorker, mp, sub, nil,
		WithTurnTimeouts(TurnTimeouts{Idle: 100 * time.Millisecond}))
	start := time.Now()
	p.Start()
	defer p.Stop()

	cmd := turnResult(t, sub, 5*time.Second)
	require.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond, "not before the idle timeout")
	require.False(t, cmd.Succeeded)
	require.ErrorIs(t, cmd.Error, ErrTurnIdleTimeout)
	require.Contains(t, cmd.Error.Error(), "timed out")
	require.Contains(t, cmd.Error.Error(), "orchestration.turn_idle_timeout")
	require.EqualValues(t, 1, mp.cancels.Load(), "the CLI was cancelled once")
	require.Contains(t, p.Output().Lines(), "⚠️ "+cmd.Error.Error(), "the process pane shows why")
}

// Output events reset the idle timer: a long, chatty turn is not killed.
func TestWatchdog_OutputEventsResetIdleTimer(t *testing.T) {
	mp := newStoppableProcess(10)
	sub := &mockCommandSubmitter{}
	const idle = 500 * time.Millisecond
	p := New("worker-1", repository.RoleWorker, mp, sub, nil, WithTurnTimeouts(TurnTimeouts{Idle: idle}))
	p.Start()
	defer p.Stop()

	// Emit for 3x the idle timeout, an event every 20ms (25x margin).
	deadline := time.Now().Add(3 * idle)
	for time.Now().Before(deadline) {
		require.True(t, mp.send(assistantEvent("working")), "the turn ended early")
		time.Sleep(20 * time.Millisecond)
	}
	require.Empty(t, sub.getSubmitted(), "a chatty turn is not timed out")
	mp.end(client.StatusCompleted)

	cmd := turnResult(t, sub, 5*time.Second)
	require.True(t, cmd.Succeeded)
	require.NoError(t, cmd.Error)
	require.Zero(t, mp.cancels.Load())
}

// Stdout lines that never become events (skipped or unparsed) also count:
// the watchdog reads the process's LastEventTime when it has one.
func TestWatchdog_LastEventTimeResetsIdleTimer(t *testing.T) {
	ep := &eventSourceProcess{stoppableProcess: newStoppableProcess(10), base: time.Now()}
	sub := &mockCommandSubmitter{}
	const idle = 500 * time.Millisecond
	p := New("worker-1", repository.RoleWorker, ep, sub, nil, WithTurnTimeouts(TurnTimeouts{Idle: idle}))
	p.Start()
	defer p.Stop()

	deadline := time.Now().Add(3 * idle)
	for time.Now().Before(deadline) {
		ep.touch() // a stdout line, but no event on the channel
		time.Sleep(20 * time.Millisecond)
	}
	require.Empty(t, sub.getSubmitted(), "stdout activity without events keeps the turn alive")

	// Then the CLI goes silent.
	cmd := turnResult(t, sub, 5*time.Second)
	require.ErrorIs(t, cmd.Error, ErrTurnIdleTimeout)
	require.EqualValues(t, 1, ep.cancels.Load())
}

// turn_max_duration > 0 ends a turn that keeps emitting past the cap.
func TestWatchdog_MaxDuration_EndsChattyTurn(t *testing.T) {
	mp := newStoppableProcess(10)
	sub := &mockCommandSubmitter{}
	const maxDur = 200 * time.Millisecond
	p := New("worker-1", repository.RoleWorker, mp, sub, nil,
		WithTurnTimeouts(TurnTimeouts{Idle: time.Minute, Max: maxDur}))
	start := time.Now()
	p.Start()
	defer p.Stop()

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			mp.send(assistantEvent("still going")) // false once the turn ended
		}
	}()

	cmd := turnResult(t, sub, 5*time.Second)
	require.GreaterOrEqual(t, time.Since(start), maxDur)
	require.False(t, cmd.Succeeded)
	require.ErrorIs(t, cmd.Error, ErrTurnMaxDuration)
	require.NotErrorIs(t, cmd.Error, ErrTurnIdleTimeout)
	require.Contains(t, cmd.Error.Error(), "timed out")
	require.Contains(t, cmd.Error.Error(), "orchestration.turn_max_duration")
}

// turn_idle_timeout: 0 and turn_max_duration: 0 disable the watchdog: a
// silent CLI is not cancelled. Negative values (only reachable without config
// validation, e.g. from code) are treated the same.
func TestWatchdog_ZeroDisables(t *testing.T) {
	for name, timeouts := range map[string]TurnTimeouts{
		"zero":     {},
		"negative": {Idle: -time.Second, Max: -time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			mp := newStoppableProcess(10)
			sub := &mockCommandSubmitter{}
			p := New("worker-1", repository.RoleWorker, mp, sub, nil, WithTurnTimeouts(timeouts))
			require.Nil(t, newTurnWatchdog(mp, timeouts, time.Now()), "no watchdog at all")
			p.Start()
			defer p.Stop()

			time.Sleep(200 * time.Millisecond)
			require.Empty(t, sub.getSubmitted())
			require.Zero(t, mp.cancels.Load(), "a silent CLI is not cancelled")

			mp.end(client.StatusCompleted)
			require.True(t, turnResult(t, sub, 5*time.Second).Succeeded)
		})
	}
}

// Max alone (idle disabled) still bounds a silent turn.
func TestWatchdog_MaxDurationOnly(t *testing.T) {
	mp := newStoppableProcess(10)
	sub := &mockCommandSubmitter{}
	p := New("worker-1", repository.RoleWorker, mp, sub, nil,
		WithTurnTimeouts(TurnTimeouts{Max: 100 * time.Millisecond}))
	p.Start()
	defer p.Stop()

	require.ErrorIs(t, turnResult(t, sub, 5*time.Second).Error, ErrTurnMaxDuration)
}

// Stop (pause, stop_process) ends the loop and its watchdog: no timeout fires
// afterwards and no turn result is submitted.
func TestWatchdog_StoppedProcessIsNotTimedOut(t *testing.T) {
	mp := newStoppableProcess(10)
	mp.hold = true // the channels stay open: Stop ends the loop through its context
	sub := &mockCommandSubmitter{}
	const idle = 100 * time.Millisecond
	p := New("worker-1", repository.RoleWorker, mp, sub, nil, WithTurnTimeouts(TurnTimeouts{Idle: idle}))
	p.Start()
	p.Stop()
	require.EqualValues(t, 1, mp.cancels.Load(), "Stop cancelled the CLI")

	time.Sleep(3 * idle)
	require.Empty(t, sub.getSubmitted())
	require.EqualValues(t, 1, mp.cancels.Load(), "the watchdog did not cancel after Stop")
	require.NotContains(t, p.Output().String(), "timed out")
}

// Between turns nothing is timed out, and each turn is measured from its own
// start: a resumed turn gets the full idle timeout again, and the previous
// turn's timeout error does not carry over.
func TestWatchdog_PerTurn(t *testing.T) {
	const idle = 500 * time.Millisecond
	sub := &mockCommandSubmitter{}
	first := newStoppableProcess(10)
	p := New("worker-1", repository.RoleWorker, first, sub, nil, WithTurnTimeouts(TurnTimeouts{Idle: idle}))
	p.Start()
	defer p.Stop()
	require.ErrorIs(t, turnResult(t, sub, 5*time.Second).Error, ErrTurnIdleTimeout)

	// Idle between turns for longer than the timeout: nothing happens.
	time.Sleep(2 * idle)
	require.Len(t, sub.getSubmitted(), 1)

	second := newStoppableProcess(10)
	p.Resume(second)
	require.True(t, second.send(assistantEvent("hi")))
	second.end(client.StatusCompleted)
	require.Eventually(t, func() bool { return len(sub.getSubmitted()) == 2 }, 5*time.Second, 5*time.Millisecond)
	cmd := sub.getSubmitted()[1].(*command.ProcessTurnCompleteCommand)
	require.True(t, cmd.Succeeded, "the second turn completes normally")
	require.NoError(t, cmd.Error)
	require.Zero(t, second.cancels.Load())
}

// A Dormant process restored on a cold resume applies its timeouts once resumed.
func TestWatchdog_DormantProcessGetsTimeouts(t *testing.T) {
	sub := &mockCommandSubmitter{}
	p := NewDormant("worker-1", repository.RoleWorker, "sess-1", sub, nil,
		WithTurnTimeouts(TurnTimeouts{Idle: 100 * time.Millisecond}))
	mp := newStoppableProcess(10)
	p.Resume(mp)
	defer p.Stop()

	require.ErrorIs(t, turnResult(t, sub, 5*time.Second).Error, ErrTurnIdleTimeout)
	require.Equal(t, "sess-1", p.SessionID(), "the failed turn keeps the known-good session")
}

// The timeout is the turn's error even if the CLI reports another one while it
// is being stopped; a context-exceeded error, the more useful one, is kept.
func TestWatchdog_ErrorPrecedence(t *testing.T) {
	t.Run("timeout wins over errors while stopping", func(t *testing.T) {
		mp := newStoppableProcess(10)
		mp.hold = true
		sub := &mockCommandSubmitter{}
		p := New("worker-1", repository.RoleWorker, mp, sub, nil,
			WithTurnTimeouts(TurnTimeouts{Idle: 50 * time.Millisecond}))
		p.Start()
		defer p.Stop()
		require.Eventually(t, func() bool { return mp.cancels.Load() > 0 }, 5*time.Second, time.Millisecond)
		// The CLI is being stopped: it reports an error event, then exits.
		require.True(t, mp.send(client.OutputEvent{Type: client.EventError, Error: &client.ErrorInfo{Message: "interrupted"}}))
		require.True(t, mp.sendErr(&testError{msg: "claude process exited: signal: terminated"}))
		mp.end(client.StatusCancelled)
		cmd := turnResult(t, sub, 5*time.Second)
		require.ErrorIs(t, cmd.Error, ErrTurnIdleTimeout)
		require.False(t, cmd.Succeeded)
	})
	t.Run("context exceeded is kept", func(t *testing.T) {
		mp := newStoppableProcess(10)
		sub := &mockCommandSubmitter{}
		p := New("worker-1", repository.RoleWorker, mp, sub, nil,
			WithTurnTimeouts(TurnTimeouts{Idle: 500 * time.Millisecond}))
		p.Start()
		defer p.Stop()
		p.handleInFlightError(&ContextExceededError{}) // well before the timeout fires
		_, ok := errors.AsType[*ContextExceededError](turnResult(t, sub, 5*time.Second).Error)
		require.True(t, ok)
	})
}

// Exit boundary: a CLI that exits on its own right as the watchdog fires has
// completed. Its Cancel is a no-op and the turn keeps its own outcome; the
// timeout is not reported.
func TestWatchdog_CompletedAtExpiry_IsNotTimedOut(t *testing.T) {
	mp := newStoppableProcess(10)
	sub := &mockCommandSubmitter{}
	p := New("worker-1", repository.RoleWorker, mp, sub, nil,
		WithTurnTimeouts(TurnTimeouts{Idle: 50 * time.Millisecond}))
	p.setSessionID("sess-1")
	mp.exit(client.StatusCompleted) // exited; its output is still being drained
	p.Start()
	defer p.Stop()

	require.Eventually(t, func() bool { return mp.cancels.Load() > 0 }, 5*time.Second, time.Millisecond,
		"the watchdog fired")
	mp.end(client.StatusCompleted)

	cmd := turnResult(t, sub, 5*time.Second)
	require.True(t, cmd.Succeeded)
	require.NoError(t, cmd.Error)
	require.Equal(t, "sess-1", p.SessionID())
}

// Once stdout has closed the CLI is exiting: the watchdog is disarmed, so an
// exit that takes longer than the idle timeout (or races it) is not timed out.
func TestWatchdog_DisarmedWhenEventsClose(t *testing.T) {
	mp := newStoppableProcess(10)
	sub := &mockCommandSubmitter{}
	const idle = 300 * time.Millisecond // the loop reads the closed channel long before this
	p := New("worker-1", repository.RoleWorker, mp, sub, nil, WithTurnTimeouts(TurnTimeouts{Idle: idle, Max: idle}))
	require.True(t, mp.send(assistantEvent("done")))
	mp.closeEvents()
	p.Start()
	defer p.Stop()

	time.Sleep(4 * idle) // well past both limits, while the CLI is still exiting
	require.Zero(t, mp.cancels.Load(), "the watchdog did not fire after stdout closed")
	require.Empty(t, sub.getSubmitted())

	mp.end(client.StatusCompleted)
	cmd := turnResult(t, sub, 5*time.Second)
	require.True(t, cmd.Succeeded)
	require.NoError(t, cmd.Error)
}

// A first turn that times out keeps the session the CLI reported: the CLI ran,
// so its session can be resumed. (A first turn that fails otherwise clears it,
// see TestHandleProcessComplete_ClearsSessionIDOnFailureWithNoPrevious.)
func TestWatchdog_FirstTurnTimeoutKeepsSessionID(t *testing.T) {
	mp := newStoppableProcess(10)
	sub := &mockCommandSubmitter{}
	p := New("worker-1", repository.RoleWorker, mp, sub, nil,
		WithTurnTimeouts(TurnTimeouts{Idle: 200 * time.Millisecond}))
	require.True(t, mp.send(client.OutputEvent{Type: client.EventSystem, SubType: "init", SessionID: "sess-new"}))
	p.Start()
	defer p.Stop()

	cmd := turnResult(t, sub, 5*time.Second)
	require.ErrorIs(t, cmd.Error, ErrTurnIdleTimeout)
	require.Equal(t, "sess-new", p.SessionID())
}

func TestIsTurnTimeout(t *testing.T) {
	require.True(t, IsTurnTimeout(ErrTurnIdleTimeout))
	require.True(t, IsTurnTimeout(fmt.Errorf("wrapped: %w", ErrTurnMaxDuration)))
	require.False(t, IsTurnTimeout(errors.New("turn timed out")))
	require.False(t, IsTurnTimeout(nil))
}

// The watchdog adds no measurable per-event cost: 10,000 events through the
// event loop with both limits on average well under 1ms each.
func TestWatchdog_EventLoopCostPerEvent(t *testing.T) {
	const n = 10_000
	mp := newStoppableProcess(n)
	sub := &mockCommandSubmitter{}
	p := New("worker-1", repository.RoleWorker, mp, sub, nil,
		WithTurnTimeouts(TurnTimeouts{Idle: time.Minute, Max: time.Hour}))
	for range n {
		require.True(t, mp.send(assistantEvent("x")))
	}
	mp.end(client.StatusCompleted)

	start := time.Now()
	p.Start()
	cmd := turnResult(t, sub, 30*time.Second)
	elapsed := time.Since(start)
	require.True(t, cmd.Succeeded)
	perEvent := elapsed / n
	t.Logf("%d events in %s (%s per event)", n, elapsed, perEvent)
	require.Less(t, perEvent, time.Millisecond)
}

// BenchmarkEventLoop measures the event loop's per-event cost, with and
// without the watchdog (compare with benchstat).
func BenchmarkEventLoop(b *testing.B) {
	for name, timeouts := range map[string]TurnTimeouts{
		"watchdog-off": {},
		"watchdog-on":  {Idle: time.Minute, Max: time.Hour},
	} {
		b.Run(name, func(b *testing.B) {
			mp := newStoppableProcess(b.N)
			for range b.N {
				mp.send(assistantEvent("x"))
			}
			mp.end(client.StatusCompleted)
			sub := &mockCommandSubmitter{}
			p := New("worker-1", repository.RoleWorker, mp, sub, nil, WithTurnTimeouts(timeouts))
			b.ResetTimer()
			p.Start()
			<-p.eventDone
		})
	}
}
