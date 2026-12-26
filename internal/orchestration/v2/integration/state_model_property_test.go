package integration_test

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"pgregory.net/rapid"

	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/session"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/v2/types"
	taskpkg "github.com/zjrosen/perles/internal/task"
)

// ===========================================================================
// Property test of the handler state model (A2b, D8-D20)
// ===========================================================================
//
// Random sequences of the real handlers run over the in-memory repositories: assign, report,
// review, verdict, review feedback, approve, mark complete/failed, stop, retire, replace,
// context-exceeded, a failed or timed-out turn, an assign whose bd update or prompt enqueue
// fails (and must roll back), and restore (a cold resume through session.RestoreProcessRepository).
// After every step these invariants must hold:
//
//  1. No live worker is rejected by both assign_task and report_implementation_complete when
//     one of them is its next step: an Idle worker can be assigned a task, and an Implementing
//     or AddressingFeedback worker can report. Both are checked on a copy of the state.
//  2. No TaskRepo entry names a retired or idle process as its active implementer: assign_task
//     only refuses a task (ErrTaskAlreadyAssigned) for a live, non-idle worker that holds it.
//     And no task ever has two live owners: at most one live worker holds a task in an
//     implementer phase, and the entry names it.
//  3. No handler returns ErrInvalidPhaseTransition, and every phase change a step makes is a
//     ValidTransitions edge. Restore is checked separately: it rehydrates every restored
//     non-retired worker to Idle with no task.
//  4. Reviewer ownership: every live Reviewing worker is named as Reviewer by the TaskRepo entry
//     of the task it holds, so its verdict can land and no second review of the task can be
//     assigned behind its back (perles-68x). It is checked on the state and, like invariant 2's
//     probe, on a copy right after assign_task gives each task to a new idle worker.

// minStateModelChecks is the minimum number of rapid runs per execution.
const minStateModelChecks = 2000

var (
	stateModelTasks   = []string{"perles-t1", "perles-t2", "perles-t3"}
	stateModelWorkers = 4
)

func TestStateModel_Property(t *testing.T) {
	requireMinRapidChecks(t, minStateModelChecks)

	rapid.Check(t, func(rt *rapid.T) {
		m := newStateModel(rt)
		rt.Repeat(stateModelActions(m))
	})
}

// stateModelActions is the alphabet. rapid picks an action uniformly, so the steps of the
// review and commit path, and the generic failed turn, are listed happyPathWeight times each. Otherwise the releasing
// actions (stop, retire, replace, context-exceeded, failed and timed-out turns, mark failed,
// restore) end most
// assignments before they reach review or commit. The "" entry is the invariant check rapid
// runs after every action.
func stateModelActions(m *stateModel) map[string]func(*rapid.T) {
	const happyPathWeight = 3
	actions := map[string]func(*rapid.T){
		"mark failed":          m.markFailed,
		"stop":                 m.stop,
		"retire":               m.retire,
		"replace":              m.replace,
		"context exceed":       m.contextExceeded,
		"turn timeout":         m.turnTimeout,
		"restore":              m.restore,
		"assign bd fails":      func(rt *rapid.T) { m.failedAssign(rt, true) },
		"assign enqueue fails": func(rt *rapid.T) { m.failedAssign(rt, false) },
		"":                     m.checkInvariants,
	}
	happyPath := map[string]func(*rapid.T){
		"assign":        m.assign,
		"report":        m.report,
		"review":        m.review,
		"verdict":       m.verdict,
		"feedback":      m.feedback,
		"approve":       m.approve,
		"mark complete": m.markComplete,
		// The only action that leaves a Failed worker holding its task (and its review), the
		// state D20 overwrites, so it needs the same weight to reach a reassignment.
		"turn failed": m.turnFailed,
	}
	for name, action := range happyPath {
		for i := 1; i <= happyPathWeight; i++ {
			actions[fmt.Sprintf("%s #%d", name, i)] = action
		}
	}
	return actions
}

// requireMinRapidChecks raises -rapid.checks to at least minChecks for this test (rapid runs
// a fifth of them under -short, so that is accounted for) and restores it afterwards.
func requireMinRapidChecks(t *testing.T, minChecks int) {
	t.Helper()
	f := flag.Lookup("rapid.checks")
	if f == nil {
		t.Fatal("rapid.checks flag is not registered")
	}
	want := minChecks
	if testing.Short() {
		want *= 5
	}
	current, err := strconv.Atoi(f.Value.String())
	if err != nil {
		t.Fatalf("parse rapid.checks: %v", err)
	}
	if current >= want {
		return
	}
	if err := flag.Set("rapid.checks", strconv.Itoa(want)); err != nil {
		t.Fatalf("set rapid.checks: %v", err)
	}
	t.Cleanup(func() {
		if err := flag.Set("rapid.checks", strconv.Itoa(current)); err != nil {
			t.Errorf("restore rapid.checks: %v", err)
		}
	})
}

// stateModelBD is the bd executor the handlers need: every issue exists and writes succeed.
// Other methods are not used by the handlers under test (the nil embedded interface panics).
type stateModelBD struct {
	taskpkg.TaskExecutor
}

func (stateModelBD) ShowIssue(id string) (*taskpkg.Issue, error) {
	return &taskpkg.Issue{ID: id, Status: taskpkg.StatusOpen}, nil
}

func (stateModelBD) UpdateStatus(string, taskpkg.Status) error { return nil }

func (stateModelBD) AddComment(string, string, string) error { return nil }

// stateModel is the system under test: the three in-memory repositories the handlers share.
type stateModel struct {
	processRepo *repository.MemoryProcessRepository
	taskRepo    *repository.MemoryTaskRepository
	queueRepo   *repository.MemoryQueueRepository
}

func newStateModel(rt *rapid.T) *stateModel {
	m := &stateModel{
		processRepo: repository.NewMemoryProcessRepository(),
		taskRepo:    repository.NewMemoryTaskRepository(),
		queueRepo:   repository.NewMemoryQueueRepository(0),
	}
	m.save(rt, &repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusReady,
	})
	for i := 1; i <= stateModelWorkers; i++ {
		// Past the startup turn, so context-exceeded takes its own path. Replacements are not,
		// so on them it takes the startup-failure path, which releases the same way.
		m.save(rt, &repository.Process{
			ID: fmt.Sprintf("worker-%d", i), Role: repository.RoleWorker, Status: repository.StatusReady,
			HasCompletedTurn: true,
		})
	}
	return m
}

func (m *stateModel) save(rt *rapid.T, proc *repository.Process) {
	if err := m.processRepo.Save(proc); err != nil {
		rt.Fatalf("save %s: %v", proc.ID, err)
	}
}

// workerIDs returns every worker ID, retired ones included, in a stable order.
func (m *stateModel) workerIDs() []string {
	var ids []string
	for _, proc := range m.processRepo.Workers() {
		ids = append(ids, proc.ID)
	}
	slices.Sort(ids)
	return ids
}

func (m *stateModel) drawWorker(rt *rapid.T, label string) string {
	return rapid.SampledFrom(m.workerIDs()).Draw(rt, label)
}

// drawWorkerIn mostly draws a live worker in one of phases, the worker the command expects,
// so that runs get deep into review and commit. Otherwise (or when there is none) it draws
// any worker, so the guards are exercised too.
func (m *stateModel) drawWorkerIn(rt *rapid.T, label string, phases ...events.ProcessPhase) string {
	var candidates []string
	for _, proc := range m.processRepo.Workers() {
		if isLive(proc) && slices.Contains(phases, phaseOf(proc)) {
			candidates = append(candidates, proc.ID)
		}
	}
	slices.Sort(candidates)
	if len(candidates) > 0 && rapid.IntRange(0, 3).Draw(rt, label+" targeted") > 0 {
		return rapid.SampledFrom(candidates).Draw(rt, label)
	}
	return m.drawWorker(rt, label)
}

// drawBusyWorker is the worker a releasing action (stop, retire, replace, context-exceeded)
// acts on: mostly one holding a task in any non-idle phase, so releases land mid-assignment and
// mid-review, where they can orphan the other worker on the task.
func (m *stateModel) drawBusyWorker(rt *rapid.T) string {
	return m.drawWorkerIn(rt, "worker", append(slices.Clone(implementerPhases), events.ProcessPhaseReviewing)...)
}

func (m *stateModel) drawTask(rt *rapid.T) string {
	return rapid.SampledFrom(stateModelTasks).Draw(rt, "task")
}

// drawEntryTask mostly returns a task that already has a TaskRepo entry, so assign_task often
// meets an earlier assignment (released, stale or active) and the D20 overwrite is exercised.
// Otherwise (or when there is none) it returns any task.
func (m *stateModel) drawEntryTask(rt *rapid.T) string {
	var withEntry []string
	for _, task := range m.taskRepo.All() {
		withEntry = append(withEntry, task.TaskID)
	}
	slices.Sort(withEntry)
	if len(withEntry) > 0 && rapid.Bool().Draw(rt, "task with entry") {
		return rapid.SampledFrom(withEntry).Draw(rt, "task")
	}
	return m.drawTask(rt)
}

// drawHeldTask returns the task a drawn worker holds or, half the time, any task, so commands
// that act on an assignment mostly hit a real one.
func (m *stateModel) drawHeldTask(rt *rapid.T, workerID string) string {
	proc, err := m.processRepo.Get(workerID)
	if err == nil && proc.TaskID != "" && rapid.Bool().Draw(rt, "held") {
		return proc.TaskID
	}
	return m.drawTask(rt)
}

// phases returns every process's phase (nil counts as Idle).
func (m *stateModel) phases() map[string]events.ProcessPhase {
	out := make(map[string]events.ProcessPhase)
	for _, proc := range m.processRepo.List() {
		out[proc.ID] = phaseOf(proc)
	}
	return out
}

func phaseOf(proc *repository.Process) events.ProcessPhase {
	if proc.Phase == nil {
		return events.ProcessPhaseIdle
	}
	return *proc.Phase
}

// run executes one command and checks invariant 3 for it: no ErrInvalidPhaseTransition, and
// every phase change is a ValidTransitions edge. Other errors are the guards doing their job.
func (m *stateModel) run(rt *rapid.T, h interface {
	Handle(context.Context, command.Command) (*command.CommandResult, error)
}, cmd command.Command) {
	before := m.phases()
	_, err := h.Handle(context.Background(), cmd)
	if errors.Is(err, types.ErrInvalidPhaseTransition) {
		rt.Fatalf("%s returned an invalid phase transition: %v", cmd.Type(), err)
	}
	for id, to := range m.phases() {
		from, existed := before[id]
		if !existed || from == to {
			continue
		}
		if !handler.IsValidTransition(from, to) {
			rt.Fatalf("%s moved %s %s -> %s, which is not a ValidTransitions edge", cmd.Type(), id, from, to)
		}
	}
}

func (m *stateModel) assignHandler() *handler.AssignTaskHandler {
	return handler.NewAssignTaskHandler(m.processRepo, m.taskRepo,
		handler.WithBDExecutor(stateModelBD{}), handler.WithQueueRepository(m.queueRepo))
}

func (m *stateModel) reportHandler() *handler.ReportCompleteHandler {
	return handler.NewReportCompleteHandler(m.processRepo, m.taskRepo, m.queueRepo,
		handler.WithReportCompleteBDExecutor(stateModelBD{}))
}

// ---------------------------------------------------------------------------
// Actions
// ---------------------------------------------------------------------------

func (m *stateModel) assign(rt *rapid.T) {
	workerID := m.drawWorkerIn(rt, "worker", events.ProcessPhaseIdle)
	m.run(rt, m.assignHandler(),
		command.NewAssignTaskCommand(command.SourceMCPTool, workerID, m.drawEntryTask(rt), "Implement it", ""))
}

// failedAssign is an assign_task whose bd UpdateStatus (bdFails) or prompt Enqueue fails. It
// must roll back (perles-cug): the worker and the task entry end as they were, except that a
// review the D20 overwrite released stays released, and bd's status is reset after a failed
// Enqueue. Otherwise the worker would hold the task with no prompt and D20 would refuse it to
// everyone else.
func (m *stateModel) failedAssign(rt *rapid.T, bdFails bool) {
	workerID := m.drawWorkerIn(rt, "worker", events.ProcessPhaseIdle)
	taskID := m.drawEntryTask(rt)
	workerBefore, err := m.processRepo.Get(workerID)
	if err != nil {
		rt.Fatalf("get %s: %v", workerID, err)
	}
	entryBefore, entryErr := m.taskRepo.Get(taskID)

	bd := &failingBD{failInProgress: bdFails}
	queueRepo := m.queueRepo
	if !bdFails {
		// A full queue for the worker, separate from the model's, so only this assign sees it.
		queueRepo = repository.NewMemoryQueueRepository(1)
		if err := queueRepo.GetOrCreate(workerID).Enqueue("earlier", repository.SenderCoordinator); err != nil {
			rt.Fatalf("fill queue: %v", err)
		}
	}
	h := handler.NewAssignTaskHandler(m.processRepo, m.taskRepo,
		handler.WithBDExecutor(bd), handler.WithQueueRepository(queueRepo))
	before := m.phases()
	_, err = h.Handle(context.Background(),
		command.NewAssignTaskCommand(command.SourceMCPTool, workerID, taskID, "Implement it", ""))
	if err == nil {
		rt.Fatalf("assign_task of %s to %s succeeded despite the failure", taskID, workerID)
	}
	if bd.inProgress && !bdFails && !slices.Contains(bd.resets, taskpkg.StatusOpen) {
		rt.Fatalf("assign_task of %s marked it in_progress in bd and failed without resetting it", taskID)
	}

	workerAfter, getErr := m.processRepo.Get(workerID)
	if getErr != nil {
		rt.Fatalf("get %s: %v", workerID, getErr)
	}
	if phaseOf(workerAfter) != phaseOf(workerBefore) || workerAfter.TaskID != workerBefore.TaskID {
		rt.Fatalf("failed assign_task of %s (%v) left %s %s with task %q, was %s with task %q", taskID, err,
			workerID, phaseOf(workerAfter), workerAfter.TaskID, phaseOf(workerBefore), workerBefore.TaskID)
	}
	entryAfter, afterErr := m.taskRepo.Get(taskID)
	switch {
	case entryErr != nil:
		if afterErr == nil {
			rt.Fatalf("failed assign_task of %s (%v) left an entry %+v where there was none", taskID, err, entryAfter)
		}
	case afterErr != nil:
		rt.Fatalf("failed assign_task of %s (%v) removed its entry %+v", taskID, err, entryBefore)
	default:
		want := *entryBefore
		if want.Reviewer != "" && entryAfter.Reviewer == "" {
			want.Reviewer = "" // the overwrite's release stands
		}
		if *entryAfter != want {
			rt.Fatalf("failed assign_task of %s (%v) changed its entry from %+v to %+v", taskID, err, entryBefore, entryAfter)
		}
	}
	for id, to := range m.phases() {
		if from, existed := before[id]; existed && from != to && !handler.IsValidTransition(from, to) {
			rt.Fatalf("failed assign_task moved %s %s -> %s, which is not a ValidTransitions edge", id, from, to)
		}
	}
}

// failingBD is stateModelBD whose UpdateStatus to in_progress fails when failInProgress is
// set. It records a successful in_progress update and the statuses set after it.
type failingBD struct {
	stateModelBD
	failInProgress bool
	inProgress     bool
	resets         []taskpkg.Status
}

func (b *failingBD) UpdateStatus(_ string, status taskpkg.Status) error {
	if status != taskpkg.StatusInProgress {
		b.resets = append(b.resets, status)
		return nil
	}
	if b.failInProgress {
		return errors.New("bd is down")
	}
	b.inProgress = true
	return nil
}

func (m *stateModel) report(rt *rapid.T) {
	m.run(rt, m.reportHandler(),
		command.NewReportCompleteCommand(command.SourceMCPTool,
			m.drawWorkerIn(rt, "worker", events.ProcessPhaseImplementing, events.ProcessPhaseAddressingFeedback), "done"))
}

func (m *stateModel) review(rt *rapid.T) {
	implementerID := m.drawWorkerIn(rt, "implementer", events.ProcessPhaseAwaitingReview)
	taskID := m.drawHeldTask(rt, implementerID)
	reviewerID := m.drawWorkerIn(rt, "reviewer", events.ProcessPhaseIdle)
	m.run(rt, handler.NewAssignReviewHandler(m.processRepo, m.taskRepo, m.queueRepo),
		command.NewAssignReviewCommand(command.SourceMCPTool, reviewerID, taskID, implementerID, command.ReviewTypeSimple))
}

func (m *stateModel) verdict(rt *rapid.T) {
	verdict := rapid.SampledFrom([]command.Verdict{command.VerdictApproved, command.VerdictDenied}).Draw(rt, "verdict")
	m.run(rt, handler.NewReportVerdictHandler(m.processRepo, m.taskRepo, m.queueRepo,
		handler.WithReportVerdictBDExecutor(stateModelBD{})),
		command.NewReportVerdictCommand(command.SourceMCPTool, m.drawWorkerIn(rt, "reviewer", events.ProcessPhaseReviewing), verdict, "comments"))
}

func (m *stateModel) feedback(rt *rapid.T) {
	implementerID := m.drawWorkerIn(rt, "implementer", events.ProcessPhaseAddressingFeedback)
	m.run(rt, handler.NewAssignReviewFeedbackHandler(m.processRepo, m.taskRepo, m.queueRepo),
		command.NewAssignReviewFeedbackCommand(command.SourceMCPTool, implementerID, m.drawHeldTask(rt, implementerID), "fix it"))
}

func (m *stateModel) approve(rt *rapid.T) {
	implementerID := m.drawWorkerIn(rt, "implementer", events.ProcessPhaseAwaitingReview)
	m.run(rt, handler.NewApproveCommitHandler(m.processRepo, m.taskRepo, m.queueRepo),
		command.NewApproveCommitCommand(command.SourceMCPTool, implementerID, m.drawHeldTask(rt, implementerID)))
}

func (m *stateModel) markComplete(rt *rapid.T) {
	m.run(rt, handler.NewMarkTaskCompleteHandler(stateModelBD{}, m.taskRepo,
		handler.WithMarkTaskCompleteProcessRepo(m.processRepo)),
		command.NewMarkTaskCompleteCommand(command.SourceMCPTool,
			m.drawHeldTask(rt, m.drawWorkerIn(rt, "worker", events.ProcessPhaseCommitting))))
}

func (m *stateModel) markFailed(rt *rapid.T) {
	m.run(rt, handler.NewMarkTaskFailedHandler(stateModelBD{}, m.processRepo, m.taskRepo),
		command.NewMarkTaskFailedCommand(command.SourceMCPTool, m.drawHeldTask(rt, m.drawWorker(rt, "worker")), "blocked"))
}

func (m *stateModel) stop(rt *rapid.T) {
	force := rapid.Bool().Draw(rt, "force")
	m.run(rt, handler.NewStopWorkerHandler(m.processRepo, m.taskRepo, m.queueRepo, nil),
		command.NewStopProcessCommand(command.SourceMCPTool, m.drawBusyWorker(rt), force, "stop"))
}

func (m *stateModel) retire(rt *rapid.T) {
	m.run(rt, handler.NewRetireProcessHandler(m.processRepo, nil, handler.WithRetireTaskRepository(m.taskRepo)),
		command.NewRetireProcessCommand(command.SourceMCPTool, m.drawBusyWorker(rt), "retire"))
}

func (m *stateModel) replace(rt *rapid.T) {
	m.run(rt, handler.NewReplaceProcessHandler(m.processRepo, process.NewProcessRegistry(),
		handler.WithReplaceTaskRepository(m.taskRepo)),
		command.NewReplaceProcessCommand(command.SourceMCPTool, m.drawBusyWorker(rt), "replace"))
}

func (m *stateModel) contextExceeded(rt *rapid.T) {
	m.run(rt, handler.NewProcessTurnCompleteHandler(m.processRepo, m.queueRepo,
		handler.WithTurnCompleteTaskRepository(m.taskRepo)),
		command.NewProcessTurnCompleteCommand(m.drawBusyWorker(rt), false, nil, &process.ContextExceededError{}))
}

// turnFailed is a turn that fails for another reason after the worker's first success: the
// worker is Failed but keeps its phase and task.
func (m *stateModel) turnFailed(rt *rapid.T) {
	m.run(rt, handler.NewProcessTurnCompleteHandler(m.processRepo, m.queueRepo,
		handler.WithTurnCompleteTaskRepository(m.taskRepo)),
		command.NewProcessTurnCompleteCommand(m.drawBusyWorker(rt), false, nil, errors.New("exit status 1")))
}

// turnTimeout is a turn ended by a turn limit (D14), which releases the worker's task.
func (m *stateModel) turnTimeout(rt *rapid.T) {
	m.run(rt, handler.NewProcessTurnCompleteHandler(m.processRepo, m.queueRepo,
		handler.WithTurnCompleteTaskRepository(m.taskRepo)),
		command.NewProcessTurnCompleteCommand(m.drawBusyWorker(rt), false, nil,
			fmt.Errorf("%w for 15m0s (orchestration.turn_idle_timeout)", process.ErrTurnIdleTimeout)))
}

// restore is a cold resume: the workers are snapshotted the way metadata.json records them,
// and the process repository is rebuilt by session.RestoreProcessRepository. The TaskRepo and
// the queues are in memory and do not survive the restart.
func (m *stateModel) restore(rt *rapid.T) {
	rs := &session.ResumableSession{Metadata: &session.Metadata{}}
	for _, proc := range m.processRepo.Workers() {
		w := session.WorkerMetadata{ID: proc.ID, TaskID: proc.TaskID, RetiredAt: proc.RetiredAt}
		if proc.Phase != nil {
			w.FinalPhase = string(*proc.Phase)
		}
		if proc.Status == repository.StatusRetired {
			rs.RetiredWorkers = append(rs.RetiredWorkers, w)
		} else {
			rs.ActiveWorkers = append(rs.ActiveWorkers, w)
		}
	}

	restored := repository.NewMemoryProcessRepository()
	if _, err := session.RestoreProcessRepository(restored, rs); err != nil {
		rt.Fatalf("restore: %v", err)
	}
	for _, w := range rs.ActiveWorkers {
		proc, err := restored.Get(w.ID)
		if err != nil {
			rt.Fatalf("restored worker %s: %v", w.ID, err)
		}
		if phaseOf(proc) != events.ProcessPhaseIdle || proc.TaskID != "" || proc.Status != repository.StatusReady {
			rt.Fatalf("restored worker %s is %s/%s with task %q, want ready/idle with no task",
				w.ID, proc.Status, phaseOf(proc), proc.TaskID)
		}
	}

	m.processRepo = restored
	m.taskRepo = repository.NewMemoryTaskRepository()
	m.queueRepo = repository.NewMemoryQueueRepository(0)
}

// ---------------------------------------------------------------------------
// Invariants
// ---------------------------------------------------------------------------

func isLive(proc *repository.Process) bool {
	switch proc.Status {
	case repository.StatusRetired, repository.StatusFailed, repository.StatusStopped:
		return false
	}
	return true
}

var implementerPhases = []events.ProcessPhase{
	events.ProcessPhaseImplementing, events.ProcessPhaseAwaitingReview,
	events.ProcessPhaseAddressingFeedback, events.ProcessPhaseCommitting,
}

func (m *stateModel) checkInvariants(rt *rapid.T) {
	m.checkProgress(rt)
	m.checkOwnership(rt)
	m.checkReviewerOwnership(rt, "")
}

// checkReviewerOwnership is invariant 4. context prefixes the failure message.
func (m *stateModel) checkReviewerOwnership(rt *rapid.T, context string) {
	for _, proc := range m.processRepo.Workers() {
		if !isLive(proc) || phaseOf(proc) != events.ProcessPhaseReviewing {
			continue
		}
		task, err := m.taskRepo.Get(proc.TaskID)
		if err != nil {
			rt.Fatalf("%sreviewer %s is Reviewing task %q, which has no entry: %v", context, proc.ID, proc.TaskID, err)
		}
		if task.Reviewer != proc.ID {
			rt.Fatalf("%sreviewer %s is Reviewing task %s, but the entry names reviewer %q (implementer %q, status %s)",
				context, proc.ID, proc.TaskID, task.Reviewer, task.Implementer, task.Status)
		}
	}
}

// checkProgress is invariant 1, on a copy of the state for each worker.
func (m *stateModel) checkProgress(rt *rapid.T) {
	for _, proc := range m.processRepo.Workers() {
		if proc.Status != repository.StatusReady {
			continue
		}
		var err error
		switch phaseOf(proc) {
		case events.ProcessPhaseIdle:
			c := m.clone()
			_, err = c.assignHandler().Handle(context.Background(),
				command.NewAssignTaskCommand(command.SourceMCPTool, proc.ID, "perles-fresh", "Implement it", ""))
		case events.ProcessPhaseImplementing, events.ProcessPhaseAddressingFeedback:
			c := m.clone()
			_, err = c.reportHandler().Handle(context.Background(),
				command.NewReportCompleteCommand(command.SourceMCPTool, proc.ID, "done"))
		default:
			continue // AwaitingReview, Reviewing and Committing wait on another command
		}
		if err != nil {
			rt.Fatalf("worker %s (%s, task %q) is stuck: rejected by both assign_task and report_complete: %v",
				proc.ID, phaseOf(proc), proc.TaskID, err)
		}
	}
}

// checkOwnership is invariant 2.
func (m *stateModel) checkOwnership(rt *rapid.T) {
	for _, taskID := range stateModelTasks {
		// What assign_task says about the task, seen from a worker that could otherwise take
		// it: a new idle worker added to a copy of the state.
		c := m.clone()
		c.save(rt, &repository.Process{ID: "worker-probe", Role: repository.RoleWorker, Status: repository.StatusReady})
		_, err := c.assignHandler().Handle(context.Background(),
			command.NewAssignTaskCommand(command.SourceMCPTool, "worker-probe", taskID, "Implement it", ""))

		var owners []*repository.Process
		for _, proc := range m.processRepo.Workers() {
			if isLive(proc) && proc.TaskID == taskID && slices.Contains(implementerPhases, phaseOf(proc)) {
				owners = append(owners, proc)
			}
		}
		if len(owners) > 1 {
			rt.Fatalf("task %s has %d live owners: %s and %s", taskID, len(owners), owners[0].ID, owners[1].ID)
		}

		if !errors.Is(err, types.ErrTaskAlreadyAssigned) {
			if err != nil {
				rt.Fatalf("assign_task of %s to an idle worker failed: %v", taskID, err)
			}
			// Invariant 4 must also hold right after the reassignment, so a reviewer orphaned
			// by assign_task overwriting its entry is caught without drawing that assign.
			c.checkReviewerOwnership(rt, "after assign_task of "+taskID+" to worker-probe: ")
			if len(owners) == 1 {
				rt.Fatalf("task %s can be assigned away from its live owner %s", taskID, owners[0].ID)
			}
			continue
		}

		if len(owners) != 1 {
			rt.Fatalf("assign_task refuses %s (%v) but no live worker holds it", taskID, err)
		}
		owner := owners[0]
		if err.Error() != "task is already assigned to "+owner.ID {
			rt.Fatalf("assign_task refuses %s with %q, want it to name %s", taskID, err, owner.ID)
		}
		task, getErr := m.taskRepo.Get(taskID)
		if getErr != nil || task.Implementer != owner.ID {
			rt.Fatalf("live owner %s of %s is not the entry's implementer (%+v, %v)", owner.ID, taskID, task, getErr)
		}
	}
}

// clone deep-copies the repositories so a check can run handlers without changing the model.
func (m *stateModel) clone() *stateModel {
	c := &stateModel{
		processRepo: repository.NewMemoryProcessRepository(),
		taskRepo:    repository.NewMemoryTaskRepository(),
		queueRepo:   repository.NewMemoryQueueRepository(0),
	}
	for _, proc := range m.processRepo.List() {
		cp := *proc
		if proc.Phase != nil {
			phase := *proc.Phase
			cp.Phase = &phase
		}
		c.processRepo.AddProcess(&cp)
	}
	for _, task := range m.taskRepo.All() {
		cp := *task
		c.taskRepo.AddTask(&cp)
	}
	return c
}
