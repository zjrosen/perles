// Package runtime builds the per-workflow orchestration runtime: the v2 infrastructure, the Fabric
// logger → broker → forwarder chain, the coordinator, worker and observer MCP servers, and the HTTP
// mux that serves them. The control plane Supervisor owns everything around it (worktree, listener,
// session, cold-resume restore and lifecycle).
package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/events"
	"github.com/zjrosen/perles/internal/orchestration/fabric"
	fabricpersist "github.com/zjrosen/perles/internal/orchestration/fabric/persistence"
	"github.com/zjrosen/perles/internal/orchestration/mcp"
	v2 "github.com/zjrosen/perles/internal/orchestration/v2"
	"github.com/zjrosen/perles/internal/orchestration/v2/adapter"
	"github.com/zjrosen/perles/internal/orchestration/v2/handler"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
	"github.com/zjrosen/perles/internal/pubsub"
)

// MCPRequestLogger records the requests an MCP server handles (the session's mcp_requests.jsonl).
type MCPRequestLogger interface {
	AttachMCPBroker(ctx context.Context, broker *pubsub.Broker[events.MCPEvent])
}

// Config configures Build.
type Config struct {
	// Infrastructure configures the v2 infrastructure. Its Port, WorkDir and TaskExecutor are
	// also given to the coordinator MCP server, and its Tracer traces coordinator tool calls.
	Infrastructure v2.InfrastructureConfig

	// NewInfrastructure creates the infrastructure. Nil means v2.NewInfrastructure.
	NewInfrastructure func(v2.InfrastructureConfig) (*v2.Infrastructure, error)

	// FabricLogDir is the directory the Fabric event log (fabric.jsonl) is written to. Required
	// when the infrastructure has a Fabric service.
	FabricLogDir string

	// AccountabilityWriter lets workers persist their accountability summaries. Optional.
	AccountabilityWriter mcp.AccountabilityWriter

	// MCPRequestLogger is attached to every MCP server's broker. Optional.
	MCPRequestLogger MCPRequestLogger

	// BeforeStart runs after the Fabric chain is wired and before the infrastructure starts, e.g.
	// to attach session logging or to restore persisted Fabric state. Optional.
	BeforeStart func(*v2.Infrastructure)
}

// Runtime is a built, started workflow runtime.
type Runtime struct {
	Infra *v2.Infrastructure
	// Mux serves /mcp (coordinator), /worker/<id> and /observer.
	Mux *http.ServeMux
	// FabricBroker batches @mention notifications; nil without a Fabric service.
	FabricBroker *fabric.Broker
	// FabricLogger persists Fabric events; nil without a Fabric service.
	FabricLogger *fabricpersist.EventLogger
}

// Build creates and starts the infrastructure, wires the Fabric chain and creates the MCP servers
// and their mux. The infrastructure's processor and the MCP servers live until ctx is cancelled.
// On error everything Build started is stopped again.
func Build(ctx context.Context, cfg Config) (_ *Runtime, err error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("building runtime: %w", err)
	}
	newInfra := cfg.NewInfrastructure
	if newInfra == nil {
		newInfra = v2.NewInfrastructure
	}

	infra, err := newInfra(cfg.Infrastructure)
	if err != nil {
		return nil, fmt.Errorf("creating infrastructure: %w", err)
	}
	rt := &Runtime{Infra: infra}
	defer func() {
		if err != nil {
			rt.stop()
		}
	}()

	if err := rt.wireFabric(cfg.FabricLogDir); err != nil {
		return nil, err
	}

	if cfg.BeforeStart != nil {
		cfg.BeforeStart(infra)
	}

	// InitSession is idempotent, so restored channels are reused.
	if err := infra.Start(ctx); err != nil {
		return nil, fmt.Errorf("starting infrastructure: %w", err)
	}

	rt.Mux = newMux(ctx, cfg, infra)
	return rt, nil
}

// wireFabric connects the Fabric service to its event log, the @mention broker and a forwarder
// that publishes Fabric events on the infrastructure's event bus for the dashboard.
func (rt *Runtime) wireFabric(logDir string) error {
	svc := rt.Infra.Core.FabricService
	if svc == nil {
		return nil
	}
	if logDir == "" {
		return errors.New("creating fabric event logger: no log directory")
	}

	logger, err := fabricpersist.NewEventLogger(logDir)
	if err != nil {
		return fmt.Errorf("creating fabric event logger: %w", err)
	}
	rt.FabricLogger = logger

	rt.FabricBroker = fabric.NewBroker(fabric.BrokerConfig{
		CmdSubmitter:  rt.Infra.Core.CmdSubmitter,
		Subscriptions: svc.SubscriptionRepository(),
		Participants:  svc.ParticipantRepository(),
		SlugLookup:    svc,
	})

	eventBus := rt.Infra.Core.EventBus
	forward := func(event fabric.Event) {
		eventBus.Publish(pubsub.UpdatedEvent, event)
	}
	svc.SetEventHandler(fabricpersist.ChainHandler(logger.HandleEvent, rt.FabricBroker.HandleEvent, forward))

	rt.FabricBroker.Start()
	return nil
}

// stop releases what a failed Build started.
func (rt *Runtime) stop() {
	if rt.FabricBroker != nil {
		rt.FabricBroker.Stop()
	}
	if rt.FabricLogger != nil {
		if err := rt.FabricLogger.Close(); err != nil {
			log.Debug(log.CatOrch, "Failed to close fabric logger", "subsystem", "runtime", "error", err)
		}
	}
	rt.Infra.Shutdown()
}

// newMux creates the coordinator, worker and observer MCP servers and routes /mcp, /worker/<id>
// and /observer to them.
func newMux(ctx context.Context, cfg Config, infra *v2.Infrastructure) *http.ServeMux {
	icfg := cfg.Infrastructure
	fabricSvc := infra.Core.FabricService

	coord := mcp.NewCoordinatorServerWithV2Adapter(icfg.WorkDir, icfg.Port, icfg.TaskExecutor, infra.Core.Adapter)
	if icfg.Tracer != nil {
		coord.SetTracer(icfg.Tracer)
	}
	if fabricSvc != nil {
		coord.SetFabricService(fabricSvc)
	}

	observer := mcp.NewObserverServer(repository.ObserverID)
	if fabricSvc != nil {
		observer.SetFabricService(fabricSvc)
	}

	if cfg.MCPRequestLogger != nil {
		cfg.MCPRequestLogger.AttachMCPBroker(ctx, coord.Broker())
		cfg.MCPRequestLogger.AttachMCPBroker(ctx, observer.Broker())
	}

	workers := &workerServers{
		ctx:                  ctx,
		accountabilityWriter: cfg.AccountabilityWriter,
		requestLogger:        cfg.MCPRequestLogger,
		v2Adapter:            infra.Core.Adapter,
		turnEnforcer:         infra.Internal.TurnEnforcer,
		fabricService:        fabricSvc,
		servers:              make(map[string]*mcp.WorkerServer),
	}

	mux := http.NewServeMux()
	mux.Handle("/mcp", coord.ServeHTTP())
	mux.HandleFunc("/worker/", workers.ServeHTTP)
	mux.Handle("/observer", observer.ServeHTTP())
	return mux
}

// workerServers creates one worker MCP server per worker ID, on first request to /worker/{id}.
type workerServers struct {
	ctx                  context.Context
	accountabilityWriter mcp.AccountabilityWriter
	requestLogger        MCPRequestLogger
	v2Adapter            *adapter.V2Adapter
	turnEnforcer         handler.TurnCompletionEnforcer
	fabricService        *fabric.Service

	mu      sync.RWMutex
	servers map[string]*mcp.WorkerServer
}

// ServeHTTP handles HTTP requests for worker MCP endpoints.
func (c *workerServers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	workerID := strings.TrimPrefix(r.URL.Path, "/worker/")
	if workerID == "" {
		http.Error(w, "worker ID required in path", http.StatusBadRequest)
		return
	}
	c.getOrCreate(workerID).ServeHTTP().ServeHTTP(w, r)
}

// getOrCreate returns an existing worker server or creates a new one.
func (c *workerServers) getOrCreate(workerID string) *mcp.WorkerServer {
	c.mu.RLock()
	ws, ok := c.servers[workerID]
	c.mu.RUnlock()
	if ok {
		return ws
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if ws, ok := c.servers[workerID]; ok {
		return ws
	}

	ws = mcp.NewWorkerServer(workerID)
	if c.accountabilityWriter != nil {
		ws.SetAccountabilityWriter(c.accountabilityWriter)
	}
	if c.v2Adapter != nil {
		ws.SetV2Adapter(c.v2Adapter)
	}
	if c.turnEnforcer != nil {
		ws.SetTurnEnforcer(c.turnEnforcer)
	}
	if c.fabricService != nil {
		ws.SetFabricService(c.fabricService)
	}
	if c.requestLogger != nil {
		c.requestLogger.AttachMCPBroker(c.ctx, ws.Broker())
	}

	c.servers[workerID] = ws
	log.Debug(log.CatOrch, "Created worker server", "subsystem", "runtime", "workerID", workerID)
	return ws
}
