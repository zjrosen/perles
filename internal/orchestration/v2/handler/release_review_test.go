package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/v2/types"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// ===========================================================================
// Releasing an implementer mid-review releases the review (perles-68x)
// ===========================================================================

// releasePath is a command that releases worker-1, the implementer of setupReviewInProgress,
// and the action its coordinator notice names ("its implementer worker-1 was <action>").
type releasePath struct {
	action string
	run    func() (*command.CommandResult, error)
}

// releaseTestBD is a bd executor on which every issue exists and status updates succeed.
func releaseTestBD(t *testing.T) *mocks.MockTaskExecutor {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().ShowIssue(releaseTestTaskID).
		Return(&taskpkg.Issue{ID: releaseTestTaskID, Status: taskpkg.StatusInProgress}, nil).Maybe()
	bdExecutor.EXPECT().UpdateStatus(releaseTestTaskID, mock.Anything).Return(nil).Maybe()
	return bdExecutor
}

// releaseImplementerPaths returns every path that releases worker-1 mid-review, run against
// processRepo and taskRepo.
func releaseImplementerPaths(t *testing.T, processRepo *repository.MemoryProcessRepository,
	taskRepo *repository.MemoryTaskRepository) map[string]releasePath {
	queueRepo := repository.NewMemoryQueueRepository(0)
	turnComplete := func(cmd command.Command) (*command.CommandResult, error) {
		return NewProcessTurnCompleteHandler(processRepo, queueRepo, WithTurnCompleteTaskRepository(taskRepo)).
			Handle(context.Background(), cmd)
	}
	return map[string]releasePath{
		"stop": {"stopped", func() (*command.CommandResult, error) {
			return NewStopWorkerHandler(processRepo, taskRepo, queueRepo, nil).Handle(context.Background(),
				command.NewStopProcessCommand(command.SourceMCPTool, "worker-1", false, "stop"))
		}},
		"retire": {"retired", func() (*command.CommandResult, error) {
			return NewRetireProcessHandler(processRepo, nil, WithRetireTaskRepository(taskRepo)).Handle(context.Background(),
				command.NewRetireProcessCommand(command.SourceMCPTool, "worker-1", "retire"))
		}},
		"replace": {"replaced", func() (*command.CommandResult, error) {
			return NewReplaceProcessHandler(processRepo, process.NewProcessRegistry(), WithReplaceTaskRepository(taskRepo)).
				Handle(context.Background(), command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-1", "stuck"))
		}},
		"context exceeded": {"out of context", func() (*command.CommandResult, error) {
			return turnComplete(command.NewProcessTurnCompleteCommand("worker-1", false, nil, &process.ContextExceededError{}))
		}},
		"turn timeout": {"stopped by a turn limit", func() (*command.CommandResult, error) {
			return turnComplete(timedOutTurn("worker-1"))
		}},
		"startup failure": {"lost at startup", func() (*command.CommandResult, error) {
			// A replacement worker can be assigned (and report) before its first turn completes.
			proc, err := processRepo.Get("worker-1")
			if err != nil {
				return nil, err
			}
			proc.HasCompletedTurn = false
			if err := processRepo.Save(proc); err != nil {
				return nil, err
			}
			return turnComplete(command.NewProcessTurnCompleteCommand("worker-1", false, nil, errors.New("exit 1")))
		}},
		// A generic failed turn leaves the Failed implementer holding the task and its review;
		// assign_task releases the review when it overwrites the entry (D20).
		"failed turn, then reassigned": {"released and the task was reassigned to worker-8", func() (*command.CommandResult, error) {
			if _, err := turnComplete(command.NewProcessTurnCompleteCommand("worker-1", false, nil, errors.New("exit 1"))); err != nil {
				return nil, err
			}
			processRepo.AddProcess(&repository.Process{
				ID: "worker-8", Role: repository.RoleWorker, Status: repository.StatusReady, HasCompletedTurn: true,
			})
			return NewAssignTaskHandler(processRepo, taskRepo, WithBDExecutor(releaseTestBD(t)),
				WithQueueRepository(queueRepo)).Handle(context.Background(),
				command.NewAssignTaskCommand(command.SourceMCPTool, "worker-8", releaseTestTaskID, "Implement it", ""))
		}},
	}
}

func releasePathNames(t *testing.T) []string {
	var names []string
	for name := range releaseImplementerPaths(t, repository.NewMemoryProcessRepository(), repository.NewMemoryTaskRepository()) {
		names = append(names, name)
	}
	return names
}

func TestReleaseImplementer_ReleasesTheReview(t *testing.T) {
	for _, name := range releasePathNames(t) {
		t.Run(name, func(t *testing.T) {
			processRepo, taskRepo := setupReviewInProgress(t)
			path := releaseImplementerPaths(t, processRepo, taskRepo)[name]
			result, err := path.run()
			require.NoError(t, err)

			// The reviewer is idle with no task; its status is left alone (it is mid-turn).
			reviewer, err := processRepo.Get("worker-2")
			require.NoError(t, err)
			require.Equal(t, events.ProcessPhaseIdle, *reviewer.Phase)
			require.Empty(t, reviewer.TaskID)
			require.Equal(t, repository.StatusWorking, reviewer.Status)

			task, err := taskRepo.Get(releaseTestTaskID)
			require.NoError(t, err)
			require.Empty(t, task.Reviewer)

			// The reviewer's release is reported, and the coordinator is told.
			var reviewerEvent *events.ProcessEvent
			for _, ev := range result.Events {
				if pe, ok := ev.(events.ProcessEvent); ok && pe.ProcessID == "worker-2" {
					reviewerEvent = &pe
				}
			}
			require.NotNil(t, reviewerEvent, "no event for the released reviewer")
			require.Equal(t, events.ProcessStatusChange, reviewerEvent.Type)
			require.Equal(t, events.ProcessPhaseIdle, *reviewerEvent.Phase)
			var notice *command.SendToProcessCommand
			for _, cmd := range result.FollowUp {
				if send, ok := cmd.(*command.SendToProcessCommand); ok && send.ProcessID == repository.CoordinatorID {
					notice = send
				}
			}
			require.NotNil(t, notice, "the coordinator is not told the review was cancelled")
			require.Contains(t, notice.Content, "Review of task "+releaseTestTaskID+" by worker-2 was cancelled")
			require.Contains(t, notice.Content, "its implementer worker-1 was "+path.action+".")

			// The notice is a follow-up too, but it is not a queued delivery: with the worker's
			// queue empty, QueuedDelivery stays false. Only the turn-timeout path can regress
			// here (it used to compute QueuedDelivery from len(followUps)); the startup-failure
			// result never sets it, and context-exceeded always delivers to the coordinator.
			if turnResult, ok := result.Data.(*ProcessTurnCompleteResult); ok && name != "context exceeded" {
				require.False(t, turnResult.QueuedDelivery, "the worker's queue is empty")
			}

			bdExecutor := releaseTestBD(t)

			// Its verdict is rejected rather than landing on the released task.
			_, err = NewReportVerdictHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0),
				WithReportVerdictBDExecutor(bdExecutor)).Handle(
				context.Background(),
				command.NewReportVerdictCommand(command.SourceMCPTool, "worker-2", command.VerdictDenied, "no"))
			require.ErrorIs(t, err, types.ErrNoTaskAssigned)

			// The task can be assigned again, and no worker is left Reviewing it.
			processRepo.AddProcess(&repository.Process{
				ID: "worker-9", Role: repository.RoleWorker, Status: repository.StatusReady, HasCompletedTurn: true,
			})
			_, err = NewAssignTaskHandler(processRepo, taskRepo, WithBDExecutor(bdExecutor),
				WithQueueRepository(repository.NewMemoryQueueRepository(0))).Handle(context.Background(),
				command.NewAssignTaskCommand(command.SourceMCPTool, "worker-9", releaseTestTaskID, "Implement it", ""))
			if name == "failed turn, then reassigned" {
				require.ErrorIs(t, err, types.ErrTaskAlreadyAssigned, "worker-8 holds it now")
			} else {
				require.NoError(t, err)
			}
			for _, proc := range processRepo.Workers() {
				if proc.Phase != nil && *proc.Phase == events.ProcessPhaseReviewing {
					require.NotEqual(t, releaseTestTaskID, proc.TaskID, "%s is still Reviewing the task", proc.ID)
				}
			}
		})
	}
}

// Releasing an implementer with no review in progress sends no notice and touches no other
// worker.
func TestReleaseImplementer_NoReviewSendsNoNotice(t *testing.T) {
	for _, name := range releasePathNames(t) {
		t.Run(name, func(t *testing.T) {
			processRepo, taskRepo := setupReviewInProgress(t)
			task, err := taskRepo.Get(releaseTestTaskID)
			require.NoError(t, err)
			task.Reviewer = ""
			require.NoError(t, taskRepo.Save(task))

			result, err := releaseImplementerPaths(t, processRepo, taskRepo)[name].run()
			require.NoError(t, err)
			for _, cmd := range result.FollowUp {
				_, isSend := cmd.(*command.SendToProcessCommand)
				require.False(t, isSend, "unexpected coordinator notice")
			}
			reviewer, err := processRepo.Get("worker-2")
			require.NoError(t, err)
			require.Equal(t, events.ProcessPhaseReviewing, *reviewer.Phase, "an unrelated worker is left alone")
		})
	}
}

// Stop and retire release the review best effort: a repository error is logged, and the stop
// or retire still completes.
func TestReleaseImplementer_StopAndRetireReleaseBestEffort(t *testing.T) {
	for _, name := range []string{"stop", "retire"} {
		t.Run(name, func(t *testing.T) {
			memRepo, taskRepo := setupReviewInProgress(t)
			processRepo := &failingSaveProcessRepo{
				MemoryProcessRepository: memRepo, failID: "worker-2", failStatus: repository.StatusWorking,
				err: errors.New("disk full"),
			}
			var err error
			if name == "stop" {
				_, err = NewStopWorkerHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0), nil).
					Handle(context.Background(), command.NewStopProcessCommand(command.SourceMCPTool, "worker-1", false, "stop"))
			} else {
				_, err = NewRetireProcessHandler(processRepo, nil, WithRetireTaskRepository(taskRepo)).
					Handle(context.Background(), command.NewRetireProcessCommand(command.SourceMCPTool, "worker-1", "retire"))
			}
			require.NoError(t, err)
			implementer, err := memRepo.Get("worker-1")
			require.NoError(t, err)
			require.Contains(t, []repository.ProcessStatus{repository.StatusStopped, repository.StatusRetired}, implementer.Status)
		})
	}
}

// ===========================================================================
// releaseReview
// ===========================================================================

func TestReleaseReview_NothingToReleaseIsNoOp(t *testing.T) {
	processRepo, memTaskRepo := setupReviewInProgress(t)
	taskRepo := &spyTaskRepo{MemoryTaskRepository: memTaskRepo}

	for _, tc := range []struct{ name, taskID, implementerID string }{
		{"empty task", "", "worker-1"},
		{"missing task", "perles-missing", "worker-1"},
		{"not the implementer", releaseTestTaskID, "worker-2"},
	} {
		evs, notice, err := releaseReview(processRepo, taskRepo, tc.taskID, tc.implementerID, "stopped")
		require.NoError(t, err, tc.name)
		require.Empty(t, evs, tc.name)
		require.Nil(t, notice, tc.name)
	}
	evs, notice, err := releaseReview(processRepo, nil, releaseTestTaskID, "worker-1", "stopped")
	require.NoError(t, err, "nil task repository")
	require.Empty(t, evs)
	require.Nil(t, notice)
	require.Zero(t, taskRepo.saves)
}

// A reviewer that already left the task is not touched; the stale Reviewer is still cleared.
func TestReleaseReview_ReviewerMovedOn(t *testing.T) {
	processRepo, taskRepo := setupReviewInProgress(t)
	reviewer, err := processRepo.Get("worker-2")
	require.NoError(t, err)
	reviewer.Phase = phasePtr(events.ProcessPhaseImplementing)
	reviewer.TaskID = "perles-other"
	require.NoError(t, processRepo.Save(reviewer))

	evs, notice, err := releaseReview(processRepo, taskRepo, releaseTestTaskID, "worker-1", "stopped")
	require.NoError(t, err)
	require.Empty(t, evs)
	require.Nil(t, notice)
	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Empty(t, task.Reviewer)
	reviewer, err = processRepo.Get("worker-2")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseImplementing, *reviewer.Phase)
	require.Equal(t, "perles-other", reviewer.TaskID)
}

// A reviewer the process repository no longer has holds nothing: only the stale Reviewer is
// cleared, with no event or notice.
func TestReleaseReview_MissingReviewer(t *testing.T) {
	withReviewer, taskRepo := setupReviewInProgress(t)
	processRepo := repository.NewMemoryProcessRepository()
	for _, proc := range withReviewer.List() {
		if proc.ID != "worker-2" {
			processRepo.AddProcess(proc)
		}
	}

	evs, notice, err := releaseReview(processRepo, taskRepo, releaseTestTaskID, "worker-1", "stopped")
	require.NoError(t, err)
	require.Empty(t, evs)
	require.Nil(t, notice)
	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Empty(t, task.Reviewer)
}

// A Get error for the task or the reviewer is returned before anything is changed.
func TestReleaseReview_GetErrorsLeaveStateUntouched(t *testing.T) {
	getErr := errors.New("connection reset")

	memRepo, taskRepo := setupReviewInProgress(t)
	_, _, err := releaseReview(&failingGetProcessRepo{MemoryProcessRepository: memRepo, failID: "worker-2", err: getErr},
		taskRepo, releaseTestTaskID, "worker-1", "stopped")
	require.ErrorIs(t, err, getErr)
	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, "worker-2", task.Reviewer, "the task is not changed when the reviewer can't be read")

	processRepo, memTaskRepo := setupReviewInProgress(t)
	_, _, err = releaseReview(processRepo, &failingGetTaskRepo{MemoryTaskRepository: memTaskRepo, err: getErr},
		releaseTestTaskID, "worker-1", "stopped")
	require.ErrorIs(t, err, getErr)
	reviewer, err := processRepo.Get("worker-2")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseReviewing, *reviewer.Phase)
}

func TestReleaseReview_NoCoordinatorStillReleases(t *testing.T) {
	withCoordinator, taskRepo := setupReviewInProgress(t)
	processRepo := repository.NewMemoryProcessRepository()
	for _, proc := range withCoordinator.Workers() {
		processRepo.AddProcess(proc)
	}

	evs, notice, err := releaseReview(processRepo, taskRepo, releaseTestTaskID, "worker-1", "stopped")
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Nil(t, notice)
	reviewer, err := processRepo.Get("worker-2")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseIdle, *reviewer.Phase)
}

func TestReleaseReview_ReturnsSaveErrors(t *testing.T) {
	saveErr := errors.New("disk full")

	processRepo, memTaskRepo := setupReviewInProgress(t)
	_, _, err := releaseReview(processRepo, &failingSaveTaskRepo{MemoryTaskRepository: memTaskRepo, err: saveErr},
		releaseTestTaskID, "worker-1", "stopped")
	require.ErrorIs(t, err, saveErr)

	// The reviewer is saved first: when that fails, the entry still names it, so a later
	// release (assign_task's backstop) can find the review again.
	memRepo, taskRepo := setupReviewInProgress(t)
	failing := &failingSaveProcessRepo{
		MemoryProcessRepository: memRepo, failID: "worker-2", failStatus: repository.StatusWorking, err: saveErr,
	}
	_, _, err = releaseReview(failing, taskRepo, releaseTestTaskID, "worker-1", "stopped")
	require.ErrorIs(t, err, saveErr)
	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, "worker-2", task.Reviewer, "a failed reviewer save leaves the entry naming the reviewer")
}

// A reviewer the entry still names but that is no longer live has already let go of the review:
// only the stale Reviewer is cleared. It is not reset, and no "idle again" notice is sent.
func TestReleaseReview_ReviewerNoLongerLive(t *testing.T) {
	for _, status := range []repository.ProcessStatus{
		repository.StatusRetired, repository.StatusFailed, repository.StatusStopped,
	} {
		t.Run(string(status), func(t *testing.T) {
			processRepo, taskRepo := setupReviewInProgress(t)
			reviewer, err := processRepo.Get("worker-2")
			require.NoError(t, err)
			reviewer.Status = status
			require.NoError(t, processRepo.Save(reviewer))

			evs, notice, err := releaseReview(processRepo, taskRepo, releaseTestTaskID, "worker-1", "stopped")
			require.NoError(t, err)
			require.Empty(t, evs)
			require.Nil(t, notice)
			task, err := taskRepo.Get(releaseTestTaskID)
			require.NoError(t, err)
			require.Empty(t, task.Reviewer)
			reviewer, err = processRepo.Get("worker-2")
			require.NoError(t, err)
			require.Equal(t, events.ProcessPhaseReviewing, *reviewer.Phase, "a %s reviewer is not reset", status)
			require.Equal(t, releaseTestTaskID, reviewer.TaskID)
		})
	}
}

// An entry whose implementer was already cleared (stop's release failed, then stop cleared
// Implementer) is released by assign_task's backstop with an empty implementer ID; the notice
// does not name an empty ID.
func TestReleaseReview_EmptyImplementerNoticeWording(t *testing.T) {
	processRepo, taskRepo := setupReviewInProgress(t)
	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	task.Implementer = ""
	require.NoError(t, taskRepo.Save(task))

	_, notice, err := releaseReview(processRepo, taskRepo, releaseTestTaskID, "",
		"released and the task was reassigned to worker-8")
	require.NoError(t, err)
	require.NotNil(t, notice)
	content := notice.(*command.SendToProcessCommand).Content
	require.Contains(t, content, "because the task's implementer was released and the task was reassigned to worker-8.")
	require.NotContains(t, content, "implementer  was")
}

// ===========================================================================
// assign_task_review refuses a review still held by a live reviewer
// ===========================================================================

func TestAssignReview_RejectsTaskWithLiveReviewer(t *testing.T) {
	processRepo, taskRepo := setupReviewInProgress(t)
	processRepo.AddProcess(&repository.Process{
		ID: "worker-3", Role: repository.RoleWorker, Status: repository.StatusReady, HasCompletedTurn: true,
	})

	_, err := NewAssignReviewHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0)).Handle(
		context.Background(), command.NewAssignReviewCommand(
			command.SourceMCPTool, "worker-3", releaseTestTaskID, "worker-1", command.ReviewTypeSimple))
	require.ErrorIs(t, err, types.ErrTaskAlreadyInReview)
	require.EqualError(t, err, "task is already being reviewed by worker-2")

	task, err := taskRepo.Get(releaseTestTaskID)
	require.NoError(t, err)
	require.Equal(t, "worker-2", task.Reviewer, "the live review is kept")
	newReviewer, err := processRepo.Get("worker-3")
	require.NoError(t, err)
	require.Nil(t, newReviewer.Phase, "the refused reviewer is untouched")
}

// A reviewer that is no longer live, or no longer on the task, does not block a new review.
func TestAssignReview_AllowsReleasedReviewer(t *testing.T) {
	for name, release := range map[string]func(*repository.Process){
		"retired": func(p *repository.Process) { p.Status = repository.StatusRetired },
		"failed":  func(p *repository.Process) { p.Status = repository.StatusFailed },
		"stopped": func(p *repository.Process) { p.Status = repository.StatusStopped },
		"moved on": func(p *repository.Process) {
			p.Phase = phasePtr(events.ProcessPhaseImplementing)
			p.TaskID = "perles-other"
		},
		"idle": func(p *repository.Process) { forceIdle(p) },
	} {
		t.Run(name, func(t *testing.T) {
			processRepo, taskRepo := setupReviewInProgress(t)
			reviewer, err := processRepo.Get("worker-2")
			require.NoError(t, err)
			release(reviewer)
			require.NoError(t, processRepo.Save(reviewer))
			processRepo.AddProcess(&repository.Process{
				ID: "worker-3", Role: repository.RoleWorker, Status: repository.StatusReady, HasCompletedTurn: true,
			})

			_, err = NewAssignReviewHandler(processRepo, taskRepo, repository.NewMemoryQueueRepository(0)).Handle(
				context.Background(), command.NewAssignReviewCommand(
					command.SourceMCPTool, "worker-3", releaseTestTaskID, "worker-1", command.ReviewTypeSimple))
			require.NoError(t, err)
			task, err := taskRepo.Get(releaseTestTaskID)
			require.NoError(t, err)
			require.Equal(t, "worker-3", task.Reviewer)
		})
	}
}
