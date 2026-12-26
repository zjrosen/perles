package process

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

// ErrTurnIdleTimeout fails a turn whose CLI wrote nothing on stdout for longer
// than TurnTimeouts.Idle (orchestration.turn_idle_timeout). The CLI's process
// tree is stopped and the turn ends "timed out", not "crashed" (D14).
var ErrTurnIdleTimeout = errors.New("turn timed out: no output from the CLI")

// ErrTurnMaxDuration fails a turn that ran longer than TurnTimeouts.Max
// (orchestration.turn_max_duration), however much output it produced.
var ErrTurnMaxDuration = errors.New("turn timed out: maximum turn duration reached")

// IsTurnTimeout reports whether err is a turn ended by a TurnTimeouts limit
// (ErrTurnIdleTimeout or ErrTurnMaxDuration).
func IsTurnTimeout(err error) bool {
	return errors.Is(err, ErrTurnIdleTimeout) || errors.Is(err, ErrTurnMaxDuration)
}

// TurnTimeouts bounds a single turn: from Start or Resume until the CLI's
// event and error channels close. A zero (or negative) field disables that
// limit. The limits only run while a turn's event loop runs, so a process that
// is idle between turns, paused or stopped is never timed out.
type TurnTimeouts struct {
	// Idle is the longest the CLI may write nothing on stdout. Every stdout
	// line counts, including empty and unparsed ones.
	Idle time.Duration
	// Max is the longest a turn may run in total.
	Max time.Duration
}

// enabled reports whether any limit is set.
func (t TurnTimeouts) enabled() bool {
	return t.Idle > 0 || t.Max > 0
}

// Option configures a Process.
type Option func(*Process)

// WithTurnTimeouts sets the per-turn idle timeout and maximum duration.
func WithTurnTimeouts(t TurnTimeouts) Option {
	return func(p *Process) {
		p.turnTimeouts = t
	}
}

// lastEventSource is implemented by processes that record when their CLI last
// wrote a stdout line (client.BaseProcess and every provider embedding it).
type lastEventSource interface {
	LastEventTime() time.Time
}

var _ lastEventSource = (*client.BaseProcess)(nil)

// turnWatchdog enforces TurnTimeouts for one turn of the event loop. It uses
// one timer, re-armed only when it fires, so an output event costs nothing
// beyond (for a process without a lastEventSource) reading the clock.
type turnWatchdog struct {
	timeouts TurnTimeouts
	start    time.Time
	source   lastEventSource // nil: lastSeen tracks events seen by the loop
	lastSeen time.Time
	timer    *time.Timer
}

// newTurnWatchdog starts a watchdog for a turn that started at start. It
// returns nil when no limit is set.
func newTurnWatchdog(proc client.HeadlessProcess, timeouts TurnTimeouts, start time.Time) *turnWatchdog {
	if !timeouts.enabled() {
		return nil
	}
	w := &turnWatchdog{timeouts: timeouts, start: start, lastSeen: start}
	if src, ok := proc.(lastEventSource); ok {
		w.source = src
	}
	// A limit can't be reached at the start (both are > 0 when set); if one
	// were, a zero wait makes the timer fire at once and fire reports it.
	wait, err := w.check(start)
	if err != nil {
		wait = 0
	}
	w.timer = time.NewTimer(wait)
	return w
}

// C returns the channel that fires when a limit may have been reached, or nil
// (which blocks forever in a select) for a nil or finished watchdog.
func (w *turnWatchdog) C() <-chan time.Time {
	if w == nil || w.timer == nil {
		return nil
	}
	return w.timer.C
}

// observe records an output event the loop received at now. Only needed when
// the process does not record its own stdout activity.
func (w *turnWatchdog) observe(now time.Time) {
	if w == nil || w.source != nil {
		return
	}
	w.lastSeen = now
}

// fire is called when C fires. It returns the turn's timeout error, after
// which the watchdog is finished, or nil after re-arming the timer for the
// next possible expiry.
func (w *turnWatchdog) fire(now time.Time) error {
	wait, err := w.check(now)
	if err != nil {
		w.stop()
		return err
	}
	w.timer.Reset(wait)
	return nil
}

// stop releases the timer. Safe on a nil or finished watchdog.
func (w *turnWatchdog) stop() {
	if w == nil || w.timer == nil {
		return
	}
	w.timer.Stop()
	w.timer = nil
}

// lastActivity is the later of the turn start and the last stdout activity.
func (w *turnWatchdog) lastActivity() time.Time {
	last := w.lastSeen
	if w.source != nil {
		if t := w.source.LastEventTime(); t.After(last) {
			last = t
		}
	}
	return last
}

// check returns the timeout error if a limit is reached at now; otherwise it
// returns how long until the next one could be.
func (w *turnWatchdog) check(now time.Time) (time.Duration, error) {
	wait := time.Duration(math.MaxInt64)
	if w.timeouts.Max > 0 {
		elapsed := now.Sub(w.start)
		if elapsed >= w.timeouts.Max {
			return 0, fmt.Errorf("%w after %s (orchestration.turn_max_duration)",
				ErrTurnMaxDuration, w.timeouts.Max)
		}
		wait = w.timeouts.Max - elapsed
	}
	if w.timeouts.Idle > 0 {
		silent := now.Sub(w.lastActivity())
		if silent >= w.timeouts.Idle {
			return 0, fmt.Errorf("%w for %s (orchestration.turn_idle_timeout)",
				ErrTurnIdleTimeout, w.timeouts.Idle)
		}
		wait = min(wait, w.timeouts.Idle-silent)
	}
	return wait, nil
}
