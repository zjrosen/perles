package handler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	beadsadapter "github.com/zjrosen/perles/internal/beads/adapter"
	beadsinfra "github.com/zjrosen/perles/internal/beads/infrastructure"
	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// ===========================================================================
// MarkTaskCompleteHandler Tests
// ===========================================================================

func TestMarkTaskCompleteHandler_Success(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	handler := NewMarkTaskCompleteHandler(bdExecutor, nil)

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	require.NoError(t, err)
	require.True(t, result.Success, "expected success, got failure: %v", result.Error)
}

func TestMarkTaskCompleteHandler_ReturnsResult(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	handler := NewMarkTaskCompleteHandler(bdExecutor, nil)

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	require.NoError(t, err)

	completeResult, ok := result.Data.(*MarkTaskCompleteResult)
	require.True(t, ok, "expected MarkTaskCompleteResult, got: %T", result.Data)
	require.Equal(t, "perles-abc1.2", completeResult.TaskID)
}

func TestMarkTaskCompleteHandler_FailsOnUpdateStatusError(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus(mock.Anything, mock.Anything).Return(errors.New("bd database locked"))

	handler := NewMarkTaskCompleteHandler(bdExecutor, nil)

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	_, err := handler.Handle(context.Background(), cmd)

	require.Error(t, err, "expected error on BD UpdateTaskStatus failure")
	require.Contains(t, err.Error(), "bd database locked")
	require.Contains(t, err.Error(), "failed to update BD task status")
}

func TestMarkTaskCompleteHandler_FailsOnAddCommentError(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus(mock.Anything, mock.Anything).Return(nil)
	bdExecutor.EXPECT().AddComment(mock.Anything, mock.Anything, mock.Anything).Return(errors.New("bd comment service unavailable"))

	handler := NewMarkTaskCompleteHandler(bdExecutor, nil)

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	_, err := handler.Handle(context.Background(), cmd)

	require.Error(t, err, "expected error on BD AddComment failure")
	require.Contains(t, err.Error(), "bd comment service unavailable")
	require.Contains(t, err.Error(), "failed to add BD comment")
}

// closeRefusalText is bd's (>= 1.3) refusal to move an issue with open
// children into closed without --force.
const closeRefusalText = "cannot close perles-abc1.2: 2 open child issue(s); close children first or use --force to override"

// TestMarkTaskCompleteHandler_CloseRefusalKeepsTaskAndReturnsReason verifies a
// close-policy refusal reaches the coordinator with bd's reason, adds no
// completion comment, and leaves the task tracked so it can be retried.
func TestMarkTaskCompleteHandler_CloseRefusalKeepsTaskAndReturnsReason(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).
		Return(errors.New("bd update failed: Error updating perles-abc1.2: " + closeRefusalText))

	taskRepo := repository.NewMemoryTaskRepository()
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID:      "perles-abc1.2",
		Implementer: "worker-1",
		Status:      repository.TaskImplementing,
	}))

	handler := NewMarkTaskCompleteHandler(bdExecutor, taskRepo)
	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	_, err := handler.Handle(context.Background(), cmd)

	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to update BD task status")
	require.Contains(t, err.Error(), closeRefusalText)
	_, getErr := taskRepo.Get("perles-abc1.2")
	require.NoError(t, getErr, "a refused close leaves the task assignment in place")
}

// TestMarkTaskCompleteHandler_CloseRefusalEndToEnd runs mark_task_complete
// against the real beads executor stack with a fake bd that refuses the close
// the way bd >= 1.3 does (prose plus a JSON report on stderr, exit 1).
func TestMarkTaskCompleteHandler_CloseRefusalEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake bd is a POSIX shell script")
	}
	script := "#!/bin/sh\n" +
		"echo 'Error updating perles-abc1.2: " + closeRefusalText + "' >&2\n" +
		`echo '{"error":"1 of 1 issues failed to update","failed":[{"id":"perles-abc1.2","error":"updating issue: ` + closeRefusalText + `"}],"schema_version":1}' >&2` + "\n" +
		"exit 1\n"
	binDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "bd"), []byte(script), 0o755)) //nolint:gosec // test executable
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	executor := beadsadapter.NewBeadsTaskExecutor(beadsinfra.NewBDExecutor(t.TempDir(), ""))
	handler := NewMarkTaskCompleteHandler(executor, nil)
	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	_, err := handler.Handle(context.Background(), cmd)

	require.Error(t, err)
	require.Equal(t,
		"failed to update BD task status: bd update failed: Error updating perles-abc1.2: "+closeRefusalText,
		err.Error())
}

func TestMarkTaskCompleteHandler_PanicsIfBDExecutorNil(t *testing.T) {
	require.Panics(t, func() {
		NewMarkTaskCompleteHandler(nil, nil)
	}, "expected panic when bdExecutor is nil")
}

func TestMarkTaskCompleteHandler_DeletesTaskFromRepository(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	// Create task repo with a task
	taskRepo := repository.NewMemoryTaskRepository()
	task := &repository.TaskAssignment{
		TaskID:      "perles-abc1.2",
		Implementer: "worker-1",
		Status:      repository.TaskImplementing,
	}
	require.NoError(t, taskRepo.Save(task))

	// Create process repo with the implementer worker
	processRepo := repository.NewMemoryProcessRepository()
	awaitingReview := events.ProcessPhaseAwaitingReview
	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
		Phase:  &awaitingReview,
		TaskID: "perles-abc1.2",
	}
	require.NoError(t, processRepo.Save(worker))

	// Verify task exists before handler
	_, err := taskRepo.Get("perles-abc1.2")
	require.NoError(t, err, "task should exist before handle")

	handler := NewMarkTaskCompleteHandler(bdExecutor, taskRepo,
		WithMarkTaskCompleteProcessRepo(processRepo))

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	require.NoError(t, err)
	require.True(t, result.Success)

	// Verify task was deleted
	_, err = taskRepo.Get("perles-abc1.2")
	require.ErrorIs(t, err, repository.ErrTaskNotFound, "task should be deleted after handle")

	// Verify implementer was reset to idle
	updated, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.NotNil(t, updated.Phase)
	require.Equal(t, events.ProcessPhaseIdle, *updated.Phase)
	require.Equal(t, repository.StatusReady, updated.Status)
	require.Empty(t, updated.TaskID, "TaskID should be cleared")
}

func TestMarkTaskCompleteHandler_SucceedsWhenTaskNotInRepo(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	// Create empty task repo (task doesn't exist in memory)
	taskRepo := repository.NewMemoryTaskRepository()

	handler := NewMarkTaskCompleteHandler(bdExecutor, taskRepo)

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	// Should succeed even though task wasn't in memory
	require.NoError(t, err)
	require.True(t, result.Success)
}

func TestMarkTaskCompleteHandler_WorksWithNilTaskRepo(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	// Construct handler with nil taskRepo (backward compatibility)
	handler := NewMarkTaskCompleteHandler(bdExecutor, nil)

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	// Should succeed without panic even with nil taskRepo
	require.NoError(t, err)
	require.True(t, result.Success)

	completeResult, ok := result.Data.(*MarkTaskCompleteResult)
	require.True(t, ok, "expected MarkTaskCompleteResult, got: %T", result.Data)
	require.Equal(t, "perles-abc1.2", completeResult.TaskID)
}

func TestMarkTaskCompleteHandler_ResetsImplementerAndReviewer(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	// Create task with both implementer and reviewer
	taskRepo := repository.NewMemoryTaskRepository()
	task := &repository.TaskAssignment{
		TaskID:      "perles-abc1.2",
		Implementer: "worker-1",
		Reviewer:    "worker-2",
		Status:      repository.TaskInReview,
	}
	require.NoError(t, taskRepo.Save(task))

	// Create processes for both workers in non-idle states
	processRepo := repository.NewMemoryProcessRepository()
	awaitingReview := events.ProcessPhaseAwaitingReview
	reviewing := events.ProcessPhaseReviewing
	worker1 := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
		Phase:  &awaitingReview,
		TaskID: "perles-abc1.2",
	}
	worker2 := &repository.Process{
		ID:     "worker-2",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
		Phase:  &reviewing,
		TaskID: "perles-abc1.2",
	}
	require.NoError(t, processRepo.Save(worker1))
	require.NoError(t, processRepo.Save(worker2))

	handler := NewMarkTaskCompleteHandler(bdExecutor, taskRepo,
		WithMarkTaskCompleteProcessRepo(processRepo))

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	require.NoError(t, err)
	require.True(t, result.Success)

	// Verify both workers were reset to idle
	for _, workerID := range []string{"worker-1", "worker-2"} {
		updated, err := processRepo.Get(workerID)
		require.NoError(t, err, "worker %s should exist", workerID)
		require.NotNil(t, updated.Phase, "worker %s phase should not be nil", workerID)
		require.Equal(t, events.ProcessPhaseIdle, *updated.Phase, "worker %s should be idle", workerID)
		require.Equal(t, repository.StatusReady, updated.Status, "worker %s should be ready", workerID)
		require.Empty(t, updated.TaskID, "worker %s TaskID should be cleared", workerID)
	}

	// Verify events were emitted for both workers
	require.NotNil(t, result.Events)
	require.Len(t, result.Events, 2, "should emit status change events for both workers")
}

func TestMarkTaskCompleteHandler_EmitsEventsForResetWorkers(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	taskRepo := repository.NewMemoryTaskRepository()
	task := &repository.TaskAssignment{
		TaskID:      "perles-abc1.2",
		Implementer: "worker-1",
		Status:      repository.TaskImplementing,
	}
	require.NoError(t, taskRepo.Save(task))

	processRepo := repository.NewMemoryProcessRepository()
	implementing := events.ProcessPhaseImplementing
	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusWorking,
		Phase:  &implementing,
		TaskID: "perles-abc1.2",
	}
	require.NoError(t, processRepo.Save(worker))

	handler := NewMarkTaskCompleteHandler(bdExecutor, taskRepo,
		WithMarkTaskCompleteProcessRepo(processRepo))

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	require.NoError(t, err)
	require.True(t, result.Success)
	require.Len(t, result.Events, 1)

	// Verify the event is a ProcessStatusChange with idle phase
	event, ok := result.Events[0].(events.ProcessEvent)
	require.True(t, ok, "expected ProcessEvent, got %T", result.Events[0])
	require.Equal(t, events.ProcessStatusChange, event.Type)
	require.Equal(t, "worker-1", event.ProcessID)
	require.Equal(t, events.ProcessStatusReady, event.Status)
	require.NotNil(t, event.Phase)
	require.Equal(t, events.ProcessPhaseIdle, *event.Phase)
}

func TestMarkTaskCompleteHandler_SkipsRetiredProcess(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	taskRepo := repository.NewMemoryTaskRepository()
	task := &repository.TaskAssignment{
		TaskID:      "perles-abc1.2",
		Implementer: "worker-1",
		Status:      repository.TaskImplementing,
	}
	require.NoError(t, taskRepo.Save(task))

	// Worker is already retired
	processRepo := repository.NewMemoryProcessRepository()
	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusRetired,
		TaskID: "perles-abc1.2",
	}
	require.NoError(t, processRepo.Save(worker))

	handler := NewMarkTaskCompleteHandler(bdExecutor, taskRepo,
		WithMarkTaskCompleteProcessRepo(processRepo))

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	require.NoError(t, err)
	require.True(t, result.Success)

	// Verify retired worker was NOT modified
	updated, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, repository.StatusRetired, updated.Status, "retired worker should not be changed")
}

func TestMarkTaskCompleteHandler_GracefulWithMissingProcess(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	taskRepo := repository.NewMemoryTaskRepository()
	task := &repository.TaskAssignment{
		TaskID:      "perles-abc1.2",
		Implementer: "worker-99", // This worker doesn't exist in processRepo
		Status:      repository.TaskImplementing,
	}
	require.NoError(t, taskRepo.Save(task))

	// Empty process repo - worker-99 doesn't exist
	processRepo := repository.NewMemoryProcessRepository()

	handler := NewMarkTaskCompleteHandler(bdExecutor, taskRepo,
		WithMarkTaskCompleteProcessRepo(processRepo))

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	// Should succeed gracefully even though process doesn't exist
	require.NoError(t, err)
	require.True(t, result.Success)
}

func TestMarkTaskCompleteHandler_SkipsAlreadyIdleProcess(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	taskRepo := repository.NewMemoryTaskRepository()
	task := &repository.TaskAssignment{
		TaskID:      "perles-abc1.2",
		Implementer: "worker-1",
		Status:      repository.TaskImplementing,
	}
	require.NoError(t, taskRepo.Save(task))

	// Worker is already idle/ready with no task
	processRepo := repository.NewMemoryProcessRepository()
	idle := events.ProcessPhaseIdle
	worker := &repository.Process{
		ID:     "worker-1",
		Role:   repository.RoleWorker,
		Status: repository.StatusReady,
		Phase:  &idle,
		TaskID: "",
	}
	require.NoError(t, processRepo.Save(worker))

	handler := NewMarkTaskCompleteHandler(bdExecutor, taskRepo,
		WithMarkTaskCompleteProcessRepo(processRepo))

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	require.NoError(t, err)
	require.True(t, result.Success)

	// No events should be emitted - worker was already idle
	require.Empty(t, result.Events, "no events should be emitted for already-idle worker")

	// Worker should still be idle/ready
	updated, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, repository.StatusReady, updated.Status)
	require.Equal(t, events.ProcessPhaseIdle, *updated.Phase)
}

func TestMarkTaskCompleteHandler_WorksWithNilProcessRepo(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

	// Task repo has a task but no processRepo provided (backward compatibility)
	taskRepo := repository.NewMemoryTaskRepository()
	task := &repository.TaskAssignment{
		TaskID:      "perles-abc1.2",
		Implementer: "worker-1",
		Status:      repository.TaskImplementing,
	}
	require.NoError(t, taskRepo.Save(task))

	// No options - processRepo is nil
	handler := NewMarkTaskCompleteHandler(bdExecutor, taskRepo)

	cmd := command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2")
	result, err := handler.Handle(context.Background(), cmd)

	// Should succeed without process reset (backward compatible)
	require.NoError(t, err)
	require.True(t, result.Success)

	// Task should still be deleted
	_, err = taskRepo.Get("perles-abc1.2")
	require.ErrorIs(t, err, repository.ErrTaskNotFound)
}

// ===========================================================================
// MarkTaskFailedHandler Tests
// ===========================================================================

func TestMarkTaskFailedHandler_Success(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	// MarkTaskFailed only calls AddComment, not UpdateStatus
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task failed: Build failed due to missing dependency").Return(nil)

	handler := NewMarkTaskFailedHandler(bdExecutor, repository.NewMemoryProcessRepository(), repository.NewMemoryTaskRepository())

	cmd := command.NewMarkTaskFailedCommand(command.SourceMCPTool, "perles-abc1.2", "Build failed due to missing dependency")
	result, err := handler.Handle(context.Background(), cmd)

	require.NoError(t, err)
	require.True(t, result.Success, "expected success, got failure: %v", result.Error)
}

func TestMarkTaskFailedHandler_ReturnsResult(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task failed: Tests failing").Return(nil)

	handler := NewMarkTaskFailedHandler(bdExecutor, repository.NewMemoryProcessRepository(), repository.NewMemoryTaskRepository())

	cmd := command.NewMarkTaskFailedCommand(command.SourceMCPTool, "perles-abc1.2", "Tests failing")
	result, err := handler.Handle(context.Background(), cmd)

	require.NoError(t, err)

	failedResult, ok := result.Data.(*MarkTaskFailedResult)
	require.True(t, ok, "expected MarkTaskFailedResult, got: %T", result.Data)
	require.Equal(t, "perles-abc1.2", failedResult.TaskID)
	require.Equal(t, "Tests failing", failedResult.Reason)
}

func TestMarkTaskFailedHandler_FailsOnAddCommentError(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().AddComment(mock.Anything, mock.Anything, mock.Anything).Return(errors.New("bd comment service unavailable"))

	handler := NewMarkTaskFailedHandler(bdExecutor, repository.NewMemoryProcessRepository(), repository.NewMemoryTaskRepository())

	cmd := command.NewMarkTaskFailedCommand(command.SourceMCPTool, "perles-abc1.2", "Some reason")
	_, err := handler.Handle(context.Background(), cmd)

	require.Error(t, err, "expected error on BD AddComment failure")
	require.Contains(t, err.Error(), "bd comment service unavailable")
	require.Contains(t, err.Error(), "failed to add BD comment")
}

func TestMarkTaskFailedHandler_PanicsIfDependencyNil(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	processRepo := repository.NewMemoryProcessRepository()
	taskRepo := repository.NewMemoryTaskRepository()
	require.PanicsWithValue(t, "bdExecutor is required for MarkTaskFailedHandler", func() {
		NewMarkTaskFailedHandler(nil, processRepo, taskRepo)
	})
	require.PanicsWithValue(t, "processRepo is required for MarkTaskFailedHandler", func() {
		NewMarkTaskFailedHandler(bdExecutor, nil, taskRepo)
	})
	require.PanicsWithValue(t, "taskRepo is required for MarkTaskFailedHandler", func() {
		NewMarkTaskFailedHandler(bdExecutor, processRepo, nil)
	})
}

const failedTestTaskID = "perles-abc1.2"

// setupFailedTaskInReview builds a task in review: worker-1 AwaitingReview (implementer),
// worker-2 Reviewing (reviewer), and an idle worker-3.
func setupFailedTaskInReview(t *testing.T) (*repository.MemoryProcessRepository, *repository.MemoryTaskRepository) {
	t.Helper()
	taskRepo := repository.NewMemoryTaskRepository()
	require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
		TaskID:      failedTestTaskID,
		Implementer: "worker-1",
		Reviewer:    "worker-2",
		Status:      repository.TaskInReview,
	}))
	processRepo := repository.NewMemoryProcessRepository()
	awaitingReview := events.ProcessPhaseAwaitingReview
	reviewing := events.ProcessPhaseReviewing
	idle := events.ProcessPhaseIdle
	for _, p := range []*repository.Process{
		{ID: "worker-1", Role: repository.RoleWorker, Status: repository.StatusReady, Phase: &awaitingReview, TaskID: failedTestTaskID},
		{ID: "worker-2", Role: repository.RoleWorker, Status: repository.StatusWorking, Phase: &reviewing, TaskID: failedTestTaskID},
		{ID: "worker-3", Role: repository.RoleWorker, Status: repository.StatusReady, Phase: &idle},
	} {
		require.NoError(t, processRepo.Save(p))
	}
	return processRepo, taskRepo
}

func expectFailedComment(t *testing.T) *mocks.MockTaskExecutor {
	t.Helper()
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().AddComment(failedTestTaskID, "coordinator", "Task failed: tests fail").Return(nil)
	return bdExecutor
}

// D18: mark_task_failed used to only add a bd comment, leaving the implementer AwaitingReview
// and the reviewer Reviewing with the TaskID, so assign_task rejected them with ErrProcessNotIdle.
func TestMarkTaskFailed_ReleasesWorkers(t *testing.T) {
	processRepo, taskRepo := setupFailedTaskInReview(t)

	h := NewMarkTaskFailedHandler(expectFailedComment(t), processRepo, taskRepo)
	result, err := h.Handle(context.Background(),
		command.NewMarkTaskFailedCommand(command.SourceMCPTool, failedTestTaskID, "tests fail"))
	require.NoError(t, err)
	require.True(t, result.Success)

	for _, workerID := range []string{"worker-1", "worker-2"} {
		proc, err := processRepo.Get(workerID)
		require.NoError(t, err)
		require.Equal(t, events.ProcessPhaseIdle, *proc.Phase, "worker %s phase", workerID)
		require.Equal(t, repository.StatusReady, proc.Status, "worker %s status", workerID)
		require.Empty(t, proc.TaskID, "worker %s TaskID", workerID)
	}
	_, err = taskRepo.Get(failedTestTaskID)
	require.ErrorIs(t, err, repository.ErrTaskNotFound)

	require.Len(t, result.Events, 2)
	for i, workerID := range []string{"worker-1", "worker-2"} {
		event := result.Events[i].(events.ProcessEvent)
		require.Equal(t, events.ProcessStatusChange, event.Type)
		require.Equal(t, workerID, event.ProcessID)
		require.Equal(t, events.ProcessStatusReady, event.Status)
		require.Equal(t, events.ProcessPhaseIdle, *event.Phase)
	}

	// The failed task can be assigned again, here to its former reviewer.
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().ShowIssue(failedTestTaskID).
		Return(&taskpkg.Issue{ID: failedTestTaskID, Status: taskpkg.StatusInProgress}, nil).Maybe()
	bdExecutor.EXPECT().UpdateStatus(failedTestTaskID, mock.Anything).Return(nil).Maybe()
	assign := NewAssignTaskHandler(processRepo, taskRepo, WithBDExecutor(bdExecutor),
		WithQueueRepository(repository.NewMemoryQueueRepository(0)))
	_, err = assign.Handle(context.Background(),
		command.NewAssignTaskCommand(command.SourceMCPTool, "worker-2", failedTestTaskID, "Try again", ""))
	require.NoError(t, err)

	task, err := taskRepo.Get(failedTestTaskID)
	require.NoError(t, err)
	require.Equal(t, "worker-2", task.Implementer)
	require.Empty(t, task.Reviewer)
	require.Equal(t, repository.TaskImplementing, task.Status)
}

// The ownership check mirrors mark_task_complete (D3): a reviewer that has moved on to other
// work is left alone, while the implementer is still released.
func TestMarkTaskFailed_LeavesReviewerOnOtherWorkAlone(t *testing.T) {
	implementing := events.ProcessPhaseImplementing
	idle := events.ProcessPhaseIdle

	tests := []struct {
		name   string
		phase  *events.ProcessPhase
		taskID string
	}{
		{"assigned another task", &implementing, "perles-new1"},
		{"no task but mid-turn", &idle, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			processRepo, taskRepo := setupFailedTaskInReview(t)
			require.NoError(t, processRepo.Save(&repository.Process{
				ID: "worker-2", Role: repository.RoleWorker, Status: repository.StatusWorking,
				Phase: tt.phase, TaskID: tt.taskID,
			}))

			h := NewMarkTaskFailedHandler(expectFailedComment(t), processRepo, taskRepo)
			result, err := h.Handle(context.Background(),
				command.NewMarkTaskFailedCommand(command.SourceMCPTool, failedTestTaskID, "tests fail"))
			require.NoError(t, err)
			require.Len(t, result.Events, 1)
			require.Equal(t, "worker-1", result.Events[0].(events.ProcessEvent).ProcessID)

			reviewer, err := processRepo.Get("worker-2")
			require.NoError(t, err)
			require.Equal(t, repository.StatusWorking, reviewer.Status)
			require.Equal(t, *tt.phase, *reviewer.Phase)
			require.Equal(t, tt.taskID, reviewer.TaskID)

			implementer, err := processRepo.Get("worker-1")
			require.NoError(t, err)
			require.Equal(t, events.ProcessPhaseIdle, *implementer.Phase)
			require.Empty(t, implementer.TaskID)
		})
	}
}

// A task with no assignment entry (e.g. after a restart) still gets the bd comment, and
// no worker is touched.
func TestMarkTaskFailed_NoEntryStillComments(t *testing.T) {
	processRepo, _ := setupFailedTaskInReview(t)

	h := NewMarkTaskFailedHandler(expectFailedComment(t), processRepo, repository.NewMemoryTaskRepository())
	result, err := h.Handle(context.Background(),
		command.NewMarkTaskFailedCommand(command.SourceMCPTool, failedTestTaskID, "tests fail"))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Empty(t, result.Events)
	require.Equal(t, failedTestTaskID, result.Data.(*MarkTaskFailedResult).TaskID)

	implementer, err := processRepo.Get("worker-1")
	require.NoError(t, err)
	require.Equal(t, events.ProcessPhaseAwaitingReview, *implementer.Phase)
	require.Equal(t, failedTestTaskID, implementer.TaskID)
}

// failingDeleteTaskRepo fails every Delete.
type failingDeleteTaskRepo struct {
	*repository.MemoryTaskRepository
	err error
}

func (r *failingDeleteTaskRepo) Delete(string) error { return r.err }

// Repository errors are returned, not swallowed.
func TestMarkTaskFailed_ReturnsRepositoryErrors(t *testing.T) {
	repoErr := errors.New("disk full")

	t.Run("process save", func(t *testing.T) {
		memRepo, taskRepo := setupFailedTaskInReview(t)
		processRepo := &failingSaveProcessRepo{
			MemoryProcessRepository: memRepo, failID: "worker-1", failStatus: repository.StatusReady, err: repoErr,
		}
		h := NewMarkTaskFailedHandler(expectFailedComment(t), processRepo, taskRepo)
		result, err := h.Handle(context.Background(),
			command.NewMarkTaskFailedCommand(command.SourceMCPTool, failedTestTaskID, "tests fail"))
		require.ErrorIs(t, err, repoErr)
		require.Contains(t, err.Error(), "failed to save process worker-1")
		require.Nil(t, result)
		// The entry is kept, so the coordinator can retry.
		_, err = taskRepo.Get(failedTestTaskID)
		require.NoError(t, err)
	})

	t.Run("task get", func(t *testing.T) {
		processRepo, taskRepo := setupFailedTaskInReview(t)
		h := NewMarkTaskFailedHandler(expectFailedComment(t), processRepo,
			&failingGetTaskRepo{MemoryTaskRepository: taskRepo, err: repoErr})
		result, err := h.Handle(context.Background(),
			command.NewMarkTaskFailedCommand(command.SourceMCPTool, failedTestTaskID, "tests fail"))
		require.ErrorIs(t, err, repoErr)
		require.Nil(t, result)
	})

	t.Run("task delete", func(t *testing.T) {
		processRepo, taskRepo := setupFailedTaskInReview(t)
		h := NewMarkTaskFailedHandler(expectFailedComment(t), processRepo,
			&failingDeleteTaskRepo{MemoryTaskRepository: taskRepo, err: repoErr})
		result, err := h.Handle(context.Background(),
			command.NewMarkTaskFailedCommand(command.SourceMCPTool, failedTestTaskID, "tests fail"))
		require.ErrorIs(t, err, repoErr)
		require.Contains(t, err.Error(), "failed to delete task "+failedTestTaskID)
		require.Nil(t, result)
	})
}

func TestMarkTaskFailedHandler_DoesNotUpdateStatus(t *testing.T) {
	bdExecutor := mocks.NewMockTaskExecutor(t)
	// MarkTaskFailed only calls AddComment, not UpdateStatus - verify UpdateStatus is never called
	bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task failed: Some reason").Return(nil)

	handler := NewMarkTaskFailedHandler(bdExecutor, repository.NewMemoryProcessRepository(), repository.NewMemoryTaskRepository())

	cmd := command.NewMarkTaskFailedCommand(command.SourceMCPTool, "perles-abc1.2", "Some reason")
	_, err := handler.Handle(context.Background(), cmd)

	require.NoError(t, err)
	// mockery will fail if UpdateStatus is unexpectedly called
}

func TestMarkTaskCompleteHandler_LeavesReviewerOnOtherWorkAlone(t *testing.T) {
	implementing := events.ProcessPhaseImplementing
	idle := events.ProcessPhaseIdle

	tests := []struct {
		name   string
		phase  *events.ProcessPhase
		taskID string
	}{
		{"assigned another task", &implementing, "perles-new1"},
		{"no task but mid-turn", &idle, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bdExecutor := mocks.NewMockTaskExecutor(t)
			bdExecutor.EXPECT().UpdateStatus("perles-abc1.2", taskpkg.StatusClosed).Return(nil)
			bdExecutor.EXPECT().AddComment("perles-abc1.2", "coordinator", "Task completed").Return(nil)

			// The reviewer stays on the assignment after approving
			taskRepo := repository.NewMemoryTaskRepository()
			require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
				TaskID:   "perles-abc1.2",
				Reviewer: "worker-2",
				Status:   repository.TaskCommitting,
			}))
			processRepo := repository.NewMemoryProcessRepository()
			require.NoError(t, processRepo.Save(&repository.Process{
				ID:     "worker-2",
				Role:   repository.RoleWorker,
				Status: repository.StatusWorking,
				Phase:  tt.phase,
				TaskID: tt.taskID,
			}))

			handler := NewMarkTaskCompleteHandler(bdExecutor, taskRepo, WithMarkTaskCompleteProcessRepo(processRepo))
			result, err := handler.Handle(context.Background(), command.NewMarkTaskCompleteCommand(command.SourceMCPTool, "perles-abc1.2"))
			require.NoError(t, err)
			require.Empty(t, result.Events)

			reviewer, err := processRepo.Get("worker-2")
			require.NoError(t, err)
			require.Equal(t, repository.StatusWorking, reviewer.Status)
			require.Equal(t, *tt.phase, *reviewer.Phase)
			require.Equal(t, tt.taskID, reviewer.TaskID)
		})
	}
}

// mark_task_complete logs a worker save error instead of failing: bd already closed the task.
func TestMarkTaskCompleteHandler_WorkerSaveErrorDoesNotFail(t *testing.T) {
	memRepo, taskRepo := setupFailedTaskInReview(t)
	processRepo := &failingSaveProcessRepo{
		MemoryProcessRepository: memRepo, failID: "worker-1", failStatus: repository.StatusReady, err: errors.New("disk full"),
	}
	bdExecutor := mocks.NewMockTaskExecutor(t)
	bdExecutor.EXPECT().UpdateStatus(failedTestTaskID, taskpkg.StatusClosed).Return(nil)
	bdExecutor.EXPECT().AddComment(failedTestTaskID, "coordinator", "Task completed").Return(nil)

	h := NewMarkTaskCompleteHandler(bdExecutor, taskRepo, WithMarkTaskCompleteProcessRepo(processRepo))
	result, err := h.Handle(context.Background(), command.NewMarkTaskCompleteCommand(command.SourceMCPTool, failedTestTaskID))
	require.NoError(t, err)
	require.Len(t, result.Events, 1)
	require.Equal(t, "worker-2", result.Events[0].(events.ProcessEvent).ProcessID)
	_, err = taskRepo.Get(failedTestTaskID)
	require.ErrorIs(t, err, repository.ErrTaskNotFound)
}
