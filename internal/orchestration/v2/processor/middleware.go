// Package processor provides middleware components for the command processor.
// Middleware wraps command handlers to add cross-cutting concerns like
// logging, command logging and persistence, and timeout enforcement.
package processor

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
)

// Middleware wraps a CommandHandler to add additional behavior.
// Middleware functions are composed using ChainMiddleware.
type Middleware func(CommandHandler) CommandHandler

// ChainMiddleware applies middlewares to a handler in reverse order.
// The first middleware in the list will be the outermost wrapper.
// For example: ChainMiddleware(handler, logging, dedup, timeout)
// Results in: logging(dedup(timeout(handler)))
func ChainMiddleware(handler CommandHandler, middlewares ...Middleware) CommandHandler {
	for i := range slices.Backward(middlewares) {
		handler = middlewares[i](handler)
	}
	return handler
}

// ===========================================================================
// Logging Middleware
// ===========================================================================

// LoggingMiddlewareConfig configures the logging middleware.
type LoggingMiddlewareConfig struct {
	// Reserved for future configuration options
}

// NewLoggingMiddleware creates a middleware that logs command execution.
func NewLoggingMiddleware(cfg LoggingMiddlewareConfig) Middleware {
	return func(next CommandHandler) CommandHandler {
		return HandlerFunc(func(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
			start := time.Now()

			// Extract trace ID if available
			traceID := ""
			if bc, ok := cmd.(*command.BaseCommand); ok {
				traceID = bc.TraceID()
			} else if hasTraceID, ok := cmd.(interface{ TraceID() string }); ok {
				traceID = hasTraceID.TraceID()
			}

			// Extract source if available
			source := ""
			if hasSource, ok := cmd.(interface{ Source() command.CommandSource }); ok {
				source = string(hasSource.Source())
			}

			// Execute the handler
			result, err := next.Handle(ctx, cmd)

			// Calculate duration
			duration := time.Since(start)

			// Log after processing
			if err != nil {
				log.Error(log.CatCommands, "command failed",
					"command_id", cmd.ID(),
					"command_type", cmd.Type().String(),
					"trace_id", traceID,
					"duration", duration,
					"source", source,
					"error", err.Error(),
				)
			} else if result != nil && !result.Success {
				errMsg := ""
				if result.Error != nil {
					errMsg = result.Error.Error()
				}
				log.Warn(log.CatCommands, "command completed with error result",
					"command_id", cmd.ID(),
					"command_type", cmd.Type().String(),
					"trace_id", traceID,
					"duration", duration,
					"source", source,
					"error", errMsg,
				)
			} else {
				log.Debug(log.CatCommands, "command completed",
					"command_id", cmd.ID(),
					"command_type", cmd.Type().String(),
					"trace_id", traceID,
					"duration", duration,
					"source", source,
					"success", result != nil && result.Success,
				)
			}

			return result, err
		})
	}
}

// ===========================================================================
// Command Log Middleware
// ===========================================================================

// CommandLogMiddlewareConfig configures the command log middleware.
type CommandLogMiddlewareConfig struct {
	// EventBus is the pub/sub broker for publishing CommandLogEvents.
	// If nil, the middleware will be a no-op.
	EventBus EventPublisher
}

// EventPublisher is an interface for publishing events.
// This allows the middleware to be tested with a mock publisher.
// Note: This uses a string type for eventType to avoid coupling to pubsub package.
type EventPublisher interface {
	Publish(eventType string, payload any)
}

// NewCommandLogMiddleware creates a middleware that emits CommandLogEvent for each
// processed command. This provides visibility into command processing for the UI.
// If the eventBus is nil, the middleware is a no-op (graceful degradation).
func NewCommandLogMiddleware(cfg CommandLogMiddlewareConfig) Middleware {
	return func(next CommandHandler) CommandHandler {
		return HandlerFunc(func(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
			// If no event bus, just pass through
			if cfg.EventBus == nil {
				return next.Handle(ctx, cmd)
			}

			start := time.Now()

			// Execute the handler
			result, err := next.Handle(ctx, cmd)

			// Calculate duration
			duration := time.Since(start)

			// Determine success and error
			var success bool
			var cmdErr error

			if err != nil {
				// Handler returned an error
				success = false
				cmdErr = err
			} else if result != nil && !result.Success {
				// Handler returned a failure result
				success = false
				cmdErr = result.Error
			} else {
				// Success
				success = true
			}

			// Extract source if available
			var source command.CommandSource
			if hasSource, ok := cmd.(interface{ Source() command.CommandSource }); ok {
				source = hasSource.Source()
			}

			// Extract trace ID if available
			var traceID string
			if hasTraceID, ok := cmd.(interface{ TraceID() string }); ok {
				traceID = hasTraceID.TraceID()
			}

			// Emit the event
			event := CommandLogEvent{
				CommandID:   cmd.ID(),
				CommandType: cmd.Type(),
				Source:      source,
				Success:     success,
				Error:       cmdErr,
				Duration:    duration,
				Timestamp:   time.Now(),
				TraceID:     traceID,
			}
			cfg.EventBus.Publish("updated", event)

			return result, err
		})
	}
}

// ===========================================================================
// Command Persistence Middleware
// ===========================================================================

// CommandWriter defines the interface for persisting command events to storage.
// This is implemented by session.Session.WriteCommandEvent.
type CommandWriter interface {
	WriteCommandEvent(event CommandEvent) error
}

// CommandEvent represents a V2 command processor event for persistence.
// This is the same structure as session.CommandEvent to avoid import cycles.
type CommandEvent struct {
	CommandID   string          `json:"command_id"`
	CommandType string          `json:"command_type"`
	Source      string          `json:"source"`
	Success     bool            `json:"success"`
	Error       string          `json:"error,omitempty"`
	DurationMs  int64           `json:"duration_ms"`
	Timestamp   time.Time       `json:"timestamp"`
	TraceID     string          `json:"trace_id,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	ResultData  any             `json:"result_data,omitempty"`
}

// CommandPersistenceMiddlewareConfig configures the command persistence middleware.
type CommandPersistenceMiddlewareConfig struct {
	// WriterProvider returns the current CommandWriter (session).
	// Using a provider function allows the writer to change (e.g., session restart).
	// If nil or returns nil, the middleware is a no-op.
	WriterProvider func() CommandWriter
}

// NewCommandPersistenceMiddleware creates a middleware that persists CommandEvents
// to commands.jsonl via the provided writer.
// If writerProvider is nil or returns nil, the middleware is a no-op (graceful degradation).
func NewCommandPersistenceMiddleware(cfg CommandPersistenceMiddlewareConfig) Middleware {
	return func(next CommandHandler) CommandHandler {
		return HandlerFunc(func(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
			// If no writer provider, just pass through
			if cfg.WriterProvider == nil {
				return next.Handle(ctx, cmd)
			}

			start := time.Now()

			// Execute the handler
			result, err := next.Handle(ctx, cmd)

			// Get the current writer (may be nil if session not started)
			writer := cfg.WriterProvider()
			if writer == nil {
				return result, err
			}

			// Calculate duration
			duration := time.Since(start)

			// Determine success and error
			var success bool
			var cmdErrStr string

			if err != nil {
				success = false
				cmdErrStr = err.Error()
			} else if result != nil && !result.Success {
				success = false
				if result.Error != nil {
					cmdErrStr = result.Error.Error()
				}
			} else {
				success = true
			}

			// Extract source if available
			var sourceStr string
			if hasSource, ok := cmd.(interface{ Source() command.CommandSource }); ok {
				sourceStr = string(hasSource.Source())
			}

			// Extract trace ID if available
			var traceID string
			if hasTraceID, ok := cmd.(interface{ TraceID() string }); ok {
				traceID = hasTraceID.TraceID()
			}

			// Serialize command payload for debugging (best effort, don't fail on errors)
			var payload json.RawMessage
			if payloadBytes, marshalErr := json.Marshal(cmd); marshalErr == nil {
				payload = payloadBytes
			}

			// Capture result data if available
			var resultData any
			if result != nil && result.Data != nil {
				resultData = result.Data
			}

			// Write the event (fire-and-forget, don't block command processing)
			event := CommandEvent{
				CommandID:   cmd.ID(),
				CommandType: cmd.Type().String(),
				Source:      sourceStr,
				Success:     success,
				Error:       cmdErrStr,
				DurationMs:  duration.Milliseconds(),
				Timestamp:   time.Now(),
				TraceID:     traceID,
				Payload:     payload,
				ResultData:  resultData,
			}

			if writeErr := writer.WriteCommandEvent(event); writeErr != nil {
				log.Warn(log.CatOrch, "failed to persist command event",
					"command_id", cmd.ID(),
					"error", writeErr,
				)
			}

			return result, err
		})
	}
}

// ===========================================================================
// Timeout Middleware
// ===========================================================================

// DefaultTimeoutWarningThreshold is the default threshold for logging slow handler warnings.
const DefaultTimeoutWarningThreshold = 100 * time.Millisecond

// TimeoutMiddlewareConfig configures the timeout middleware.
type TimeoutMiddlewareConfig struct {
	WarningThreshold time.Duration
}

// NewTimeoutMiddleware creates a middleware that logs warnings when handlers
// exceed the configured threshold.
// IMPORTANT: This middleware does NOT abort slow handlers - doing so could
// leave the system in an inconsistent state. It only logs warnings for
// performance monitoring.
func NewTimeoutMiddleware(cfg TimeoutMiddlewareConfig) Middleware {
	threshold := cfg.WarningThreshold
	if threshold == 0 {
		threshold = DefaultTimeoutWarningThreshold
	}

	return func(next CommandHandler) CommandHandler {
		return HandlerFunc(func(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
			start := time.Now()

			// Execute the handler
			result, err := next.Handle(ctx, cmd)

			// Check if handler exceeded threshold
			duration := time.Since(start)
			if duration > threshold {
				// Extract trace ID if available
				traceID := ""
				if hasTraceID, ok := cmd.(interface{ TraceID() string }); ok {
					traceID = hasTraceID.TraceID()
				}

				log.Warn(log.CatOrch, "handler exceeded time threshold",
					"command_id", cmd.ID(),
					"command_type", cmd.Type().String(),
					"trace_id", traceID,
					"duration", duration,
					"threshold", threshold,
				)
			}

			return result, err
		})
	}
}
