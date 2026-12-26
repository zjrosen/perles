package handler_test

import (
	"context"
	"errors"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/orchestration/v2/types"
)

// Command types each infrastructure registered before A5a, captured from the positional
// registerHandlers (Infrastructure) and NewSimpleInfrastructure (SimpleInfrastructure).
var (
	preA5aSimpleInfrastructureCommands = []string{
		"deliver_process_queued",
		"process_turn_complete",
		"send_to_process",
		"spawn_process",
	}
	preA5aInfrastructureCommands = []string{
		"approve_commit",
		"assign_review",
		"assign_review_feedback",
		"assign_task",
		"deliver_process_queued",
		"generate_accountability_summary",
		"mark_task_complete",
		"mark_task_failed",
		"notify_user",
		"pause_process",
		"process_turn_complete",
		"replace_process",
		"report_complete",
		"report_verdict",
		"resume_process",
		"retire_process",
		"send_to_process",
		"signal_workflow_complete",
		"spawn_process",
		"stop_process",
	}
)

// recordingRegistrar records every registration, duplicates included.
type recordingRegistrar struct {
	registered []string
	handlers   map[command.CommandType]types.CommandHandler
}

func (r *recordingRegistrar) RegisterHandler(cmdType command.CommandType, h types.CommandHandler) {
	if r.handlers == nil {
		r.handlers = make(map[command.CommandType]types.CommandHandler)
	}
	r.registered = append(r.registered, string(cmdType))
	r.handlers[cmdType] = h
}

func (r *recordingRegistrar) sorted() []string {
	out := append([]string(nil), r.registered...)
	sort.Strings(out)
	return out
}

func fullHandlerDeps(t *testing.T) handler.HandlerDeps {
	return handler.HandlerDeps{
		ProcessRepo:        repository.NewMemoryProcessRepository(),
		TaskRepo:           repository.NewMemoryTaskRepository(),
		QueueRepo:          repository.NewMemoryQueueRepository(repository.DefaultQueueMaxSize),
		Registry:           process.NewProcessRegistry(),
		Spawner:            stubSpawner{},
		Deliverer:          &mockDeliverer{},
		TurnEnforcer:       handler.NewTurnCompletionTracker(),
		Tasks:              mocks.NewMockTaskExecutor(t),
		UncommittedChanges: func() (bool, error) { return false, nil },
		SessionDirProvider: staticSessionDir("/sessions/s"),
	}
}

type staticSessionDir string

func (s staticSessionDir) GetSessionDir() string { return string(s) }

type stubSpawner struct{}

func (stubSpawner) SpawnProcess(context.Context, string, repository.ProcessRole, handler.SpawnOptions) (*process.Process, error) {
	return nil, nil
}

type mockDeliverer struct{}

func (mockDeliverer) Deliver(_ context.Context, _, _ string) error { return nil }

func TestRegisterCoreHandlers_RegistersExactlyTheChatSet(t *testing.T) {
	r := &recordingRegistrar{}
	handler.RegisterCoreHandlers(r, fullHandlerDeps(t))
	require.Equal(t, preA5aSimpleInfrastructureCommands, r.sorted())
}

func TestRegisterOrchestrationHandlers_RegistersTheRest(t *testing.T) {
	core := &recordingRegistrar{}
	handler.RegisterCoreHandlers(core, fullHandlerDeps(t))
	orch := &recordingRegistrar{}
	handler.RegisterOrchestrationHandlers(orch, fullHandlerDeps(t))

	for _, cmd := range orch.registered {
		require.NotContains(t, core.registered, cmd, "%s registered by both", cmd)
	}
	both := &recordingRegistrar{}
	handler.RegisterCoreHandlers(both, fullHandlerDeps(t))
	handler.RegisterOrchestrationHandlers(both, fullHandlerDeps(t))
	require.Equal(t, preA5aInfrastructureCommands, both.sorted(), "no duplicates, none missing")
}

// Optional dependencies (turn enforcer, tracer, sounds, session-ref notifier, Fabric,
// uncommitted-changes checker, session metadata, workflow state, session dir) left nil
// register without panicking, and every handler is still built.
func TestRegisterHandlers_NilOptionalDeps(t *testing.T) {
	deps := handler.HandlerDeps{
		ProcessRepo: repository.NewMemoryProcessRepository(),
		TaskRepo:    repository.NewMemoryTaskRepository(),
		QueueRepo:   repository.NewMemoryQueueRepository(repository.DefaultQueueMaxSize),
		Registry:    process.NewProcessRegistry(),
		Spawner:     stubSpawner{},
		Deliverer:   &mockDeliverer{},
		Tasks:       mocks.NewMockTaskExecutor(t),
	}
	r := &recordingRegistrar{}
	require.NotPanics(t, func() {
		handler.RegisterCoreHandlers(r, deps)
		handler.RegisterOrchestrationHandlers(r, deps)
	})
	require.Equal(t, preA5aInfrastructureCommands, r.sorted())
	for cmdType, h := range r.handlers {
		require.NotNil(t, h, cmdType)
	}
}

func TestNewRoleClients(t *testing.T) {
	newProvider := func(c client.HeadlessClient, ext map[string]any, err error) client.AgentProvider {
		p := mocks.NewMockAgentProvider(t)
		p.EXPECT().Client().Return(c, err).Maybe()
		p.EXPECT().Extensions().Return(ext).Maybe()
		return p
	}
	coordClient := mocks.NewMockHeadlessClient(t)
	workerClient := mocks.NewMockHeadlessClient(t)

	t.Run("worker and observer fall back", func(t *testing.T) {
		clients, err := handler.NewRoleClients(client.AgentProviders{
			client.RoleCoordinator: newProvider(coordClient, map[string]any{"m": "c"}, nil),
		})
		require.NoError(t, err)
		want := handler.RoleClient{Client: coordClient, Extensions: map[string]any{"m": "c"}}
		require.Equal(t, handler.RoleClients{Coordinator: want, Worker: want, Observer: want}, clients)
	})

	t.Run("each role its own client", func(t *testing.T) {
		clients, err := handler.NewRoleClients(client.AgentProviders{
			client.RoleCoordinator: newProvider(coordClient, map[string]any{"m": "c"}, nil),
			client.RoleWorker:      newProvider(workerClient, map[string]any{"m": "w"}, nil),
		})
		require.NoError(t, err)
		require.Same(t, coordClient, clients.Coordinator.Client)
		require.Same(t, workerClient, clients.Worker.Client)
		require.Same(t, workerClient, clients.Observer.Client, "observer falls back to worker")
		require.Equal(t, map[string]any{"m": "w"}, clients.Observer.Extensions)
	})

	for role, name := range map[client.AgentProviderRole]string{
		client.RoleCoordinator: "coordinator", client.RoleWorker: "worker", client.RoleObserver: "observer",
	} {
		t.Run("error from "+name, func(t *testing.T) {
			providers := client.AgentProviders{
				client.RoleCoordinator: newProvider(coordClient, nil, nil),
				client.RoleWorker:      newProvider(workerClient, nil, nil),
				client.RoleObserver:    newProvider(workerClient, nil, nil),
			}
			providers[role] = newProvider(nil, nil, errors.New("boom"))
			_, err := handler.NewRoleClients(providers)
			require.ErrorContains(t, err, "failed to get "+name+" client: boom")
		})
	}
}
