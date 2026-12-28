package handler

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/internal/fakecli/fakeclitest"
	orchmock "github.com/zjrosen/perles/internal/orchestration/mock"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// rawLineParser turns every fakecli stdout line into an EventSystem event.
type rawLineParser struct{}

func (rawLineParser) ParseEvent([]byte) (client.OutputEvent, error) {
	return client.OutputEvent{Type: client.EventSystem, SubType: "raw"}, nil
}
func (rawLineParser) ExtractSessionRef(client.OutputEvent, []byte) string { return "" }
func (rawLineParser) IsContextExhausted(client.OutputEvent) bool          { return false }
func (rawLineParser) ContextWindowSize() int                              { return 0 }

// capturingSubmitter records the commands a process submits.
type capturingSubmitter struct {
	mu   sync.Mutex
	cmds []command.Command
}

func (s *capturingSubmitter) Submit(cmd command.Command) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cmds = append(s.cmds, cmd)
}

func (s *capturingSubmitter) turnComplete(t *testing.T, timeout time.Duration) *command.ProcessTurnCompleteCommand {
	t.Helper()
	var cmd *command.ProcessTurnCompleteCommand
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.cmds) == 0 {
			return false
		}
		cmd, _ = s.cmds[0].(*command.ProcessTurnCompleteCommand)
		return true
	}, timeout, 10*time.Millisecond, "the turn never completed")
	require.NotNil(t, cmd)
	return cmd
}

// runFakeCLITurn spawns fakecli with args through client.SpawnBuilder (the
// path every provider uses) as worker-1's turn, with the given limits, and
// returns the turn's result and the CLI's PID.
func runFakeCLITurn(t *testing.T, timeouts process.TurnTimeouts, args ...string) (*command.ProcessTurnCompleteCommand, int) {
	t.Helper()
	bp, err := client.NewSpawnBuilder(context.Background()).
		WithExecutable(fakeclitest.Build(t), args).
		WithParser(rawLineParser{}).
		WithProviderName("fakecli").
		Build()
	require.NoError(t, err)
	fakeclitest.KillOnCleanup(t, bp.PID())

	sub := &capturingSubmitter{}
	proc := process.New("worker-1", repository.RoleWorker, bp, sub, nil, process.WithTurnTimeouts(timeouts))
	proc.Start()
	t.Cleanup(proc.Stop)

	cmd := sub.turnComplete(t, client.KillGracePeriod+20*time.Second)
	require.NoError(t, proc.Wait())
	return cmd, bp.PID()
}

// handleTurnComplete runs cmd through ProcessTurnCompleteHandler for a worker
// that has completed a turn before, and returns the ProcessError it reports.
func handleTurnComplete(t *testing.T, cmd *command.ProcessTurnCompleteCommand) events.ProcessEvent {
	t.Helper()
	processRepo := repository.NewMemoryProcessRepository()
	processRepo.AddProcess(&repository.Process{
		ID:               "worker-1",
		Role:             repository.RoleWorker,
		Status:           repository.StatusWorking,
		HasCompletedTurn: true,
	})
	h := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(10))
	result, err := h.Handle(context.Background(), cmd)
	require.NoError(t, err)
	require.True(t, result.Success)

	updated, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, repository.StatusFailed, updated.Status, "the turn is over: not left Working")

	for _, ev := range result.Events {
		if pe, ok := ev.(events.ProcessEvent); ok && pe.Type == events.ProcessError {
			return pe
		}
	}
	t.Fatalf("no ProcessError event in %v", result.Events)
	return events.ProcessEvent{}
}

// D14, fake CLI: a CLI that hangs silently past turn_idle_timeout is
// cancelled (its process is gone) and the turn fails with ErrTurnIdleTimeout.
// The error the handler reports, which the coordinator's pane and the session
// log show, says "timed out", not "crashed" or "exited". Linux, macOS, Windows.
func TestTurnTimeout_SilentFakeCLI_TimedOut(t *testing.T) {
	const idle = 300 * time.Millisecond
	start := time.Now()
	cmd, pid := runFakeCLITurn(t, process.TurnTimeouts{Idle: idle}) // no flags: ready line, then silence

	require.GreaterOrEqual(t, time.Since(start), idle)
	require.False(t, cmd.Succeeded)
	require.ErrorIs(t, cmd.Error, process.ErrTurnIdleTimeout)
	fakeclitest.RequireGone(t, 5*time.Second, pid)

	ev := handleTurnComplete(t, cmd)
	require.ErrorIs(t, ev.Error, process.ErrTurnIdleTimeout)
	require.Contains(t, ev.Error.Error(), "timed out")
	require.NotContains(t, ev.Error.Error(), "exited")
	require.NotContains(t, ev.Error.Error(), "crash")
}

// A fake CLI that keeps writing is not idle-timed-out; turn_max_duration ends it.
func TestTurnTimeout_ChattyFakeCLI_MaxDuration(t *testing.T) {
	// Max must exceed Idle, so that only ticks resetting the idle timer let the
	// turn reach it. Idle is long because a loaded Windows CI runner has stalled
	// the CLI's output for over 1s.
	const (
		idle   = 5 * time.Second
		maxDur = 6 * time.Second
	)
	start := time.Now()
	cmd, pid := runFakeCLITurn(t,
		process.TurnTimeouts{Idle: idle, Max: maxDur},
		"-tick", (20 * time.Millisecond).String())

	require.ErrorIs(t, cmd.Error, process.ErrTurnMaxDuration, "ticks must keep resetting the idle timeout")
	require.GreaterOrEqual(t, time.Since(start), maxDur)
	fakeclitest.RequireGone(t, 5*time.Second, pid)

	ev := handleTurnComplete(t, cmd)
	require.Contains(t, ev.Error.Error(), "timed out")
}

// A fake CLI that finishes within the limits completes normally.
func TestTurnTimeout_FakeCLIWithinLimits_Succeeds(t *testing.T) {
	cmd, _ := runFakeCLITurn(t, process.TurnTimeouts{Idle: 5 * time.Second, Max: time.Minute},
		"-lines", strconv.Itoa(100), "-exit")
	require.True(t, cmd.Succeeded)
	require.NoError(t, cmd.Error)
}

// timedOutTurn is a turn that ended on the idle watchdog, as process.Process submits it.
func timedOutTurn(workerID string) *command.ProcessTurnCompleteCommand {
	return command.NewProcessTurnCompleteCommand(workerID, false, nil,
		fmt.Errorf("%w for 15m0s (orchestration.turn_idle_timeout)", process.ErrTurnIdleTimeout))
}

// D14/D20: a timed-out implementer is Failed with no phase or task, its task is released as
// interrupted (the release is reported for the session), and assign_task can give the same
// task to another worker.
func TestTurnTimeout_ReleasesImplementerTask(t *testing.T) {
	processRepo, taskRepo := setupImplementingWorker(t)
	processRepo.AddProcess(&repository.Process{
		ID: "worker-2", Role: repository.RoleWorker, Status: repository.StatusReady,
		Phase: phasePtr(events.ProcessPhaseIdle), HasCompletedTurn: true,
	})

	h := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
		WithTurnCompleteTaskRepository(taskRepo))
	result, err := h.Handle(context.Background(), timedOutTurn("worker-1"))
	require.NoError(t, err)
	require.Equal(t, repository.StatusFailed, result.Data.(*ProcessTurnCompleteResult).NewStatus)

	requireReleased(t, processRepo, taskRepo, "worker-1", repository.StatusFailed)

	require.Len(t, result.Events, 2)
	release := result.Events[0].(events.ProcessEvent)
	require.Equal(t, events.ProcessStatusChange, release.Type)
	require.Equal(t, events.ProcessStatusFailed, release.Status)
	require.Equal(t, events.ProcessPhaseIdle, *release.Phase)
	require.Empty(t, release.TaskID, "the released task is not reported as held")
	errEv := result.Events[1].(events.ProcessEvent)
	require.Equal(t, events.ProcessError, errEv.Type)
	require.ErrorIs(t, errEv.Error, process.ErrTurnIdleTimeout)
	require.Contains(t, errEv.Error.Error(), "timed out")

	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().ShowIssue(releaseTestTaskID).
		Return(&taskpkg.Issue{ID: releaseTestTaskID, Status: taskpkg.StatusInProgress}, nil).Maybe()
	bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, mock.Anything).Return(nil).Maybe()
	assign := NewAssignTaskHandler(processRepo, taskRepo, WithBDExecutor(bdExecutor),
		WithQueueRepository(repository.NewMemoryQueueRepository(0)))
	_, err = assign.Handle(context.Background(),
		command.NewAssignTaskCommand(command.SourceMCPTool, "worker-2", releaseTestTaskID, "Implement it", ""))
	require.NoError(t, err, "the timed-out worker's task can be assigned again")
	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, "worker-2", task.Implementer)
	require.Equal(t, repository.TaskImplementing, task.Status)
}

// A timed-out reviewer releases only the review, like a reviewer out of context; so does
// turn_max_duration.
func TestTurnTimeout_ReviewerReleasesOnlyTheReview(t *testing.T) {
	processRepo, taskRepo := setupReviewInProgress(t)
	processRepo.AddProcess(&repository.Process{
		ID: "worker-3", Role: repository.RoleWorker, Status: repository.StatusReady, HasCompletedTurn: true,
	})

	h := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
		WithTurnCompleteTaskRepository(taskRepo))
	_, err := h.Handle(context.Background(), command.NewProcessTurnCompleteCommand("worker-2", false, nil,
		fmt.Errorf("%w after 1h0m0s (orchestration.turn_max_duration)", process.ErrTurnMaxDuration)))
	require.NoError(t, err)

	requireReviewReleased(t, processRepo, taskRepo, "worker-2", repository.StatusFailed, "worker-3")
}

// Other mid-session failures keep today's behavior: the worker keeps its phase and task.
func TestTurnTimeout_OtherFailureKeepsTask(t *testing.T) {
	processRepo, taskRepo := setupImplementingWorker(t)
	h := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
		WithTurnCompleteTaskRepository(taskRepo))
	result, err := h.Handle(context.Background(),
		command.NewProcessTurnCompleteCommand("worker-1", false, nil, errors.New("resume failed")))
	require.NoError(t, err)
	require.Len(t, result.Events, 1, "only the ProcessError")

	worker, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseImplementing, *worker.Phase)
	require.Equal(t, releaseTestTaskID, worker.TaskID)
	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, repository.TaskImplementing, task.Status)
}

func TestTurnTimeout_ReturnsReleaseError(t *testing.T) {
	processRepo, memTaskRepo := setupImplementingWorker(t)
	saveErr := errors.New("task store down")
	taskRepo := &failingSaveTaskRepo{MemoryTaskRepository: memTaskRepo, err: saveErr}

	h := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
		WithTurnCompleteTaskRepository(taskRepo))
	_, err := h.Handle(context.Background(), timedOutTurn("worker-1"))
	require.ErrorIs(t, err, saveErr)
}

// Wiring: the UnifiedProcessSpawner passes its TurnTimeouts to the processes it spawns, so
// a silent CLI it spawned is timed out.
func TestUnifiedProcessSpawner_AppliesTurnTimeouts(t *testing.T) {
	sub := &capturingSubmitter{}
	spawner := NewUnifiedProcessSpawner(UnifiedSpawnerConfig{
		CoordinatorClient: orchmock.NewClient(), // spawns silent mock processes
		WorkDir:           t.TempDir(),
		Port:              1,
		Submitter:         sub,
		TurnTimeouts:      process.TurnTimeouts{Idle: 100 * time.Millisecond},
	})
	proc, err := spawner.SpawnProcess(context.Background(), "worker-1", repository.RoleWorker, SpawnOptions{})
	require.NoError(t, err)
	t.Cleanup(proc.Stop)

	cmd := sub.turnComplete(t, 5*time.Second)
	require.False(t, cmd.Succeeded)
	require.ErrorIs(t, cmd.Error, process.ErrTurnIdleTimeout)
}

// A timeout releases the implementer's task in any phase, as context-exceeded does,
// including AwaitingReview, AddressingFeedback and Committing.
func TestTurnTimeout_ReleasesInAnyPhase(t *testing.T) {
	for _, phase := range []events.ProcessPhase{
		events.ProcessPhaseImplementing, events.ProcessPhaseAwaitingReview,
		events.ProcessPhaseAddressingFeedback, events.ProcessPhaseCommitting,
	} {
		t.Run(string(phase), func(t *testing.T) {
			processRepo, taskRepo := setupImplementingWorker(t)
			worker, err := processRepo.Get("worker-1")
			require.NoError(t, err)
			worker.Phase = phasePtr(phase)
			require.NoError(t, processRepo.Save(worker))

			h := NewProcessTurnCompleteHandler(processRepo, repository.NewMemoryQueueRepository(0),
				WithTurnCompleteTaskRepository(taskRepo))
			_, err = h.Handle(context.Background(), timedOutTurn("worker-1"))
			require.NoError(t, err)
			requireReleased(t, processRepo, taskRepo, "worker-1", repository.StatusFailed)
		})
	}
}
