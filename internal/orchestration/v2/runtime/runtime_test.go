package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/mocks"
	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/fabric"
	fabricpersist "github.com/zjrosen/perles/internal/orchestration/fabric/persistence"
	v2 "github.com/zjrosen/perles/internal/orchestration/v2"
	"github.com/zjrosen/perles/internal/pubsub"
)

func testInfraConfig(t *testing.T) v2.InfrastructureConfig {
	t.Helper()
	provider := mocks.NewMockAgentProvider(t)
	provider.EXPECT().Client().Return(mocks.NewMockHeadlessClient(t), nil).Maybe()
	provider.EXPECT().Extensions().Return(map[string]any{}).Maybe()
	provider.EXPECT().Type().Return(client.ClientClaude).Maybe()
	return v2.InfrastructureConfig{
		Port:           8080,
		AgentProviders: client.AgentProviders{client.RoleCoordinator: provider},
		WorkDir:        t.TempDir(),
		TaskExecutor:   mocks.NewMockTaskExecutor(t),
	}
}

// recordingLogger records the MCP brokers attached for request logging.
type recordingLogger struct {
	mu       sync.Mutex
	attached int
}

func (l *recordingLogger) AttachMCPBroker(context.Context, *pubsub.Broker[events.MCPEvent]) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attached++
}

func (l *recordingLogger) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.attached
}

func buildRuntime(t *testing.T, cfg Config) *Runtime {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	rt, err := Build(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() {
		if rt.FabricBroker != nil {
			rt.FabricBroker.Stop()
		}
		if rt.FabricLogger != nil {
			require.NoError(t, rt.FabricLogger.Close())
		}
		rt.Infra.Shutdown()
		cancel()
	})
	return rt
}

// toolNames lists the tools the MCP endpoint at path serves.
func toolNames(t *testing.T, srv *httptest.Server, path string) []string {
	t.Helper()
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	resp, err := http.Post(srv.URL+path, "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, path)

	var out struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	names := make([]string, 0, len(out.Result.Tools))
	for _, tool := range out.Result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// A runtime built without the Supervisor serves the coordinator, worker and observer MCP servers.
func TestBuild_ServesRoleEndpoints(t *testing.T) {
	logger := &recordingLogger{}
	rt := buildRuntime(t, Config{
		Infrastructure:   testInfraConfig(t),
		FabricLogDir:     t.TempDir(),
		MCPRequestLogger: logger,
	})
	require.True(t, rt.Infra.Core.Processor.IsRunning())
	require.Equal(t, 2, logger.count(), "coordinator and observer brokers are logged")

	srv := httptest.NewServer(rt.Mux)
	defer srv.Close()

	coord := toolNames(t, srv, "/mcp")
	require.Contains(t, coord, "spawn_worker")
	require.Contains(t, coord, "fabric_send")

	worker := toolNames(t, srv, "/worker/worker-1")
	require.Contains(t, worker, "report_implementation_complete")
	require.Contains(t, worker, "fabric_join")
	require.NotContains(t, worker, "spawn_worker")
	require.Equal(t, 3, logger.count(), "the worker's broker is logged on its first request")
	toolNames(t, srv, "/worker/worker-1")
	require.Equal(t, 3, logger.count(), "a worker server is created once")

	observer := toolNames(t, srv, "/observer")
	require.Contains(t, observer, "fabric_inbox")
	require.NotContains(t, observer, "spawn_worker")
	require.NotContains(t, observer, "report_implementation_complete")

	resp, err := http.Post(srv.URL+"/worker/", "application/json", bytes.NewReader([]byte(`{}`)))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "a worker ID is required")
}

// Fabric messages sent through the built runtime are logged and reach the forwarder, which
// publishes them on the infrastructure's event bus.
func TestBuild_FabricMessagesReachForwarder(t *testing.T) {
	logDir := t.TempDir()
	var beforeStartRan bool
	rt := buildRuntime(t, Config{
		Infrastructure: testInfraConfig(t),
		FabricLogDir:   logDir,
		BeforeStart: func(infra *v2.Infrastructure) {
			beforeStartRan = true
			require.False(t, infra.Core.Processor.IsRunning(), "BeforeStart runs before Start")
		},
	})
	require.True(t, beforeStartRan)
	require.NotNil(t, rt.FabricBroker)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := rt.Infra.Core.EventBus.Subscribe(ctx)

	_, err := rt.Infra.Core.FabricService.SendMessage(fabric.SendMessageInput{
		ChannelSlug: "general",
		Content:     "hello from the runtime test",
		CreatedBy:   "coordinator",
	})
	require.NoError(t, err)

	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-sub:
			if fe, ok := ev.Payload.(fabric.Event); ok && fe.Type == fabric.EventMessagePosted {
				require.Contains(t, fe.Thread.Content, "hello from the runtime test")
				data, err := os.ReadFile(filepath.Join(logDir, fabricpersist.FabricEventsFile))
				require.NoError(t, err)
				require.Contains(t, string(data), "hello from the runtime test", "the event log persists it")
				return
			}
		case <-deadline:
			t.Fatal("fabric message never reached the event bus")
		}
	}
}

// requireNoLeak fails unless the goroutine count returns to before. Eventually runs the
// condition in a goroutine of its own, which is not counted.
func requireNoLeak(t *testing.T, before int) {
	t.Helper()
	require.Eventually(t, func() bool {
		return goruntime.NumGoroutine()-1 <= before
	}, 5*time.Second, 10*time.Millisecond, "goroutines leaked")
}

func TestBuild_Errors(t *testing.T) {
	t.Run("cancelled context", func(t *testing.T) {
		before := goruntime.NumGoroutine()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rt, err := Build(ctx, Config{Infrastructure: testInfraConfig(t), FabricLogDir: t.TempDir()})
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, rt)
		requireNoLeak(t, before)
	})

	t.Run("context cancelled before Start", func(t *testing.T) {
		before := goruntime.NumGoroutine()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, err := Build(ctx, Config{
			Infrastructure: testInfraConfig(t),
			FabricLogDir:   t.TempDir(),
			BeforeStart:    func(*v2.Infrastructure) { cancel() },
		})
		require.ErrorContains(t, err, "starting infrastructure")
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, rt)
		requireNoLeak(t, before)
	})

	t.Run("invalid infrastructure config", func(t *testing.T) {
		before := goruntime.NumGoroutine()
		cfg := testInfraConfig(t)
		cfg.Port = 0
		rt, err := Build(context.Background(), Config{Infrastructure: cfg, FabricLogDir: t.TempDir()})
		require.ErrorContains(t, err, "creating infrastructure")
		require.Nil(t, rt)
		requireNoLeak(t, before)
	})

	t.Run("infrastructure factory error", func(t *testing.T) {
		boom := errors.New("boom")
		rt, err := Build(context.Background(), Config{
			NewInfrastructure: func(v2.InfrastructureConfig) (*v2.Infrastructure, error) { return nil, boom },
		})
		require.ErrorIs(t, err, boom)
		require.Nil(t, rt)
	})

	t.Run("no fabric log directory", func(t *testing.T) {
		before := goruntime.NumGoroutine()
		rt, err := Build(context.Background(), Config{Infrastructure: testInfraConfig(t)})
		require.ErrorContains(t, err, "no log directory")
		require.Nil(t, rt)
		requireNoLeak(t, before)
	})

	t.Run("unwritable fabric log directory", func(t *testing.T) {
		before := goruntime.NumGoroutine()
		rt, err := Build(context.Background(), Config{
			Infrastructure: testInfraConfig(t),
			FabricLogDir:   filepath.Join(t.TempDir(), "missing"),
		})
		require.ErrorContains(t, err, "creating fabric event logger")
		require.Nil(t, rt)
		requireNoLeak(t, before)
	})
}
