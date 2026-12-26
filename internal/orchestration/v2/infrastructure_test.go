package v2

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/events"
	orchmock "github.com/zjrosen/perles/internal/orchestration/mock"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/workflow"
)

// createTestTaskExecutor creates a MockTaskExecutor for infrastructure tests.
func createTestTaskExecutor(t *testing.T) *mocks.MockTaskExecutor {
	return mocks.NewMockTaskExecutor(t)
}

// createTestAgentProvider creates an AgentProvider mock for testing.
func createTestAgentProvider(t *testing.T) client.AgentProvider {
	mockClient := mocks.NewMockHeadlessClient(t)
	mockClient.EXPECT().Type().Return(client.ClientClaude).Maybe()

	mockProvider := mocks.NewMockAgentProvider(t)
	mockProvider.EXPECT().Client().Return(mockClient, nil).Maybe()
	mockProvider.EXPECT().Extensions().Return(map[string]any{}).Maybe()
	mockProvider.EXPECT().Type().Return(client.ClientClaude).Maybe()
	return mockProvider
}

// ===========================================================================
// Config Validation Tests
// ===========================================================================

func TestInfrastructureConfig_Validate(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir: "/tmp/test",
		}
		err := cfg.Validate()
		assert.NoError(t, err)
	})

	t.Run("missing port returns error", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 0, // Invalid: zero port
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir: "/tmp/test",
		}
		err := cfg.Validate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "port is required")
	})

	t.Run("nil AgentProviders returns error", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port:           8080,
			AgentProviders: nil, // Invalid: nil providers
			WorkDir:        "/tmp/test",
		}
		err := cfg.Validate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "AgentProviders is required")
	})

	t.Run("empty WorkDir returns error", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir: "", // Invalid: empty work dir
		}
		err := cfg.Validate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "work directory is required")
	})
}

// ===========================================================================
// NewInfrastructure Tests
// ===========================================================================

func TestNewInfrastructure(t *testing.T) {
	t.Run("creates infrastructure with valid config", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir:      "/tmp/test",
			TaskExecutor: createTestTaskExecutor(t),
		}

		infra, err := NewInfrastructure(cfg)
		require.NoError(t, err)
		require.NotNil(t, infra)

		// Verify Core components are created
		assert.NotNil(t, infra.Core.Processor)
		assert.NotNil(t, infra.Core.Adapter)
		assert.NotNil(t, infra.Core.EventBus)
		assert.NotNil(t, infra.Core.CmdSubmitter)

		// Verify Repositories are created
		assert.NotNil(t, infra.Repositories.ProcessRepo)
		assert.NotNil(t, infra.Repositories.TaskRepo)
		assert.NotNil(t, infra.Repositories.QueueRepo)

		// Verify Internal components are created
		assert.NotNil(t, infra.Internal.ProcessRegistry)
	})

	t.Run("returns error for invalid config", func(t *testing.T) {
		cfg := InfrastructureConfig{} // All fields empty - invalid

		infra, err := NewInfrastructure(cfg)
		assert.Error(t, err)
		assert.Nil(t, infra)
		assert.Contains(t, err.Error(), "invalid infrastructure config")
	})

	t.Run("returns error for nil AgentProviders", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port:           8080,
			AgentProviders: nil,
			WorkDir:        "/tmp/test",
		}

		infra, err := NewInfrastructure(cfg)
		assert.Error(t, err)
		assert.Nil(t, infra)
		assert.Contains(t, err.Error(), "AgentProviders is required")
	})

	t.Run("returns error for zero Port", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 0,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir: "/tmp/test",
		}

		infra, err := NewInfrastructure(cfg)
		assert.Error(t, err)
		assert.Nil(t, infra)
		assert.Contains(t, err.Error(), "port is required")
	})
}

// ===========================================================================
// Lifecycle Tests
// ===========================================================================

func TestInfrastructure_Start(t *testing.T) {
	t.Run("starts processor and waits for ready", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir:      "/tmp/test",
			TaskExecutor: createTestTaskExecutor(t),
		}

		infra, err := NewInfrastructure(cfg)
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		// Start should succeed and processor should be running
		err = infra.Start(ctx)
		require.NoError(t, err)

		// Processor should be running after Start returns
		assert.True(t, infra.Core.Processor.IsRunning())

		// Clean up
		infra.Shutdown()
	})

	t.Run("returns error when context is cancelled during start", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir:      "/tmp/test",
			TaskExecutor: createTestTaskExecutor(t),
		}

		infra, err := NewInfrastructure(cfg)
		require.NoError(t, err)

		// Create an already-cancelled context
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // Cancel immediately

		// Start should fail because context is already cancelled
		err = infra.Start(ctx)
		assert.Error(t, err)
	})
}

func TestInfrastructure_Drain(t *testing.T) {
	t.Run("gracefully shuts down processor", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir:      "/tmp/test",
			TaskExecutor: createTestTaskExecutor(t),
		}

		infra, err := NewInfrastructure(cfg)
		require.NoError(t, err)

		ctx := context.Background()
		err = infra.Start(ctx)
		require.NoError(t, err)

		// Processor should be running
		assert.True(t, infra.Core.Processor.IsRunning())

		// Drain should stop the processor
		infra.Drain()

		// Processor should no longer be running after Drain
		assert.False(t, infra.Core.Processor.IsRunning())
	})

	t.Run("handles drain on unstarted infrastructure", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir:      "/tmp/test",
			TaskExecutor: createTestTaskExecutor(t),
		}

		infra, err := NewInfrastructure(cfg)
		require.NoError(t, err)

		// Drain should not panic even if Start was never called
		assert.NotPanics(t, func() {
			infra.Drain()
		})
	})
}

func TestInfrastructure_Shutdown(t *testing.T) {
	t.Run("stops all components cleanly", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir:      "/tmp/test",
			TaskExecutor: createTestTaskExecutor(t),
		}

		infra, err := NewInfrastructure(cfg)
		require.NoError(t, err)

		ctx := context.Background()
		err = infra.Start(ctx)
		require.NoError(t, err)

		// All components should be running
		assert.True(t, infra.Core.Processor.IsRunning())

		// Shutdown should stop everything cleanly
		assert.NotPanics(t, func() {
			infra.Shutdown()
		})

		// Processor should no longer be running
		assert.False(t, infra.Core.Processor.IsRunning())
	})

	t.Run("handles shutdown on unstarted infrastructure", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir:      "/tmp/test",
			TaskExecutor: createTestTaskExecutor(t),
		}

		infra, err := NewInfrastructure(cfg)
		require.NoError(t, err)

		// Shutdown should not panic even if Start was never called
		assert.NotPanics(t, func() {
			infra.Shutdown()
		})
	})

	t.Run("can be called multiple times safely", func(t *testing.T) {
		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: createTestAgentProvider(t),
			},
			WorkDir:      "/tmp/test",
			TaskExecutor: createTestTaskExecutor(t),
		}

		infra, err := NewInfrastructure(cfg)
		require.NoError(t, err)

		ctx := context.Background()
		err = infra.Start(ctx)
		require.NoError(t, err)

		// Calling Shutdown multiple times should not panic
		assert.NotPanics(t, func() {
			infra.Shutdown()
			infra.Shutdown()
		})
	})
}

// ===========================================================================
// Handler Registration Tests
// ===========================================================================

func TestAllHandlersRegistered(t *testing.T) {
	cfg := InfrastructureConfig{
		Port: 8080,
		AgentProviders: client.AgentProviders{
			client.RoleCoordinator: createTestAgentProvider(t),
		},
		WorkDir:      "/tmp/test",
		TaskExecutor: createTestTaskExecutor(t),
	}

	infra, err := NewInfrastructure(cfg)
	require.NoError(t, err)

	// Start the infrastructure so we can verify handlers are properly registered
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err = infra.Start(ctx)
	require.NoError(t, err)
	defer infra.Drain()

	// The processor should be running and ready to process commands
	assert.True(t, infra.Core.Processor.IsRunning())

	// Verify all repositories are properly wired
	assert.NotNil(t, infra.Repositories.ProcessRepo)
	assert.NotNil(t, infra.Repositories.TaskRepo)
	assert.NotNil(t, infra.Repositories.QueueRepo)

	// Verify process registry is created
	assert.NotNil(t, infra.Internal.ProcessRegistry)
}

// ===========================================================================
// Integration Tests
// ===========================================================================

func TestInfrastructure_Integration(t *testing.T) {
	t.Run("full lifecycle: create, start, drain", func(t *testing.T) {
		mockClient := mocks.NewMockHeadlessClient(t)
		mockClient.EXPECT().Type().Return(client.ClientClaude).Maybe()
		// Allow Spawn to be called if needed during tests
		mockClient.On("Spawn", mock.Anything, mock.Anything).
			Return(nil, nil).
			Maybe()

		// Create provider mock with extensions
		mockProvider := mocks.NewMockAgentProvider(t)
		mockProvider.EXPECT().Client().Return(mockClient, nil).Maybe()
		mockProvider.EXPECT().Extensions().Return(map[string]any{"model": "claude-3"}).Maybe()
		mockProvider.EXPECT().Type().Return(client.ClientClaude).Maybe()
		provider := mockProvider

		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: provider,
			},
			WorkDir:      "/tmp/test",
			TaskExecutor: createTestTaskExecutor(t),
		}

		// Create
		infra, err := NewInfrastructure(cfg)
		require.NoError(t, err)
		require.NotNil(t, infra)

		// Start
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		err = infra.Start(ctx)
		require.NoError(t, err)
		assert.True(t, infra.Core.Processor.IsRunning())

		// Drain
		infra.Drain()
		assert.False(t, infra.Core.Processor.IsRunning())
	})

	t.Run("creates infrastructure with WorkflowStateProvider", func(t *testing.T) {
		mockClient := mocks.NewMockHeadlessClient(t)
		mockClient.EXPECT().Type().Return(client.ClientClaude).Maybe()

		mockProvider := mocks.NewMockAgentProvider(t)
		mockProvider.EXPECT().Client().Return(mockClient, nil).Maybe()
		mockProvider.EXPECT().Extensions().Return(map[string]any{}).Maybe()
		mockProvider.EXPECT().Type().Return(client.ClientClaude).Maybe()

		// Create a mock workflow state provider
		workflowProvider := &mockWorkflowStateProvider{}

		cfg := InfrastructureConfig{
			Port: 8080,
			AgentProviders: client.AgentProviders{
				client.RoleCoordinator: mockProvider,
			},
			WorkDir:               "/tmp/test",
			TaskExecutor:          createTestTaskExecutor(t),
			WorkflowStateProvider: workflowProvider,
		}

		// Create infrastructure with WorkflowStateProvider
		infra, err := NewInfrastructure(cfg)
		require.NoError(t, err)
		require.NotNil(t, infra)

		// Start the infrastructure
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		err = infra.Start(ctx)
		require.NoError(t, err)
		assert.True(t, infra.Core.Processor.IsRunning())

		// Clean up
		infra.Shutdown()
	})
}

// mockWorkflowStateProvider implements handler.WorkflowStateProvider for testing.
type mockWorkflowStateProvider struct{}

func (m *mockWorkflowStateProvider) GetActiveWorkflowState() (*workflow.WorkflowState, error) {
	return nil, nil
}

func TestInfrastructure_Observer(t *testing.T) {
	start := func(t *testing.T, providers client.AgentProviders, beforeStart func(*Infrastructure)) (*Infrastructure, context.Context) {
		infra, err := NewInfrastructure(InfrastructureConfig{
			Port:           8080,
			AgentProviders: providers,
			WorkDir:        "/tmp/test",
			TaskExecutor:   createTestTaskExecutor(t),
		})
		require.NoError(t, err)
		if beforeStart != nil {
			beforeStart(infra)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)
		require.NoError(t, infra.Start(ctx))
		t.Cleanup(infra.Shutdown)
		return infra, ctx
	}

	t.Run("spawns with the observer client and is subscribed", func(t *testing.T) {
		// Only the observer's client expects Spawn, so using another role's client fails the test.
		spawnErr := errors.New("observer client used")
		extensions := map[string]any{"role": "observer"}
		observerClient := mocks.NewMockHeadlessClient(t)
		observerClient.EXPECT().Type().Return(client.ClientClaude).Maybe()
		observerClient.EXPECT().Spawn(mock.Anything, mock.MatchedBy(func(cfg client.Config) bool {
			return assert.ObjectsAreEqual(extensions, cfg.Extensions)
		})).Return(nil, spawnErr).Once()
		observer := mocks.NewMockAgentProvider(t)
		observer.EXPECT().Client().Return(observerClient, nil)
		observer.EXPECT().Extensions().Return(extensions)

		infra, ctx := start(t, client.AgentProviders{
			client.RoleCoordinator: createTestAgentProvider(t),
			client.RoleWorker:      createTestAgentProvider(t),
			client.RoleObserver:    observer,
		}, nil)

		subs, err := infra.Core.FabricService.GetSubscriptions(repository.ObserverID)
		require.NoError(t, err)
		require.Len(t, subs, 5)

		result, err := infra.Core.Processor.SubmitAndWait(ctx, command.NewSpawnProcessCommand(command.SourceInternal, repository.RoleObserver))
		require.NoError(t, err)
		require.ErrorIs(t, result.Error, spawnErr)
	})

	t.Run("disabled observer has no subscriptions, even restored ones", func(t *testing.T) {
		infra, _ := start(t, client.AgentProviders{
			client.RoleCoordinator: createTestAgentProvider(t),
		}, func(infra *Infrastructure) {
			require.NoError(t, infra.Core.FabricService.InitSession(repository.CoordinatorID))
			require.NoError(t, infra.Core.FabricService.SubscribeObserver())
		})

		subs, err := infra.Core.FabricService.GetSubscriptions(repository.ObserverID)
		require.NoError(t, err)
		require.Empty(t, subs)
	})
}

// TestNewInfrastructure_WiresTaskRepoIntoReleasePaths checks that NewInfrastructure gives the
// replace and turn-complete handlers the shared task repository, so replacing a worker and a
// worker running out of context both release the worker's task (D8, D9).
func TestNewInfrastructure_WiresTaskRepoIntoReleasePaths(t *testing.T) {
	mockProvider := mocks.NewMockAgentProvider(t)
	mockProvider.EXPECT().Client().Return(orchmock.NewClient(), nil).Maybe()
	mockProvider.EXPECT().Extensions().Return(map[string]any{}).Maybe()
	mockProvider.EXPECT().Type().Return(client.ClientMock).Maybe()

	infra, err := NewInfrastructure(InfrastructureConfig{
		Port:           8080,
		AgentProviders: client.AgentProviders{client.RoleCoordinator: mockProvider},
		WorkDir:        t.TempDir(),
		TaskExecutor:   createTestTaskExecutor(t),
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, infra.Start(ctx))
	defer infra.Shutdown()

	processRepo := infra.Repositories.ProcessRepo
	taskRepo := infra.Repositories.TaskRepo
	implementing := events.ProcessPhaseImplementing
	require.NoError(t, processRepo.Save(&repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusReady,
	}))
	for _, w := range []struct{ workerID, taskID string }{{"worker-1", "perles-t.1"}, {"worker-2", "perles-t.2"}} {
		require.NoError(t, processRepo.Save(&repository.Process{
			ID: w.workerID, Role: repository.RoleWorker, Status: repository.StatusWorking,
			Phase: &implementing, TaskID: w.taskID, HasCompletedTurn: true,
		}))
		require.NoError(t, taskRepo.Save(&repository.TaskAssignment{
			TaskID: w.taskID, Implementer: w.workerID, Status: repository.TaskImplementing,
		}))
	}

	_, err = infra.Core.Processor.SubmitAndWait(ctx,
		command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-1", "stuck"))
	require.NoError(t, err)
	task, err := taskRepo.Get("perles-t.1")
	require.NoError(t, err)
	require.Equal(t, repository.TaskInterrupted, task.Status, "replace releases the task")

	_, err = infra.Core.Processor.SubmitAndWait(ctx,
		command.NewProcessTurnCompleteCommand("worker-2", false, nil, &process.ContextExceededError{}))
	require.NoError(t, err)
	task, err = taskRepo.Get("perles-t.2")
	require.NoError(t, err)
	require.Equal(t, repository.TaskInterrupted, task.Status, "context exceeded releases the task")
}

// D13: NewInfrastructure passes UncommittedChangesChecker into both the stop and the replace
// handler.
func TestNewInfrastructure_WiresUncommittedChangesChecker(t *testing.T) {
	mockProvider := mocks.NewMockAgentProvider(t)
	mockProvider.EXPECT().Client().Return(orchmock.NewClient(), nil).Maybe()
	mockProvider.EXPECT().Extensions().Return(map[string]any{}).Maybe()
	mockProvider.EXPECT().Type().Return(client.ClientMock).Maybe()

	var calls atomic.Int32
	infra, err := NewInfrastructure(InfrastructureConfig{
		Port:           8080,
		AgentProviders: client.AgentProviders{client.RoleCoordinator: mockProvider},
		WorkDir:        t.TempDir(),
		TaskExecutor:   createTestTaskExecutor(t),
		UncommittedChangesChecker: func() (bool, error) {
			calls.Add(1)
			return true, nil
		},
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, infra.Start(ctx))
	defer infra.Shutdown()

	processRepo := infra.Repositories.ProcessRepo
	require.NoError(t, processRepo.Save(&repository.Process{
		ID: repository.CoordinatorID, Role: repository.RoleCoordinator, Status: repository.StatusReady,
	}))
	for _, id := range []string{"worker-1", "worker-2"} {
		require.NoError(t, processRepo.Save(&repository.Process{
			ID: id, Role: repository.RoleWorker, Status: repository.StatusReady,
		}))
	}

	result, err := infra.Core.Processor.SubmitAndWait(ctx,
		command.NewStopProcessCommand(command.SourceMCPTool, "worker-1", false, ""))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, int32(1), calls.Load(), "stop runs the configured checker")
	require.Contains(t, result.Data.(*handler.StopWorkerResult).Warning, "worker-1 was stopped")

	result, err = infra.Core.Processor.SubmitAndWait(ctx,
		command.NewReplaceProcessCommand(command.SourceMCPTool, "worker-2", ""))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, int32(2), calls.Load(), "replace runs the configured checker")
	require.Contains(t, result.Data.(*handler.ReplaceProcessResult).Warning, "worker-2 was replaced")
}
