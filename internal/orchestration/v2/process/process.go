package process

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/client/providers/claude"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/metrics"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
)

// DefaultOutputBufferCapacity is the default number of lines to keep in output buffer.
const DefaultOutputBufferCapacity = 100

// CommandSubmitter abstracts command submission to the FIFO processor.
// Process uses this to submit commands on state transitions (e.g., turn complete).
type CommandSubmitter interface {
	// Submit enqueues a command for processing.
	Submit(cmd command.Command)
}

// Process manages a single AI process and its event loop.
// It works identically for both coordinator and worker roles - the event loop,
// output buffering, metrics tracking, and turn completion are the same.
// Role-specific behavior is handled by the handlers, not by this struct.
type Process struct {
	// ID is the unique identifier (e.g., "coordinator", "worker-1").
	ID string
	// Role identifies whether this is coordinator or worker.
	Role repository.ProcessRole

	proc         client.HeadlessProcess
	output       *OutputBuffer
	cmdSubmitter CommandSubmitter
	eventBus     *pubsub.Broker[any]

	ctx       context.Context
	cancel    context.CancelFunc
	eventDone chan struct{} // Closed when eventLoop completes

	mu                   sync.RWMutex
	sessionID            string
	sessionIDAtTurnStart string // Session ID at start of current turn (for rollback on failure)
	metrics              *metrics.TokenMetrics
	cumulativeCostUSD    float64 // Running total cost across all turns
	taskID               string  // Worker-specific: current task ID
	isRetired            bool    // Whether this process has been retired
	lastError            error   // Last error received during this turn (for passing to command)
	turnTimeouts         TurnTimeouts
	timeoutErr           error             // ErrTurnIdleTimeout or ErrTurnMaxDuration once the watchdog ended this turn
	clientType           client.ClientType // Client the session was created with ("" = the role's configured client)
	freshSession         bool              // Restored with no resumable session: the next delivery starts a new one
	stops                uint64            // Number of Stop calls so far: Resume refuses to attach if one began during it
}

// ErrStopped is returned by Resume when Stop ran while it was waiting for the previous
// event loop: the new AI process is cancelled instead of attached (perles-cef).
var ErrStopped = errors.New("process was stopped while resuming")

// New creates a Process. Call Start() to begin the event loop.
//
// Parameters:
//   - id: unique process identifier (e.g., "coordinator", "worker-1")
//   - role: RoleCoordinator or RoleWorker
//   - proc: the AI process to manage
//   - submitter: for submitting commands on state transitions
//   - eventBus: for publishing process events to subscribers
//   - opts: e.g. WithTurnTimeouts
func New(id string, role repository.ProcessRole, proc client.HeadlessProcess, submitter CommandSubmitter, eventBus *pubsub.Broker[any], opts ...Option) *Process {
	ctx, cancel := context.WithCancel(context.Background())
	p := &Process{
		ID:           id,
		Role:         role,
		proc:         proc,
		output:       NewOutputBuffer(DefaultOutputBufferCapacity),
		cmdSubmitter: submitter,
		eventBus:     eventBus,
		ctx:          ctx,
		cancel:       cancel,
		eventDone:    make(chan struct{}),
		metrics:      &metrics.TokenMetrics{},
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// NewDormant creates a Process without a live AI subprocess.
// Used for session restoration - the process holds the session ID and can be
// activated later via Resume() when a message needs to be delivered.
//
// The dormant process is in a "ready to resume" state:
// - No AI subprocess attached (proc is nil)
// - No event loop running
// - eventDone is pre-closed so Resume() won't block waiting for a prior event loop
//
// Parameters:
//   - id: unique process identifier (e.g., "coordinator", "worker-1")
//   - role: RoleCoordinator or RoleWorker
//   - sessionID: the AI session ID for resuming conversations (from saved session)
//   - submitter: for submitting commands on state transitions
//   - eventBus: for publishing process events to subscribers
//   - opts: e.g. WithTurnTimeouts, applied to every turn once resumed
func NewDormant(id string, role repository.ProcessRole, sessionID string, submitter CommandSubmitter, eventBus *pubsub.Broker[any], opts ...Option) *Process {
	ctx, cancel := context.WithCancel(context.Background())
	// Pre-close eventDone so Resume() won't block waiting for a prior event loop
	eventDone := make(chan struct{})
	close(eventDone)
	p := &Process{
		ID:           id,
		Role:         role,
		proc:         nil, // No live subprocess yet
		sessionID:    sessionID,
		output:       NewOutputBuffer(DefaultOutputBufferCapacity),
		cmdSubmitter: submitter,
		eventBus:     eventBus,
		ctx:          ctx,
		cancel:       cancel,
		eventDone:    eventDone,
		metrics:      &metrics.TokenMetrics{},
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Start launches the event loop goroutine.
// The goroutine processes AI events and submits a ProcessTurnCompleteCommand when done.
func (p *Process) Start() {
	p.mu.Lock()
	p.resetTurnStateLocked()
	p.mu.Unlock()
	go p.eventLoop()
}

// Stop cancels the event loop context and waits for it to finish.
// This is useful for graceful shutdown. Safe to call multiple times.
func (p *Process) Stop() {
	// Snapshot proc, cancel and eventDone under the lock: Resume replaces all three on the
	// processor goroutine, and Stop runs from shutdown on another one (perles-042).
	// Counting the Stop in the same critical section tells a Resume that has not attached its
	// new process yet that this Stop only saw the old handles, so it must not attach (perles-cef).
	p.mu.Lock()
	p.stops++
	proc := p.proc
	cancel := p.cancel
	eventDone := p.eventDone
	p.mu.Unlock()

	// Kill the AI subprocess first - this closes its Events() channel
	if proc != nil {
		_ = proc.Cancel()
	}

	// Stop the event loop
	cancel()
	<-eventDone
}

// Resume attaches a new AI process and restarts the event loop.
// Called when delivering a queued message to a Ready process.
// Note: Status change to Working is handled by DeliverQueuedHandler BEFORE
// calling Resume, so Process doesn't need to emit that event.
//
// A Stop that begins while Resume waits for the previous event loop snapshots the old
// handles, so it could not stop the new process. Resume then cancels proc (its whole process
// tree) instead of attaching it, starts no turn and returns ErrStopped. A Resume that begins
// after a Stop restarts the process as usual.
func (p *Process) Resume(proc client.HeadlessProcess) error {
	p.mu.Lock()
	stops := p.stops
	// Cancel previous event loop if still running
	p.cancel()
	prevDone := p.eventDone
	p.mu.Unlock()

	// Wait for previous event loop to complete
	<-prevDone

	p.mu.Lock()
	if p.stops != stops {
		p.mu.Unlock()
		if err := proc.Cancel(); err != nil {
			log.Warn(log.CatOrch, "cancelling a process resumed during Stop failed", "id", p.ID, "error", err)
		}
		return ErrStopped
	}
	p.proc = proc
	p.resetTurnStateLocked()
	// Create fresh context and done channel for the new event loop
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.eventDone = make(chan struct{})
	p.mu.Unlock()

	// Start new event loop goroutine
	go p.eventLoop()
	return nil
}

// eventLoop processes AI events and publishes them to the event bus.
// This is identical for coordinator and workers - both follow the same pattern:
//   - Process output events and buffer them
//   - Extract session ID and metrics
//   - Submit ProcessTurnCompleteCommand when the AI turn finishes
//   - End the turn if a TurnTimeouts limit is reached (see timeOutTurn)
func (p *Process) eventLoop() {
	defer close(p.eventDone)

	p.mu.RLock()
	proc := p.proc
	timeouts := p.turnTimeouts
	p.mu.RUnlock()

	if proc == nil {
		return
	}

	// The watchdog runs only while this turn's loop does: Stop (pause, stop)
	// and the end of the turn both stop it, so it never fires between turns.
	watchdog := newTurnWatchdog(proc, timeouts, time.Now())
	defer watchdog.stop()

	procEvents := proc.Events()
	procErrors := proc.Errors()

	// Track when each channel closes. We must wait for BOTH to close
	// before calling handleProcessComplete to ensure all errors are processed.
	var eventsClosed, errorsClosed bool

	for !eventsClosed || !errorsClosed {
		select {
		case <-p.ctx.Done():
			return

		case now := <-watchdog.C():
			if err := watchdog.fire(now); err != nil {
				p.timeOutTurn(proc, err)
			}

		case event, ok := <-procEvents:
			if !ok {
				eventsClosed = true
				procEvents = nil // Prevent busy loop on closed channel
				// Stdout is done: the CLI is exiting and its errors channel closes
				// once it has. A clean exit racing the timer is never a timeout.
				watchdog.stop()
				continue
			}
			watchdog.observe(time.Now())
			p.handleOutputEvent(&event)

		case err, ok := <-procErrors:
			if !ok {
				errorsClosed = true
				procErrors = nil // Prevent busy loop on closed channel
				continue
			}
			p.handleError(err)
		}
	}

	p.handleProcessComplete()
}

// resetTurnStateLocked resets the per-turn state when a turn starts (D4): in
// Start for the first turn and in Resume for every later one, before the event
// loop runs. p.mu must be held.
func (p *Process) resetTurnStateLocked() {
	// Errors belong to a single turn: without this, an error from the previous
	// turn would mark every later turn as failed.
	p.lastError = nil
	// Capture session ID at turn start for rollback on failure.
	// If Claude can't find the session, it emits init with a new session ID
	// then exits with error. We need to rollback to the previous valid session.
	p.sessionIDAtTurnStart = p.sessionID
	p.timeoutErr = nil
}

// timeOutTurn ends the turn on a TurnTimeouts limit: it records err as the
// turn's error and cancels the CLI, which stops its whole process tree. The
// loop keeps draining until the CLI's channels close, and handleProcessComplete
// then reports the turn as failed with err, so the handler and the coordinator
// see "timed out", not a crash.
func (p *Process) timeOutTurn(proc client.HeadlessProcess, err error) {
	log.Warn(log.CatOrch, "turn timed out; stopping the CLI", "id", p.ID, "error", err)
	p.mu.Lock()
	p.timeoutErr = err
	p.mu.Unlock()
	p.output.Append("⚠️ " + err.Error())
	if cancelErr := proc.Cancel(); cancelErr != nil {
		log.Warn(log.CatOrch, "cancelling a timed-out turn failed", "id", p.ID, "error", cancelErr)
	}
}

// handleOutputEvent processes a single output event from the AI process.
func (p *Process) handleOutputEvent(event *client.OutputEvent) {
	// Extract session ID from events.
	// Always update session ID when present - providers send the correct session ID
	// for the current turn. Failed resumes are handled by sessionIDAtTurnStart rollback
	// in handleProcessComplete.
	if event.SessionID != "" {
		p.setSessionID(event.SessionID)
	}

	if event.Usage != nil {
		// Build TokenMetrics from simplified event usage
		m := &metrics.TokenMetrics{
			TokensUsed:    event.Usage.TokensUsed,
			TotalTokens:   event.Usage.TotalTokens,
			OutputTokens:  event.Usage.OutputTokens,
			TurnCostUSD:   event.TotalCostUSD,
			LastUpdatedAt: time.Now(),
		}

		p.setMetrics(m)

		// Emit token usage event
		if m.TokensUsed > 0 {
			p.publishTokenUsageEvent(m)
		}
	}

	// Extract cost from result events when usage data is absent.
	// Cost data typically arrives in result events (TotalCostUSD > 0) while usage data
	// arrives in assistant events. Since result events often have event.Usage == nil,
	// we need to extract cost separately from the usage block above.
	// Only extract here if Usage was nil - otherwise cost was already processed above.
	if event.Type == client.EventResult && event.TotalCostUSD > 0 && event.Usage == nil {
		p.addTurnCost(event.TotalCostUSD)
		p.publishCostEvent(event.TotalCostUSD)
	}

	// Check for context exhaustion in assistant messages with error code
	// This catches the Claude-specific pattern where error is in message content
	if event.IsAssistant() && event.Error != nil && event.Error.IsContextExceeded() {
		p.output.Append("⚠️ Context Exhausted")
		p.handleInFlightError(&ContextExceededError{})
		return
	}

	// Handle error events (e.g., turn.failed, error from Codex, context exceeded from OpenCode)
	if event.Type == client.EventError {
		errMsg := event.GetErrorMessage()
		p.output.Append("⚠️ Error: " + errMsg)

		// Check if this is a context exceeded error
		if event.Error != nil && event.Error.IsContextExceeded() {
			p.output.Append("⚠️ Context Exhausted")
			p.handleInFlightError(&ContextExceededError{})
			return
		}

		p.handleInFlightError(fmt.Errorf("process error: %s", errMsg))
		return
	}

	// Handle result events - may include errors (e.g., "Prompt is too long")
	if event.IsResult() {
		// Check for error results first (e.g., context window exceeded)
		if event.IsErrorResult {
			errMsg := event.GetErrorMessage()
			// Write error to output buffer so it appears in process pane
			p.output.Append("⚠️ Error: " + errMsg)

			// Check if this is a context exceeded error (Amp sends this in result events)
			if event.Error != nil && event.Error.IsContextExceeded() {
				p.handleInFlightError(&ContextExceededError{})
				return
			}

			// Publish immediately for real-time TUI visibility
			p.handleInFlightError(fmt.Errorf("process error: %s", errMsg))
			return
		}
	}

	// Store text output in buffer and emit as output event
	if event.IsAssistant() && event.Message != nil {
		text := event.Message.GetText()
		if text != "" {
			p.output.Append(text)
			p.publishOutputEvent(text, event.Raw, event.Delta)
		}

		// Also emit tool calls for visibility
		for i := range event.Message.Content {
			block := &event.Message.Content[i]
			if block.Type == "tool_use" && block.Name != "" {
				toolMsg := claude.FormatToolDisplay(block)
				p.output.Append(toolMsg)
				p.publishOutputEvent(toolMsg, nil, false)
			}
		}
	}

	// Handle tool_use events (Codex emits these separately from assistant messages)
	if event.IsToolUse() && event.Message != nil {
		for i := range event.Message.Content {
			block := &event.Message.Content[i]
			if block.Type == "tool_use" && block.Name != "" {
				toolMsg := claude.FormatToolDisplay(block)
				p.output.Append(toolMsg)
				p.publishOutputEvent(toolMsg, nil, false)
			}
		}
	}

	// Store tool results in buffer
	if event.IsToolResult() && event.Tool != nil {
		output := event.Tool.GetOutput()
		if output != "" {
			// Truncate very long tool outputs
			if len(output) > 500 {
				output = output[:500] + "..."
			}
			p.output.Append("[" + event.Tool.Name + "] " + output)
		}
	}
}

// handleError processes an error from the AI process (typically exit errors).
// Stores the error for passing to ProcessTurnCompleteCommand.
// Does NOT publish ProcessError - the handler is the authoritative source
// of events and will emit ProcessError for startup failures.
// For in-flight errors that need immediate visibility, use handleInFlightError.
func (p *Process) handleError(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastError != nil {
		return
	}
	p.lastError = err
}

// handleInFlightError processes an error that occurs during the turn (not at exit).
// These are published immediately for real-time TUI visibility (e.g., usage limits).
// Also stores the error for the handler to include in its ProcessError event.
//
// Note: Does NOT overwrite if we already have a ContextExceededError, since
// that's the most informative error for the handler.
func (p *Process) handleInFlightError(err error) {
	p.mu.Lock()
	// Don't overwrite a ContextExceededError with a generic error
	if _, ok := errors.AsType[*ContextExceededError](p.lastError); !ok {
		p.lastError = err
	}
	p.mu.Unlock()
	p.publishErrorEvent(err)
}

// handleProcessComplete is called when the AI process finishes a turn.
// It submits a ProcessTurnCompleteCommand for the handler to update repository.
func (p *Process) handleProcessComplete() {
	p.mu.RLock()
	proc := p.proc
	m := p.metrics
	sessionIDAtStart := p.sessionIDAtTurnStart
	lastErr := p.lastError
	timeoutErr := p.timeoutErr
	p.mu.RUnlock()

	if proc == nil {
		return
	}

	// Wait for process to fully complete
	_ = proc.Wait()

	// Determine outcome based on process status AND in-flight errors.
	// A turn is only successful if the process exited cleanly AND no in-flight
	// errors were captured (e.g., API errors like "tool_use ids must be unique").
	var succeeded bool
	procStatus := proc.Status()

	// A turn limit only counts if it is what ended the turn. A CLI that exited on
	// its own just before the watchdog fired has completed (its Cancel was a
	// no-op): the timeout is dropped and the turn's own outcome stands.
	if procStatus == client.StatusCompleted {
		timeoutErr = nil
	}
	if timeoutErr != nil {
		// The timeout is why the turn ended; errors that came while the CLI was
		// being stopped are its consequence. A context-exceeded error is kept:
		// it is the more useful one (the handler replaces the process).
		if _, ok := errors.AsType[*ContextExceededError](lastErr); !ok {
			lastErr = timeoutErr
		}
	}

	switch {
	case procStatus == client.StatusCompleted:
		// Process exited cleanly, but check for in-flight errors (API errors, etc.)
		succeeded = lastErr == nil
	case timeoutErr != nil:
		// Stopped by a turn limit. The session the CLI reported is real (it ran,
		// it did not fail to resume), so keep it for the next turn to resume.
		succeeded = false
	default:
		succeeded = false
		// If process failed, the session ID we captured from init may be invalid.
		// This happens when Claude can't find the session to resume - it emits an init
		// with a new session ID, but then immediately exits with error.
		// Restore the session ID from turn start to avoid using the invalid new one.
		p.mu.Lock()
		if sessionIDAtStart != "" {
			// Restore the known-good session ID from before this turn
			p.sessionID = sessionIDAtStart
		} else {
			// No previous session - clear the invalid one from this failed turn
			p.sessionID = ""
		}
		p.mu.Unlock()
	}

	// Submit unified command - handler routes based on process ID
	// Pass lastError so handler can include it in ProcessError event for startup failures
	if p.cmdSubmitter != nil {
		p.cmdSubmitter.Submit(command.NewProcessTurnCompleteCommand(
			p.ID, succeeded, m, lastErr,
		))
	}
}

// publishOutputEvent publishes an output event to the event bus.
// delta indicates this is a streaming chunk that should be accumulated with previous output.
func (p *Process) publishOutputEvent(text string, rawJSON []byte, delta bool) {
	if p.eventBus == nil {
		return
	}

	// Use unified ProcessEvent for both coordinator and workers
	// Subscribers filter by Role field
	p.eventBus.Publish(pubsub.UpdatedEvent, events.NewProcessEvent(events.ProcessOutput, p.ID, p.Role).
		WithOutput(text).
		WithDelta(delta).
		WithTaskID(p.GetTaskID()).
		WithRawJSON(rawJSON))
}

// publishTokenUsageEvent publishes a token usage event.
func (p *Process) publishTokenUsageEvent(m *metrics.TokenMetrics) {
	if p.eventBus == nil {
		return
	}

	p.eventBus.Publish(pubsub.UpdatedEvent, events.NewProcessEvent(events.ProcessTokenUsage, p.ID, p.Role).
		WithTaskID(p.GetTaskID()).
		WithMetrics(m))
}

// publishErrorEvent publishes an error event.
func (p *Process) publishErrorEvent(err error) {
	if p.eventBus == nil {
		return
	}

	p.eventBus.Publish(pubsub.UpdatedEvent, events.NewProcessEvent(events.ProcessError, p.ID, p.Role).
		WithTaskID(p.GetTaskID()).
		WithError(err))
}

// addTurnCost adds the turn cost to the cumulative total thread-safely.
// This is called when extracting cost from result events, which have TotalCostUSD > 0
// but event.Usage == nil.
func (p *Process) addTurnCost(cost float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cumulativeCostUSD += cost
	log.Debug(log.CatOrch, "cost_extracted", "id", p.ID, "session", p.sessionID, "turn_cost", cost, "cumulative", p.cumulativeCostUSD)
}

// publishCostEvent publishes a cost-only metrics event.
// This is used when cost arrives in result events without token usage data.
// The event uses the existing ProcessTokenUsage type with only cost populated,
// allowing session to accumulate cost without requiring token data.
func (p *Process) publishCostEvent(turnCost float64) {
	if p.eventBus == nil {
		return
	}

	p.eventBus.Publish(pubsub.UpdatedEvent, events.NewProcessEvent(events.ProcessTokenUsage, p.ID, p.Role).
		WithTaskID(p.GetTaskID()).
		WithMetrics(&metrics.TokenMetrics{
			TurnCostUSD:   turnCost,
			TotalCostUSD:  turnCost, // Turn cost for this event (session accumulates)
			LastUpdatedAt: time.Now(),
		}))
}

// WithClientType records the client the process's session belongs to. Message delivery
// resumes the session with this client rather than the role's configured one.
func WithClientType(clientType client.ClientType) Option {
	return func(p *Process) {
		p.clientType = clientType
	}
}

// WithFreshSession marks a restored process whose recorded session cannot be resumed (its
// client is no longer available). It has no session ID, and the next delivery starts a new
// session instead of failing for lack of one.
func WithFreshSession() Option {
	return func(p *Process) {
		p.freshSession = true
	}
}

// ClientType returns the client the process's session belongs to, "" when it was not
// recorded (the role's configured client is used).
func (p *Process) ClientType() client.ClientType {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.clientType
}

// FreshSession reports whether the process was restored without a resumable session, so
// the next delivery must start a new one.
func (p *Process) FreshSession() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.freshSession
}

// setSessionID updates the session ID thread-safely.
func (p *Process) setSessionID(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sessionID = id
}

// SessionID returns the session ID thread-safely.
func (p *Process) SessionID() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.sessionID
}

// setMetrics updates the metrics thread-safely and accumulates cumulative cost.
func (p *Process) setMetrics(m *metrics.TokenMetrics) {
	p.mu.Lock()
	defer p.mu.Unlock()

	// Accumulate turn cost into cumulative total
	p.cumulativeCostUSD += m.TurnCostUSD

	log.Debug(log.CatOrch, "tokens", "id", p.ID, "session", p.sessionID, "tokens", m.TokensUsed, "cost", m.TurnCostUSD)

	// Update metrics with cumulative totals
	m.CumulativeCostUSD = p.cumulativeCostUSD
	// IMPORTANT: Publish turn cost (not cumulative) to prevent double-accumulation.
	// The session accumulates turn costs into its own total via updateTokenUsage().
	// If we published cumulative here, session would add cumulative to its running total,
	// causing costs to inflate: Turn1=$0.01→Session=$0.01, Turn2=$0.02→cumulative=$0.03
	// →Session+=$0.03→$0.04 (wrong!). By publishing turn cost, session correctly sums.
	m.TotalCostUSD = m.TurnCostUSD
	p.metrics = m
}

// Metrics returns the current metrics snapshot thread-safely.
func (p *Process) Metrics() *metrics.TokenMetrics {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.metrics
}

// GetTaskID returns the current task ID thread-safely (worker-specific).
func (p *Process) GetTaskID() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.taskID
}

// SetTaskID updates the task ID thread-safely (worker-specific).
func (p *Process) SetTaskID(taskID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.taskID = taskID
}

// Output returns the output buffer.
func (p *Process) Output() *OutputBuffer {
	return p.output
}

// IsRunning returns true if the underlying process is running.
func (p *Process) IsRunning() bool {
	p.mu.RLock()
	proc := p.proc
	p.mu.RUnlock()

	if proc == nil {
		return false
	}
	return proc.IsRunning()
}

// WorkDir returns the working directory of the process.
func (p *Process) WorkDir() string {
	p.mu.RLock()
	proc := p.proc
	p.mu.RUnlock()

	if proc == nil {
		return ""
	}
	return proc.WorkDir()
}

// Cancel stops the underlying AI process.
func (p *Process) Cancel() error {
	p.mu.RLock()
	proc := p.proc
	p.mu.RUnlock()

	if proc != nil {
		return proc.Cancel()
	}
	return nil
}

// Wait blocks until the underlying process completes.
func (p *Process) Wait() error {
	p.mu.RLock()
	proc := p.proc
	p.mu.RUnlock()

	if proc != nil {
		return proc.Wait()
	}
	return nil
}

// SetRetired marks this process as retired.
func (p *Process) SetRetired(retired bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.isRetired = retired
}

// IsRetired returns true if this process has been retired.
func (p *Process) IsRetired() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.isRetired
}

// Events returns the underlying process's events channel for direct access.
// Use with caution - prefer using Process methods.
func (p *Process) Events() <-chan client.OutputEvent {
	p.mu.RLock()
	proc := p.proc
	p.mu.RUnlock()

	if proc == nil {
		// Return a closed channel
		ch := make(chan client.OutputEvent)
		close(ch)
		return ch
	}
	return proc.Events()
}

// Errors returns the underlying process's errors channel for direct access.
func (p *Process) Errors() <-chan error {
	p.mu.RLock()
	proc := p.proc
	p.mu.RUnlock()

	if proc == nil {
		// Return a closed channel
		ch := make(chan error)
		close(ch)
		return ch
	}
	return proc.Errors()
}

// Status returns the underlying process status.
func (p *Process) Status() client.ProcessStatus {
	p.mu.RLock()
	proc := p.proc
	p.mu.RUnlock()

	if proc == nil {
		return client.StatusPending
	}
	return proc.Status()
}

// PID returns the OS process ID of the underlying AI process.
// Returns 0 if the process is not running or not available.
func (p *Process) PID() int {
	p.mu.RLock()
	proc := p.proc
	p.mu.RUnlock()

	if proc == nil {
		return 0
	}
	return proc.PID()
}

type ContextExceededError struct{}

func (e *ContextExceededError) Error() string {
	return "context exceeded limit"
}
