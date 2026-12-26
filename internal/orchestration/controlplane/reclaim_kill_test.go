package controlplane

import (
	"io"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/internal/fakecli/fakeclitest"
	"github.com/zjrosen/perles/internal/orchestration/proctree"
)

// Ownership reclaim from a dead owner kills the agent tree it left running:
// the agent and the agent's forked child are gone before the workflow is
// claimed, so two agents never resume one session.
func TestDurableRegistry_List_DeadOwner_KillsOwnersProcessTree(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	registry := NewDurableRegistry("test-project", db.SessionRepository())

	inst, err := NewWorkflowInstance(&WorkflowSpec{
		TemplateID:    "test-template",
		InitialPrompt: "Test prompt",
		Name:          "Orphaned Workflow",
	})
	require.NoError(t, err)
	require.NoError(t, registry.Put(inst))

	// A stand-in perles owner that started a forking agent the way
	// client.SpawnBuilder does.
	owner := exec.Command(fakeclitest.Build(t), "-owner")
	stdout, err := owner.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, owner.Start())
	pids := fakeclitest.ReadReady(t, stdout, 10*time.Second, "cli", "agent", "child")
	fakeclitest.KillOnCleanup(t, pids["agent"], pids["child"])
	go func() { _, _ = io.Copy(io.Discard, stdout) }() //nolint:errcheck // drain only

	ownerPID := pids["cli"]
	session, err := db.SessionRepository().FindByGUID("test-project", string(inst.ID))
	require.NoError(t, err)
	session.SetOwnerCurrentPID(&ownerPID)
	require.NoError(t, db.SessionRepository().Save(session))

	// While the owner lives, the workflow is locked and its agents are left alone.
	results := registry.List(ListQuery{})
	require.Len(t, results, 1)
	require.True(t, results[0].IsLocked)
	require.True(t, proctree.Alive(pids["agent"]))

	// The owner dies without stopping its agent.
	require.NoError(t, owner.Process.Kill())
	require.Error(t, owner.Wait())
	if runtime.GOOS != "windows" {
		// On Windows the kernel already ended the job, and on Linux Pdeathsig
		// may have ended the agent, but the agent's own child is an orphan
		// until the reclaim kills it.
		require.True(t, proctree.Alive(pids["child"]), "child should outlive its owner until reclaim")
	}

	results = registry.List(ListQuery{})
	require.Len(t, results, 1)
	require.False(t, results[0].IsLocked)
	fakeclitest.RequireGone(t, 5*time.Second, pids["agent"], pids["child"])

	session, err = db.SessionRepository().FindByGUID("test-project", string(inst.ID))
	require.NoError(t, err)
	require.Equal(t, os.Getpid(), *session.OwnerCurrentPID(), "should have claimed ownership")
}
