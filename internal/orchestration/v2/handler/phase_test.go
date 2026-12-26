package handler

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/v2/types"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// TestMain initializes the process-wide logger once for this package, so tests can
// subscribe to it with log.NewListener (log.Init only takes effect once per process).
func TestMain(m *testing.M) {
	os.Exit(runWithLogger(m))
}

func runWithLogger(m *testing.M) int {
	dir, err := os.MkdirTemp("", "handler-test-log")
	if err != nil {
		panic(err)
	}
	cleanup, err := log.Init(filepath.Join(dir, "debug.log"))
	if err != nil {
		panic(err)
	}
	code := m.Run()
	cleanup() // close the log file first so Windows can remove the directory
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintf(os.Stderr, "remove test log dir: %v\n", err)
	}
	return code
}

// collectLogUntil subscribes to the logger, runs fn, then logs a sentinel and returns every
// entry logged before it, so the caller sees all of fn's output.
func collectLogUntil(t *testing.T, fn func()) []string {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	listener := log.NewListener(ctx)
	require.NotNil(t, listener, "logger not initialized")

	fn()
	sentinel := "collectLogUntil sentinel " + t.Name()
	log.Info(log.CatOrch, sentinel)

	var entries []string
	for {
		event, ok := listener.Listen()().(log.LogEvent)
		require.True(t, ok, "timed out waiting for log sentinel")
		if strings.Contains(event.Payload, sentinel) {
			return entries
		}
		entries = append(entries, event.Payload)
	}
}

// allPhases lists every worker phase.
var allPhases = []events.ProcessPhase{
	events.ProcessPhaseIdle,
	events.ProcessPhaseImplementing,
	events.ProcessPhaseAwaitingReview,
	events.ProcessPhaseReviewing,
	events.ProcessPhaseAddressingFeedback,
	events.ProcessPhaseCommitting,
}

// fromPhases is allPhases plus nil (a worker that was never assigned).
func fromPhases() []*events.ProcessPhase {
	out := []*events.ProcessPhase{nil}
	for _, p := range allPhases {
		out = append(out, phasePtr(p))
	}
	return out
}

func phaseName(p *events.ProcessPhase) string {
	if p == nil {
		return "nil"
	}
	return string(*p)
}

// ===========================================================================
// ValidTransitions and setPhase
// ===========================================================================

func TestValidTransitions_CoversEveryPhase(t *testing.T) {
	for _, p := range allPhases {
		require.Contains(t, ValidTransitions, p, "phase %s has no ValidTransitions entry", p)
	}
	require.Len(t, ValidTransitions, len(allPhases))
}

func TestSetPhase_AcceptsEveryEdgeAndRejectsEveryNonEdge(t *testing.T) {
	for _, from := range fromPhases() {
		for _, to := range allPhases {
			t.Run(phaseName(from)+"->"+string(to), func(t *testing.T) {
				var before *events.ProcessPhase
				if from != nil {
					before = phasePtr(*from)
				}
				proc := &repository.Process{ID: "worker-1", Phase: before, TaskID: "perles-abc1.2"}

				tableFrom := events.ProcessPhaseIdle // nil counts as Idle
				if from != nil {
					tableFrom = *from
				}
				err := setPhase(proc, to)
				if IsValidTransition(tableFrom, to) {
					require.NoError(t, err)
					require.NotNil(t, proc.Phase)
					require.Equal(t, to, *proc.Phase)
					return
				}
				require.ErrorIs(t, err, types.ErrInvalidPhaseTransition)
				require.Contains(t, err.Error(), string(tableFrom)+" -> "+string(to))
				require.Equal(t, before, proc.Phase, "rejected write must leave Phase unchanged")
				require.Equal(t, "perles-abc1.2", proc.TaskID, "rejected write must leave TaskID unchanged")
			})
		}
	}
}

// D2: a DENIED verdict already moves the implementer to AddressingFeedback, and
// assign_review_feedback moves it there again. That one self-edge is explicit; there is no
// generic from == to rule.
func TestValidTransitions_OnlySelfEdgeIsAddressingFeedback(t *testing.T) {
	require.True(t, IsValidTransition(events.ProcessPhaseAddressingFeedback, events.ProcessPhaseAddressingFeedback))
	for from, tos := range ValidTransitions {
		for _, to := range tos {
			if from == to {
				require.Equal(t, events.ProcessPhaseAddressingFeedback, from, "unexpected self-edge %s -> %s", from, to)
			}
		}
	}
	// nil counts as Idle, and Idle -> Idle is not an edge
	require.ErrorIs(t, setPhase(&repository.Process{}, events.ProcessPhaseIdle), types.ErrInvalidPhaseTransition)
}

// D2: assign_review_feedback succeeds for an implementer the DENIED verdict already moved to
// AddressingFeedback.
func TestAssignReviewFeedback_AfterDenied_UsesExplicitSelfEdge(t *testing.T) {
	processRepo := repository.NewMemoryProcessRepository()
	taskRepo := repository.NewMemoryTaskRepository()
	queueRepo := repository.NewMemoryQueueRepository(0)
	processRepo.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusWorking,
		Phase: phasePtr(events.ProcessPhaseAddressingFeedback), TaskID: "perles-abc1.2",
	})
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID: "perles-abc1.2", Implementer: "worker-1", Status: repository.TaskDenied,
	}))

	_, err := NewAssignReviewFeedbackHandler(processRepo, taskRepo, queueRepo).
		Handle(context.Background(), command.NewAssignReviewFeedbackCommand(command.SourceMCPTool, "worker-1", "perles-abc1.2", "fix it"))
	require.NoError(t, err)

	implementer, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseAddressingFeedback, *implementer.Phase)
	require.Equal(t, "perles-abc1.2", implementer.TaskID)
}

// ===========================================================================
// TaskID clearing
// ===========================================================================

func TestSetPhase_ToIdleClearsTaskID(t *testing.T) {
	for _, from := range allPhases {
		if !IsValidTransition(from, events.ProcessPhaseIdle) {
			continue
		}
		t.Run(string(from), func(t *testing.T) {
			proc := &repository.Process{Phase: phasePtr(from), TaskID: "perles-abc1.2"}
			require.NoError(t, setPhase(proc, events.ProcessPhaseIdle))
			require.Equal(t, events.ProcessPhaseIdle, *proc.Phase)
			require.Empty(t, proc.TaskID)
		})
	}
}

func TestSetPhase_ToNonIdleKeepsTaskID(t *testing.T) {
	proc := &repository.Process{Phase: phasePtr(events.ProcessPhaseImplementing), TaskID: "perles-abc1.2"}
	require.NoError(t, setPhase(proc, events.ProcessPhaseAwaitingReview))
	require.Equal(t, "perles-abc1.2", proc.TaskID)
}

func TestForceIdle_FromEveryPhaseClearsTaskID(t *testing.T) {
	for _, from := range allPhases {
		t.Run(string(from), func(t *testing.T) {
			proc := &repository.Process{Phase: phasePtr(from), TaskID: "perles-abc1.2"}
			forceIdle(proc)
			require.NotNil(t, proc.Phase)
			require.Equal(t, events.ProcessPhaseIdle, *proc.Phase)
			require.Empty(t, proc.TaskID)
		})
	}
}

func TestForceIdle_NilPhaseStaysNil(t *testing.T) {
	proc := &repository.Process{ID: "coordinator", TaskID: "perles-abc1.2"}
	forceIdle(proc)
	require.Nil(t, proc.Phase)
	require.Empty(t, proc.TaskID)
}

// ===========================================================================
// Guards
// ===========================================================================

func TestRequirePhase_ReturnsSentinelUnchanged(t *testing.T) {
	proc := &repository.Process{Phase: phasePtr(events.ProcessPhaseReviewing)}
	err := requirePhase(proc, types.ErrProcessNotIdle, events.ProcessPhaseIdle)
	require.Same(t, types.ErrProcessNotIdle, err)

	require.NoError(t, requirePhase(proc, types.ErrProcessNotIdle, events.ProcessPhaseIdle, events.ProcessPhaseReviewing))
	require.NoError(t, requirePhase(&repository.Process{}, types.ErrProcessNotIdle, events.ProcessPhaseIdle), "nil counts as Idle")
}

// guardCase runs one handler whose phase guard is under test, with the guarded process in
// phase (nil allowed). Every other precondition of the handler is satisfied.
type guardCase struct {
	name     string
	sentinel error
	text     string
	allowed  []events.ProcessPhase
	run      func(t *testing.T, phase *events.ProcessPhase) error
}

func guardCases() []guardCase {
	return []guardCase{
		{
			name:     "assign_task",
			sentinel: types.ErrProcessNotIdle,
			text:     "process is not in idle phase",
			allowed:  []events.ProcessPhase{events.ProcessPhaseIdle},
			run: func(t *testing.T, phase *events.ProcessPhase) error {
				processRepo := repository.NewMemoryProcessRepository()
				taskRepo := repository.NewMemoryTaskRepository()
				processRepo.AddProcess(&repository.Process{
					ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusReady, Phase: phase,
				})
				bdExecutor := mocks.NewMockTaskExecutor(t)
				bdExecutor.EXPECT().ShowIssue(mock.Anything).Return(&taskpkg.Issue{ID: "perles-abc1.2", Status: taskpkg.StatusOpen}, nil).Maybe()
				bdExecutor.EXPECT().UpdateStatus(mock.Anything, mock.Anything).Return(nil).Maybe()
				h := NewAssignTaskHandler(processRepo, taskRepo, WithBDExecutor(bdExecutor),
					WithQueueRepository(repository.NewMemoryQueueRepository(0)))
				_, err := h.Handle(context.Background(),
					command.NewAssignTaskCommand(command.SourceMCPTool, "worker-1", "perles-abc1.2", "summary", ""))
				return err
			},
		},
		{
			name:     "assign_task_review",
			sentinel: types.ErrProcessNotIdle,
			text:     "process is not in idle phase",
			allowed:  []events.ProcessPhase{events.ProcessPhaseIdle},
			run: func(t *testing.T, phase *events.ProcessPhase) error {
				processRepo := repository.NewMemoryProcessRepository()
				taskRepo := repository.NewMemoryTaskRepository()
				processRepo.AddProcess(&repository.Process{
					ID: "worker-2", Role: repository.RoleWorker, Status: repository.StatusReady, Phase: phase,
				})
				require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
					TaskID: "perles-abc1.2", Implementer: "worker-1", Status: repository.TaskImplementing,
				}))
				h := NewAssignReviewHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0))
				_, err := h.Handle(context.Background(), command.NewAssignReviewCommand(
					command.SourceMCPTool, "worker-2", "perles-abc1.2", "worker-1", command.ReviewTypeSimple))
				return err
			},
		},
		{
			name:     "report_implementation_complete",
			sentinel: types.ErrProcessNotImplementing,
			text:     "process is not in implementing phase",
			allowed:  []events.ProcessPhase{events.ProcessPhaseImplementing, events.ProcessPhaseAddressingFeedback},
			run: func(t *testing.T, phase *events.ProcessPhase) error {
				processRepo := repository.NewMemoryProcessRepository()
				taskRepo := repository.NewMemoryTaskRepository()
				processRepo.AddProcess(&repository.Process{
					ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusWorking,
					Phase: phase, TaskID: "perles-abc1.2",
				})
				require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
					TaskID: "perles-abc1.2", Implementer: "worker-1", Status: repository.TaskImplementing,
				}))
				h := NewReportCompleteHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0),
					WithReportCompleteBDExecutor(mocks.NewMockTaskExecutor(t)))
				_, err := h.Handle(context.Background(), command.NewReportCompleteCommand(command.SourceMCPTool, "worker-1", ""))
				return err
			},
		},
		{
			name:     "approve_commit",
			sentinel: types.ErrProcessNotAwaitingReview,
			text:     "process is not awaiting review",
			allowed:  []events.ProcessPhase{events.ProcessPhaseAwaitingReview},
			run: func(t *testing.T, phase *events.ProcessPhase) error {
				processRepo := repository.NewMemoryProcessRepository()
				taskRepo := repository.NewMemoryTaskRepository()
				processRepo.AddProcess(&repository.Process{
					ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusReady,
					Phase: phase, TaskID: "perles-abc1.2",
				})
				require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
					TaskID: "perles-abc1.2", Implementer: "worker-1", Status: repository.TaskApproved,
				}))
				h := NewApproveCommitHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0))
				_, err := h.Handle(context.Background(), command.NewApproveCommitCommand(command.SourceMCPTool, "worker-1", "perles-abc1.2"))
				return err
			},
		},
		{
			name:     "assign_review_feedback",
			sentinel: types.ErrProcessNotAwaitingReview,
			text:     "process is not awaiting review",
			allowed:  []events.ProcessPhase{events.ProcessPhaseAwaitingReview, events.ProcessPhaseAddressingFeedback},
			run: func(t *testing.T, phase *events.ProcessPhase) error {
				processRepo := repository.NewMemoryProcessRepository()
				taskRepo := repository.NewMemoryTaskRepository()
				processRepo.AddProcess(&repository.Process{
					ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusReady,
					Phase: phase, TaskID: "perles-abc1.2",
				})
				require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
					TaskID: "perles-abc1.2", Implementer: "worker-1", Status: repository.TaskDenied,
				}))
				h := NewAssignReviewFeedbackHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0))
				_, err := h.Handle(context.Background(), command.NewAssignReviewFeedbackCommand(
					command.SourceMCPTool, "worker-1", "perles-abc1.2", "feedback"))
				return err
			},
		},
	}
}

// Each guard keeps today's result for a nil phase: the Idle guards accept it, the others
// reject it with their own sentinel.
func TestGuards_NilPhase(t *testing.T) {
	for _, gc := range guardCases() {
		t.Run(gc.name, func(t *testing.T) {
			err := gc.run(t, nil)
			if len(gc.allowed) == 1 && gc.allowed[0] == events.ProcessPhaseIdle {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, gc.sentinel)
		})
	}
}

// Every guard accepts exactly its allowed phases and otherwise returns its original sentinel,
// whose text is pinned byte-for-byte (agents see it; v2/prompt/worker.go quotes the
// implementing one).
func TestGuards_SentinelPerPhase(t *testing.T) {
	for _, gc := range guardCases() {
		for _, phase := range allPhases {
			t.Run(gc.name+"/"+string(phase), func(t *testing.T) {
				err := gc.run(t, phasePtr(phase))
				for _, allowed := range gc.allowed {
					if phase == allowed {
						require.NoError(t, err)
						return
					}
				}
				require.ErrorIs(t, err, gc.sentinel)
				require.Equal(t, gc.text, err.Error())
			})
		}
	}
}

func TestGuardSentinels_TextPinned(t *testing.T) {
	require.Equal(t, "process is not in idle phase", types.ErrProcessNotIdle.Error())
	require.Equal(t, "process is not in implementing phase", types.ErrProcessNotImplementing.Error())
	require.Equal(t, "process is not awaiting review", types.ErrProcessNotAwaitingReview.Error())
}

// ===========================================================================
// Guarded writes validate before any Save
// ===========================================================================

type spyProcessRepo struct {
	*repository.MemoryProcessRepository
	saves int
}

func (s *spyProcessRepo) Save(p *repository.Process) error {
	s.saves++
	return s.MemoryProcessRepository.Save(p)
}

type spyTaskRepo struct {
	*repository.MemoryTaskRepository
	saves int
}

func (s *spyTaskRepo) Save(task *repository.TaskAssignment) error {
	s.saves++
	return s.MemoryTaskRepository.Save(task)
}

// The verdict handler moves the reviewer to Idle through setPhase. A reviewer that is already
// Idle while holding the task is a table violation (Idle -> Idle is not an edge), so the
// handler must fail before mutating the task or saving either process.
func TestReportVerdict_TableViolationSavesNothing(t *testing.T) {
	for _, verdict := range []command.Verdict{command.VerdictApproved, command.VerdictDenied} {
		t.Run(string(verdict), func(t *testing.T) {
			processRepo := &spyProcessRepo{MemoryProcessRepository: repository.NewMemoryProcessRepository()}
			taskRepo := &spyTaskRepo{MemoryTaskRepository: repository.NewMemoryTaskRepository()}
			processRepo.AddProcess(&repository.Process{
				ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusWorking,
				Phase: phasePtr(events.ProcessPhaseAwaitingReview), TaskID: "perles-abc1.2",
			})
			processRepo.AddProcess(&repository.Process{
				ID: "worker-2", Role: repository.RoleWorker, Status: repository.StatusWorking,
				Phase: phasePtr(events.ProcessPhaseIdle), TaskID: "perles-abc1.2",
			})
			require.NoError(t, taskRepo.MemoryTaskRepository.Save(&repository.TaskAssignment{
				TaskID: "perles-abc1.2", Implementer: "worker-1", Reviewer: "worker-2", Status: repository.TaskInReview,
			}))

			// No AddComment expectation: the bd comment must not be written either.
			h := NewReportVerdictHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0),
				WithReportVerdictBDExecutor(mocks.NewMockTaskExecutor(t)))
			_, err := h.Handle(context.Background(),
				command.NewReportVerdictCommand(command.SourceMCPTool, "worker-2", verdict, "comments"))
			require.ErrorIs(t, err, types.ErrInvalidPhaseTransition)

			require.Zero(t, processRepo.saves, "no process may be saved")
			require.Zero(t, taskRepo.saves, "the task may not be saved")
			task, err := taskRepo.Get("perles-abc1.2")
			require.NoError(t, err)
			require.Equal(t, repository.TaskInReview, task.Status, "the task may not be mutated")
			require.Equal(t, "worker-2", task.Reviewer)
			implementer, err := processRepo.Get("worker-1")
			require.NoError(t, err)
			require.Equal(t, events.ProcessPhaseAwaitingReview, *implementer.Phase)
		})
	}
}

// TEMPORARY (deleted by perles-4qy.6, which guards this write): the DENIED verdict's
// implementer write has never been guarded (D19). A2a keeps today's unconditional write and
// only logs the ValidTransitions violation.
func TestReportVerdict_DeniedUnguardedImplementerWriteLogsViolation(t *testing.T) {
	processRepo := repository.NewMemoryProcessRepository()
	taskRepo := repository.NewMemoryTaskRepository()
	processRepo.AddProcess(&repository.Process{
		ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusWorking,
		Phase: phasePtr(events.ProcessPhaseImplementing), TaskID: "perles-abc1.2",
	})
	processRepo.AddProcess(&repository.Process{
		ID: "worker-2", Role: repository.RoleWorker, Status: repository.StatusWorking,
		Phase: phasePtr(events.ProcessPhaseReviewing), TaskID: "perles-abc1.2",
	})
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID: "perles-abc1.2", Implementer: "worker-1", Reviewer: "worker-2", Status: repository.TaskInReview,
	}))
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Review DENIED by worker-2: needs work").Return(nil)
	h := NewReportVerdictHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0),
		WithReportVerdictBDExecutor(bdExecutor))

	var err error
	entries := collectLogUntil(t, func() {
		_, err = h.Handle(context.Background(),
			command.NewReportVerdictCommand(command.SourceMCPTool, "worker-2", command.VerdictDenied, "needs work"))
	})
	require.NoError(t, err)

	var violation string
	for _, e := range entries {
		if strings.Contains(e, "Phase transition violates ValidTransitions") && strings.Contains(e, "processID=worker-1") {
			violation = e
		}
	}
	require.NotEmpty(t, violation, "expected a logged violation, got %q", entries)
	require.Contains(t, violation, "[WARN]")
	require.Contains(t, violation, "from=implementing to=addressing_feedback")

	// Today's behavior is kept: the write happens anyway and the implementer keeps its task.
	implementer, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseAddressingFeedback, *implementer.Phase)
	require.Equal(t, "perles-abc1.2", implementer.TaskID)
	require.Equal(t, repository.StatusWorking, implementer.Status)
	reviewer, err := processRepo.Get("worker-2")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseIdle, *reviewer.Phase)
	require.Empty(t, reviewer.TaskID)
}

func TestSetPhaseUnguarded_ValidEdgeLogsNothing(t *testing.T) {
	proc := &repository.Process{ID: "worker-valid-edge", Phase: phasePtr(events.ProcessPhaseAwaitingReview), TaskID: "perles-abc1.2"}
	entries := collectLogUntil(t, func() {
		setPhaseUnguarded(proc, events.ProcessPhaseAddressingFeedback)
	})
	for _, e := range entries {
		require.NotContains(t, e, "processID=worker-valid-edge")
	}
	require.Equal(t, events.ProcessPhaseAddressingFeedback, *proc.Phase)
}

// ===========================================================================
// Source scan
// ===========================================================================

// Outside phase.go, no non-test file in this package writes a phase or clears a TaskID by
// hand: setPhase and forceIdle are the only writers.
func TestPhaseWritesOnlyInPhaseGo(t *testing.T) {
	phaseWrite := regexp.MustCompile(`\.Phase\s*=[^=]`)
	taskIDClear := regexp.MustCompile(`\.TaskID\s*=\s*""`)

	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	scanned := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "phase.go" {
			continue
		}
		scanned++
		data, err := os.ReadFile(f) //nolint:gosec // G304: files come from a glob of this package
		require.NoError(t, err)
		for i, line := range strings.Split(string(data), "\n") {
			require.False(t, phaseWrite.MatchString(line), "%s:%d writes .Phase outside phase.go: %s", f, i+1, line)
			require.False(t, taskIDClear.MatchString(line), "%s:%d clears .TaskID outside phase.go: %s", f, i+1, line)
		}
	}
	require.Greater(t, scanned, 5, "scan found too few handler files")

	// The patterns do match the writes they guard against.
	require.True(t, phaseWrite.MatchString("proc.Phase = &idle"))
	require.False(t, phaseWrite.MatchString("proc.Phase == nil"))
	require.True(t, taskIDClear.MatchString(`proc.TaskID = ""`))
}
